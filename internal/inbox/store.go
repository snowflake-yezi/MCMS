package inbox

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"mcms/internal/delivery"
	"mcms/internal/stalwart"
)

//go:embed schema.sql
var schema string

var ErrMailboxChanged = errors.New("mailbox identity changed")
var ErrInvalidQuery = errors.New("invalid mailbox search")

type NewMessageEvent struct {
	Item        Item
	BodyText    string
	Attachments []stalwart.Attachment
}

type Store struct {
	pool               *pgxpool.Pool
	OnMailboxChanged   func(context.Context, string, string, []NewMessageEvent)
	OnSnapshotComplete func(mailboxID, mailboxUID string)
	OnNewMessageTx     func(context.Context, pgx.Tx, []NewMessageEvent) error
	OnNewMessage       func(context.Context, NewMessageEvent)
}

func New(pool *pgxpool.Pool) *Store { return &Store{pool: pool} }

func (store *Store) Migrate(ctx context.Context) error {
	// Use a dedicated session so the migration lock also covers the concurrent
	// index build after the schema transaction commits. Closing releases the lock.
	pooled, err := store.pool.Acquire(ctx)
	if err != nil {
		return err
	}
	conn := pooled.Hijack()
	defer conn.Close(context.Background())
	// A blocking advisory-lock statement holds a snapshot that a concurrent
	// partial index build may need to drain. Wait between statements instead.
	for {
		var locked bool
		if err := conn.QueryRow(ctx, `SELECT pg_try_advisory_lock(50478162703859)`).Scan(&locked); err != nil {
			return err
		}
		if locked {
			break
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
	if _, err := conn.Exec(ctx, schema); err != nil {
		return err
	}
	var invalid bool
	err = conn.QueryRow(ctx, `SELECT EXISTS (SELECT FROM pg_index i
		JOIN pg_class c ON c.oid=i.indexrelid JOIN pg_namespace n ON n.oid=c.relnamespace
		WHERE n.nspname=current_schema() AND c.relname='mcms_inbox_by_message_id' AND NOT i.indisvalid)`).Scan(&invalid)
	if err != nil {
		return err
	}
	if invalid {
		if _, err := conn.Exec(ctx, `DROP INDEX CONCURRENTLY mcms_inbox_by_message_id`); err != nil {
			return err
		}
	}
	_, err = conn.Exec(ctx, `CREATE INDEX CONCURRENTLY IF NOT EXISTS mcms_inbox_by_message_id ON mcms_inbox_message (mailbox_id, message_id) WHERE message_id <> ''`)
	return err
}

type Item struct {
	MessageID      string    `json:"messageId,omitempty"`
	MailboxUID     string    `json:"mailboxUid,omitempty"`
	ID             string    `json:"id"`
	SyncSeq        int64     `json:"syncSeq"`
	MailboxID      string    `json:"mailboxId"`
	Address        string    `json:"address"`
	Subject        string    `json:"subject"`
	From           string    `json:"from"`
	To             string    `json:"to"`
	ReceivedAt     time.Time `json:"receivedAt"`
	Snippet        string    `json:"snippet"`
	Unread         bool      `json:"unread"`
	Starred        bool      `json:"starred"`
	HasAttachments bool      `json:"hasAttachments"`
	FolderRoles    []string  `json:"folderRoles,omitempty"`
}

type SyncPage struct {
	Items      []Item `json:"items"`
	NextCursor int64  `json:"nextCursor"`
	HasMore    bool   `json:"hasMore"`
}

type MailboxStats struct {
	MailboxID      string     `json:"mailboxId"`
	TotalCount     int64      `json:"messageCount"`
	UnreadCount    int64      `json:"unreadCount"`
	StarredCount   int64      `json:"starredCount"`
	InboxCount     int64      `json:"inboxCount"`
	InboxUnread    int64      `json:"inboxUnread"`
	ArchiveCount   int64      `json:"archiveCount"`
	JunkCount      int64      `json:"junkCount"`
	TrashCount     int64      `json:"trashCount"`
	LastReceivedAt *time.Time `json:"lastReceivedAt,omitempty"`
}

type Query struct {
	MailboxSessionCheck *MailboxCredentialCheck
	MessageID           string
	// ScopeBindings pins explicit grants outside ScopeDomains to their authorized incarnation.
	ScopeBindings     map[string]string
	ExcludedAddresses []string
	// A non-nil map restricts the static branch to currently configured, available accounts.
	ScopeStaticOwners             map[string]string
	ScopeAll                      bool
	ScopeDomains                  []string
	Cursor                        *delivery.Cursor
	Sender, Domain, After, Before string
	Owners                        map[string]string
	MailboxIDs                    []string
	Folder                        string
	Text                          string
	BodyOnly                      bool
	UnreadOnly                    bool
	StarredOnly                   bool
	HasAttachmentsOnly            bool
	Limit                         int
	Offset                        int
}

type Result struct {
	Items    []Item `json:"items"`
	HasMore  bool   `json:"hasMore"`
	SearchIn string `json:"searchIn,omitempty"`
}

func (store *Store) Stats(ctx context.Context, mailboxIDs []string) (map[string]MailboxStats, error) {
	return readStats(ctx, store.pool, mailboxIDs)
}

type queryer interface {
	Query(context.Context, string, ...any) (pgx.Rows, error)
}

func (store *Store) StatsVerified(ctx context.Context, mailboxIDs []string, owners map[string]string) (map[string]MailboxStats, error) {
	if len(mailboxIDs) > 0 && owners == nil {
		return nil, ErrMailboxChanged
	}
	tx, err := store.ownerSnapshot(ctx, mailboxIDs, owners)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	return readStats(ctx, tx, mailboxIDs)
}

func (store *Store) ownerSnapshot(ctx context.Context, mailboxIDs []string, owners map[string]string) (pgx.Tx, error) {
	for _, addr := range mailboxIDs {
		if owners != nil && owners[addr] == "" {
			return nil, ErrMailboxChanged
		}
	}
	tx, err := store.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, err
	}

	if err := verifyOwners(ctx, tx, owners); err != nil {
		tx.Rollback(ctx)
		return nil, err
	}
	return tx, nil
}

// VerifyOwner checks the persisted owner independently of a cached client.
func (store *Store) VerifyOwner(ctx context.Context, address, uid string) error {
	if uid == "" {
		return ErrMailboxChanged
	}
	return verifyOwners(ctx, store.pool, map[string]string{address: uid})
}

func verifyOwners(ctx context.Context, tx interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}, bindings map[string]string) error {
	if len(bindings) == 0 {
		return nil
	}
	var changed bool
	err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT FROM jsonb_each_text($1::jsonb) b LEFT JOIN mcms_managed_mailbox m ON m.address=b.key LEFT JOIN mcms_static_mailbox s ON s.address=b.key WHERE b.value IS DISTINCT FROM coalesce(m.mailbox_uid,s.mailbox_uid,'static:'||b.key))`, bindings).Scan(&changed)
	if err == nil && changed {
		return ErrMailboxChanged
	}
	return err
}

func readStats(ctx context.Context, db queryer, mailboxIDs []string) (map[string]MailboxStats, error) {
	stats := make(map[string]MailboxStats, len(mailboxIDs))
	if len(mailboxIDs) == 0 {
		return stats, nil
	}
	rows, err := db.Query(ctx, `
		SELECT mailbox_id, total_count, unread_count, starred_count, inbox_count, inbox_unread, archive_count, junk_count, trash_count, last_received_at
        FROM mcms_mailbox_stats WHERE mailbox_id = ANY($1::text[])`, mailboxIDs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var row MailboxStats
		if err := rows.Scan(
			&row.MailboxID,
			&row.TotalCount,
			&row.UnreadCount,
			&row.StarredCount,
			&row.InboxCount,
			&row.InboxUnread,
			&row.ArchiveCount,
			&row.JunkCount,
			&row.TrashCount,
			&row.LastReceivedAt,
		); err != nil {
			return nil, err
		}
		stats[row.MailboxID] = row
	}
	return stats, rows.Err()
}

func (store *Store) CountSince(ctx context.Context, mailboxIDs []string, since time.Time) (int64, error) {
	if len(mailboxIDs) == 0 {
		return 0, nil
	}
	var count int64
	err := store.pool.QueryRow(ctx, `
		SELECT COUNT(*) FROM mcms_inbox_message
		WHERE mailbox_id = ANY($1::text[]) AND received_at >= $2`, mailboxIDs, since).Scan(&count)
	return count, err
}

func (store *Store) Recent(ctx context.Context, mailboxIDs []string, limit int) ([]Item, error) {
	if len(mailboxIDs) == 0 || limit <= 0 {
		return []Item{}, nil
	}
	res, err := store.Search(ctx, Query{MailboxIDs: mailboxIDs, Folder: "all", Limit: limit, Offset: 0})
	return res.Items, err
}

func (store *Store) Search(ctx context.Context, query Query) (Result, error) {
	result := Result{Items: []Item{}}
	if query.BodyOnly {
		if strings.TrimSpace(query.Text) == "" {
			return result, ErrInvalidQuery
		}
		result.SearchIn = "body"
	}
	if query.Limit == 0 {
		query.Limit = 30
	}
	if query.Limit < 1 || query.Limit > 100 || query.Offset < 0 || utf8.RuneCountInString(query.Text) > 256 || strings.ContainsRune(query.Text, 0) {
		return result, ErrInvalidQuery
	}
	args := []any{query.MailboxIDs}
	filters := []string{"mailbox_id = ANY($1::text[])"}
	joinScope := query.Owners == nil && (query.ScopeAll || len(query.ScopeDomains) > 0 || query.ScopeBindings != nil)
	ownerColumn, ownerJoin := "''::text", ""
	if joinScope {
		ownerColumn = "owner.mailbox_uid"
		args, filters = nil, []string{"true"}
		if !query.ScopeAll {
			args = append(args, query.ScopeDomains)
			clause := "lower(split_part(owner.address,'@',2)) = ANY($1::text[])"
			if len(query.MailboxIDs) > 0 {
				clause += " OR owner.address = ANY($2::text[])"
				args = append(args, query.MailboxIDs)
			}
			filters = []string{"(" + clause + ")"}
		}
		staticFilter := ""
		if query.ScopeStaticOwners != nil {
			args = append(args, query.ScopeStaticOwners)
			staticFilter = fmt.Sprintf(" AND s.mailbox_uid = ($%d::jsonb ->> s.address)", len(args))
		}
		ownerJoin = ` JOIN (SELECT address, mailbox_uid FROM mcms_managed_mailbox WHERE account_id <> ''
            UNION ALL SELECT s.address, s.mailbox_uid FROM mcms_static_mailbox s
            WHERE NOT EXISTS (SELECT FROM mcms_managed_mailbox m WHERE m.address=s.address)` + staticFilter + `
        ) owner ON owner.address=mcms_inbox_message.mailbox_id`
	} else {
		filters = append(filters, `NOT EXISTS (SELECT FROM mcms_managed_mailbox m WHERE m.address=mcms_inbox_message.mailbox_id AND m.account_id='')`)
	}
	if len(query.ExcludedAddresses) > 0 {
		args = append(args, query.ExcludedAddresses)
		filters = append(filters, fmt.Sprintf(`NOT (mailbox_id = ANY($%d::text[]))`, len(args)))
	}
	if query.Folder == "" {
		query.Folder = "inbox"
	}
	switch query.Folder {
	case "all":
	case "starred":
		filters = append(filters, "starred = true")
	case "inbox", "archive", "trash", "junk":
		args = append(args, query.Folder)
		filters = append(filters, fmt.Sprintf("$%d::text = ANY(folder_roles)", len(args)))
	default:
		return result, ErrInvalidQuery
	}
	if query.UnreadOnly {
		filters = append(filters, "unread = true")
	}
	if query.StarredOnly {
		filters = append(filters, "starred = true")
	}
	if query.HasAttachmentsOnly {
		filters = append(filters, "has_attachments = true")
	}
	if query.MessageID != "" {
		id := stalwart.NormalizeMessageID(query.MessageID)
		if id == "" {
			return result, ErrInvalidQuery
		}
		args = append(args, id)
		filters = append(filters, fmt.Sprintf("message_id = $%d", len(args)))
	}
	if query.Sender != "" {
		if utf8.RuneCountInString(query.Sender) > 320 || strings.ContainsRune(query.Sender, 0) {
			return result, ErrInvalidQuery
		}
		args = append(args, "%"+escapePattern.Replace(query.Sender)+"%")
		filters = append(filters, fmt.Sprintf("sender ILIKE $%d ESCAPE '!'", len(args)))
	}
	if query.Domain != "" {
		args = append(args, strings.ToLower(query.Domain))
		filters = append(filters, fmt.Sprintf("lower(split_part(mailbox_id,'@',2))=$%d", len(args)))
	}
	for _, bound := range []struct{ value, operator string }{{query.After, ">="}, {query.Before, "<"}} {
		if bound.value == "" {
			continue
		}
		date, err := time.Parse(time.DateOnly, bound.value)
		if err != nil {
			date, err = time.Parse(time.RFC3339Nano, bound.value)
			if err != nil {
				return result, ErrInvalidQuery
			}
		} else if bound.operator == "<" {
			date = date.AddDate(0, 0, 1)
		}
		args = append(args, date)
		filters = append(filters, fmt.Sprintf("received_at %s $%d", bound.operator, len(args)))
	}
	if !joinScope && len(query.MailboxIDs) == 0 {
		return result, nil
	}
	args, filters = appendTextFilters(query, args, filters)
	if c := query.Cursor; c != nil {
		n := len(args) + 1
		filters = append(filters, fmt.Sprintf(`(received_at < $%[1]d OR received_at = $%[1]d AND ('inbound' < $%[2]d OR 'inbound' = $%[2]d AND (mailbox_id COLLATE "C",email_id COLLATE "C") > ($%[3]d,$%[4]d)))`, n, n+1, n+2, n+3))
		args = append(args, c.Timestamp, c.Direction, c.Mailbox, c.ID)
	}
	preview := "snippet"
	if query.BodyOnly {
		// Fetch context from the indexed body, not the header or a stale opening
		// preview. PostgreSQL counts characters here, even for multibyte text.
		args = append(args, strings.Fields(query.Text)[0])
		preview = fmt.Sprintf(`substr(right(search_text, body_chars),
			greatest(1, strpos(lower(right(search_text, body_chars)), lower($%d::text)) - 48), 512)`, len(args))
	}
	args = append(args, query.Limit+1, query.Offset)
	statement := `SELECT email_id, message_id, sync_seq, mailbox_id, subject, sender, recipients, received_at, ` + preview + `, unread, starred, has_attachments, folder_roles, ` + ownerColumn + `
		FROM mcms_inbox_message ` + ownerJoin + ` WHERE ` + strings.Join(filters, " AND ") + fmt.Sprintf(
		" ORDER BY received_at DESC, mailbox_id COLLATE \"C\", email_id COLLATE \"C\" LIMIT $%d OFFSET $%d", len(args)-1, len(args))
	var db queryer = store.pool
	if query.Owners != nil || joinScope {
		bindings := query.Owners
		if joinScope {
			bindings = query.ScopeBindings
		}
		if bindings != nil {
			for _, addr := range query.MailboxIDs {
				if bindings[addr] == "" {
					return result, ErrMailboxChanged
				}
			}
		}
		tx, err := store.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
		if err != nil {
			return result, err
		}
		defer tx.Rollback(ctx)
		if err := query.MailboxSessionCheck.verify(ctx, tx); err != nil {
			return result, err
		}
		if err := verifyOwners(ctx, tx, bindings); err != nil {
			return result, err
		}
		// A generic plan cannot distinguish a rare reference from a common
		// body term. Keep replanning local to this cross-mailbox search.
		if joinScope && query.BodyOnly {
			if _, err := tx.Exec(ctx, "SET LOCAL plan_cache_mode = force_custom_plan"); err != nil {
				return result, fmt.Errorf("plan cross-mailbox body search: %w", err)
			}
		}
		db = tx
	}
	rows, err := db.Query(ctx, statement, args...)
	if err != nil {
		return result, err
	}
	defer rows.Close()
	for rows.Next() {
		var item Item
		if err := rows.Scan(&item.ID, &item.MessageID, &item.SyncSeq, &item.MailboxID, &item.Subject, &item.From, &item.To, &item.ReceivedAt, &item.Snippet, &item.Unread, &item.Starred, &item.HasAttachments, &item.FolderRoles, &item.MailboxUID); err != nil {
			return result, err
		}
		item.Address = item.MailboxID
		if query.BodyOnly {
			item.Snippet = clean(strings.Join(strings.Fields(item.Snippet), " "), 512)
		}
		if !joinScope {
			item.MailboxUID = query.Owners[item.MailboxID]
		}
		if len(result.Items) == query.Limit {
			result.HasMore = true
			break
		}
		result.Items = append(result.Items, item)
	}
	return result, rows.Err()
}

func (store *Store) SyncAfter(ctx context.Context, mailboxIDs []string, afterSeq int64, limit int) (SyncPage, error) {
	return store.SyncAfterVerified(ctx, mailboxIDs, nil, afterSeq, limit)
}

func (store *Store) SyncAfterVerified(ctx context.Context, mailboxIDs []string, owners map[string]string, afterSeq int64, limit int) (SyncPage, error) {
	page := SyncPage{Items: []Item{}, NextCursor: afterSeq}
	if limit <= 0 {
		limit = 50
	}
	if limit > 200 || afterSeq < 0 {
		return page, ErrInvalidQuery
	}
	if len(mailboxIDs) == 0 {
		return page, nil
	}
	tx, err := store.ownerSnapshot(ctx, mailboxIDs, owners)
	if err != nil {
		return page, err
	}
	defer tx.Rollback(ctx)
	rows, err := tx.Query(ctx, `
		SELECT email_id, message_id, sync_seq, mailbox_id, subject, sender, recipients, received_at, snippet, unread, starred, has_attachments, folder_roles
		FROM mcms_inbox_message
		WHERE mailbox_id = ANY($1::text[]) AND sync_seq > $2
		ORDER BY sync_seq ASC
		LIMIT $3`, mailboxIDs, afterSeq, limit+1)
	if err != nil {
		return page, err
	}
	return scanSyncPage(rows, page, limit)
}

// SyncAfterScoped reads both membership and messages from one published snapshot.
func (store *Store) SyncAfterScoped(ctx context.Context, scope MailboxScope, configured []string, afterSeq int64, limit int) (SyncPage, error) {
	page := SyncPage{Items: []Item{}, NextCursor: afterSeq}
	if limit < 1 || limit > 200 || afterSeq < 0 {
		return page, ErrInvalidQuery
	}
	tx, err := store.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return page, err
	}
	defer tx.Rollback(ctx)
	owners, args, err := scope.OwnerRelation(ctx, tx)
	if err != nil {
		return page, err
	}
	// Removed static clients are absent from configured. A temporary outage or
	// identity change must not let later rows advance past their indexed mail.
	if len(configured) > 0 {
		var gap bool
		err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT FROM unnest($1::text[]) a(address)
 WHERE NOT EXISTS(SELECT FROM mcms_managed_mailbox m WHERE m.address=a.address)
 AND NOT EXISTS(SELECT FROM mcms_static_mailbox s WHERE s.address=a.address AND s.account_id<>'' AND s.mailbox_uid=($2::jsonb ->> a.address))
 AND EXISTS(SELECT FROM mcms_inbox_message WHERE mailbox_id=a.address AND sync_seq>$3))`, configured, scope.StaticOwners, afterSeq).Scan(&gap)
		if err != nil {
			return page, err
		}
		if gap {
			return page, errors.New("static mailbox temporarily unavailable")
		}
	}
	args["after"], args["limit"] = afterSeq, limit+1
	rows, err := tx.Query(ctx, `SELECT email_id,message_id,sync_seq,mailbox_id,subject,sender,recipients,received_at,snippet,unread,starred,has_attachments,folder_roles
 FROM mcms_inbox_message JOIN (`+owners+`) b ON b.address=mailbox_id WHERE sync_seq>@after ORDER BY sync_seq LIMIT @limit`, args)
	if err != nil {
		return page, err
	}
	return scanSyncPage(rows, page, limit)
}

func (store *Store) MessageSeq(ctx context.Context, box, uid, id string) (int64, error) {
	tx, err := store.ownerSnapshot(ctx, []string{box}, map[string]string{box: uid})
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)
	var seq int64
	err = tx.QueryRow(ctx, `SELECT sync_seq FROM mcms_inbox_message WHERE mailbox_id=$1 AND email_id=$2`, box, id).Scan(&seq)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, nil
	}
	return seq, err
}

func scanSyncPage(rows pgx.Rows, page SyncPage, limit int) (SyncPage, error) {
	defer rows.Close()
	for rows.Next() {
		var item Item
		if err := rows.Scan(&item.ID, &item.MessageID, &item.SyncSeq, &item.MailboxID, &item.Subject, &item.From, &item.To, &item.ReceivedAt, &item.Snippet, &item.Unread, &item.Starred, &item.HasAttachments, &item.FolderRoles); err != nil {
			return page, err
		}
		item.Address = item.MailboxID
		if len(page.Items) == limit {
			page.HasMore = true
			break
		}
		page.Items = append(page.Items, item)
		page.NextCursor = item.SyncSeq
	}
	return page, rows.Err()
}

func (store *Store) OpenExportJSONL(ctx context.Context, query Query) (func(io.Writer) error, error) {
	if query.Limit <= 0 || query.Limit > 5000 {
		return nil, ErrInvalidQuery
	}
	if utf8.RuneCountInString(query.Text) > 256 || strings.ContainsRune(query.Text, 0) {
		return nil, ErrInvalidQuery
	}
	args := []any{query.MailboxIDs}
	filters := []string{"mailbox_id = ANY($1::text[])"}
	if query.Folder == "" {
		query.Folder = "all"
	}
	switch query.Folder {
	case "all":
	case "starred":
		filters = append(filters, "starred = true")
	case "inbox", "archive", "trash", "junk":
		args = append(args, query.Folder)
		filters = append(filters, fmt.Sprintf("$%d::text = ANY(folder_roles)", len(args)))
	default:
		return nil, ErrInvalidQuery
	}
	if query.BodyOnly && strings.TrimSpace(query.Text) == "" {
		return nil, ErrInvalidQuery
	}
	args, filters = appendTextFilters(query, args, filters)
	args = append(args, query.Limit)
	statement := `SELECT email_id, message_id, sync_seq, mailbox_id, subject, sender, recipients, received_at, snippet, unread, starred, has_attachments, folder_roles
		FROM mcms_inbox_message WHERE ` + strings.Join(filters, " AND ") + fmt.Sprintf(
		" ORDER BY sync_seq ASC LIMIT $%d", len(args))
	tx, err := store.ownerSnapshot(ctx, query.MailboxIDs, query.Owners)
	if err != nil {
		return nil, err
	}
	rows, err := tx.Query(ctx, statement, args...)
	if err != nil {
		tx.Rollback(ctx)
		return nil, err
	}
	// pgx may surface server errors on the first Next call.
	if !rows.Next() {
		err := rows.Err()
		rows.Close()
		tx.Rollback(ctx)
		if err != nil {
			return nil, err
		}
		return func(io.Writer) error { return nil }, nil
	}
	return func(w io.Writer) error {
		defer tx.Rollback(ctx)
		defer rows.Close()
		enc := json.NewEncoder(w)
		for {
			var item Item
			if err := rows.Scan(&item.ID, &item.MessageID, &item.SyncSeq, &item.MailboxID, &item.Subject, &item.From, &item.To, &item.ReceivedAt, &item.Snippet, &item.Unread, &item.Starred, &item.HasAttachments, &item.FolderRoles); err != nil {
				return err
			}
			item.Address = item.MailboxID
			if err := enc.Encode(item); err != nil {
				return err
			}
			if !rows.Next() {
				return rows.Err()
			}
		}
	}, nil
}

type DayVolume struct {
	Date  string `json:"date"`
	Count int64  `json:"count"`
}

func (store *Store) DeleteMessage(ctx context.Context, mailboxID, emailID string) error {
	return store.deleteMessage(ctx, mailboxID, "", emailID)
}

func (store *Store) DeleteMessageForUID(ctx context.Context, mailboxID, mailboxUID, emailID string) error {
	if mailboxUID == "" {
		return ErrMailboxChanged
	}
	return store.deleteMessage(ctx, mailboxID, mailboxUID, emailID)
}

func (store *Store) deleteMessage(ctx context.Context, mailboxID, mailboxUID, emailID string) error {
	return pgx.BeginFunc(ctx, store.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `INSERT INTO mcms_inbox_sync(mailbox_id) VALUES ($1) ON CONFLICT DO NOTHING`, mailboxID); err != nil {
			return err
		}
		// Invalidate in-flight optimistic pages even if the email was not indexed yet.
		if _, err := tx.Exec(ctx, `UPDATE mcms_inbox_sync SET email_state=email_state WHERE mailbox_id=$1`, mailboxID); err != nil {
			return err
		}
		if mailboxUID != "" {
			if err := verifyOwners(ctx, tx, map[string]string{mailboxID: mailboxUID}); err != nil {
				return err
			}
		}
		_, err := tx.Exec(ctx, `DELETE FROM mcms_inbox_message WHERE mailbox_id=$1 AND email_id=$2`, mailboxID, emailID)
		return err
	})
}

func (store *Store) JunkCount(ctx context.Context, mailboxes []string) (int64, error) {
	if len(mailboxes) == 0 {
		return 0, nil
	}
	var count int64
	err := store.pool.QueryRow(ctx, `SELECT coalesce(sum(junk_count),0)::bigint FROM mcms_mailbox_stats WHERE mailbox_id = ANY($1::text[])`, mailboxes).Scan(&count)
	return count, err
}

func (store *Store) DailyVolume(ctx context.Context, mailboxes []string, days int) ([]DayVolume, error) {
	if days < 1 || days > 30 {
		days = 7
	}
	now := time.Now().UTC()
	buckets := make([]DayVolume, days)
	index := make(map[string]int, days)
	for i := 0; i < days; i++ {
		day := now.AddDate(0, 0, -(days - 1 - i)).Format("2006-01-02")
		buckets[i] = DayVolume{Date: day, Count: 0}
		index[day] = i
	}
	if len(mailboxes) == 0 {
		return buckets, nil
	}
	since := now.AddDate(0, 0, -(days - 1)).Truncate(24 * time.Hour)
	rows, err := store.pool.Query(ctx, `
		SELECT to_char(date_trunc('day', received_at AT TIME ZONE 'UTC'), 'YYYY-MM-DD') AS day, COUNT(*)
		FROM mcms_inbox_message
		WHERE mailbox_id = ANY($1::text[]) AND received_at >= $2
		GROUP BY 1 ORDER BY 1 ASC`, mailboxes, since)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var day string
		var cnt int64
		if err := rows.Scan(&day, &cnt); err != nil {
			return nil, err
		}
		if pos, ok := index[day]; ok {
			buckets[pos].Count = cnt
		}
	}
	return buckets, rows.Err()
}

func (store *Store) DatabaseSize(ctx context.Context) (int64, error) {
	var sz int64
	err := store.pool.QueryRow(ctx, `SELECT pg_database_size(current_database())`).Scan(&sz)
	return sz, err
}

var escapePattern = strings.NewReplacer("!", "!!", "%", "!%", "_", "!_")

// Use the existing trigram and Han indexes for candidate selection, then
// check every fragment against the body before ordering and pagination.
func appendTextFilters(query Query, args []any, filters []string) ([]any, []string) {
	for _, word := range strings.Fields(query.Text) {
		shortHan := utf8.RuneCountInString(word) <= 2 && strings.IndexFunc(word, func(char rune) bool { return !unicode.Is(unicode.Han, char) }) == -1
		if shortHan && !query.BodyOnly {
			continue
		}
		args = append(args, "%"+escapePattern.Replace(word)+"%")
		if !shortHan {
			filters = append(filters, fmt.Sprintf("search_text ILIKE $%d ESCAPE '!'", len(args)))
		}
		if query.BodyOnly {
			// NULL marks an old row awaiting backfill; never search its headers as a fallback.
			filters = append(filters, fmt.Sprintf("right(search_text, body_chars) ILIKE $%d ESCAPE '!'", len(args)))
		}
	}
	if grams := hanTerms(query.Text); len(grams) > 0 {
		args = append(args, strings.Join(grams, " "))
		filters = append(filters, fmt.Sprintf("search_vector @@ plainto_tsquery('simple', $%d)", len(args)))
	}
	return args, filters
}

func clean(value string, maxBytes int) string {
	value = strings.ToValidUTF8(strings.ReplaceAll(value, "\x00", ""), "\uFFFD")
	if len(value) <= maxBytes {
		return value
	}
	for !utf8.RuneStart(value[maxBytes]) {
		maxBytes--
	}
	return value[:maxBytes]
}

func hanTerms(text string) []string {
	terms := []string{}
	seen := make(map[string]struct{})
	add := func(term string) {
		if _, ok := seen[term]; !ok {
			seen[term] = struct{}{}
			terms = append(terms, term)
		}
	}
	var previous rune
	for _, char := range text {
		if !unicode.Is(unicode.Han, char) {
			previous = 0
			continue
		}
		add(string(char))
		if previous != 0 {
			add(string([]rune{previous, char}))
		}
		previous = char
	}
	return terms
}

func addresses(input []stalwart.Address) string {
	parts := make([]string, 0, len(input))
	for _, address := range input {
		if address.Name == "" {
			parts = append(parts, address.Email)
		} else {
			parts = append(parts, address.Name+" <"+address.Email+">")
		}
	}
	return clean(strings.Join(parts, ", "), 8192)
}

func Summarize(mailboxID string, message stalwart.Message) Item {
	preview := message.Preview
	if preview == "" {
		preview = strings.Join(strings.Fields(clean(message.Text, 1024)), " ")
	}
	var mid string
	if len(message.MessageID) > 0 {
		mid = stalwart.NormalizeMessageID(message.MessageID[0])
	}
	return Item{MessageID: mid,
		ID: message.ID, MailboxID: mailboxID, Address: mailboxID,
		Subject: clean(message.Subject, 8192), From: addresses(message.From), To: addresses(message.To),
		ReceivedAt: message.ReceivedAt, Snippet: clean(preview, 512),
		Unread: !message.Seen, Starred: message.Flagged, HasAttachments: len(message.Attachments) > 0,
	}
}

const upsertMessage = `INSERT INTO mcms_inbox_message
	(mailbox_id, email_id, subject, sender, recipients, received_at, snippet, unread, starred, has_attachments, folder_roles, search_text, search_vector, scan_epoch, message_id, body_chars)
	VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,array_to_tsvector($13::text[]),$14,$15,$16)
	ON CONFLICT (mailbox_id, email_id) DO UPDATE SET (subject, sender, recipients, received_at, snippet, unread, starred, has_attachments, folder_roles, search_text, search_vector, scan_epoch, message_id, body_chars) =
	(EXCLUDED.subject, EXCLUDED.sender, EXCLUDED.recipients, EXCLUDED.received_at, EXCLUDED.snippet, EXCLUDED.unread, EXCLUDED.starred, EXCLUDED.has_attachments, EXCLUDED.folder_roles,
	 CASE WHEN mcms_inbox_message.search_text = EXCLUDED.search_text THEN mcms_inbox_message.search_text ELSE EXCLUDED.search_text END,
	 CASE WHEN mcms_inbox_message.search_text = EXCLUDED.search_text THEN mcms_inbox_message.search_vector ELSE EXCLUDED.search_vector END,
	 EXCLUDED.scan_epoch, EXCLUDED.message_id, EXCLUDED.body_chars)
	RETURNING email_id, sync_seq`

func queueMessage(batch *pgx.Batch, mailboxID string, epoch int64, message stalwart.Message, roles map[string]string) {
	item := Summarize(mailboxID, message)
	folderRoles := []string{}
	for _, folderID := range message.FolderIDs {
		if role := roles[folderID]; role != "" {
			folderRoles = append(folderRoles, role)
		}
	}
	text, bodyChars := indexText(mailboxID, item, message)
	batch.Queue(upsertMessage, mailboxID, item.ID, item.Subject, item.From, item.To, item.ReceivedAt, item.Snippet, item.Unread, item.Starred, item.HasAttachments, folderRoles, text, hanTerms(text), epoch, item.MessageID, bodyChars)
}

func indexText(mailboxID string, item Item, message stalwart.Message) (string, int) {
	names := make([]string, 0, len(message.Attachments))
	for _, file := range message.Attachments {
		names = append(names, file.Name)
	}
	body := clean(message.Text, 128<<10)
	text := strings.Join([]string{item.MessageID, item.Subject, item.From, item.To, addresses(message.Cc), mailboxID, clean(strings.Join(names, " "), 8192), body}, "\n")
	return text, utf8.RuneCountInString(body)
}
