package ops

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"mcms/internal/delivery"
	"mcms/internal/domain"
	"mcms/internal/inbox"
)

const sentColumns = `id,mailbox_id,from_address,from_name,to_addresses,cc_addresses,bcc_addresses,subject,text_body,html_body,message_id,in_reply_to,relay_id,relay_name,status,error_message,attachments,size_bytes,actor,sent_at,deliveries,references_header,retry_of`
const snippetSQL = `left(coalesce(nullif(text_body,''),html_body),160)`

var ErrDeletePending = errors.New("邮件正在投递中，暂不可删除")
var ErrIdempotencyMismatch = errors.New("Idempotency-Key 已被其他请求使用")
var ErrDuplicateClientKey = errors.New("该发信草稿已提交过，原记录已删除，请新建草稿后再发")

func sentHash(value string) string {
	h := sha256.Sum256([]byte(value))
	return hex.EncodeToString(h[:])
}

func scanSent(row pgx.Row, extra ...any) (SentMessage, error) {
	var m SentMessage
	fields := []any{&m.ID, &m.MailboxID, &m.FromAddress, &m.FromName, &m.To, &m.Cc, &m.Bcc, &m.Subject, &m.Text, &m.HTML, &m.MessageID, &m.InReplyTo, &m.RelayID, &m.RelayName, &m.Status, &m.ErrorMessage, &m.Attachments, &m.SizeBytes, &m.Actor, &m.SentAt, &m.Deliveries, &m.References, &m.RetryOf, &m.Snippet}
	err := row.Scan(append(fields, extra...)...)
	return m, err
}

// BindRequestHash fingerprints the effective payload. Open API callers supply their own hash.
func (in *SendMailInput) BindRequestHash() error {
	if in.ClientKey == "" || in.RequestHash != "" {
		return nil
	}
	payload := *in
	var err error
	payload.MailboxID, err = NormalizeMailAddress(payload.MailboxID)
	if err != nil {
		return err
	}
	if err := payload.normalize(); err != nil {
		return err
	}
	payload.Actor = ""
	payload.ClientKey = ""
	payload.Attachments = nil
	for _, a := range in.Attachments {
		data, err := base64.StdEncoding.DecodeString(a.ContentBase64)
		if err != nil {
			return invalidMail("附件 Base64 内容无效")
		}
		sum := sha256.Sum256(data)
		a.ContentBase64 = hex.EncodeToString(sum[:])
		payload.Attachments = append(payload.Attachments, a)
	}
	encoded, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	in.RequestHash = sentHash(string(encoded))
	return nil
}

const interruptedDelivery = "发信进程中断，投递结果未知，请核实后再决定是否重试"

func (s *Store) ReconcileStalePending(ctx context.Context) (int64, error) {
	tag, err := s.pool.Exec(ctx, `UPDATE mcms_sent_message SET status='unknown', pending_until=NULL,
		error_message=CASE WHEN deleted_at IS NULL THEN coalesce(nullif(error_message,''),$1::text) ELSE '' END,
		deliveries=CASE WHEN deleted_at IS NULL THEN coalesce((SELECT jsonb_agg(CASE WHEN item->>'status'='pending'
			THEN item || jsonb_build_object('status','unknown','error',$1::text) ELSE item END ORDER BY ord)
			FROM jsonb_array_elements(deliveries) WITH ORDINALITY AS d(item,ord)), '[]'::jsonb) ELSE '[]'::jsonb END
		WHERE status='pending' AND coalesce(pending_until,sent_at + interval '3 minutes') <= clock_timestamp()`, interruptedDelivery)
	return tag.RowsAffected(), err
}

func (s *Store) SendMail(ctx context.Context, in SendMailInput) (SentMessage, error) {
	var empty SentMessage
	owner, err := NormalizeMailAddress(in.MailboxID)
	if err != nil {
		return empty, err
	}
	in.MailboxID = owner
	if err = in.normalize(); err != nil {
		return empty, err
	}
	if err := in.BindRequestHash(); err != nil {
		return empty, err
	}
	if _, err := s.ReconcileStalePending(ctx); err != nil {
		return empty, err
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return empty, err
	}
	defer tx.Rollback(context.Background())
	// Hold the managed row through reservation, including alias authorization.
	if err := validateSender(ctx, tx, owner, in.MailboxUID, in.FromAddress, in.CredVersion); err != nil {
		return empty, err
	}
	uid := in.MailboxUID
	var keyHash string
	if in.ClientKey != "" {
		keyHash = sentHash(uid + "\x00" + in.ClientKey)
		// Serialize the missing-key case as well as replay of an existing row.
		if _, err = tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1,1))`, keyHash); err != nil {
			return empty, err
		}
		var hash string
		var deleted bool
		var senderDomain string
		err := tx.QueryRow(ctx, `SELECT request_hash, deleted_at IS NOT NULL,lower(split_part(from_address,'@',2)) FROM mcms_sent_message WHERE client_key_hash=$1 FOR SHARE`, keyHash).Scan(&hash, &deleted, &senderDomain)
		if err == nil && !deleted && in.SenderDomains != nil && !slices.Contains(in.SenderDomains, senderDomain) {
			return empty, ErrUnauthorizedSender
		}
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return empty, err
		}
		if deleted && !strings.HasPrefix(in.ClientKey, "open:") {
			return empty, ErrDuplicateClientKey
		}
		if err == nil && in.RequestHash != "" && (hash == "" || hash != in.RequestHash) {
			return empty, ErrIdempotencyMismatch
		}
		if deleted {
			return empty, ErrDuplicateClientKey
		}
		if err == nil {
			return scanSent(tx.QueryRow(ctx, `SELECT `+sentColumns+`,`+snippetSQL+` FROM mcms_sent_message WHERE mailbox_id=$1 AND mailbox_uid=$2 AND client_key_hash=$3 AND deleted_at IS NULL`, owner, uid, keyHash))
		}
	}
	// Replays return the existing receipt above. Every new reservation holds
	// the draft through the pending insert, releasing it before SMTP.
	if in.DraftID != "" {
		if err := lockSendDraft(ctx, tx, in); err != nil {
			return empty, err
		}
	}
	if in.RetryOf != "" {
		var root string
		err = tx.QueryRow(ctx, `SELECT root.id FROM mcms_sent_message attempt JOIN mcms_sent_message root ON root.id=coalesce(nullif(attempt.retry_of,''),attempt.id) WHERE attempt.id=$1 AND attempt.mailbox_id=$2 AND attempt.mailbox_uid=$3 AND attempt.deleted_at IS NULL AND root.mailbox_id=$2 AND root.mailbox_uid=$3 AND root.deleted_at IS NULL AND ($4::text[] IS NULL OR lower(split_part(attempt.from_address,'@',2))=ANY($4) AND lower(split_part(root.from_address,'@',2))=ANY($4)) FOR UPDATE OF root`, in.RetryOf, owner, uid, in.SenderDomains).Scan(&root)
		if errors.Is(err, pgx.ErrNoRows) {
			return empty, ErrRetryConflict
		}
		if err != nil {
			return empty, err
		}
		latest, err := latestOutcomes(ctx, tx, root, owner, uid)
		if err != nil {
			return empty, err
		}
		for _, addr := range slices.Concat(in.To, in.Cc, in.Bcc) {
			if latest[sentHash(addr)] != "failed" {
				return empty, ErrRetryConflict
			}
		}
		in.RetryOf = root
	}
	_, domain, _ := strings.Cut(in.FromAddress, "@")
	relay, password, err := s.resolveRelay(ctx, tx, domain, in.RelayID)
	if err != nil {
		return empty, err
	}
	raw, mid, attachments, err := buildNormalizedMessage(in, relay)
	if err != nil {
		return empty, err
	}
	if relay.DailyLimit > 0 {
		// Serialize the count and insertion across all MCMS instances for this relay.
		if _, err = tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1,0))`, relay.ID); err != nil {
			return empty, err
		}
		var count int64
		if err = tx.QueryRow(ctx, `SELECT count(*) FROM mcms_sent_message WHERE relay_id=$1 AND status IN ('pending','sent','partial','unknown') AND sent_at >= date_trunc('day',clock_timestamp(),'UTC')`, relay.ID).Scan(&count); err != nil {
			return empty, err
		}
		if count >= int64(relay.DailyLimit) {
			return empty, fmt.Errorf("%w（%s，每日 %d 封）", ErrDailyLimitReached, relay.Name, relay.DailyLimit)
		}
	}
	hashes := []string{}
	for _, addr := range slices.Concat(in.To, in.Cc, in.Bcc) {
		hashes = append(hashes, sentHash(addr))
	}
	id := randomID("sent_", 16)
	lease := s.PendingLease
	if lease <= 0 {
		lease = 3 * time.Minute
	}
	saved, err := scanSent(tx.QueryRow(ctx, `INSERT INTO mcms_sent_message (`+sentColumns+`,mailbox_uid,client_key,client_key_hash,recipient_hashes,request_hash,pending_until) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,'pending','',$15,$16,$17,clock_timestamp(),$18,$19,$20,$21,$22,$23,$24,$25,clock_timestamp()+$26::interval) RETURNING `+sentColumns+`,`+snippetSQL, id, owner, in.FromAddress, in.FromName, in.To, in.Cc, in.Bcc, in.Subject, in.Text, in.HTML, mid, in.InReplyTo, relay.ID, relay.Name, attachments, len(raw), in.Actor, planDelivery(relay, in), in.References, in.RetryOf, uid, in.ClientKey, keyHash, hashes, in.RequestHash, lease))
	if err != nil {
		return empty, err
	}
	if err = tx.Commit(ctx); err != nil {
		return empty, err
	}
	report, deliveryErr := DeliverSMTP(ctx, relay, password, in, raw)
	saveCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	detail := ""
	if deliveryErr != nil {
		detail = deliveryErr.Error()
	}
	// Deletion during SMTP may erase the envelope. Only finalize quota status in that case.
	tag, err := s.pool.Exec(saveCtx, `UPDATE mcms_sent_message SET status=$2,pending_until=NULL,deliveries=CASE WHEN deleted_at IS NULL THEN $3::jsonb ELSE '[]'::jsonb END,error_message=CASE WHEN deleted_at IS NULL THEN $4 ELSE '' END WHERE id=$1 AND ((mailbox_id=$5 AND mailbox_uid=$6) OR deleted_at IS NOT NULL)`, id, report.Status, report.Deliveries, detail, owner, uid)
	if err != nil || tag.RowsAffected() != 1 {
		return saved, errors.New("投递结果未能保存，请核实后再重试")
	}
	saved.Status = report.Status
	saved.Deliveries = report.Deliveries
	saved.ErrorMessage = detail
	return saved, deliveryErr
}

const currentOwner = `mailbox_uid<>'' AND mailbox_uid=coalesce((SELECT m.mailbox_uid FROM mcms_managed_mailbox m WHERE m.address=mcms_sent_message.mailbox_id),(SELECT m.mailbox_uid FROM mcms_static_mailbox m WHERE m.address=mcms_sent_message.mailbox_id),'static:'||mailbox_id)`

var escapeSent = strings.NewReplacer("!", "!!", "%", "!%", "_", "!_")

func sentPattern(query string) string {
	if query == "" {
		return ""
	}
	return "%" + escapeSent.Replace(query) + "%"
}

const sentScope = ` FROM mcms_sent_message WHERE deleted_at IS NULL AND ` + currentOwner + ` AND mailbox_uid=($1::jsonb ->> mailbox_id) AND ($2='' OR mailbox_id=$2)
 AND ($4::text[] IS NULL OR lower(split_part(from_address,'@',2))=ANY($4::text[]))
 AND ($3='' OR search_text ILIKE $3 ESCAPE '!')`

type SentScope struct {
	Directory     *inbox.MailboxScope
	Owners        map[string]string // pinned selection or legacy config-only directory
	SenderDomains []string
}

func (scope SentScope) relation(ctx context.Context, tx pgx.Tx) (string, pgx.NamedArgs, error) {
	args := pgx.NamedArgs{"owners": scope.Owners}
	condition := currentOwner + ` AND mailbox_uid=(@owners::jsonb ->> mailbox_id)`
	if scope.Directory != nil {
		owners, params, err := scope.Directory.OwnerRelation(ctx, tx)
		if err != nil {
			return "", nil, err
		}
		args = params
		condition = `(mailbox_id,mailbox_uid) IN (` + owners + `)`
	}
	args["senders"] = scope.SenderDomains
	return ` FROM mcms_sent_message WHERE deleted_at IS NULL AND ` + condition + `
 AND (@senders::text[] IS NULL OR lower(split_part(from_address,'@',2))=ANY(@senders))`, args, nil
}

func (s *Store) ListSentMessages(ctx context.Context, owners map[string]string, mailboxFilter, query string, limit, offset int, allowedSenderDomains ...string) (SentListResult, error) {
	return s.ListScopedSent(ctx, SentScope{Owners: owners, SenderDomains: allowedSenderDomains}, mailboxFilter, query, limit, offset)
}

func (s *Store) ListScopedSent(ctx context.Context, scope SentScope, mailboxFilter, query string, limit, offset int) (SentListResult, error) {
	result := SentListResult{Items: []SentMessageSummary{}}
	if _, err := s.ReconcileStalePending(ctx); err != nil {
		return result, err
	}
	if limit < 1 || limit > 100 {
		limit = 30
	}
	offset = max(offset, 0)
	err := pgx.BeginTxFunc(ctx, s.pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		from, args, err := scope.relation(ctx, tx)
		if err != nil {
			return err
		}
		from += ` AND (@box='' OR mailbox_id=@box) AND (@pattern='' OR search_text ILIKE @pattern ESCAPE '!')`
		args["box"], args["pattern"] = mailboxFilter, sentPattern(query)
		if err := tx.QueryRow(ctx, `SELECT count(*)`+from, args).Scan(&result.Total); err != nil {
			return err
		}
		args["limit"], args["offset"] = limit, offset
		rows, err := tx.Query(ctx, `SELECT id,mailbox_id,from_address,from_name,to_addresses,cc_addresses,subject,`+snippetSQL+`,relay_id,relay_name,status,error_message,jsonb_array_length(attachments),size_bytes,sent_at,deliveries`+from+` ORDER BY sent_at DESC,id DESC LIMIT @limit OFFSET @offset`, args)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var m SentMessageSummary
			if err = rows.Scan(&m.ID, &m.MailboxID, &m.FromAddress, &m.FromName, &m.To, &m.Cc, &m.Subject, &m.Snippet, &m.RelayID, &m.RelayName, &m.Status, &m.ErrorMessage, &m.AttachmentCount, &m.SizeBytes, &m.SentAt, &m.Deliveries); err != nil {
				return err
			}
			m.HasAttachments = m.AttachmentCount > 0
			result.Items = append(result.Items, m)
		}
		result.HasMore = result.Total-int64(offset) > int64(len(result.Items))
		return rows.Err()
	})
	return result, err
}
func (s *Store) GetSentMessage(ctx context.Context, owners map[string]string, id string, allowedSenderDomains ...string) (SentMessage, error) {
	return s.GetScopedSent(ctx, SentScope{Owners: owners, SenderDomains: allowedSenderDomains}, id)
}

func (s *Store) GetScopedSent(ctx context.Context, scope SentScope, id string) (SentMessage, error) {
	var m SentMessage
	if _, err := s.ReconcileStalePending(ctx); err != nil {
		return m, err
	}
	err := pgx.BeginTxFunc(ctx, s.pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		from, args, err := scope.relation(ctx, tx)
		if err != nil {
			return err
		}
		args["id"] = id
		var uid string
		m, err = scanSent(tx.QueryRow(ctx, `SELECT `+sentColumns+`,`+snippetSQL+`,mailbox_uid`+from+` AND id=@id`, args), &uid)
		if err != nil {
			return err
		}
		root := m.RetryOf
		if root == "" {
			root = m.ID
		}
		latest, err := latestOutcomes(ctx, tx, root, m.MailboxID, uid)
		if err != nil {
			return err
		}
		filter := func(addrs []string) []string {
			result := []string{}
			for _, addr := range addrs {
				if latest[sentHash(addr)] == "failed" {
					result = append(result, addr)
				}
			}
			return result
		}
		m.RetryableRecipients = &RetryRecipients{filter(m.To), filter(m.Cc), filter(m.Bcc)}
		return nil
	})
	if errors.Is(err, pgx.ErrNoRows) {
		err = ErrNotFound
	}
	return m, err
}
func (s *Store) DeleteSentMessage(ctx context.Context, owners map[string]string, id string, allowedSenderDomains ...string) error {
	return s.DeleteScopedSent(ctx, SentScope{Owners: owners, SenderDomains: allowedSenderDomains}, id)
}

func (s *Store) DeleteScopedSent(ctx context.Context, scope SentScope, id string) error {
	// Keep a quota receipt while erasing message contents and personal details.
	return pgx.BeginTxFunc(ctx, s.pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead}, func(tx pgx.Tx) error {
		var status string
		from, args, err := scope.relation(ctx, tx)
		if err != nil {
			return err
		}
		args["id"] = id
		err = tx.QueryRow(ctx, `SELECT status`+from+` AND id=@id FOR UPDATE`, args).Scan(&status)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		if status == "pending" {
			return ErrDeletePending
		}
		_, err = tx.Exec(ctx, `UPDATE mcms_sent_message SET deleted_at=now(),mailbox_id='',mailbox_uid='',deliveries='[]',from_address='',from_name='',to_addresses='{}',cc_addresses='{}',bcc_addresses='{}',subject='',text_body='',html_body='',message_id='',in_reply_to='',references_header='',client_key='',actor='',error_message='',attachments='[]' WHERE id=$1`, id)
		return err
	})
}

// Key outcomes by recipient hash so scrubbed attempts retain their claims.
func latestOutcomes(ctx context.Context, tx pgx.Tx, root, owner, uid string) (map[string]string, error) {
	rows, err := tx.Query(ctx, `SELECT id,deleted_at IS NOT NULL,deliveries,recipient_hashes FROM mcms_sent_message WHERE (id=$1 OR retry_of=$1) AND (deleted_at IS NOT NULL OR (mailbox_id=$2 AND mailbox_uid=$3)) ORDER BY sent_at,id`, root, owner, uid)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	latest := map[string]string{}
	for rows.Next() {
		var id string
		var deleted bool
		var outcomes []DeliveryOutcome
		var hashes []string
		if err := rows.Scan(&id, &deleted, &outcomes, &hashes); err != nil {
			return nil, err
		}
		if deleted {
			if id == root {
				return map[string]string{}, nil
			}
			if len(hashes) == 0 {
				clear(latest)
			} // Pre-migration tombstone with unknown targets.
			for _, hash := range hashes {
				latest[hash] = "unknown"
			}
			continue
		}
		for _, d := range outcomes {
			for _, addr := range d.Recipients {
				latest[sentHash(addr)] = d.Status
			}
		}
	}
	return latest, rows.Err()
}

func (s *Store) CountScopedSent(ctx context.Context, scope SentScope, mailbox string) (int64, error) {
	var count int64
	err := pgx.BeginTxFunc(ctx, s.pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		from, args, err := scope.relation(ctx, tx)
		if err != nil {
			return err
		}
		args["box"] = mailbox
		return tx.QueryRow(ctx, `SELECT count(*)`+from+` AND (@box='' OR mailbox_id=@box)`, args).Scan(&count)
	})
	return count, err
}

func validateSender(ctx context.Context, tx pgx.Tx, owner, expectedUID, from string, expectedVersion *int64) error {
	var uid string
	var version int64
	var pending bool
	var aliases []domain.MailboxAlias
	err := tx.QueryRow(ctx, `SELECT mailbox_uid,aliases,cred_version,cred_reset_pending FROM mcms_managed_mailbox WHERE address=$1 FOR SHARE`, owner).Scan(&uid, &aliases, &version, &pending)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	if errors.Is(err, pgx.ErrNoRows) {
		err = tx.QueryRow(ctx, `SELECT mailbox_uid FROM mcms_static_mailbox WHERE address=$1 FOR SHARE`, owner).Scan(&uid)
		if errors.Is(err, pgx.ErrNoRows) {
			uid = "static:" + owner
		} else if err != nil {
			return err
		}
	}
	if uid == "" || uid != expectedUID || expectedVersion != nil && (pending || version != *expectedVersion) {
		return ErrUnauthorizedSender
	}
	if from != owner && !slices.ContainsFunc(aliases, func(a domain.MailboxAlias) bool { return a.Enabled && strings.EqualFold(a.Address, from) }) {
		return ErrUnauthorizedSender
	}
	return nil
}

type DeliveryEntry struct {
	ID             string    `json:"id"`
	Direction      string    `json:"direction"`
	Status         string    `json:"status"`
	Mailbox        string    `json:"mailbox"`
	From           string    `json:"from"`
	To             string    `json:"to"`
	Subject        string    `json:"subject"`
	Timestamp      time.Time `json:"timestamp"`
	RelayName      string    `json:"relayName,omitempty"`
	ErrorMessage   string    `json:"errorMessage,omitempty"`
	HasAttachments bool      `json:"hasAttachments"`
}

func (s *Store) ListSentForAdmin(ctx context.Context, owners map[string]string, query string, limit int, domains []string, cursor *delivery.Cursor) ([]DeliveryEntry, error) {
	args := []any{owners, "", sentPattern(query), domains, limit}
	sql := `SELECT id,'outbound',status,mailbox_id,from_address,array_to_string(to_addresses||cc_addresses||bcc_addresses,', '),subject,sent_at,relay_name,error_message,jsonb_array_length(attachments)>0` + sentScope + ` AND ($4::text[] IS NULL OR lower(split_part(mailbox_id,'@',2))=ANY($4))`
	if cursor != nil {
		sql += ` AND (sent_at<$6 OR sent_at=$6 AND ('outbound'<$7 OR 'outbound'=$7 AND (mailbox_id COLLATE "C",id COLLATE "C")>($8,$9)))`
		args = append(args, cursor.Timestamp, cursor.Direction, cursor.Mailbox, cursor.ID)
	}
	rows, err := s.pool.Query(ctx, sql+` ORDER BY sent_at DESC,mailbox_id COLLATE "C",id COLLATE "C" LIMIT $5`, args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[DeliveryEntry])
}
