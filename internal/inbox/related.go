package inbox

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
)

type RelatedMessage struct {
	Direction   string    `json:"direction"`
	ID          string    `json:"id"`
	MailboxID   string    `json:"mailboxId"`
	MailboxUID  string    `json:"mailboxUid"`
	Subject     string    `json:"subject"`
	From        string    `json:"from"`
	To          string    `json:"to"`
	Snippet     string    `json:"snippet"`
	Timestamp   time.Time `json:"timestamp"`
	MessageID   string    `json:"messageId"`
	Status      string    `json:"status,omitempty"`
	Unread      *bool     `json:"unread,omitempty"`
	FolderRoles []string  `json:"folderRoles,omitzero"`
}

func (store *Store) Related(ctx context.Context, box, uid, anchor string, ids []string, credential *MailboxCredentialCheck) ([]RelatedMessage, bool, error) {
	// The index is keyed by address, so verify its incarnation in the read snapshot.
	tx, err := store.ownerSnapshot(ctx, []string{box}, map[string]string{box: uid})
	if err != nil {
		return nil, false, err
	}
	defer tx.Rollback(ctx)
	if err := credential.verify(ctx, tx); err != nil {
		return nil, false, err
	}
	rows, err := tx.Query(ctx, `SELECT email_id, subject, sender, recipients, snippet, received_at, message_id, unread, folder_roles
		FROM mcms_inbox_message WHERE mailbox_id = $1 AND message_id <> '' AND message_id = ANY($2::text[]) AND email_id <> $3
		ORDER BY received_at ASC, email_id LIMIT 21`, box, ids, anchor)
	if err != nil {
		return nil, false, err
	}
	items, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (RelatedMessage, error) {
		m := RelatedMessage{Direction: "inbound", MailboxID: box, MailboxUID: uid}
		err := row.Scan(&m.ID, &m.Subject, &m.From, &m.To, &m.Snippet, &m.Timestamp, &m.MessageID, &m.Unread, &m.FolderRoles)
		return m, err
	})
	return items[:min(len(items), 20)], len(items) > 20, err
}
