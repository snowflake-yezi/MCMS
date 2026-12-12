package inbox

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"mcms/internal/domain"
)

// MailboxScope separates live domain authority from grants pinned to an incarnation.
type MailboxScope struct {
	AllManaged           bool
	Domains              []string
	ExplicitOwners       map[string]string
	StaticOwners         map[string]string // nil allows all persisted static owners; empty admits none
	ExcludedAddresses    []string
	RequireManaged       bool
	RestrictAliasDomains bool
	MailboxSessionCheck  *MailboxCredentialCheck
}

type MailboxCredentialCheck struct {
	Address, MailboxUID string
	CredVersion         int64
}

type MailboxListQuery struct {
	Q, Domain, Address, Sort string
	Exact, UnreadOnly        bool
	Limit, Offset            int
}

type MailboxRecordView struct {
	domain.MailboxRecord
	Stats MailboxStats
}

type DomainFacet struct {
	Name        string `json:"name"`
	Count       int    `json:"count"`
	UnreadCount int64  `json:"unreadCount"`
}

type MailboxTotals struct {
	Total        int64 `json:"total"`
	Unread       int64 `json:"unread"`
	Starred      int64 `json:"starred"`
	Inbox        int64 `json:"inbox"`
	InboxUnread  int64 `json:"inboxUnread"`
	Archive      int64 `json:"archive"`
	Junk         int64 `json:"junk"`
	Trash        int64 `json:"trash"`
	UsedBytes    int64 `json:"usedBytes"`
	QuotaBytes   int64 `json:"quotaBytes"`
	MailboxCount int64 `json:"mailboxCount"`
	AliasCount   int64 `json:"aliasCount"`
}

type MailboxListPage struct {
	Mailboxes         []MailboxRecordView
	Total, TotalAll   int
	HasMore           bool
	Domains           []DomainFacet
	Summary           MailboxTotals
	DefaultQuotaBytes int64
}

type OverviewStats struct {
	MailboxTotals
	Recent24h      int64
	DailyVolume    []DayVolume
	RecentMessages []Item
}

func (s MailboxScope) args() pgx.NamedArgs {
	return pgx.NamedArgs{"all": s.AllManaged, "domains": s.Domains, "explicit": s.ExplicitOwners,
		"restrictAliases": s.RestrictAliasDomains,
		"managed":         s.RequireManaged, "statics": s.StaticOwners, "excluded": s.ExcludedAddresses}
}

// Keep the owner relation inlineable: a predicate on address must reach both PKs.
// Even unresolved managed rows shadow static identities. Filter aliases before
// exposing them to any aggregate, search predicate or result projection.
const scopedOwners = `WITH owners AS (
 SELECT address, mailbox_uid, account_id, domain_id, cred_version, cred_reset_pending,
        used_bytes, quota_bytes, description, aliases AS raw_aliases
 FROM mcms_managed_mailbox WHERE account_id <> ''
 UNION ALL
 SELECT s.address,s.mailbox_uid,s.account_id,'',0::bigint,false,0::bigint,0::bigint,'','[]'::jsonb
 FROM mcms_static_mailbox s
 WHERE s.account_id <> '' AND (@statics::jsonb IS NULL OR s.mailbox_uid=(@statics::jsonb ->> s.address))
 AND NOT EXISTS (SELECT FROM mcms_managed_mailbox m WHERE m.address=s.address)
), authorized AS (
 SELECT o.*, lower(split_part(address,'@',2)) AS domain,
 CASE WHEN jsonb_typeof(raw_aliases) <> 'array' OR raw_aliases='[]' THEN '[]'::jsonb
      WHEN NOT @restrictAliases AND coalesce(cardinality(@excluded::text[]),0)=0 THEN raw_aliases
      ELSE coalesce((SELECT jsonb_agg(a ORDER BY n)
        FROM jsonb_array_elements(raw_aliases) WITH ORDINALITY AS x(a,n)
        WHERE (NOT @restrictAliases OR lower(split_part(a->>'address','@',2))=ANY(@domains::text[]))
        AND lower(a->>'address') <> ALL(coalesce(@excluded::text[],'{}'))),'[]') END AS aliases
 FROM owners o WHERE address <> ALL(coalesce(@excluded::text[],'{}'))
 AND (@all OR lower(split_part(address,'@',2))=ANY(@domains::text[])
      OR (NOT @managed AND mailbox_uid=(@explicit::jsonb ->> address)))
) `

const scopedMailboxes = scopedOwners + `, boxes AS (
 SELECT b.*,coalesce(total_count,0) total_count,coalesce(unread_count,0) unread_count,
 coalesce(starred_count,0) starred_count,coalesce(inbox_count,0) inbox_count,
 coalesce(inbox_unread,0) inbox_unread,coalesce(archive_count,0) archive_count,
 coalesce(junk_count,0) junk_count,coalesce(trash_count,0) trash_count,last_received_at
 FROM authorized b LEFT JOIN mcms_mailbox_stats st ON st.mailbox_id=b.address
) `

const boxColumns = `SELECT address,mailbox_uid,account_id,domain_id,cred_version,cred_reset_pending,
 used_bytes,quota_bytes,description,aliases,total_count,unread_count,starred_count,inbox_count,
 inbox_unread,archive_count,junk_count,trash_count,last_received_at FROM boxes `

func scanMailbox(row pgx.Row) (MailboxRecordView, error) {
	var b MailboxRecordView
	st := &b.Stats
	err := row.Scan(&b.Address, &b.MailboxUID, &b.AccountID, &b.DomainID, &b.CredVersion, &b.CredResetPending,
		&b.UsedBytes, &b.QuotaBytes, &b.Description, &b.Aliases, &st.TotalCount, &st.UnreadCount, &st.StarredCount,
		&st.InboxCount, &st.InboxUnread, &st.ArchiveCount, &st.JunkCount, &st.TrashCount, &st.LastReceivedAt)
	st.MailboxID = b.Address
	return b, err
}

func (store *Store) discoverySnapshot(ctx context.Context, s MailboxScope, address string) (pgx.Tx, error) {
	tx, err := store.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, err
	}
	if err := s.checkBindings(ctx, tx, address); err != nil {
		tx.Rollback(ctx)
		return nil, err
	}
	return tx, nil
}

func (c *MailboxCredentialCheck) verify(ctx context.Context, tx pgx.Tx) error {
	if c == nil {
		return nil
	}
	// Static logins have version zero and are valid only without a managed shadow.
	var valid bool
	err := tx.QueryRow(ctx, `SELECT coalesce(
 (SELECT mailbox_uid=$2 AND cred_version=$3 AND NOT cred_reset_pending FROM mcms_managed_mailbox WHERE address=$1),
 $3=0 AND EXISTS (SELECT FROM mcms_static_mailbox WHERE address=$1 AND mailbox_uid=$2))`, c.Address, c.MailboxUID, c.CredVersion).Scan(&valid)
	if err != nil {
		return err
	}
	if !valid {
		return ErrMailboxChanged
	}
	return nil
}

func (s MailboxScope) checkBindings(ctx context.Context, tx pgx.Tx, address string) error {
	if err := s.MailboxSessionCheck.verify(ctx, tx); err != nil {
		return err
	}
	// Discovery never accepts a synthetic static:<address> fallback. Check even
	// grants outside the requested page or excluded by the managed-only filter.
	var changed bool
	var err error
	if len(s.ExplicitOwners) == 1 {
		for addr, uid := range s.ExplicitOwners {
			err = tx.QueryRow(ctx, `SELECT $2::text='' OR $2 IS DISTINCT FROM coalesce(
 (SELECT mailbox_uid FROM mcms_managed_mailbox WHERE address=$1),
 (SELECT mailbox_uid FROM mcms_static_mailbox WHERE address=$1))`, addr, uid).Scan(&changed)
		}
	} else if len(s.ExplicitOwners) > 1 {
		err = tx.QueryRow(ctx, `SELECT EXISTS (SELECT FROM jsonb_each_text($1::jsonb) g
          LEFT JOIN mcms_managed_mailbox m ON m.address=g.key
          LEFT JOIN mcms_static_mailbox st ON st.address=g.key
          WHERE g.value='' OR g.value IS DISTINCT FROM coalesce(m.mailbox_uid,st.mailbox_uid))`, s.ExplicitOwners).Scan(&changed)
	}
	// An exact request for a replaced static identity is a conflict, not a miss.
	_, domainName, _ := strings.Cut(address, "@")
	allowed := s.AllManaged || slices.Contains(s.Domains, domainName) || (!s.RequireManaged && s.ExplicitOwners[address] != "")
	if uid, ok := s.StaticOwners[address]; err == nil && !changed && ok && allowed && !slices.Contains(s.ExcludedAddresses, address) {
		err = tx.QueryRow(ctx, `SELECT NOT EXISTS (SELECT FROM mcms_managed_mailbox WHERE address=$1)
 AND NOT EXISTS (SELECT FROM mcms_static_mailbox WHERE address=$1 AND mailbox_uid=$2)`, address, uid).Scan(&changed)
	}
	if err != nil {
		return err
	}
	if changed {
		return ErrMailboxChanged
	}
	return nil
}

const exactMailbox = scopedMailboxes + boxColumns + `WHERE address=@address`

// Narrow only after validating the complete set of grants in the snapshot.
func (s MailboxScope) pointArgs(address string) pgx.NamedArgs {
	if uid := s.ExplicitOwners[address]; uid != "" {
		s.ExplicitOwners = map[string]string{address: uid}
	} else {
		s.ExplicitOwners = nil
	}
	if s.StaticOwners != nil {
		uid, ok := s.StaticOwners[address]
		s.StaticOwners = map[string]string{}
		if ok {
			s.StaticOwners[address] = uid
		}
	}
	args := s.args()
	args["address"] = address
	return args
}

func (store *Store) ResolveMailbox(ctx context.Context, s MailboxScope, address string) (MailboxRecordView, bool, error) {
	address = strings.ToLower(strings.TrimSpace(address))
	tx, err := store.discoverySnapshot(ctx, s, address)
	if err != nil {
		return MailboxRecordView{}, false, err
	}
	defer tx.Rollback(ctx)
	b, err := scanMailbox(tx.QueryRow(ctx, exactMailbox, s.pointArgs(address)))
	if errors.Is(err, pgx.ErrNoRows) {
		return MailboxRecordView{}, false, nil
	}
	return b, err == nil, err
}

const totalsSQL = `count(*),coalesce(sum(jsonb_array_length(aliases)),0),
 coalesce(sum(used_bytes),0),coalesce(sum(quota_bytes),0),coalesce(sum(total_count),0),
 coalesce(sum(unread_count),0),coalesce(sum(starred_count),0),coalesce(sum(inbox_count),0),
 coalesce(sum(inbox_unread),0),coalesce(sum(archive_count),0),coalesce(sum(junk_count),0),coalesce(sum(trash_count),0)`

func (t *MailboxTotals) columns() []any {
	return []any{&t.MailboxCount, &t.AliasCount, &t.UsedBytes, &t.QuotaBytes, &t.Total, &t.Unread, &t.Starred, &t.Inbox, &t.InboxUnread, &t.Archive, &t.Junk, &t.Trash}
}

const matchesMailbox = `(@domain::text='' OR domain=@domain)
 AND (NOT @unread OR unread_count>0) AND (@pattern::text='' OR address ILIKE @pattern ESCAPE '!'
 OR description ILIKE @pattern ESCAPE '!' OR EXISTS (
 SELECT FROM jsonb_array_elements(aliases) a WHERE a->>'address' ILIKE @pattern ESCAPE '!'))`

// GROUPING SETS also emits the grand total for an empty directory or an offset
// beyond the last page. Only the bounded page needs to decode aliases in Go.
func facetsSQL(scopeFilter string) string {
	return scopedMailboxes + `SELECT ` + totalsSQL + `,coalesce(domain,''),grouping(domain),
 count(*) FILTER (WHERE ` + matchesMailbox + `),coalesce(max(cfg.default_quota_bytes),
 (SELECT default_quota_bytes FROM mcms_ingress_settings WHERE id=1),0)
 FROM boxes LEFT JOIN mcms_ingress_settings cfg ON cfg.id=1
 WHERE ` + scopeFilter + ` GROUP BY GROUPING SETS ((domain),()) ORDER BY coalesce(domain,'') COLLATE "C"`
}

const exactAddressFilter = `address=@address`

func mailboxPageSQL(scopeFilter, order string) string {
	return scopedMailboxes + boxColumns + `WHERE ` + scopeFilter + ` AND ` + matchesMailbox + ` ORDER BY ` + order + `address COLLATE "C" LIMIT nullif(@limit::bigint,0) OFFSET @offset`
}

func (store *Store) ListMailboxesPage(ctx context.Context, s MailboxScope, q MailboxListQuery) (MailboxListPage, error) {
	p := MailboxListPage{Mailboxes: []MailboxRecordView{}, Domains: []DomainFacet{}}
	if q.Limit < 0 || q.Offset < 0 {
		return p, ErrInvalidQuery
	}
	order := ""
	term := strings.TrimSpace(q.Q)
	switch q.Sort {
	case "", "address":
		if term != "" {
			order = `(address=@term) DESC,`
		}
	case "usage":
		order = `CASE WHEN quota_bytes>0 THEN used_bytes::float8/quota_bytes ELSE 0 END DESC,used_bytes DESC,`
	case "unread":
		order = `unread_count DESC,`
	case "recent":
		order = `last_received_at DESC NULLS LAST,`
	default:
		return p, ErrInvalidQuery
	}
	address := strings.ToLower(strings.TrimSpace(q.Address))
	tx, err := store.discoverySnapshot(ctx, s, address)
	if err != nil {
		return p, err
	}
	defer tx.Rollback(ctx)
	args := s.args()
	scopeFilter := "true"
	if q.Exact || address != "" {
		args = s.pointArgs(address)
		scopeFilter = exactAddressFilter
	}
	args["domain"] = strings.ToLower(strings.TrimSpace(q.Domain))
	args["unread"] = q.UnreadOnly
	args["pattern"] = ""
	if term != "" {
		args["term"] = strings.ToLower(term)
		args["pattern"] = "%" + escapePattern.Replace(term) + "%"
	}
	rows, err := tx.Query(ctx, facetsSQL(scopeFilter), args)
	if err != nil {
		return p, err
	}
	defer rows.Close()
	for rows.Next() {
		var t MailboxTotals
		var name string
		var grand, total int
		if err = rows.Scan(append(t.columns(), &name, &grand, &total, &p.DefaultQuotaBytes)...); err != nil {
			return p, err
		}
		if grand == 1 {
			p.Summary = t
			p.TotalAll = int(t.MailboxCount)
			p.Total = total
		} else {
			p.Domains = append(p.Domains, DomainFacet{name, int(t.MailboxCount), t.Unread})
		}
	}
	if err = rows.Err(); err != nil || q.Offset >= p.Total {
		return p, err
	}
	args["limit"] = q.Limit
	args["offset"] = q.Offset
	rows, err = tx.Query(ctx, mailboxPageSQL(scopeFilter, order), args)
	if err != nil {
		return p, err
	}
	defer rows.Close()
	for rows.Next() {
		b, err := scanMailbox(rows)
		if err != nil {
			return p, err
		}
		p.Mailboxes = append(p.Mailboxes, b)
	}
	p.HasMore = q.Offset+len(p.Mailboxes) < p.Total
	return p, rows.Err()
}

// SenderDomains keeps the capabilities response proportional to domains, not accounts.
func (store *Store) SenderDomains(ctx context.Context, s MailboxScope) ([]string, error) {
	tx, err := store.discoverySnapshot(ctx, s, "")
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	rows, err := tx.Query(ctx, scopedMailboxes+`SELECT DISTINCT name FROM authorized b CROSS JOIN LATERAL (
 SELECT b.domain AS name UNION ALL SELECT lower(split_part(a->>'address','@',2))
 FROM jsonb_array_elements(b.aliases) a WHERE a->>'enabled'='true') d ORDER BY name`, s.args())
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// ResolveOwners is for bounded selections such as the mailboxes of an owner's drafts.
func (store *Store) ResolveOwners(ctx context.Context, s MailboxScope, ids []string) (map[string]string, error) {
	owners := map[string]string{}
	tx, err := store.discoverySnapshot(ctx, s, "")
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	if len(ids) == 0 {
		return owners, nil
	}
	args := s.args()
	args["ids"] = ids
	rows, err := tx.Query(ctx, scopedMailboxes+`SELECT address,mailbox_uid FROM authorized WHERE address=ANY(@ids::text[])`, args)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var addr, uid string
		if err := rows.Scan(&addr, &uid); err != nil {
			return nil, err
		}
		owners[addr] = uid
	}
	return owners, rows.Err()
}

// OwnerRelation lets receipt queries use discovery's live owner set in their
// own snapshot without materializing the directory in Go.
func (s MailboxScope) OwnerRelation(ctx context.Context, tx pgx.Tx) (string, pgx.NamedArgs, error) {
	if err := s.checkBindings(ctx, tx, ""); err != nil {
		return "", nil, err
	}
	return scopedOwners + `SELECT address,mailbox_uid FROM authorized`, s.args(), nil
}

func (store *Store) OverviewAggregates(ctx context.Context, s MailboxScope, since time.Time, days int) (OverviewStats, error) {
	var out OverviewStats
	tx, err := store.discoverySnapshot(ctx, s, "")
	if err != nil {
		return out, err
	}
	defer tx.Rollback(ctx)
	args := s.args()
	if err = tx.QueryRow(ctx, scopedMailboxes+`SELECT `+totalsSQL+` FROM boxes`, args).Scan(out.columns()...); err != nil {
		return out, err
	}
	if days < 1 || days > 30 {
		days = 7
	}
	start := time.Now().UTC().Truncate(24*time.Hour).AddDate(0, 0, 1-days)
	args["start"] = start
	args["since"] = since
	out.DailyVolume = make([]DayVolume, days)
	for i := range days {
		out.DailyVolume[i].Date = start.AddDate(0, 0, i).Format(time.DateOnly)
	}
	const messages = ` FROM mcms_inbox_message m JOIN authorized b ON b.address=m.mailbox_id `
	rows, err := tx.Query(ctx, scopedMailboxes+`SELECT (received_at AT TIME ZONE 'UTC')::date-(@start::timestamptz AT TIME ZONE 'UTC')::date,
 count(*),count(*) FILTER(WHERE received_at>=@since) `+messages+` WHERE received_at>=least(@start,@since) GROUP BY 1`, args)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		var i int
		var count, recent int64
		if err = rows.Scan(&i, &count, &recent); err != nil {
			return out, err
		}
		out.Recent24h += recent
		if i >= 0 && i < days {
			out.DailyVolume[i].Count = count
		}
	}
	if err = rows.Err(); err != nil {
		return out, err
	}
	rows, err = tx.Query(ctx, scopedMailboxes+`SELECT message_id,mailbox_uid,email_id,sync_seq,mailbox_id,address,subject,sender,recipients,
 received_at,snippet,unread,starred,has_attachments,folder_roles`+messages+`ORDER BY received_at DESC,mailbox_id COLLATE "C",email_id COLLATE "C" LIMIT 8`, args)
	if err != nil {
		return out, err
	}
	out.RecentMessages, err = pgx.CollectRows(rows, pgx.RowToStructByPos[Item])
	return out, err
}
