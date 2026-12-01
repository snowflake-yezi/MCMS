package inbox

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
	"mcms/internal/stalwart"
)

const syncPageSize = 32

type Source interface {
	Folders(context.Context) ([]stalwart.Folder, error)
	State(context.Context) (string, error)
	ListIDs(context.Context, int, int) ([]string, string, error)
	Changes(context.Context, string, int) (stalwart.Delta, error)
	GetForIndex(context.Context, []string) ([]stalwart.Message, []string, error)
}

type cursor struct {
	emailState string
	epoch      int64
	position   int
	baseline   string
	queryState string
	roleState  string
}

func loadCursor(ctx context.Context, tx pgx.Tx, mailboxID string) (cursor, error) {
	var state cursor
	if _, err := tx.Exec(ctx, "INSERT INTO mcms_inbox_sync (mailbox_id) VALUES ($1) ON CONFLICT DO NOTHING", mailboxID); err != nil {
		return state, err
	}
	err := tx.QueryRow(ctx, `SELECT email_state, scan_epoch, scan_position, scan_baseline, query_state, role_state
		FROM mcms_inbox_sync WHERE mailbox_id = $1 FOR UPDATE`, mailboxID).Scan(&state.emailState, &state.epoch, &state.position, &state.baseline, &state.queryState, &state.roleState)
	return state, err
}

func (state cursor) save(ctx context.Context, tx pgx.Tx, mailboxID string) error {
	_, err := tx.Exec(ctx, `UPDATE mcms_inbox_sync SET email_state=$2, scan_epoch=$3, scan_position=$4, scan_baseline=$5,
		query_state=$6, role_state=$7 WHERE mailbox_id=$1`, mailboxID, state.emailState, state.epoch, state.position, state.baseline, state.queryState, state.roleState)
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
	batch := &pgx.Batch{}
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
			queueMessage(batch, mailboxID, epoch, message, roles)
			if createdSet[message.ID] {
				item := Summarize(mailboxID, message)
				for _, fid := range message.FolderIDs {
					if r := roles[fid]; r != "" {
						item.FolderRoles = append(item.FolderRoles, r)
					}
				}
				createdEvents = append(createdEvents, NewMessageEvent{
					Item:        item,
					BodyText:    clean(message.Text, 64<<10),
					Attachments: message.Attachments,
				})
			}
		}
		for _, id := range missing {
			if !remaining[id] {
				return nil, errors.New("unexpected missing email in JMAP index response")
			}
			delete(remaining, id)
			destroyed = append(destroyed, id)
		}
		if len(remaining) != 0 {
			return nil, errors.New("incomplete JMAP index response")
		}
	}
	if len(destroyed) > 0 {
		batch.Queue(`DELETE FROM mcms_inbox_message WHERE mailbox_id = $1 AND email_id = ANY($2::text[])`, mailboxID, destroyed)
	}
	if batch.Len() == 0 {
		return nil, nil
	}
	if err := tx.SendBatch(ctx, batch).Close(); err != nil {
		return nil, err
	}
	for i := range createdEvents {
		var seq int64
		if err := tx.QueryRow(ctx, `SELECT sync_seq FROM mcms_inbox_message WHERE mailbox_id=$1 AND email_id=$2`, mailboxID, createdEvents[i].Item.ID).Scan(&seq); err == nil {
			createdEvents[i].Item.SyncSeq = seq
		}
	}
	return createdEvents, nil
}

func (state *cursor) snapshot(ctx context.Context, tx pgx.Tx, source Source, mailboxID string, roles map[string]string) (bool, error) {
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
	state.queryState = queryState
	state.position += len(ids)
	if len(ids) == syncPageSize {
		return true, nil
	}
	if _, err := tx.Exec(ctx, `DELETE FROM mcms_inbox_message WHERE mailbox_id=$1 AND scan_epoch <> $2`, mailboxID, state.epoch); err != nil {
		return false, err
	}
	state.emailState = state.baseline
	state.baseline = ""
	state.position = 0
	state.queryState = ""
	return true, nil
}

func (state *cursor) changes(ctx context.Context, tx pgx.Tx, source Source, mailboxID string, roles map[string]string) (bool, []NewMessageEvent, error) {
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
	state.emailState = delta.State
	return delta.More, events, nil
}

func (store *Store) Sync(ctx context.Context, mailboxID string, source Source) error {
	folderSet, err := folderRoles(ctx, source)
	if err != nil {
		return err
	}
	for ctx.Err() == nil {
		pageCtx, cancel := context.WithTimeout(ctx, 45*time.Second)
		var more bool
		var newEvents []NewMessageEvent
		err := pgx.BeginFunc(pageCtx, store.pool, func(tx pgx.Tx) error {
			state, err := loadCursor(pageCtx, tx, mailboxID)
			if err != nil {
				return err
			}
			previous := state
			if state.roleState != folderSet.signature {
				state.rescan()
				state.roleState = folderSet.signature
			}
			if state.emailState == "" {
				more, err = state.snapshot(pageCtx, tx, source, mailboxID, folderSet.roles)
			} else {
				more, newEvents, err = state.changes(pageCtx, tx, source, mailboxID, folderSet.roles)
			}
			if err != nil || state == previous {
				return err
			}
			return state.save(pageCtx, tx, mailboxID)
		})
		cancel()
		if err == nil && store.OnNewMessage != nil && len(newEvents) > 0 {
			for _, evt := range newEvents {
				store.OnNewMessage(ctx, evt)
			}
		}
		if err != nil || !more {
			return err
		}
	}
	return ctx.Err()
}

func (store *Store) Refresh(ctx context.Context, mailboxID string, source Source, id string) error {
	ctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	folderSet, err := folderRoles(ctx, source)
	if err != nil {
		return err
	}
	return pgx.BeginFunc(ctx, store.pool, func(tx pgx.Tx) error {
		state, err := loadCursor(ctx, tx, mailboxID)
		if err != nil {
			return err
		}
		_, err = applyMessages(ctx, tx, source, mailboxID, state.epoch, folderSet.roles, []string{id}, nil, nil)
		return err
	})
}

func (store *Store) Run(ctx context.Context, mailboxID string, source Source, interval time.Duration) {
	if interval <= 0 {
		interval = 10 * time.Second
	}
	delay := interval
	for ctx.Err() == nil {
		err := store.Sync(ctx, mailboxID, source)
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			slog.Warn("mailbox sync will retry", "mailbox", mailboxID, "error", err)
			delay = min(delay*2, max(interval, 2*time.Minute))
		} else {
			delay = interval
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(delay):
		}
	}
}
