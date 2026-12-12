package ops

import (
	"context"

	"github.com/jackc/pgx/v5"
	"mcms/internal/inbox"
)

// Pin the resolved incarnation in addition to checking live directory access
// and the mailbox session's credentials in the receipt read snapshot.
func (s *Store) readReceipts(ctx context.Context, scope SentScope, box, uid string, read func(pgx.Tx, string, pgx.NamedArgs) error) error {
	return pgx.BeginTxFunc(ctx, s.pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		from, args, err := scope.relation(ctx, tx)
		if err != nil {
			return err
		}
		args["box"], args["uid"] = box, uid
		return read(tx, from+` AND mailbox_id=@box AND mailbox_uid=@uid`, args)
	})
}

func relatedSentSQL(from string) string {
	return `SELECT id, subject, from_address, array_to_string(to_addresses || cc_addresses, ', '), ` + snippetSQL + `, sent_at, message_id, status` + from + `
		AND ((message_id <> '' AND message_id = ANY(@ids::text[])) OR
		     (in_reply_to <> '' AND length(in_reply_to) <= 512 AND in_reply_to = ANY(@ids::text[])))
		ORDER BY sent_at, id LIMIT 21`
}

func (s *Store) RelatedSent(ctx context.Context, scope SentScope, box, uid string, ids []string) ([]inbox.RelatedMessage, bool, error) {
	var items []inbox.RelatedMessage
	err := s.readReceipts(ctx, scope, box, uid, func(tx pgx.Tx, from string, args pgx.NamedArgs) error {
		args["ids"] = ids
		rows, err := tx.Query(ctx, relatedSentSQL(from), args)
		if err != nil {
			return err
		}
		items, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (inbox.RelatedMessage, error) {
			m := inbox.RelatedMessage{Direction: "outbound", MailboxID: box, MailboxUID: uid}
			err := row.Scan(&m.ID, &m.Subject, &m.From, &m.To, &m.Snippet, &m.Timestamp, &m.MessageID, &m.Status)
			return m, err
		})
		return err
	})
	return items[:min(len(items), 20)], len(items) > 20, err
}

func recentRecipientsSQL(from string) string {
	// Deduplicate case-insensitively but keep the latest spelling for delivery.
	return `SELECT (array_agg(address ORDER BY sent_at DESC, id DESC, address))[1] FROM (
		SELECT id, sent_at, to_addresses, cc_addresses` + from + `
		ORDER BY sent_at DESC, id DESC LIMIT 500
	) recent CROSS JOIN LATERAL unnest(to_addresses || cc_addresses) AS recipients(address)
	WHERE address <> '' AND (@pattern = '' OR address ILIKE @pattern ESCAPE '!')
	GROUP BY lower(address) ORDER BY max(sent_at) DESC, lower(address) LIMIT 10`
}

func (s *Store) RecentRecipients(ctx context.Context, scope SentScope, box, uid, query string) ([]string, error) {
	var items []string
	err := s.readReceipts(ctx, scope, box, uid, func(tx pgx.Tx, from string, args pgx.NamedArgs) error {
		args["pattern"] = sentPattern(query)
		rows, err := tx.Query(ctx, recentRecipientsSQL(from), args)
		if err != nil {
			return err
		}
		items, err = pgx.CollectRows(rows, pgx.RowTo[string])
		return err
	})
	return items, err
}
