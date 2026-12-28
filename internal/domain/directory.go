package domain

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"regexp"
	"slices"
	"strings"
	"sync"

	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"mcms/internal/domaincore"
	"os"
)

//go:embed schema.sql
var directorySchema string

// Migrate initializes the directory tables used for outbound ownership checks too.
func Migrate(ctx context.Context, db interface {
	Begin(context.Context) (pgx.Tx, error)
}) error {
	return pgx.BeginFunc(ctx, db, func(tx pgx.Tx) error {
		allow := os.Getenv("MCMS_ALLOW_LEGACY_SENT_SCRUB") == "true"
		if _, err := tx.Exec(ctx, `SELECT set_config('mcms.allow_legacy_sent_scrub', $1, true)`, fmt.Sprint(allow)); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, directorySchema)
		return err
	})
}

const MaxQuotaBytes int64 = 10 << 40

var ErrInvalidQuota = errors.New("邮箱默认配额无效，请输入 0（不限制）到 10 TB 之间的数值")

func invalidQuota(q *int64) bool { return q != nil && (*q < 0 || *q > MaxQuotaBytes) }

var ErrForbiddenDomain = errors.New("此 API 密钥未授权操作该别名域名")

// ErrCreateNotApplied marks a failure before creation or after confirmed rollback.
var ErrCreateNotApplied = errors.New("邮箱未创建")
var ErrPartialMutation = errors.New("upstream mutation applied")
var ErrAliasRollback = errors.New("别名配置失败且邮箱回滚失败，请从内核同步并检查邮箱")
var ErrInvalidAlias = errors.New("别名地址无效、冲突或重复")
var ErrMailbox = errors.New("邮箱名前缀可使用字母、数字和 . _ + -，不能以点开头、结尾或包含连续的点")
var ErrPassword = errors.New("请设置 12 到 128 个字符的独立邮箱密码")
var ErrTarget = errors.New("请选择一个已经开通的收件邮箱")
var ErrDisabled = errors.New("请先启用此域名")
var ErrAllocationDisabled = errors.New("此域名已关闭新邮箱分配")
var ErrChanged = errors.New("域名配置已变化，请刷新后重试")
var ErrMailboxReplaced = errors.New("邮箱已变更，请刷新后重新选择")
var ErrDomainNotEmpty = errors.New("请先删除该域名下的全部邮箱后再删除域名")
var localName = regexp.MustCompile(`^[a-z0-9][a-z0-9._+-]{0,63}$`)

// ValidLocalPart checks a normalized mailbox name without its domain.
func ValidLocalPart(local string) bool {
	return localName.MatchString(local) && !strings.Contains(local, "..") && !strings.HasSuffix(local, ".")
}

// ValidMailboxPassword applies the mailbox credential rules without rewriting the secret.
func ValidMailboxPassword(password string) bool {
	length := utf8.RuneCountInString(password)
	return length >= 12 && length <= 128 && !strings.ContainsAny(password, "\r\n\x00")
}

type MailboxAlias struct {
	Address     string `json:"address"`
	LocalPart   string `json:"localPart"`
	DomainID    string `json:"domainId"`
	DomainName  string `json:"domainName"`
	Enabled     bool   `json:"enabled"`
	Description string `json:"description,omitempty"`
}

type AliasInput struct {
	Address     string `json:"address,omitempty"`
	DomainName  string `json:"domainName,omitempty"`
	LocalPart   string `json:"localPart"`
	DomainID    string `json:"domainId,omitempty"`
	Domain      string `json:"domain,omitempty"`
	Enabled     *bool  `json:"enabled,omitempty"`
	Description string `json:"description,omitempty"`
}

type MailboxRecord struct {
	CredResetPending bool           `json:"-"`
	CredVersion      int64          `json:"-"`
	MailboxUID       string         `json:"mailboxUid"`
	Address          string         `json:"address"`
	DomainID         string         `json:"domainId"`
	AccountID        string         `json:"accountId"`
	UsedBytes        int64          `json:"usedBytes"`
	QuotaBytes       int64          `json:"quotaBytes"`
	Description      string         `json:"description"`
	Aliases          []MailboxAlias `json:"aliases"`
}

type Entry struct {
	ID                         string     `json:"id"`
	Name                       string     `json:"name"`
	Enabled                    bool       `json:"enabled"`
	AllocationEnabled          bool       `json:"allocationEnabled"`
	CatchAll                   string     `json:"catchAll"`
	DKIMCount                  int        `json:"dkimCount"`
	MailboxCount               int        `json:"mailboxCount"`
	CheckedAt                  *time.Time `json:"checkedAt,omitempty"`
	Health                     string     `json:"health"`
	DefaultQuotaBytes          *int64     `json:"defaultQuotaBytes"`
	EffectiveDefaultQuotaBytes int64      `json:"effectiveDefaultQuotaBytes"`
}

type DNSView struct {
	Records   []Record   `json:"records"`
	Checks    []Check    `json:"checks"`
	CheckedAt *time.Time `json:"checkedAt,omitempty"`
}

type Directory struct {
	lifetime      context.Context
	stopRecovery  context.CancelFunc
	notifyPending bool // protected by write
	pool          *pgxpool.Pool
	core          *domaincore.Client
	mx, addresses string
	IPDetector    IPDetector
	cacheMu       sync.Mutex
	effective     IngressSettings
	excluded      map[string]bool
	changed       func(map[string]MailboxRecord)
	usageMu       sync.Mutex
	usageClosed   bool
	usageWorkers  sync.WaitGroup
	usageDropped  uint64
	usageNext     map[string]time.Time
	usagePrune    time.Time
	usageDirty    map[string]struct{}
	usageRetry    *time.Timer
	usageCooldown time.Duration
	usageActive   map[string]bool // at most two upstream requests, one per address
	write         sync.Mutex
}

func NewDirectory(ctx context.Context, pool *pgxpool.Pool, core *domaincore.Client, mx, addresses, serviceUser string, excluded []string, changed func(map[string]MailboxRecord)) (*Directory, error) {
	if err := Migrate(ctx, pool); err != nil {
		return nil, err
	}
	directory := &Directory{lifetime: ctx, pool: pool, core: core, IPDetector: DetectPublicIPs, mx: mx, addresses: addresses, excluded: map[string]bool{strings.ToLower(serviceUser): true}, changed: changed}
	for _, mailbox := range excluded {
		directory.excluded[strings.ToLower(mailbox)] = true
	}
	if _, err := directory.changeIngress(ctx, nil); err != nil {
		return nil, err
	}
	if err := directory.notify(ctx); err != nil {
		return nil, err
	}
	directory.lifetime, directory.stopRecovery = context.WithCancel(ctx)
	if err := directory.resumeDomainCleanup(ctx); err != nil {
		directory.stopRecovery()
		return nil, err
	}
	return directory, nil
}

func (directory *Directory) ExcludedAddresses() []string {
	return slices.Sorted(maps.Keys(directory.excluded))
}

func (directory *Directory) persist(ctx context.Context, tx pgx.Tx, item domaincore.Domain, startedAt *time.Time) error {
	keys := make([]Record, 0, len(item.Records))
	for _, record := range item.Records {
		if strings.EqualFold(record.Type, "TXT") && strings.Contains(strings.ToLower(record.Name), "._domainkey") {
			keys = append(keys, Record{Type: "TXT", Name: record.Name, Value: record.Value})
		}
	}
	slices.SortFunc(keys, func(first, second Record) int { return strings.Compare(first.Name, second.Name) })
	settings, err := directory.readIngress(ctx, tx, "FOR SHARE")
	if err != nil {
		return err
	}
	records, err := json.Marshal(Recommend(item.Name, settings.EffectiveMXHost, settings.EffectiveAddresses, keys))
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `INSERT INTO mcms_managed_domain AS old (id,name,enabled,catch_all,dkim_count,records,updated_at) VALUES ($1,$2,$3,$4,$5,$6::jsonb,clock_timestamp())
	ON CONFLICT(id) DO UPDATE SET updated_at=clock_timestamp(),name=excluded.name,enabled=excluded.enabled,catch_all=excluded.catch_all,dkim_count=excluded.dkim_count,records=excluded.records,
	checks=CASE WHEN old.records=excluded.records THEN old.checks ELSE '[]'::jsonb END,
	health=CASE WHEN old.records=excluded.records THEN old.health ELSE 'unchecked' END,
	checked_at=CASE WHEN old.records=excluded.records THEN old.checked_at END
 WHERE NOT old.delete_pending AND ($7::timestamptz IS NULL OR old.updated_at < $7)`, item.ID, item.Name, item.Enabled, item.CatchAll, len(keys), records, startedAt)
	return err
}

// Ownership commits lock ingress first, then the directory, then inbox cursors.
// A reconciliation may only publish a snapshot of the generation it read.
func (directory *Directory) commitOwnership(ctx context.Context, snapshot *int64, apply func(pgx.Tx) error) error {
	return pgx.BeginFunc(ctx, directory.pool, func(tx pgx.Tx) error {
		var generation int64
		if err := tx.QueryRow(ctx, `SELECT directory_generation FROM mcms_ingress_settings WHERE id=1 FOR UPDATE`).Scan(&generation); err != nil {
			return err
		}
		if snapshot != nil {
			if generation != *snapshot {
				return ErrChanged
			}
			if _, err := tx.Exec(ctx, `LOCK TABLE mcms_managed_mailbox IN SHARE ROW EXCLUSIVE MODE`); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(ctx, `UPDATE mcms_ingress_settings SET directory_generation=directory_generation+1 WHERE id=1`); err != nil {
			return err
		}
		return apply(tx)
	})
}

func (directory *Directory) Reconcile(ctx context.Context) error {
	directory.write.Lock()
	defer directory.write.Unlock()
	var startedAt time.Time
	var generation int64
	if err := directory.pool.QueryRow(ctx, `SELECT clock_timestamp(), directory_generation FROM mcms_ingress_settings WHERE id=1`).Scan(&startedAt, &generation); err != nil {
		return err
	}
	domains, err := directory.core.List(ctx)
	if err != nil {
		return err
	}
	domainNames := make(map[string]string, len(domains))
	ids := make([]string, 0, len(domains))
	accounts := make(map[string][]domaincore.AccountInfo, len(domains))
	present := map[string]string{}
	seenDomains := map[string]bool{}
	seenAddresses := map[string]bool{}
	seenAccounts := map[string]bool{}
	for index, summary := range domains {
		name, err := Normalize(summary.Name)
		if err != nil || strings.TrimSpace(summary.ID) == "" || seenDomains[name] {
			return domaincore.ErrIncompleteSnapshot
		}
		seenDomains[name] = true
		item, err := directory.core.Get(ctx, summary.ID)
		if err != nil {
			return err
		}
		if current, err := Normalize(item.Name); err != nil || current != name {
			return domaincore.ErrIncompleteSnapshot
		}
		domains[index] = item
		domainNames[item.ID] = item.Name
		ids = append(ids, item.ID)
		accounts[item.ID], err = directory.core.ListAccounts(ctx, item.ID)
		if err != nil {
			return err
		}
		for _, acct := range accounts[item.ID] {
			address := acct.EmailAddress // ListAccounts normalizes case and whitespace.
			if seenAddresses[address] || seenAccounts[acct.ID] {
				return domaincore.ErrIncompleteSnapshot
			}
			seenAddresses[address] = true
			seenAccounts[acct.ID] = true
			if !directory.excluded[address] {
				present[address] = acct.ID
			}
		}
	}
	err = directory.commitOwnership(ctx, &generation, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT address FROM mcms_managed_mailbox WHERE account_id IS DISTINCT FROM ($1::jsonb ->> address)
 UNION ALL SELECT addr FROM jsonb_object_keys($1::jsonb) AS addr
 WHERE NOT EXISTS (SELECT FROM mcms_managed_mailbox m WHERE m.address=addr)`, present)
		if err != nil {
			return err
		}
		obsolete, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `DELETE FROM mcms_managed_domain WHERE updated_at < $2 AND NOT (id=ANY($1::text[]))`, ids, startedAt); err != nil {
			return err
		}
		for _, item := range domains {
			if err := directory.persist(ctx, tx, item, &startedAt); err != nil {
				return err
			}
			addresses := make([]string, 0, len(accounts[item.ID]))
			for _, acct := range accounts[item.ID] {
				address := strings.ToLower(acct.EmailAddress)
				if directory.excluded[address] {
					continue
				}
				addresses = append(addresses, address)
				resolvedAliases := make([]MailboxAlias, 0, len(acct.Aliases))
				for _, al := range acct.Aliases {
					dName := domainNames[al.DomainID]
					if dName == "" {
						dName = item.Name
					}
					resolvedAliases = append(resolvedAliases, MailboxAlias{
						Address:     al.Name + "@" + dName,
						LocalPart:   al.Name,
						DomainID:    al.DomainID,
						DomainName:  dName,
						Enabled:     al.Enable,
						Description: al.Description,
					})
				}
				aliasesJSON, marshalErr := json.Marshal(resolvedAliases)
				if marshalErr != nil {
					return marshalErr
				}
				if _, err := tx.Exec(ctx, `INSERT INTO mcms_managed_mailbox(address,domain_id,account_id,used_bytes,quota_bytes,description,aliases) VALUES($1,$2,$3,$4,$5,$6,$7::jsonb)
					ON CONFLICT(address) DO UPDATE SET cred_reset_pending=mcms_managed_mailbox.cred_reset_pending AND mcms_managed_mailbox.account_id=excluded.account_id,
					mailbox_uid=CASE WHEN mcms_managed_mailbox.account_id <> excluded.account_id THEN excluded.mailbox_uid ELSE mcms_managed_mailbox.mailbox_uid END,domain_id=excluded.domain_id,account_id=excluded.account_id,used_bytes=excluded.used_bytes,quota_bytes=excluded.quota_bytes,description=excluded.description,aliases=excluded.aliases`,
					address, item.ID, acct.ID, acct.UsedDiskQuota, acct.QuotaBytes, acct.Description, aliasesJSON); err != nil {
					return err
				}
			}
			if _, err := tx.Exec(ctx, `DELETE FROM mcms_managed_mailbox WHERE domain_id=$1 AND NOT(address=ANY($2::text[]))`, item.ID, addresses); err != nil {
				return err
			}
		}
		return ClearMailboxIndex(ctx, tx, obsolete)
	})
	if err != nil {
		return err
	}
	return directory.notify(ctx)
}

func (directory *Directory) Mailboxes(ctx context.Context, id string) ([]string, error) {
	if id != "" {
		if _, err := directory.Entry(ctx, id); err != nil {
			return nil, err
		}
	}
	rows, err := directory.pool.Query(ctx, `SELECT address FROM mcms_managed_mailbox WHERE domain_id=$1 OR $1='' ORDER BY address`, id)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

func (directory *Directory) notify(ctx context.Context) error {
	addresses, err := directory.ListMailboxRecords(ctx)
	if err == nil && directory.changed != nil {
		directory.changed(addresses)
	}
	return err
}

// Called under write. Coalesce failed publications and reload the latest
// committed directory under the same lock so a retry cannot revive a deletion.
func (directory *Directory) notifyCreated(ctx context.Context, address string) {
	notifyCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	if err := directory.notify(notifyCtx); err == nil {
		return
	} else {
		slog.Warn("directory notification failed, retrying", "mailbox", address, "error", err)
	}
	directory.scheduleNotify()
}

func (directory *Directory) MXHost() string {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if settings, err := directory.IngressSettings(ctx); err == nil {
		return settings.EffectiveMXHost
	}
	directory.cacheMu.Lock()
	defer directory.cacheMu.Unlock()
	return directory.effective.EffectiveMXHost
}

const entrySelect = `SELECT d.id, d.name, d.enabled, d.allocation_enabled, d.catch_all, d.dkim_count, COALESCE(m.cnt, 0)::int, d.checked_at, d.health, d.default_quota_bytes, coalesce(d.default_quota_bytes,s.default_quota_bytes,0)
	FROM mcms_managed_domain d LEFT JOIN mcms_ingress_settings s ON s.id=1
	LEFT JOIN (SELECT domain_id, COUNT(*) AS cnt FROM mcms_managed_mailbox GROUP BY domain_id) m ON m.domain_id = d.id`

func (directory *Directory) List(ctx context.Context) ([]Entry, error) {
	return listEntries(ctx, directory.pool)
}

func (d *Directory) OverviewSnapshot(ctx context.Context) ([]Entry, IngressSettings, error) {
	var entries []Entry
	var settings IngressSettings
	err := pgx.BeginTxFunc(ctx, d.pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		var err error
		entries, err = listEntries(ctx, tx)
		if err != nil {
			return err
		}
		settings, err = d.readIngress(ctx, tx, "")
		return err
	})
	return entries, settings, err
}

func listEntries(ctx context.Context, q interface {
	Query(context.Context, string, ...any) (pgx.Rows, error)
}) ([]Entry, error) {
	rows, err := q.Query(ctx, entrySelect+` ORDER BY d.name`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[Entry])
}

func (directory *Directory) Entry(ctx context.Context, id string) (Entry, error) {
	return directory.queryEntry(ctx, entrySelect+` WHERE d.id=$1`, id)
}

func (directory *Directory) queryEntry(ctx context.Context, query, value string) (Entry, error) {
	rows, err := directory.pool.Query(ctx, query, value)
	if err != nil {
		return Entry{}, err
	}
	item, err := pgx.CollectExactlyOneRow(rows, pgx.RowToStructByPos[Entry])
	if errors.Is(err, pgx.ErrNoRows) {
		return item, domaincore.ErrNotFound
	}
	return item, err
}

func (directory *Directory) save(ctx context.Context, item domaincore.Domain) (Entry, error) {
	err := directory.commitOwnership(ctx, nil, func(tx pgx.Tx) error { return directory.persist(ctx, tx, item, nil) })
	if err != nil {
		return Entry{}, err
	}
	return directory.Entry(ctx, item.ID)
}

func (directory *Directory) Create(ctx context.Context, input string) (Entry, error) {
	name, err := Normalize(input)
	if err != nil {
		return Entry{}, err
	}
	directory.write.Lock()
	defer directory.write.Unlock()
	item, err := directory.core.Create(ctx, name)
	if err != nil {
		return Entry{}, err
	}
	saved, err := directory.save(ctx, item)
	if err != nil {
		return Entry{}, errors.Join(ErrPartialMutation, err)
	}
	return saved, nil
}

func (directory *Directory) Rotate(ctx context.Context, id string) (Entry, error) {
	directory.write.Lock()
	defer directory.write.Unlock()
	item, err := directory.core.RotateDKIM(ctx, id)
	if err != nil {
		return Entry{}, err
	}
	return directory.save(ctx, item)
}

func (directory *Directory) Update(ctx context.Context, id string, enabled *bool, catchAll *string) (Entry, error) {
	directory.write.Lock()
	defer directory.write.Unlock()
	_, err := directory.Entry(ctx, id)
	if err != nil {
		return Entry{}, err
	}
	if enabled != nil {
		err = directory.core.SetEnabled(ctx, id, *enabled)
	} else if catchAll != nil {
		target := strings.ToLower(strings.TrimSpace(*catchAll))
		if target != "" {
			var exists bool
			if err := directory.pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM mcms_managed_mailbox m JOIN mcms_managed_domain d ON d.id=m.domain_id WHERE m.address=$1 AND d.enabled)`, target).Scan(&exists); err != nil {
				return Entry{}, err
			}
			if !exists {
				return Entry{}, ErrTarget
			}
		}
		err = directory.core.SetCatchAll(ctx, id, target)
	}
	if err != nil {
		return Entry{}, err
	}
	item, err := directory.core.Get(ctx, id)
	if err != nil {
		return Entry{}, err
	}
	return directory.save(ctx, item)
}

func (directory *Directory) UpdateAllocationEnabled(ctx context.Context, id string, enabled bool, allow func(string) bool) (Entry, error) {
	directory.write.Lock()
	defer directory.write.Unlock()
	item, err := directory.Entry(ctx, id)
	if err != nil {
		return Entry{}, err
	}
	if allow != nil && !allow(item.Name) {
		return Entry{}, ErrForbiddenDomain
	}
	unlock, err := directory.lockDomains(ctx, item.Name)
	if err != nil {
		return Entry{}, err
	}
	defer unlock()
	tag, err := directory.pool.Exec(ctx, `UPDATE mcms_managed_domain SET allocation_enabled=$3 WHERE id=$1 AND name=$2 AND NOT delete_pending`, id, item.Name, enabled)
	if err != nil {
		return Entry{}, err
	}
	if tag.RowsAffected() != 1 {
		return Entry{}, ErrChanged
	}
	item.AllocationEnabled = enabled
	return item, nil
}

func (item Entry) checkMailboxAllocation(allow func(string) bool) error {
	if allow != nil && !allow(item.Name) {
		return ErrForbiddenDomain
	}
	if !item.Enabled {
		return ErrDisabled
	}
	if !item.AllocationEnabled {
		return ErrAllocationDisabled
	}
	return nil
}

func (directory *Directory) CreateMailbox(ctx context.Context, id, local, password string) (string, error) {
	address, _, err := directory.CreateMailboxScoped(ctx, id, local, password, nil, nil, nil)
	return address, err
}

func (directory *Directory) CreateMailboxScoped(ctx context.Context, id, local, password string, inputs []AliasInput, allow func(string) bool, beforeCommit func(context.Context, pgx.Tx, string, []MailboxAlias) error) (string, []MailboxAlias, error) {
	rec, err := directory.CreateMailboxWithOptions(ctx, id, local, password, CreateMailboxOptions{}, inputs, allow, beforeCommit)
	return rec.Address, rec.Aliases, err
}

type CreateMailboxOptions struct {
	QuotaBytes  *int64
	Description string
	// Batch bounds lock waits and coalesces full directory reloads.
	Batch bool
}

func (directory *Directory) lockBatchItem(ctx context.Context) error {
	if directory.write.TryLock() {
		return nil
	}
	tick := time.NewTicker(20 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-tick.C:
			if directory.write.TryLock() {
				return nil
			}
		}
	}
}

func (directory *Directory) CreateMailboxWithOptions(ctx context.Context, id, local, password string, opts CreateMailboxOptions, inputs []AliasInput, allow func(string) bool, beforeCommit func(context.Context, pgx.Tx, string, []MailboxAlias) error) (MailboxRecord, error) {
	local = strings.ToLower(strings.TrimSpace(local))
	if !ValidLocalPart(local) {
		return MailboxRecord{}, ErrMailbox
	}
	if !ValidMailboxPassword(password) {
		return MailboxRecord{}, ErrPassword
	}
	if opts.Batch {
		if err := directory.lockBatchItem(ctx); err != nil {
			return MailboxRecord{}, errors.Join(ErrCreateNotApplied, err)
		}
	} else {
		directory.write.Lock()
	}
	defer directory.write.Unlock()
	// Allocation only needs the domain flags and effective quota. Entry also
	// counts existing accounts, which would scan the growing directory once
	// per mailbox during large imports. Recheck the flags under the lock below.
	var item Entry
	err := directory.pool.QueryRow(ctx, `SELECT d.name,d.enabled,d.allocation_enabled,
		coalesce(d.default_quota_bytes,s.default_quota_bytes,0)
		FROM mcms_managed_domain d LEFT JOIN mcms_ingress_settings s ON s.id=1 WHERE d.id=$1`, id).
		Scan(&item.Name, &item.Enabled, &item.AllocationEnabled, &item.EffectiveDefaultQuotaBytes)
	if errors.Is(err, pgx.ErrNoRows) {
		return MailboxRecord{}, errors.Join(ErrCreateNotApplied, domaincore.ErrNotFound)
	}
	if err != nil {
		return MailboxRecord{}, errors.Join(ErrCreateNotApplied, err)
	}
	if err := item.checkMailboxAllocation(allow); err != nil {
		return MailboxRecord{}, err
	}
	address := local + "@" + item.Name
	if directory.excluded[address] {
		return MailboxRecord{}, domaincore.ErrConflict
	}
	aliases := []MailboxAlias{}
	if !opts.Batch || len(inputs) != 0 {
		aliases, err = directory.validateAliases(ctx, address, id, inputs, nil, allow)
		if err != nil {
			return MailboxRecord{}, errors.Join(ErrCreateNotApplied, err)
		}
	}
	unlock, err := directory.lockMailboxDomains(ctx, address, id, aliases, nil)
	if err != nil {
		return MailboxRecord{}, errors.Join(ErrCreateNotApplied, err)
	}
	defer unlock()
	err = directory.pool.QueryRow(ctx, `SELECT enabled,allocation_enabled FROM mcms_managed_domain WHERE id=$1 AND name=$2 AND NOT delete_pending`, id, item.Name).Scan(&item.Enabled, &item.AllocationEnabled)
	if errors.Is(err, pgx.ErrNoRows) {
		return MailboxRecord{}, errors.Join(ErrCreateNotApplied, ErrChanged)
	}
	if err != nil {
		return MailboxRecord{}, errors.Join(ErrCreateNotApplied, err)
	}
	if err := item.checkMailboxAllocation(allow); err != nil {
		return MailboxRecord{}, err
	}
	encoded, err := json.Marshal(aliases)
	if err != nil {
		return MailboxRecord{}, errors.Join(ErrCreateNotApplied, err)
	}
	quota := item.EffectiveDefaultQuotaBytes
	if opts.QuotaBytes != nil {
		if invalidQuota(opts.QuotaBytes) {
			return MailboxRecord{}, ErrInvalidQuota
		}
		quota = *opts.QuotaBytes
	}
	desc := []rune(strings.TrimSpace(opts.Description))
	desc = desc[:min(len(desc), 120)]
	rec := MailboxRecord{Address: address, DomainID: id, Aliases: aliases, QuotaBytes: quota, Description: string(desc)}
	accountID, err := directory.core.CreateMailbox(ctx, id, local, password)
	if err != nil {
		return MailboxRecord{}, err
	}
	rec.AccountID = accountID
	if quota > 0 || rec.Description != "" {
		var q *int64
		var d *string
		if quota > 0 {
			q = &quota
		}
		if rec.Description != "" {
			d = &rec.Description
		}
		err = directory.core.UpdateMailboxSettings(ctx, accountID, q, d)
	}
	if err == nil && len(aliases) > 0 {
		err = directory.setAliases(ctx, accountID, aliases)
	}
	if err != nil {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		if rollback := directory.core.DeleteMailbox(cleanup, accountID); rollback != nil {
			return MailboxRecord{}, fmt.Errorf("%w: %v", ErrAliasRollback, rollback)
		}
		return MailboxRecord{}, fmt.Errorf("%w: configure mailbox: %w", ErrCreateNotApplied, err)
	}
	saveCtx, cancelSave := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancelSave()
	var xid string
	var readyToCommit bool
	err = directory.commitOwnership(saveCtx, nil, func(tx pgx.Tx) error {
		err := tx.QueryRow(saveCtx, `INSERT INTO mcms_managed_mailbox(address,domain_id,account_id,used_bytes,aliases,quota_bytes,description) VALUES($1,$2,$3,0,$4::jsonb,$5,$6)
			ON CONFLICT(address) DO UPDATE SET mailbox_uid=excluded.mailbox_uid,cred_reset_pending=false,domain_id=excluded.domain_id,account_id=excluded.account_id,aliases=excluded.aliases,description=excluded.description,used_bytes=0,quota_bytes=excluded.quota_bytes RETURNING pg_current_xact_id()::text, mailbox_uid, cred_version, cred_reset_pending`, address, id, accountID, encoded, quota, rec.Description).Scan(&xid, &rec.MailboxUID, &rec.CredVersion, &rec.CredResetPending)
		if err == nil {
			err = ClearMailboxIndex(saveCtx, tx, []string{address})
		}
		if err == nil && beforeCommit != nil {
			err = beforeCommit(saveCtx, tx, address, aliases)
		}
		readyToCommit = err == nil
		return err
	})
	notify := func() {
		if opts.Batch {
			directory.scheduleNotify()
		} else {
			directory.notifyCreated(ctx, address)
		}
	}
	if err != nil {
		cleanup, cancelCleanup := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancelCleanup()
		// A lost COMMIT acknowledgement is not evidence of rollback. Check
		// this transaction's outcome before compensating in Stalwart.
		if readyToCommit {
			var state string
			checkErr := directory.pool.QueryRow(cleanup, `SELECT pg_xact_status($1::xid8)`, xid).Scan(&state)
			if checkErr != nil || state == "in progress" {
				directory.scheduleNotify()
				return MailboxRecord{}, errors.Join(ErrPartialMutation, err, checkErr)
			}
			if state == "committed" {
				notify()
				return rec, nil
			}
		}
		if rollback := directory.core.DeleteMailbox(cleanup, accountID); rollback != nil {
			return MailboxRecord{}, fmt.Errorf("%w: %v", ErrAliasRollback, rollback)
		}
		return MailboxRecord{}, errors.Join(ErrCreateNotApplied, err)
	}
	notify()
	return rec, nil
}

func (directory *Directory) FindDomainByName(ctx context.Context, name string) (Entry, error) {
	normalized, err := Normalize(name)
	if err != nil {
		return Entry{}, err
	}
	return directory.queryEntry(ctx, entrySelect+` WHERE d.name=$1`, normalized)
}

func (directory *Directory) MailboxStorage(ctx context.Context) (count, used, quota int64, err error) {
	err = directory.pool.QueryRow(ctx, `SELECT count(*),coalesce(sum(used_bytes),0),coalesce(sum(quota_bytes),0)
 FROM mcms_managed_mailbox WHERE account_id<>''`).Scan(&count, &used, &quota)
	return
}

func (directory *Directory) ListMailboxRecords(ctx context.Context) (map[string]MailboxRecord, error) {
	rows, err := directory.pool.Query(ctx, `SELECT address, cred_version, cred_reset_pending, mailbox_uid, domain_id, account_id, used_bytes, quota_bytes, description, aliases FROM mcms_managed_mailbox`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	records := make(map[string]MailboxRecord)
	for rows.Next() {
		var rec MailboxRecord
		var rawAliases []byte
		if err := rows.Scan(&rec.Address, &rec.CredVersion, &rec.CredResetPending, &rec.MailboxUID, &rec.DomainID, &rec.AccountID, &rec.UsedBytes, &rec.QuotaBytes, &rec.Description, &rawAliases); err != nil {
			return nil, err
		}
		rec.Aliases = []MailboxAlias{}
		if len(rawAliases) > 0 {
			_ = json.Unmarshal(rawAliases, &rec.Aliases)
		}
		records[rec.Address] = rec
	}
	return records, rows.Err()
}

func (directory *Directory) UpdateMailboxSettings(ctx context.Context, address string, quotaBytes *int64, description *string) (MailboxRecord, error) {
	address = strings.ToLower(strings.TrimSpace(address))
	if invalidQuota(quotaBytes) {
		return MailboxRecord{}, ErrInvalidQuota
	}
	var cleanDesc *string
	if description != nil {
		d := strings.TrimSpace(*description)
		if utf8.RuneCountInString(d) > 120 {
			d = string([]rune(d)[:120])
		}
		cleanDesc = &d
	}
	directory.write.Lock()
	defer directory.write.Unlock()
	_, accountID, err := directory.resolveManagedAccount(ctx, address, nil)
	if err != nil {
		return MailboxRecord{}, err
	}
	if err := directory.core.UpdateMailboxSettings(ctx, accountID, quotaBytes, cleanDesc); err != nil {
		return MailboxRecord{}, err
	}
	err = directory.commitOwnership(ctx, nil, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `UPDATE mcms_managed_mailbox SET quota_bytes=coalesce($2,quota_bytes), description=coalesce($3,description) WHERE address=$1 AND account_id=$4`, address, quotaBytes, cleanDesc, accountID)
		if err == nil && tag.RowsAffected() != 1 {
			return ErrChanged
		}
		return err
	})
	if err != nil {
		return MailboxRecord{}, errors.Join(ErrPartialMutation, err)
	}
	records, err := directory.ListMailboxRecords(ctx)
	if err != nil {
		return MailboxRecord{}, errors.Join(ErrPartialMutation, err)
	}
	rec, ok := records[address]
	if !ok {
		return MailboxRecord{}, errors.Join(ErrPartialMutation, domaincore.ErrNotFound)
	}
	return rec, nil
}

func (directory *Directory) bindLegacyAccount(ctx context.Context, address, accountID string, usedBytes *int64) error {
	return directory.commitOwnership(ctx, nil, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `UPDATE mcms_managed_mailbox SET account_id=$2, used_bytes=coalesce($3,used_bytes) WHERE address=$1 AND account_id=''`, address, accountID, usedBytes)
		if err == nil && tag.RowsAffected() != 1 {
			return ErrChanged
		}
		return err
	})
}

func (directory *Directory) resolveManagedAccount(ctx context.Context, address string, allow func(string) bool) (string, string, error) {
	domainID, accountID, _, err := directory.resolveManagedAccountWithState(ctx, address, allow)
	return domainID, accountID, err
}

func (directory *Directory) resolveManagedAccountWithState(ctx context.Context, address string, allow func(string) bool) (string, string, string, error) {
	address = strings.ToLower(strings.TrimSpace(address))
	if directory.excluded[address] {
		return "", "", "", domaincore.ErrNotFound
	}
	var domainID, accountID string
	var aliases []MailboxAlias
	err := directory.pool.QueryRow(ctx, `SELECT domain_id, account_id, aliases FROM mcms_managed_mailbox WHERE address=$1`, address).Scan(&domainID, &accountID, &aliases)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", "", "", domaincore.ErrNotFound
	}
	if err != nil {
		return "", "", "", err
	}
	if allow != nil {
		for _, alias := range aliases {
			_, dom, ok := strings.Cut(alias.Address, "@")
			if !ok || !allow(dom) || (alias.DomainName != "" && !allow(alias.DomainName)) {
				return "", "", "", ErrForbiddenDomain
			}
		}
	}
	if accountID != "" && allow == nil {
		return domainID, accountID, "", nil
	}
	accounts, state, err := directory.core.ListAccountsWithState(ctx, domainID)
	if err != nil {
		return "", "", "", err
	}
	if allow != nil && len(accounts) > 0 && state == "" {
		return "", "", "", domaincore.ErrIncompleteSnapshot
	}
	for _, acct := range accounts {
		matched := acct.ID != "" && (accountID == "" || accountID == acct.ID) && strings.EqualFold(acct.EmailAddress, address)
		if matched {
			if allow != nil {
				for _, alias := range acct.Aliases {
					d, err := directory.Entry(ctx, alias.DomainID)
					if errors.Is(err, domaincore.ErrNotFound) {
						return "", "", "", ErrForbiddenDomain
					}
					if err != nil {
						return "", "", "", err
					}
					if !allow(d.Name) {
						return "", "", "", ErrForbiddenDomain
					}
				}
				return domainID, acct.ID, state, nil
			}
			if err := directory.bindLegacyAccount(ctx, address, acct.ID, &acct.UsedDiskQuota); err != nil {
				return "", "", "", err
			}
			return domainID, acct.ID, state, nil
		}
	}
	return "", "", "", domaincore.ErrNotFound
}

func (directory *Directory) ResetMailboxPassword(ctx context.Context, address, password string) error {
	return directory.ResetMailboxPasswordScoped(ctx, address, password, nil)
}
func (directory *Directory) ResetMailboxPasswordScoped(ctx context.Context, address, password string, allow func(string) bool) error {
	address = strings.ToLower(strings.TrimSpace(address))
	_, dom, ok := strings.Cut(address, "@")
	if allow != nil && (!ok || !allow(dom)) {
		return ErrForbiddenDomain
	}
	if !ValidMailboxPassword(password) {
		return ErrPassword
	}
	directory.write.Lock()
	defer directory.write.Unlock()
	_, accountID, state, err := directory.resolveManagedAccountWithState(ctx, address, allow)
	if err != nil {
		return err
	}
	// Commit the fence before contacting Stalwart. A rejected retry cannot
	// resolve an earlier ambiguous outcome; only a successful reset can.
	var uid string
	var version int64
	var wasPending bool
	err = directory.pool.QueryRow(ctx, `WITH prior AS (
		SELECT address, cred_reset_pending FROM mcms_managed_mailbox WHERE address=$1 AND (account_id=$2 OR account_id='') FOR UPDATE
	) UPDATE mcms_managed_mailbox m SET cred_version=m.cred_version+1, cred_reset_pending=true
	FROM prior WHERE m.address=prior.address RETURNING m.mailbox_uid, m.cred_version, prior.cred_reset_pending`, address, accountID).Scan(&uid, &version, &wasPending)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrChanged
	}
	if err != nil {
		return err
	}
	if allow == nil {
		err = directory.core.ResetMailboxPassword(ctx, accountID, password)
	} else {
		err = directory.core.ResetMailboxPasswordIfInState(ctx, accountID, state, password)
	}
	rejected := errors.Is(err, domaincore.ErrNotFound) || errors.Is(err, domaincore.ErrConflict) || errors.Is(err, domaincore.ErrInvalidRequest)
	if err != nil && (wasPending || !rejected) {
		return err
	}
	saveCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	tag, saveErr := directory.pool.Exec(saveCtx, `UPDATE mcms_managed_mailbox SET cred_version=cred_version+CASE WHEN $4 THEN 1 ELSE 0 END, cred_reset_pending=false
		WHERE address=$1 AND mailbox_uid=$2 AND cred_version=$3 AND cred_reset_pending`, address, uid, version, err == nil)
	if saveErr == nil && tag.RowsAffected() != 1 {
		saveErr = ErrChanged
	}
	if saveErr != nil {
		return errors.Join(ErrPartialMutation, err, saveErr)
	}
	return err
}

func (directory *Directory) UpdateMailboxAliases(ctx context.Context, address string, inputs []AliasInput) ([]MailboxAlias, error) {
	return directory.UpdateMailboxAliasesScoped(ctx, address, inputs, nil)
}
func (directory *Directory) UpdateMailboxAliasesScoped(ctx context.Context, address string, inputs []AliasInput, allow func(string) bool) ([]MailboxAlias, error) {
	address = strings.ToLower(strings.TrimSpace(address))
	if allow != nil {
		_, primaryDom, ok := strings.Cut(address, "@")
		if !ok || !allow(primaryDom) {
			return nil, ErrForbiddenDomain
		}
	}
	directory.write.Lock()
	defer directory.write.Unlock()
	if directory.excluded[address] {
		return nil, domaincore.ErrNotFound
	}
	// Phase 1: load current row and resolve account_id before validating proposed aliases.
	var domainID, accountID string
	var existingRaw []byte
	err := directory.pool.QueryRow(ctx, `SELECT domain_id, account_id, aliases FROM mcms_managed_mailbox WHERE address = $1`, address).Scan(&domainID, &accountID, &existingRaw)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, domaincore.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	var existing []MailboxAlias
	if len(existingRaw) > 0 {
		if err := json.Unmarshal(existingRaw, &existing); err != nil {
			return nil, err
		}
	}
	var upstreamState string
	if accountID == "" || allow != nil {
		originalID := accountID
		accountID = ""
		accounts, state, err := directory.core.ListAccountsWithState(ctx, domainID)
		if err != nil {
			return nil, err
		}
		if allow != nil && len(accounts) > 0 && state == "" {
			return nil, domaincore.ErrIncompleteSnapshot
		}
		upstreamState = state
		var liveAliases []domaincore.AliasInfo
		for _, a := range accounts {
			if strings.EqualFold(a.EmailAddress, address) && (originalID == "" || originalID == a.ID) {
				accountID = a.ID
				liveAliases = a.Aliases
				break
			}
		}
		if accountID == "" {
			return nil, domaincore.ErrNotFound
		}
		// Merge any unreconciled live Stalwart aliases before scope validation so out-of-scope
		// live aliases cannot be wiped on first touch.
		storedCount := len(existing)
		if len(liveAliases) > 0 {
			rows, qErr := directory.pool.Query(ctx, entrySelect)
			if qErr != nil {
				return nil, qErr
			}
			allDomains, qErr := pgx.CollectRows(rows, pgx.RowToStructByPos[Entry])
			if qErr != nil {
				return nil, qErr
			}
			byID := make(map[string]Entry, len(allDomains))
			for _, d := range allDomains {
				byID[d.ID] = d
			}
			for _, la := range liveAliases {
				dom := byID[la.DomainID]
				domName := dom.Name
				full := strings.ToLower(strings.TrimSpace(la.Name))
				if domName != "" {
					full = full + "@" + domName
				}
				existing = append(existing, MailboxAlias{
					Address:     full,
					LocalPart:   strings.ToLower(strings.TrimSpace(la.Name)),
					DomainID:    la.DomainID,
					DomainName:  domName,
					Enabled:     la.Enable,
					Description: la.Description,
				})
			}
		}
		// Stored authority cannot recreate an external alias removed upstream.
		if allow != nil {
			for _, a := range existing[:storedCount] {
				if !allow(a.DomainName) && !slices.Contains(existing[storedCount:], a) {
					return nil, ErrForbiddenDomain
				}
			}
		}
		if originalID == "" {
			if err := directory.bindLegacyAccount(ctx, address, accountID, nil); err != nil {
				return nil, err
			}
		}
	}
	saved, err := directory.validateAliases(ctx, address, domainID, inputs, existing, allow)
	if err != nil {
		return nil, err
	}
	unlock, err := directory.lockMailboxDomains(ctx, address, domainID, saved, existing)
	if err != nil {
		return nil, err
	}
	defer unlock()
	var unchanged bool
	if err := directory.pool.QueryRow(ctx, `SELECT EXISTS(SELECT FROM mcms_managed_mailbox WHERE address=$1 AND account_id=$2 AND aliases=$3::jsonb)`, address, accountID, existingRaw).Scan(&unchanged); err != nil {
		return nil, err
	}
	if !unchanged {
		return nil, ErrChanged
	}
	// Phase 2: apply alias list to Stalwart outside any DB transaction, guarded by
	// observed Stalwart state for scoped edits so concurrent upstream alias additions fail safely.
	if allow == nil {
		err = directory.setAliases(ctx, accountID, saved)
	} else {
		err = directory.core.SetMailboxAliasesIfInState(ctx, accountID, upstreamState, coreAliases(saved))
	}
	if err != nil {
		return nil, err
	}
	// Phase 3: persist with CAS on both account_id and prior aliases so concurrent edits cannot be silently clobbered.
	saveCtx, cancelSave := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancelSave()
	if len(existingRaw) == 0 {
		existingRaw = []byte("[]")
	}
	err = directory.commitOwnership(saveCtx, nil, func(tx pgx.Tx) error {
		tag, err := tx.Exec(saveCtx, `UPDATE mcms_managed_mailbox SET aliases = $2::jsonb WHERE address = $1 AND account_id = $3 AND aliases = $4::jsonb`, address, saved, accountID, existingRaw)
		if err == nil && tag.RowsAffected() != 1 {
			return ErrChanged
		}
		return err
	})
	if err != nil {
		return nil, errors.Join(ErrPartialMutation, err)
	}
	return saved, nil
}
func (directory *Directory) setAliases(ctx context.Context, accountID string, aliases []MailboxAlias) error {
	return directory.core.SetMailboxAliases(ctx, accountID, coreAliases(aliases))
}
func coreAliases(aliases []MailboxAlias) []domaincore.AliasInfo {
	core := make([]domaincore.AliasInfo, 0, len(aliases))
	for _, a := range aliases {
		core = append(core, domaincore.AliasInfo{Name: a.LocalPart, DomainID: a.DomainID, Enable: a.Enabled, Description: a.Description})
	}
	return core
}
func (directory *Directory) validateAliases(ctx context.Context, address, defaultDomainID string, inputs []AliasInput, existing []MailboxAlias, allow func(string) bool) ([]MailboxAlias, error) {
	return directory.validateAliasesWith(ctx, directory.pool, address, defaultDomainID, inputs, existing, allow)
}
func (directory *Directory) validateAliasesWith(ctx context.Context, db interface {
	Query(context.Context, string, ...any) (pgx.Rows, error)
	QueryRow(context.Context, string, ...any) pgx.Row
}, address, defaultDomainID string, inputs []AliasInput, existing []MailboxAlias, allow func(string) bool) ([]MailboxAlias, error) {
	if len(inputs) > 50 {
		return nil, ErrInvalidAlias
	}
	if len(inputs) == 0 && len(existing) == 0 && allow == nil {
		return []MailboxAlias{}, nil
	}
	rows, err := db.Query(ctx, entrySelect)
	if err != nil {
		return nil, err
	}
	allDomains, err := pgx.CollectRows(rows, pgx.RowToStructByPos[Entry])
	if err != nil {
		return nil, err
	}
	byID := make(map[string]Entry, len(allDomains))
	byName := make(map[string]Entry, len(allDomains))
	for _, d := range allDomains {
		byID[d.ID] = d
		byName[d.Name] = d
	}
	seen := make(map[string]bool, len(inputs))
	addresses := make([]string, 0, len(inputs))
	resolved := make([]MailboxAlias, 0, len(inputs))
	for _, in := range inputs {
		local := strings.ToLower(strings.TrimSpace(in.LocalPart))
		names := []string{in.Domain, in.DomainName}
		if in.Address != "" {
			a, d, ok := strings.Cut(strings.ToLower(strings.TrimSpace(in.Address)), "@")
			if !ok || d == "" || local != "" && local != a {
				return nil, ErrInvalidAlias
			}
			local = a
			names = append(names, d)
		}
		if !ValidLocalPart(local) {
			return nil, ErrMailbox
		}
		targetDomain := byID[defaultDomainID]
		specified := false
		if in.DomainID != "" {
			targetDomain = byID[in.DomainID]
			if targetDomain.ID == "" {
				return nil, domaincore.ErrNotFound
			}
			specified = true
		}
		for _, name := range names {
			if name == "" {
				continue
			}
			d := byName[strings.ToLower(strings.TrimSpace(name))]
			if d.ID == "" {
				return nil, domaincore.ErrNotFound
			}
			if specified && d.ID != targetDomain.ID {
				return nil, ErrInvalidAlias
			}
			targetDomain = d
			specified = true
		}
		if targetDomain.ID == "" {
			return nil, domaincore.ErrNotFound
		}
		full := local + "@" + targetDomain.Name
		if full == address {
			return nil, ErrInvalidAlias
		}
		if directory.excluded[full] {
			return nil, domaincore.ErrConflict
		}
		if seen[full] {
			return nil, ErrInvalidAlias
		}
		seen[full] = true
		enabled := true
		if in.Enabled != nil {
			enabled = *in.Enabled
		}
		desc := strings.TrimSpace(in.Description)
		if utf8.RuneCountInString(desc) > 120 {
			desc = string([]rune(desc)[:120])
		}
		addresses = append(addresses, full)
		resolved = append(resolved, MailboxAlias{
			Address:     full,
			LocalPart:   local,
			DomainID:    targetDomain.ID,
			DomainName:  targetDomain.Name,
			Enabled:     enabled,
			Description: desc,
		})
	}
	if allow != nil {
		if !allow(byID[defaultDomainID].Name) {
			return nil, ErrForbiddenDomain
		}
		for _, a := range existing {
			d := byID[a.DomainID]
			if d.ID == "" || !allow(d.Name) || !allow(a.DomainName) {
				if !slices.Contains(resolved, a) {
					return nil, ErrForbiddenDomain
				}
			}
		}
		for _, a := range resolved {
			if !allow(a.DomainName) && !slices.Contains(existing, a) {
				return nil, ErrForbiddenDomain
			}
		}
	}
	var conflict bool
	if err := db.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM mcms_managed_mailbox m WHERE m.address=ANY($1::text[]) OR (m.address<>$2 AND EXISTS(SELECT FROM jsonb_array_elements(m.aliases) a WHERE a->>'address'=ANY($1::text[]))))`, addresses, address).Scan(&conflict); err != nil {
		return nil, err
	}
	if conflict {
		return nil, domaincore.ErrConflict
	}
	return resolved, nil
}

func (directory *Directory) DeleteMailbox(ctx context.Context, address string) error {
	return directory.DeleteMailboxScoped(ctx, address, nil)
}
func (directory *Directory) DeleteMailboxScoped(ctx context.Context, address string, allow func(string) bool) error {
	return directory.DeleteMailboxIfCurrent(ctx, address, "", allow)
}

// DeleteMailboxIfCurrent checks the selected incarnation under the same write
// lock as removal. Legacy clients that only know the address pass an empty UID.
func (directory *Directory) DeleteMailboxIfCurrent(ctx context.Context, address, expectedUID string, allow func(string) bool) error {
	address = strings.ToLower(strings.TrimSpace(address))
	directory.write.Lock()
	defer directory.write.Unlock()
	if allow != nil {
		_, dom, ok := strings.Cut(address, "@")
		if !ok || !allow(dom) {
			return ErrForbiddenDomain
		}
	}
	_, accountID, err := directory.resolveManagedAccount(ctx, address, allow)
	if err != nil {
		return err
	}
	if expectedUID != "" {
		var current bool
		if err := directory.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM mcms_managed_mailbox
			WHERE address=$1 AND account_id=$2 AND mailbox_uid=$3)`, address, accountID, expectedUID).Scan(&current); err != nil {
			return fmt.Errorf("verify mailbox before deletion: %w", err)
		}
		if !current {
			return ErrMailboxReplaced
		}
	}
	if err := directory.core.DeleteMailbox(ctx, accountID); err != nil {
		return err
	}
	err = directory.commitOwnership(ctx, nil, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `DELETE FROM mcms_managed_mailbox WHERE address=$1 AND (account_id=$2 OR account_id='')`, address, accountID)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return ErrChanged
		}
		return ClearMailboxIndex(ctx, tx, []string{address})
	})
	if err != nil {
		return errors.Join(ErrPartialMutation, err)
	}
	if err := directory.notify(ctx); err != nil {
		return errors.Join(ErrPartialMutation, err)
	}
	return nil
}

func ClearMailboxIndex(ctx context.Context, tx pgx.Tx, addresses []string) error {
	if len(addresses) == 0 {
		return nil
	}
	addresses = slices.Clone(addresses)
	slices.Sort(addresses)
	addresses = slices.Compact(addresses)
	// Establish a lockable cursor even if the predecessor's first sync is just starting.
	if _, err := tx.Exec(ctx, `INSERT INTO mcms_inbox_sync(mailbox_id) SELECT addr FROM unnest($1::text[]) addr ORDER BY addr ON CONFLICT DO NOTHING`, addresses); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `SELECT 1 FROM mcms_inbox_sync WHERE mailbox_id=ANY($1::text[]) ORDER BY mailbox_id FOR UPDATE`, addresses); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `DELETE FROM mcms_inbox_message WHERE mailbox_id=ANY($1::text[])`, addresses); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `DELETE FROM mcms_inbox_sync WHERE mailbox_id=ANY($1::text[])`, addresses)
	return err
}

func (directory *Directory) DNS(ctx context.Context, id string, check bool) (DNSView, error) {
	var view DNSView
	var name string
	var stored []Record
	err := directory.pool.QueryRow(ctx, `SELECT name,records,checks,checked_at FROM mcms_managed_domain WHERE id=$1`, id).Scan(&name, &stored, &view.Checks, &view.CheckedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return view, domaincore.ErrNotFound
	}
	if err != nil {
		return view, err
	}
	settings, err := directory.IngressSettings(ctx)
	if err != nil {
		return view, err
	}
	view.Records = settings.recommend(name, stored)
	if !slices.Equal(stored, view.Records) {
		view.Checks = []Check{}
		view.CheckedAt = nil
	}
	if !check {
		return view, err
	}
	view.Checks = CheckDNS(ctx, view.Records)
	health := "ok"
	for _, result := range view.Checks {
		if result.Status != "ok" {
			health = "attention"
			break
		}
	}
	err = directory.pool.QueryRow(ctx, `UPDATE mcms_managed_domain SET checks=$1,health=$2,checked_at=now(),records=$5::jsonb WHERE id=$3 AND records=$4::jsonb RETURNING checked_at`, view.Checks, health, id, stored, view.Records).Scan(&view.CheckedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return view, ErrChanged
	}
	return view, err
}

// DeleteDomain requires an empty domain, including accounts excluded from the local directory.
func (directory *Directory) DeleteDomain(ctx context.Context, id string) error {
	directory.write.Lock()
	defer directory.write.Unlock()
	item, err := directory.Entry(ctx, id)
	if err != nil {
		return err
	}
	unlock, err := directory.lockDomains(ctx, item.Name)
	if err != nil {
		return err
	}
	defer unlock()
	current, err := directory.Entry(ctx, id)
	if err != nil {
		return err
	}
	if current.Name != item.Name {
		return ErrChanged
	}
	if current.MailboxCount != 0 {
		return ErrDomainNotEmpty
	}

	// Persist invalidation and recovery work before the first destructive
	// request. An outage after upstream success cannot strand cached keys.
	var prepared bool
	err = directory.core.DeleteDomainGuarded(ctx, id, func() error {
		prepareErr := directory.commitOwnership(ctx, nil, func(tx pgx.Tx) error {
			tag, err := tx.Exec(ctx, `UPDATE mcms_managed_domain SET delete_pending=true,records='[]',dkim_count=0,checks='[]',checked_at=NULL,health='unchecked',updated_at=clock_timestamp()
			 WHERE id=$1 AND name=$2 AND NOT EXISTS(SELECT FROM mcms_managed_mailbox WHERE domain_id=$1)`, id, item.Name)
			if err == nil && tag.RowsAffected() != 1 {
				return ErrChanged
			}
			return err
		})
		if prepareErr != nil {
			// Even a lost acknowledgement of the marker must be recoverable.
			directory.scheduleDomainCleanup(item, false)
			return prepareErr
		}
		prepared = true
		return nil
	})
	if !prepared {
		if errors.Is(err, domaincore.ErrDomainInUse) {
			return ErrDomainNotEmpty
		}
		return err
	}
	cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	cleanupErr := directory.finishDomainCleanup(cleanup, item, err == nil)
	if cleanupErr != nil {
		directory.scheduleDomainCleanup(item, err == nil)
		slog.Warn("domain cleanup pending", "domain", id, "error", cleanupErr)
	}
	if err != nil || cleanupErr != nil {
		return errors.Join(ErrPartialMutation, err, cleanupErr)
	}
	return nil
}

func (d *Directory) DefaultQuotaBytes(ctx context.Context) (int64, error) {
	var q int64
	err := d.pool.QueryRow(ctx, `SELECT default_quota_bytes FROM mcms_ingress_settings WHERE id=1`).Scan(&q)
	return q, err
}
func (d *Directory) UpdateDefaultQuotaBytes(ctx context.Context, q int64) (int64, error) {
	if invalidQuota(&q) {
		return 0, ErrInvalidQuota
	}
	err := d.pool.QueryRow(ctx, `UPDATE mcms_ingress_settings SET default_quota_bytes=$1, updated_at=now() WHERE id=1 RETURNING default_quota_bytes`, q).Scan(&q)
	return q, err
}
func (d *Directory) UpdateDefaultQuota(ctx context.Context, id string, q *int64) (Entry, error) {
	if invalidQuota(q) {
		return Entry{}, ErrInvalidQuota
	}
	_, err := d.pool.Exec(ctx, `UPDATE mcms_managed_domain SET default_quota_bytes=$2 WHERE id=$1`, id, q)
	if err != nil {
		return Entry{}, err
	}
	return d.Entry(ctx, id)
}

// Admission never waits for another upstream request. Only admitted refreshes enter cooldown.
func (d *Directory) beginUsage(address string) bool {
	d.usageMu.Lock()
	defer d.usageMu.Unlock()
	return d.beginUsageLocked(address)
}

func (d *Directory) beginUsageLocked(address string) bool {
	if d.usageClosed {
		return false
	}
	if d.usageActive == nil {
		d.usageActive = make(map[string]bool)
		d.usageNext = map[string]time.Time{}
	}
	now := time.Now()
	cooldown := d.usageCooldown
	if cooldown <= 0 {
		cooldown = time.Minute
	}
	if !now.Before(d.usagePrune) {
		maps.DeleteFunc(d.usageNext, func(_ string, t time.Time) bool { return !now.Before(t) })
		d.usagePrune = now.Add(cooldown)
	}
	if d.usageActive[address] || len(d.usageActive) >= 2 || now.Before(d.usageNext[address]) {
		return false
	}
	d.usageActive[address] = true
	d.usageWorkers.Add(1)
	d.usageNext[address] = now.Add(cooldown)
	return true
}
func (d *Directory) RefreshMailboxUsage(ctx context.Context, address string) error {
	if !d.beginUsage(address) {
		return nil
	}
	return d.refreshAdmittedUsage(ctx, address)
}

// QueueMailboxUsage coalesces changes during cooldown or saturation. One timer
// services the bounded retry set, and only admitted requests start a worker.
func (d *Directory) QueueMailboxUsage(ctx context.Context, address string) {
	d.usageMu.Lock()
	defer d.usageMu.Unlock()
	if d.usageClosed || ctx.Err() != nil {
		return
	}
	if d.beginUsageLocked(address) {
		delete(d.usageDirty, address)
		go d.runUsage(ctx, address)
		return
	}
	if d.usageDirty == nil {
		d.usageDirty = make(map[string]struct{})
	}
	if len(d.usageDirty) < 4096 {
		d.usageDirty[address] = struct{}{}
	} else if _, exists := d.usageDirty[address]; !exists {
		d.usageDropped++
	}
	d.retryUsageLocked(ctx)
}
func (d *Directory) retryUsageLocked(ctx context.Context) {
	if len(d.usageDirty) == 0 || d.usageRetry != nil {
		return
	}
	d.usageRetry = time.AfterFunc(time.Second, func() {
		d.usageMu.Lock()
		defer d.usageMu.Unlock()
		d.usageRetry = nil
		if d.usageClosed || ctx.Err() != nil {
			clear(d.usageDirty)
			return
		}
		for address := range d.usageDirty {
			if len(d.usageActive) >= 2 {
				break
			}
			if d.beginUsageLocked(address) {
				delete(d.usageDirty, address)
				go d.runUsage(ctx, address)
			}
		}
		d.retryUsageLocked(ctx)
	})
}
func (d *Directory) runUsage(ctx context.Context, address string) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := d.refreshAdmittedUsage(ctx, address); err != nil && ctx.Err() == nil {
		slog.Warn("refresh mailbox usage", "mailbox", address, "error", err)
	}
}
func (d *Directory) refreshAdmittedUsage(ctx context.Context, address string) error {
	defer d.usageWorkers.Done()
	defer func() { d.usageMu.Lock(); delete(d.usageActive, address); d.usageMu.Unlock() }()
	var account, uid string
	err := d.pool.QueryRow(ctx, `SELECT account_id,mailbox_uid FROM mcms_managed_mailbox WHERE address=$1`, address).Scan(&account, &uid)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if account == "" {
		return nil
	}
	used, _, err := d.core.GetAccountUsage(ctx, account)
	if err != nil {
		return err
	}
	_, err = d.pool.Exec(ctx, `UPDATE mcms_managed_mailbox SET used_bytes=$2 WHERE address=$1 AND account_id=$3 AND mailbox_uid=$4`, address, used, account, uid)
	return err
}

type UsageSnapshot struct {
	Queued  int    `json:"queued"`
	Dropped uint64 `json:"dropped"`
	Active  int    `json:"active"`
}

func (d *Directory) UsageSnapshot() UsageSnapshot {
	d.usageMu.Lock()
	defer d.usageMu.Unlock()
	return UsageSnapshot{Queued: len(d.usageDirty), Dropped: d.usageDropped, Active: len(d.usageActive)}
}

func (d *Directory) Close(ctx context.Context) error {
	d.usageMu.Lock()
	d.usageClosed = true
	if d.stopRecovery != nil {
		d.stopRecovery()
	}
	if d.usageRetry != nil {
		d.usageRetry.Stop()
		d.usageRetry = nil
	}
	clear(d.usageDirty)
	d.usageMu.Unlock()
	done := make(chan struct{})
	go func() { d.usageWorkers.Wait(); close(done) }()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
