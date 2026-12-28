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
	ListIDs(context.Context, int, int) (stalwart.ListResult, error)
	Changes(context.Context, string, int) (stalwart.Delta, error)
	GetForIndex(context.Context, []string) ([]stalwart.Message, []string, error)
}

type cursor struct {
	version                 uint32 // xmin also detects local delete/refresh writes without a JMAP state change.
	messageIDBackfilled     bool
	messageIDBackfillCursor string
	mailboxUID              string
	emailState              string
	epoch                   int64
	position, total         int
	unstable, verifying     bool
	baseline                string
	queryState              string
	roleState               string
}

type cursorReader interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}

// Read ownership and the cursor from one snapshot. An idle poll needs no
// explicit transaction. For a write, recheck ownership after the lock wait.
func loadCursor(ctx context.Context, db cursorReader, mailboxID string, source Source, lock bool) (cursor, error) {
	var state cursor
	const owner = `coalesce((SELECT mailbox_uid FROM mcms_managed_mailbox WHERE address=$1),
        (SELECT mailbox_uid FROM mcms_static_mailbox WHERE address=$1),'static:'||$1)`
	query := `SELECT xmin,email_state, scan_epoch, scan_position, scan_total, scan_unstable,
        scan_verifying, scan_baseline, query_state, role_state, message_id_backfilled,
        message_id_backfill_cursor, ` + owner + ` FROM mcms_inbox_sync WHERE mailbox_id = $1`
	if lock {
		query += " FOR UPDATE"
	}
	err := db.QueryRow(ctx, query, mailboxID).Scan(&state.version, &state.emailState, &state.epoch, &state.position, &state.total, &state.unstable, &state.verifying, &state.baseline, &state.queryState, &state.roleState, &state.messageIDBackfilled, &state.messageIDBackfillCursor, &state.mailboxUID)
	if err == nil && lock {
		err = db.QueryRow(ctx, "SELECT "+owner, mailboxID).Scan(&state.mailboxUID)
	}
	if bound, ok := source.(interface{ MailboxUID() string }); err == nil && ok && bound.MailboxUID() != "" && state.mailboxUID != bound.MailboxUID() {
		return state, ErrMailboxChanged
	}
	return state, err
}

func (store *Store) startPage(ctx context.Context, mailboxID string, source Source, refreshID string) (cursor, []string, error) {
	state, err := loadCursor(ctx, store.pool, mailboxID, source, false)
	if err == nil && (refreshID != "" || !state.verifying && (state.emailState == "" || state.messageIDBackfilled)) {
		return state, nil, nil
	}
	missing := errors.Is(err, pgx.ErrNoRows)
	if err != nil && !missing {
		return state, nil, err
	}
	var ids []string
	err = pgx.BeginFunc(ctx, store.pool, func(tx pgx.Tx) error {
		if missing {
			if _, err := tx.Exec(ctx, "INSERT INTO mcms_inbox_sync (mailbox_id,message_id_backfilled) VALUES ($1,true) ON CONFLICT DO NOTHING", mailboxID); err != nil {
				return err
			}
		}
		var err error
		state, err = loadCursor(ctx, tx, mailboxID, source, false)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrMailboxChanged
		}
		if err != nil || refreshID != "" {
			return err
		}
		if state.verifying {
			rows, err := tx.Query(ctx, `SELECT email_id FROM mcms_inbox_message WHERE mailbox_id=$1 AND scan_epoch<>$2 ORDER BY email_id LIMIT $3`, mailboxID, state.epoch, syncPageSize)
			if err != nil {
				return err
			}
			ids, err = pgx.CollectRows(rows, pgx.RowTo[string])
			return err
		}
		if state.emailState != "" && !state.messageIDBackfilled {
			ids, err = state.backfillIDs(ctx, tx, mailboxID)
		}
		return err
	})
	return state, ids, err
}

func (state cursor) save(ctx context.Context, tx pgx.Tx, mailboxID string) error {
	_, err := tx.Exec(ctx, `UPDATE mcms_inbox_sync SET email_state=$2, scan_epoch=$3, scan_position=$4, scan_baseline=$5,
		query_state=$6, role_state=$7, message_id_backfilled=$8, message_id_backfill_cursor=$9, scan_total=$10, scan_unstable=$11, scan_verifying=$12 WHERE mailbox_id=$1`, mailboxID, state.emailState, state.epoch, state.position, state.baseline, state.queryState, state.roleState, state.messageIDBackfilled, state.messageIDBackfillCursor, state.total, state.unstable, state.verifying)
	return err
}

func (state *cursor) rescan(checkpoint string) {
	state.position, state.total = 0, 0
	state.unstable, state.verifying = false, false
	state.baseline = checkpoint
	if checkpoint != "" {
		state.epoch++
	}
	state.emailState = ""
	state.queryState = ""
}

type folders struct {
	roles     map[string]string
	signature string
}

type folderChangeSource interface {
	FolderChanges(context.Context, string, int) ([]stalwart.Folder, stalwart.Delta, error)
}

// Only a normal incremental poll may combine the reads. Discard the delta
// below if a role change requires a fresh snapshot.
func pollFolders(ctx context.Context, source Source, since string) (folders, *stalwart.Delta, error) {
	lookupCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	if batch, ok := source.(folderChangeSource); ok && since != "" {
		list, delta, err := batch.FolderChanges(lookupCtx, since, syncPageSize)
		if err == nil {
			roles, err := folderRoles(list)
			return roles, &delta, err
		}
		if !errors.Is(err, errors.ErrUnsupported) && !errors.Is(err, stalwart.ErrResync) {
			return folders{}, nil, err
		}
		// Repeat the standard reads on history expiry to preserve the
		// existing role-rescan and cannotCalculateChanges paths.
	}
	list, err := source.Folders(lookupCtx)
	if err != nil {
		return folders{}, nil, err
	}
	roles, err := folderRoles(list)
	return roles, nil, err
}

func folderRoles(list []stalwart.Folder) (folders, error) {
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

type syncPage struct {
	fetched                []stalwart.Message
	destroyed              []string
	created                []NewMessageEvent
	updates                pgx.Batch
	finishScan, pruneEpoch bool
}

func (p *syncPage) fetch(ctx context.Context, source Source, mailboxID string, roles map[string]string, changed, destroyed []string, createdSet map[string]bool) error {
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
			return err
		}
		remaining := make(map[string]bool, len(ids))
		for _, id := range ids {
			remaining[id] = true
		}
		for _, message := range messages {
			if !remaining[message.ID] {
				return errors.New("unexpected email in JMAP index response")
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
				return errors.New("unexpected missing email in JMAP index response")
			}
			delete(remaining, id)
			destroyed = append(destroyed, id)
			destroyedSet[id] = true
		}
		if len(remaining) != 0 {
			return errors.New("incomplete JMAP index response")
		}
	}
	p.fetched, p.destroyed, p.created = fetched, destroyed, createdEvents
	return nil
}

func (p *syncPage) applyMessagesBatch(ctx context.Context, tx pgx.Tx, mailboxID string, epoch int64, roles map[string]string) ([]NewMessageEvent, error) {
	fetched, destroyed, createdEvents := p.fetched, p.destroyed, p.created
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
		if seq, ok := seqs[evt.Item.ID]; ok {
			evt.Item.SyncSeq = seq
			filtered = append(filtered, evt)
		}
	}
	return filtered, nil
}

func (state *cursor) snapshot(ctx context.Context, p *syncPage, source Source, mailboxID string, roles map[string]string) (bool, error) {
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
	page, err := source.ListIDs(ctx, state.position, syncPageSize)
	if err != nil {
		return false, err
	}
	ids, queryState := page.IDs, page.QueryState
	if queryState == "" {
		return false, errors.New("missing JMAP query state")
	}
	if page.Total != nil && (*page.Total < 0 || len(ids) > 0 && *page.Total < state.position+len(ids) || len(ids) == 0 && *page.Total > state.position) {
		return false, errors.New("inconsistent JMAP query total")
	}
	if len(ids) > 0 && page.Position != nil && *page.Position != state.position {
		return false, errors.New("unexpected JMAP query position")
	}
	// Keep the pre-scan checkpoint even as arrivals change queryState. Changes
	// replays arrivals (including those already seen at the tail) as live events.
	if err := p.fetch(ctx, source, mailboxID, roles, ids, nil, nil); err != nil {
		return false, err
	}
	// Persist the first upper bound across jobs. Never chase a growing tail.
	if state.total == 0 && page.Total != nil {
		// An in-flight scan upgraded from an older cursor has no history of shifts.
		state.unstable = state.unstable || state.position > 0
		state.total = *page.Total
	}
	if page.Unstable || state.position > 0 && state.queryState != queryState {
		state.unstable = true
	}
	state.queryState = queryState
	state.position += len(ids)
	if len(ids) > 0 && (state.total == 0 || state.position < state.total) && (page.Total == nil || state.position < *page.Total) {
		return true, nil
	}
	if state.unstable {
		// Offset shifts may have skipped unchanged mail. Check one bounded
		// batch per step, with the same cursor CAS as a normal page.
		state.verifying = true
	} else {
		state.finishSnapshot(p)
	}
	return true, nil
}

func (state *cursor) finishSnapshot(p *syncPage) {
	p.finishScan = true
	p.pruneEpoch = !state.unstable && !state.verifying
	state.emailState, state.baseline, state.queryState = state.baseline, "", ""
	state.position, state.total = 0, 0
	state.unstable, state.verifying = false, false
}

func (p *syncPage) verify(ctx context.Context, source Source, mailboxID string, epoch int64, roles map[string]string, ids []string) error {
	if len(ids) == 0 {
		return nil
	}
	checker, ok := source.(interface {
		MissingIDs(context.Context, []string) ([]string, error)
	})
	if !ok {
		return p.fetch(ctx, source, mailboxID, roles, ids, nil, nil)
	}
	missing, err := checker.MissingIDs(ctx, ids)
	if err != nil {
		return err
	}
	p.destroyed = missing
	p.updates.Queue(`UPDATE mcms_inbox_message SET scan_epoch=$2 WHERE mailbox_id=$1 AND email_id=ANY($3::text[])`, mailboxID, epoch, ids)
	return nil
}

func (state *cursor) changes(ctx context.Context, p *syncPage, source Source, mailboxID string, roles map[string]string, prefetched *stalwart.Delta) (bool, error) {
	var delta stalwart.Delta
	var err error
	if prefetched != nil {
		delta = *prefetched
	} else {
		delta, err = source.Changes(ctx, state.emailState, syncPageSize)
	}
	if errors.Is(err, stalwart.ErrResync) {
		state.rescan("")
		return true, nil
	}
	if err != nil {
		return false, err
	}
	if delta.State == "" || (delta.More && delta.State == state.emailState) {
		return false, errors.New("invalid JMAP changes checkpoint")
	}
	var createdSet map[string]bool
	if len(delta.Created) > 0 {
		createdSet = make(map[string]bool, len(delta.Created))
		for _, id := range delta.Created {
			createdSet[id] = true
		}
	}
	err = p.fetch(ctx, source, mailboxID, roles, delta.Changed, delta.Destroyed, createdSet)
	if err != nil {
		return false, err
	}
	for i := range p.created {
		p.created[i].Item.MailboxUID = state.mailboxUID
	}
	state.emailState = delta.State
	return delta.More, nil
}

func (state *cursor) backfillIDs(ctx context.Context, tx pgx.Tx, mailboxID string) ([]string, error) {
	rows, err := tx.Query(ctx, `SELECT email_id FROM mcms_inbox_message WHERE mailbox_id=$1 AND (message_id='' OR body_chars IS NULL) AND email_id>$2 ORDER BY email_id LIMIT $3`, mailboxID, state.messageIDBackfillCursor, syncPageSize)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

func (state *cursor) backfillMessageIDs(ctx context.Context, batch *pgx.Batch, source Source, mailboxID string, ids []string) (bool, error) {
	if len(ids) > 0 {
		messages, missing, err := source.GetForIndex(ctx, ids)
		if err != nil {
			return false, err
		}
		pending := make(map[string]bool, len(ids))
		for _, id := range ids {
			pending[id] = true
		}
		for _, m := range messages {
			if !pending[m.ID] {
				return false, errors.New("unexpected email in backfill response")
			}
			delete(pending, m.ID)
			// Rebuild text and its boundary together from the same Stalwart snapshot.
			// UPDATE keeps sync_seq and avoids generating delivery events for old mail.
			item := Summarize(mailboxID, m)
			text, bodyChars := indexText(mailboxID, item, m)
			batch.Queue(`UPDATE mcms_inbox_message
				SET message_id=CASE WHEN message_id='' THEN $3 ELSE message_id END,
				    search_text=$4, search_vector=array_to_tsvector($5::text[]), body_chars=$6
				WHERE mailbox_id=$1 AND email_id=$2 AND (body_chars IS NULL OR (message_id='' AND $3<>''))`,
				mailboxID, m.ID, item.MessageID, text, hanTerms(text), bodyChars)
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
	var folderSet folders
	for page := 1; ctx.Err() == nil; page++ {
		pageCtx, cancel := context.WithTimeout(ctx, 45*time.Second)
		more, err := store.syncStep(pageCtx, mailboxID, source, &folderSet, "")
		cancel()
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
	if id == "" {
		return errors.New("missing email ID")
	}
	for ctx.Err() == nil {
		retry, err := store.syncStep(ctx, mailboxID, source, &folders{}, id)
		if err != nil || !retry {
			return err
		}
	}
	return ctx.Err()
}

var errCursorMoved = errors.New("inbox cursor moved")

func (store *Store) syncStep(ctx context.Context, mailboxID string, source Source, fs *folders, refreshID string) (bool, error) {
	previous, ids, err := store.startPage(ctx, mailboxID, source, refreshID)
	if err != nil {
		return false, err
	}

	// Stage the entire page, including historical search metadata, without a pool connection.
	var prefetched *stalwart.Delta
	if fs.signature == "" || previous.roleState != fs.signature {
		since := previous.emailState
		if refreshID != "" || previous.verifying {
			since = ""
		}
		*fs, prefetched, err = pollFolders(ctx, source, since)
		if err != nil {
			return false, err
		}
	}
	state := previous
	var p syncPage
	var more bool
	var snapshot bool
	if refreshID != "" {
		err = p.fetch(ctx, source, mailboxID, fs.roles, []string{refreshID}, nil, nil)
	} else {
		if state.roleState != fs.signature {
			// Replay Changes from the committed checkpoint after rebuilding roles,
			// even if the scan spans jobs or restarts on another role change.
			checkpoint := state.emailState
			if checkpoint == "" {
				checkpoint = state.baseline
			}
			state.rescan(checkpoint)
			state.roleState = fs.signature
		}
		if state.verifying {
			snapshot, more = true, true
			err = p.verify(ctx, source, mailboxID, state.epoch, fs.roles, ids)
			if len(ids) < syncPageSize {
				state.finishSnapshot(&p)
			}
		} else if state.emailState == "" {
			snapshot = true
			more, err = state.snapshot(ctx, &p, source, mailboxID, fs.roles)
		} else {
			more, err = state.changes(ctx, &p, source, mailboxID, fs.roles, prefetched)
			if err == nil && !more && !state.messageIDBackfilled {
				if len(p.fetched)+len(p.destroyed) > 0 {
					more = true
				} else {
					more, err = state.backfillMessageIDs(ctx, &p.updates, source, mailboxID, ids)
				}
			}
		}
	}
	if err != nil {
		return false, err
	}
	changed := len(p.fetched)+len(p.destroyed) > 0
	// Empty polls can finish with a read-only check. Keep the UID and xmin
	// comparison even when the remote state did not move.
	validate := func(db cursorReader, lock bool) error {
		live, err := loadCursor(ctx, db, mailboxID, source, lock)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrMailboxChanged
		}
		if err != nil {
			return err
		}
		if live.mailboxUID != previous.mailboxUID {
			return ErrMailboxChanged
		}
		if live != previous {
			return errCursorMoved
		}
		return nil
	}
	if !snapshot && !changed && state == previous && p.updates.Len() == 0 {
		if err := validate(store.pool, false); errors.Is(err, errCursorMoved) {
			*fs = folders{}
			return true, nil
		} else if err != nil {
			return false, err
		}
		return more, nil
	}
	var events []NewMessageEvent
	err = pgx.BeginFunc(ctx, store.pool, func(tx pgx.Tx) error {
		if err := validate(tx, true); err != nil {
			return err
		}
		var err error
		events, err = p.applyMessagesBatch(ctx, tx, mailboxID, state.epoch, fs.roles)
		if err != nil {
			return err
		}
		if p.pruneEpoch {
			deleted, err := tx.Exec(ctx, `DELETE FROM mcms_inbox_message WHERE mailbox_id=$1 AND scan_epoch <> $2`, mailboxID, state.epoch)
			if err != nil {
				return err
			}
			changed = changed || deleted.RowsAffected() > 0
		}
		if p.updates.Len() > 0 {
			if err := tx.SendBatch(ctx, &p.updates).Close(); err != nil {
				return err
			}
		}
		if len(events) > 0 && store.OnNewMessageTx != nil {
			if err := store.OnNewMessageTx(ctx, tx, events); err != nil {
				return err
			}
		}
		if state != previous || changed || p.updates.Len() > 0 {
			return state.save(ctx, tx, mailboxID)
		}
		return nil
	})
	if errors.Is(err, errCursorMoved) {
		*fs = folders{}
		return true, nil
	}
	if err != nil {
		return false, err
	}
	if snapshot {
		// Coalesce historical pages into a single invalidation, not live activity.
		if p.finishScan && (changed || previous.position > 0) && store.OnSnapshotComplete != nil {
			store.OnSnapshotComplete(mailboxID, state.mailboxUID)
		}
	} else if changed && store.OnMailboxChanged != nil {
		store.OnMailboxChanged(ctx, mailboxID, state.mailboxUID, events)
	}
	if len(events) > 0 && store.OnNewMessage != nil {
		notify, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		for _, evt := range events {
			store.OnNewMessage(notify, evt)
		}
	}
	return more, nil
}
