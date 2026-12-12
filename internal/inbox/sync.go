package inbox

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"mcms/internal/stalwart"
)

const syncPageSize = 32
const publishSeqLockID int64 = 50478162703901

type Source interface {
	Folders(context.Context) ([]stalwart.Folder, error)
	State(context.Context) (string, error)
	ListIDs(context.Context, int, int) ([]string, string, error)
	Changes(context.Context, string, int) (stalwart.Delta, error)
	GetForIndex(context.Context, []string) ([]stalwart.Message, []string, error)
}

type cursor struct {
	messageIDBackfilled     bool
	messageIDBackfillCursor string
	mailboxUID              string
	emailState              string
	epoch                   int64
	position                int
	baseline                string
	queryState              string
	roleState               string
}

func loadCursor(ctx context.Context, tx pgx.Tx, mailboxID string, source Source) (cursor, error) {
	var state cursor
	if _, err := tx.Exec(ctx, "INSERT INTO mcms_inbox_sync (mailbox_id,message_id_backfilled) VALUES ($1,true) ON CONFLICT DO NOTHING", mailboxID); err != nil {
		return state, err
	}
	err := tx.QueryRow(ctx, `SELECT email_state, scan_epoch, scan_position, scan_baseline, query_state, role_state, message_id_backfilled, message_id_backfill_cursor
		FROM mcms_inbox_sync WHERE mailbox_id = $1 FOR UPDATE`, mailboxID).Scan(&state.emailState, &state.epoch, &state.position, &state.baseline, &state.queryState, &state.roleState, &state.messageIDBackfilled, &state.messageIDBackfillCursor)
	if err == nil {
		err = tx.QueryRow(ctx, `SELECT coalesce((SELECT mailbox_uid FROM mcms_managed_mailbox WHERE address=$1),(SELECT mailbox_uid FROM mcms_static_mailbox WHERE address=$1),'static:'||$1)`, mailboxID).Scan(&state.mailboxUID)
		if bound, ok := source.(interface{ MailboxUID() string }); err == nil && ok && bound.MailboxUID() != "" && state.mailboxUID != bound.MailboxUID() {
			err = ErrMailboxChanged
		}
	}
	return state, err
}

func (state cursor) save(ctx context.Context, tx pgx.Tx, mailboxID string) error {
	_, err := tx.Exec(ctx, `UPDATE mcms_inbox_sync SET email_state=$2, scan_epoch=$3, scan_position=$4, scan_baseline=$5,
		query_state=$6, role_state=$7, message_id_backfilled=$8, message_id_backfill_cursor=$9 WHERE mailbox_id=$1`, mailboxID, state.emailState, state.epoch, state.position, state.baseline, state.queryState, state.roleState, state.messageIDBackfilled, state.messageIDBackfillCursor)
	return err
}

func (state *cursor) rescan() {
	state.position = 0
	state.baseline = ""
	state.emailState = ""
	state.queryState = ""
}

type folders struct {
	roles     map[string]string
	signature string
}

func folderRoles(ctx context.Context, source Source) (folders, error) {
	lookupCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	list, err := source.Folders(lookupCtx)
	if err != nil {
		return folders{}, err
	}
	roles := make(map[string]string)
	for _, folder := range list {
		if folder.Role != "" {
			roles[folder.ID] = folder.Role
		}
	}
	encoded, err := json.Marshal(roles)
	if err != nil {
		return folders{}, err
	}
	digest := sha256.Sum256(encoded)
	return folders{roles: roles, signature: hex.EncodeToString(digest[:])}, nil
}

func applyMessages(ctx context.Context, tx pgx.Tx, source Source, mailboxID string, epoch int64, roles map[string]string, changed, destroyed []string, createdSet map[string]bool) ([]NewMessageEvent, error) {
	// Fetch all JMAP message payloads before acquiring the short commit-order
	// publish lock so no network I/O runs while holding the advisory lock.
	destroyedSet := make(map[string]bool, len(destroyed))
	for _, id := range destroyed {
		destroyedSet[id] = true
	}
	var fetched []stalwart.Message
	var createdEvents []NewMessageEvent
	for start := 0; start < len(changed); start += syncPageSize {
		ids := changed[start:min(start+syncPageSize, len(changed))]
		messages, missing, err := source.GetForIndex(ctx, ids)
		if err != nil {
			return nil, err
		}
		remaining := make(map[string]bool, len(ids))
		for _, id := range ids {
			remaining[id] = true
		}
		for _, message := range messages {
			if !remaining[message.ID] {
				return nil, errors.New("unexpected email in JMAP index response")
			}
			delete(remaining, message.ID)
			fetched = append(fetched, message)
			if createdSet[message.ID] && !destroyedSet[message.ID] {
				item := Summarize(mailboxID, message)
				for _, fid := range message.FolderIDs {
					if r := roles[fid]; r != "" {
						item.FolderRoles = append(item.FolderRoles, r)
					}
				}
				atts := make([]stalwart.Attachment, 0, len(message.Attachments))
				for _, a := range message.Attachments {
					atts = append(atts, stalwart.Attachment{
						BlobID: clean(a.BlobID, 512),
						Name:   clean(a.Name, 512),
						Type:   clean(a.Type, 256),
						Size:   a.Size,
					})
				}
				createdEvents = append(createdEvents, NewMessageEvent{
					Item:        item,
					BodyText:    clean(message.Text, 64<<10),
					Attachments: atts,
				})
			}
		}
		for _, id := range missing {
			if !remaining[id] {
				return nil, errors.New("unexpected missing email in JMAP index response")
			}
			delete(remaining, id)
			destroyed = append(destroyed, id)
			destroyedSet[id] = true
		}
		if len(remaining) != 0 {
			return nil, errors.New("incomplete JMAP index response")
		}
	}
	if len(fetched) == 0 && len(destroyed) == 0 {
		return nil, nil
	}
	if len(fetched) > 0 {
		// Serialize sync_seq assignment with transaction commit order so concurrent
		// mailbox syncs can never publish out-of-order cursors to pull consumers.
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1)`, publishSeqLockID); err != nil {
			return nil, err
		}
	}
	batch := &pgx.Batch{}
	for _, message := range fetched {
		queueMessage(batch, mailboxID, epoch, message, roles)
	}
	if len(destroyed) > 0 {
		batch.Queue(`DELETE FROM mcms_inbox_message WHERE mailbox_id = $1 AND email_id = ANY($2::text[])`, mailboxID, destroyed)
	}
	results := tx.SendBatch(ctx, batch)
	seqs := make(map[string]int64, len(fetched))
	for range fetched {
		var emailID string
		var seq int64
		if err := results.QueryRow().Scan(&emailID, &seq); err != nil {
			_ = results.Close()
			return nil, err
		}
		seqs[emailID] = seq
	}
	if len(destroyed) > 0 {
		if _, err := results.Exec(); err != nil {
			_ = results.Close()
			return nil, err
		}
	}
	if err := results.Close(); err != nil {
		return nil, err
	}
	filtered := createdEvents[:0]
	for _, evt := range createdEvents {
		if destroyedSet[evt.Item.ID] {
			continue
		}
		if seq, ok := seqs[evt.Item.ID]; ok {
			evt.Item.SyncSeq = seq
			filtered = append(filtered, evt)
		}
	}
	return filtered, nil
}

func (state *cursor) snapshot(ctx context.Context, tx pgx.Tx, source Source, mailboxID string, roles map[string]string, changed *bool) (bool, error) {
	if state.baseline == "" {
		baseline, err := source.State(ctx)
		if err != nil {
			return false, err
		}
		if baseline == "" {
			return false, errors.New("missing JMAP email state")
		}
		state.epoch++
		state.baseline = baseline
	}
	ids, queryState, err := source.ListIDs(ctx, state.position, syncPageSize)
	if err != nil {
		return false, err
	}
	if queryState == "" {
		return false, errors.New("missing JMAP query state")
	}
	if state.position != 0 && state.queryState != queryState {
		state.rescan()
		return true, nil
	}
	if _, err := applyMessages(ctx, tx, source, mailboxID, state.epoch, roles, ids, nil, nil); err != nil {
		return false, err
	}
	*changed = len(ids) > 0
	state.queryState = queryState
	state.position += len(ids)
	if len(ids) == syncPageSize {
		return true, nil
	}
	deleted, err := tx.Exec(ctx, `DELETE FROM mcms_inbox_message WHERE mailbox_id=$1 AND scan_epoch <> $2`, mailboxID, state.epoch)
	if err != nil {
		return false, err
	}
	*changed = *changed || deleted.RowsAffected() > 0
	state.emailState = state.baseline
	state.baseline = ""
	state.position = 0
	state.queryState = ""
	return true, nil
}

func (state *cursor) changes(ctx context.Context, tx pgx.Tx, source Source, mailboxID string, roles map[string]string, changed *bool) (bool, []NewMessageEvent, error) {
	delta, err := source.Changes(ctx, state.emailState, syncPageSize)
	if errors.Is(err, stalwart.ErrResync) {
		state.rescan()
		return true, nil, nil
	}
	if err != nil {
		return false, nil, err
	}
	if delta.State == "" || (delta.More && delta.State == state.emailState) {
		return false, nil, errors.New("invalid JMAP changes checkpoint")
	}
	var createdSet map[string]bool
	if len(delta.Created) > 0 {
		createdSet = make(map[string]bool, len(delta.Created))
		for _, id := range delta.Created {
			createdSet[id] = true
		}
	}
	events, err := applyMessages(ctx, tx, source, mailboxID, state.epoch, roles, delta.Changed, delta.Destroyed, createdSet)
	if err != nil {
		return false, nil, err
	}
	for i := range events {
		events[i].Item.MailboxUID = state.mailboxUID
	}
	*changed = len(delta.Changed)+len(delta.Destroyed) > 0
	state.emailState = delta.State
	return delta.More, events, nil
}

func (state *cursor) backfillMessageIDs(ctx context.Context, tx pgx.Tx, source Source, mailboxID string) (bool, error) {
	rows, err := tx.Query(ctx, `SELECT email_id FROM mcms_inbox_message WHERE mailbox_id=$1 AND message_id='' AND email_id>$2 ORDER BY email_id LIMIT $3`, mailboxID, state.messageIDBackfillCursor, syncPageSize)
	if err != nil {
		return false, err
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return false, err
	}
	if len(ids) > 0 {
		messages, missing, err := source.GetForIndex(ctx, ids)
		if err != nil {
			return false, err
		}
		pending := make(map[string]bool, len(ids))
		for _, id := range ids {
			pending[id] = true
		}
		batch := &pgx.Batch{}
		for _, m := range messages {
			if !pending[m.ID] {
				return false, errors.New("unexpected email in backfill response")
			}
			delete(pending, m.ID)
			if len(m.MessageID) > 0 {
				if mid := stalwart.NormalizeMessageID(m.MessageID[0]); mid != "" {
					batch.Queue(`UPDATE mcms_inbox_message SET message_id=$3 WHERE mailbox_id=$1 AND email_id=$2 AND message_id=''`, mailboxID, m.ID, mid)
				}
			}
		}
		for _, id := range missing {
			if !pending[id] {
				return false, errors.New("unexpected missing email in backfill response")
			}
			delete(pending, id)
		}
		if len(pending) > 0 {
			return false, errors.New("incomplete backfill response")
		}
		if batch.Len() > 0 {
			if err := tx.SendBatch(ctx, batch).Close(); err != nil {
				return false, err
			}
		}
		state.messageIDBackfillCursor = ids[len(ids)-1]
	}
	state.messageIDBackfilled = len(ids) < syncPageSize
	if state.messageIDBackfilled {
		state.messageIDBackfillCursor = ""
	}
	return !state.messageIDBackfilled, nil
}

func (store *Store) Sync(ctx context.Context, mailboxID string, source Source) error {
	_, err := store.SyncBounded(ctx, mailboxID, source, 0, 0)
	return err
}

// SyncBounded yields at a committed page boundary when either budget is exhausted.
func (store *Store) SyncBounded(ctx context.Context, mailboxID string, source Source, maxPages int, maxDuration time.Duration) (bool, error) {
	start := time.Now()
	folderSet, err := folderRoles(ctx, source)
	if err != nil {
		return false, err
	}
	for page := 1; ctx.Err() == nil; page++ {
		pageCtx, cancel := context.WithTimeout(ctx, 45*time.Second)
		var more, changed bool
		var mailboxUID string
		var newEvents []NewMessageEvent
		err := pgx.BeginFunc(pageCtx, store.pool, func(tx pgx.Tx) error {
			state, err := loadCursor(pageCtx, tx, mailboxID, source)
			if err != nil {
				return err
			}
			mailboxUID = state.mailboxUID
			previous := state
			if state.roleState != folderSet.signature {
				state.rescan()
				state.roleState = folderSet.signature
			}
			if state.emailState == "" {
				more, err = state.snapshot(pageCtx, tx, source, mailboxID, folderSet.roles, &changed)
			} else {
				more, newEvents, err = state.changes(pageCtx, tx, source, mailboxID, folderSet.roles, &changed)
				if err == nil && !more && !state.messageIDBackfilled {
					// Commit deltas and release their publish lock before fetching history.
					if changed {
						more = true
					} else {
						more, err = state.backfillMessageIDs(pageCtx, tx, source, mailboxID)
					}
				}
			}
			if err != nil || state == previous {
				return err
			}
			if err := state.save(pageCtx, tx, mailboxID); err != nil {
				return err
			}
			if len(newEvents) > 0 && store.OnNewMessageTx != nil {
				if err := store.OnNewMessageTx(pageCtx, tx, newEvents); err != nil {
					return err
				}
			}
			return nil
		})
		cancel()
		if err == nil && changed && store.OnMailboxChanged != nil {
			store.OnMailboxChanged(ctx, mailboxID, mailboxUID, newEvents)
		}
		if err == nil && store.OnNewMessage != nil && len(newEvents) > 0 {
			for _, evt := range newEvents {
				ruleCtx, cancelRule := context.WithTimeout(context.WithoutCancel(ctx), 20*time.Second)
				store.OnNewMessage(ruleCtx, evt)
				cancelRule()
			}
		}
		if err != nil || !more {
			return false, err
		}
		if (maxPages > 0 && page >= maxPages) || (maxDuration > 0 && time.Since(start) >= maxDuration) {
			return true, nil
		}
	}
	return false, ctx.Err()
}

func (store *Store) Refresh(ctx context.Context, mailboxID string, source Source, id string) error {
	ctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	folderSet, err := folderRoles(ctx, source)
	if err != nil {
		return err
	}
	var mailboxUID string
	err = pgx.BeginFunc(ctx, store.pool, func(tx pgx.Tx) error {
		state, err := loadCursor(ctx, tx, mailboxID, source)
		if err != nil {
			return err
		}
		mailboxUID = state.mailboxUID
		_, err = applyMessages(ctx, tx, source, mailboxID, state.epoch, folderSet.roles, []string{id}, nil, nil)
		return err
	})
	if err == nil && store.OnMailboxChanged != nil {
		store.OnMailboxChanged(ctx, mailboxID, mailboxUID, nil)
	}
	return err
}
