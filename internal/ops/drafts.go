package ops

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"mcms/internal/inbox"
)

type Draft struct {
	ID          string    `json:"id"`
	MailboxID   string    `json:"mailboxId"`
	FromAddress string    `json:"fromAddress"`
	FromName    string    `json:"fromName"`
	To          []string  `json:"to"`
	Cc          []string  `json:"cc"`
	Bcc         []string  `json:"bcc"`
	Subject     string    `json:"subject"`
	Text        string    `json:"text"`
	HTML        string    `json:"html"`
	HTMLMode    bool      `json:"htmlMode"`
	InReplyTo   string    `json:"inReplyTo"`
	References  string    `json:"references"`
	RetryOf     string    `json:"retryOf"`
	ClientKey   string    `json:"clientKey"`
	CreateKey   string    `json:"createKey,omitempty"`
	Revision    int64     `json:"revision"`
	UpdatedAt   time.Time `json:"updatedAt"`
}
type DraftSummary struct {
	ID          string    `json:"id"`
	MailboxID   string    `json:"mailboxId"`
	FromAddress string    `json:"fromAddress"`
	FromName    string    `json:"fromName"`
	To          []string  `json:"to"`
	Cc          []string  `json:"cc"`
	Bcc         []string  `json:"bcc"`
	Subject     string    `json:"subject"`
	Snippet     string    `json:"snippet"`
	Revision    int64     `json:"revision"`
	HTMLMode    bool      `json:"htmlMode"`
	UpdatedAt   time.Time `json:"updatedAt"`
}
type DraftScope struct {
	Directory     *inbox.MailboxScope
	CredVersion   *int64
	Owner         string
	Mailboxes     map[string]string
	SenderDomains []string
}

const draftColumns = `id,mailbox_id,from_address,from_name,to_addresses,cc_addresses,bcc_addresses,subject,text_body,html_body,html_mode,in_reply_to,references_header,retry_of,client_key,create_key,revision,updated_at`
const draftScopeSQL = `owner_key=@owner AND mailbox_uid=(@mailboxes::jsonb ->> mailbox_id) AND mailbox_uid=coalesce((SELECT m.mailbox_uid FROM mcms_managed_mailbox m WHERE m.address=mcms_draft.mailbox_id),(SELECT s.mailbox_uid FROM mcms_static_mailbox s WHERE s.address=mcms_draft.mailbox_id),'static:'||mailbox_id) AND (@domains::text[] IS NULL OR lower(split_part(coalesce(nullif(from_address,''),mailbox_id),'@',2))=ANY(@domains))`

var ErrDraftLimit = errors.New("最多可保存 50 封草稿")

var ErrDraftConflict = errors.New("草稿已在其他窗口更新")

var ErrDraftCanceled = errors.New("该草稿已放弃")

func lockDraftOwner(ctx context.Context, tx pgx.Tx, owner string) error {
	_, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1,2))`, owner)
	return err
}

func (scope DraftScope) args() pgx.NamedArgs {
	return pgx.NamedArgs{"owner": scope.Owner, "mailboxes": scope.Mailboxes, "domains": scope.SenderDomains}
}

const draftListWhere = ` FROM mcms_draft WHERE ` + draftScopeSQL + ` AND (@mailbox='' OR mailbox_id=@mailbox)`

// Candidate addresses only. Every read and write still enforces draftScopeSQL.
func (s *Store) DraftMailboxes(ctx context.Context, owner, id, key string) ([]string, error) {
	rows, err := s.pool.Query(ctx, `SELECT DISTINCT mailbox_id FROM mcms_draft WHERE owner_key=$1 AND ($2='' OR id=$2) AND ($3='' OR create_key=$3)`, owner, id, key)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

func (s *Store) CountDrafts(ctx context.Context, scope DraftScope, mailbox string) (int, error) {
	args := scope.args()
	args["mailbox"] = mailbox
	var count int
	err := s.pool.QueryRow(ctx, `SELECT count(*)`+draftListWhere, args).Scan(&count)
	return count, err
}
func (s *Store) ListDrafts(ctx context.Context, scope DraftScope, mailbox string) ([]DraftSummary, error) {
	args := scope.args()
	args["mailbox"] = mailbox
	rows, err := s.pool.Query(ctx, `SELECT id,mailbox_id,from_address,from_name,to_addresses,cc_addresses,bcc_addresses,subject,`+snippetSQL+`,revision,html_mode,updated_at`+draftListWhere+` ORDER BY updated_at DESC,id`, args)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[DraftSummary])
}
func (s *Store) GetDraft(ctx context.Context, scope DraftScope, id string) (Draft, error) {
	args := scope.args()
	args["id"] = id
	rows, err := s.pool.Query(ctx, `SELECT `+draftColumns+` FROM mcms_draft WHERE `+draftScopeSQL+` AND id=@id`, args)
	if err != nil {
		return Draft{}, err
	}
	d, err := pgx.CollectExactlyOneRow(rows, pgx.RowToStructByPos[Draft])
	if errors.Is(err, pgx.ErrNoRows) {
		err = ErrNotFound
	}
	return d, err
}

// validateSender already holds the current mailbox identity through commit.
func lockSendDraft(ctx context.Context, tx pgx.Tx, in SendMailInput) error {
	if in.DraftRevision < 1 || in.DraftOwner == "" {
		return ErrDraftConflict
	}
	scope := DraftScope{Owner: in.DraftOwner, Mailboxes: map[string]string{in.MailboxID: in.MailboxUID}, SenderDomains: in.SenderDomains}
	args := scope.args()
	args["id"], args["mailbox"] = in.DraftID, in.MailboxID
	var live int64
	err := tx.QueryRow(ctx, `SELECT revision FROM mcms_draft WHERE `+draftScopeSQL+` AND id=@id AND mailbox_id=@mailbox FOR UPDATE`, args).Scan(&live)
	if errors.Is(err, pgx.ErrNoRows) || err == nil && live != in.DraftRevision {
		return ErrDraftConflict
	}
	return err
}

func (s *Store) SaveDraft(ctx context.Context, scope DraftScope, id string, d Draft) (Draft, error) {
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if id == "" {
			if err := lockDraftOwner(ctx, tx, scope.Owner); err != nil {
				return err
			}
			if d.CreateKey != "" {
				var canceled bool
				if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT FROM mcms_draft_canceled_key WHERE owner_key=$1 AND create_key=$2)`, scope.Owner, d.CreateKey).Scan(&canceled); err != nil {
					return err
				}
				if canceled {
					return ErrDraftCanceled
				}
			}
		}
		uid := scope.Mailboxes[d.MailboxID]
		if uid == "" || scope.Owner == "" {
			return ErrUnauthorizedSender
		}
		if d.FromAddress == "" {
			d.FromAddress = d.MailboxID
		}
		_, dom, _ := strings.Cut(d.FromAddress, "@")
		if scope.SenderDomains != nil && !slices.Contains(scope.SenderDomains, strings.ToLower(dom)) {
			return ErrUnauthorizedSender
		}
		if err := validateSender(ctx, tx, d.MailboxID, uid, d.FromAddress, scope.CredVersion); err != nil {
			return err
		}
		args := pgx.NamedArgs{
			"create": d.CreateKey, "revision": d.Revision, "id": id, "owner": scope.Owner, "mailbox": d.MailboxID, "uid": uid,
			"address": d.FromAddress, "name": d.FromName, "to": d.To, "cc": d.Cc, "bcc": d.Bcc,
			"subject": d.Subject, "text": d.Text, "html": d.HTML, "mode": d.HTMLMode,
			"parent": d.InReplyTo, "refs": d.References, "retry": d.RetryOf, "key": d.ClientKey,
			"mailboxes": scope.Mailboxes, "domains": scope.SenderDomains,
		}
		const fields = `mailbox_id,mailbox_uid,from_address,from_name,to_addresses,cc_addresses,bcc_addresses,subject,text_body,html_body,html_mode,in_reply_to,references_header,retry_of,client_key,updated_at`
		const values = `@mailbox,@uid,@address,@name,coalesce(@to::text[],'{}'),coalesce(@cc::text[],'{}'),coalesce(@bcc::text[],'{}'),@subject,@text,@html,@mode,@parent,@refs,@retry,@key,now()`
		stmt := `UPDATE mcms_draft SET revision=revision+1, (` + fields + `)=(` + values + `) WHERE ` + draftScopeSQL + ` AND id=@id AND revision=@revision`

		if id == "" {
			if d.CreateKey != "" {
				rows, err := tx.Query(ctx, `SELECT `+draftColumns+` FROM mcms_draft WHERE `+draftScopeSQL+` AND create_key=@create`, args)
				if err != nil {
					return err
				}
				existing, err := pgx.CollectExactlyOneRow(rows, pgx.RowToStructByPos[Draft])
				if err == nil {
					d = existing
					return nil
				}
				if !errors.Is(err, pgx.ErrNoRows) {
					return err
				}
			}
			var count int
			if err := tx.QueryRow(ctx, `SELECT count(*) FROM mcms_draft WHERE owner_key=$1`, scope.Owner).Scan(&count); err != nil {
				return err
			}
			if count >= 50 {
				return ErrDraftLimit
			}
			args["id"] = randomID("drf_", 8)
			stmt = `INSERT INTO mcms_draft (id,owner_key,create_key,` + fields + `) VALUES (@id,@owner,@create,` + values + `)`
		}
		err := tx.QueryRow(ctx, stmt+` RETURNING id,updated_at,revision,create_key`, args).Scan(&d.ID, &d.UpdatedAt, &d.Revision, &d.CreateKey)
		if errors.Is(err, pgx.ErrNoRows) {
			return draftMiss(ctx, tx, args)
		}
		return err
	})
	return d, err
}
func draftMiss(ctx context.Context, tx pgx.Tx, args pgx.NamedArgs) error {
	var exists bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT FROM mcms_draft WHERE `+draftScopeSQL+` AND id=@id)`, args).Scan(&exists); err != nil {
		return err
	}
	if exists {
		return ErrDraftConflict
	}
	return ErrNotFound
}
func (s *Store) DeleteDraftByCreateKey(ctx context.Context, scope DraftScope, key string) error {
	args := scope.args()
	args["create"] = key
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if err := lockDraftOwner(ctx, tx, scope.Owner); err != nil {
			return err
		}
		if key == "" {
			return nil
		}
		// A concurrent create may have committed while we waited for lockDraftOwner.
		if scope.Directory != nil {
			owners, params, err := scope.Directory.OwnerRelation(ctx, tx)
			if err != nil {
				return err
			}
			params["owner"], params["create"] = scope.Owner, key
			var allowed map[string]string
			err = tx.QueryRow(ctx, `SELECT coalesce(jsonb_object_agg(address,b.mailbox_uid),'{}') FROM (`+owners+`) b JOIN mcms_draft d ON d.mailbox_id=b.address WHERE d.owner_key=@owner AND d.create_key=@create`, params).Scan(&allowed)
			if err != nil {
				return err
			}
			args["mailboxes"] = allowed
		}
		if _, err := tx.Exec(ctx, `DELETE FROM mcms_draft_canceled_key WHERE owner_key=$1 AND created_at < now() - interval '24 hours'`, scope.Owner); err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `DELETE FROM mcms_draft WHERE `+draftScopeSQL+` AND create_key=@create AND revision=1`, args)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			var edited bool
			if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT FROM mcms_draft WHERE `+draftScopeSQL+` AND create_key=@create AND revision>1)`, args).Scan(&edited); err != nil {
				return err
			}
			if edited {
				return ErrDraftConflict
			}
		}
		_, err = tx.Exec(ctx, `INSERT INTO mcms_draft_canceled_key(owner_key,create_key) VALUES ($1,$2) ON CONFLICT DO NOTHING`, scope.Owner, key)
		return err
	})
}
func (s *Store) DeleteDraft(ctx context.Context, scope DraftScope, id string, revision int64) error {
	args := scope.args()
	args["id"] = id
	args["revision"] = revision
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `DELETE FROM mcms_draft WHERE `+draftScopeSQL+` AND id=@id AND (@revision::bigint=0 OR revision=@revision)`, args)
		if err == nil && tag.RowsAffected() == 0 {
			return draftMiss(ctx, tx, args)
		}
		return err
	})
}
