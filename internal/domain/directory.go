package domain

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"mcms/internal/domaincore"
)

//go:embed schema.sql
var directorySchema string

// Migrate initializes the directory tables used for outbound ownership checks too.
func Migrate(ctx context.Context, db interface {
	Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
}) error {
	_, err := db.Exec(ctx, directorySchema)
	return err
}

var ErrMailbox = errors.New("邮箱名前缀可使用字母、数字和 . _ + -，不能以点开头、结尾或包含连续的点")
var ErrPassword = errors.New("请设置 12 到 128 个字符的独立邮箱密码")
var ErrTarget = errors.New("请选择一个已经开通的收件邮箱")
var ErrDisabled = errors.New("请先启用此域名")
var ErrChanged = errors.New("域名配置已变化，请刷新后重试")
var localName = regexp.MustCompile(`^[a-z0-9][a-z0-9._+-]{0,63}$`)

type MailboxAlias struct {
	Address     string `json:"address"`
	LocalPart   string `json:"localPart"`
	DomainID    string `json:"domainId"`
	DomainName  string `json:"domainName"`
	Enabled     bool   `json:"enabled"`
	Description string `json:"description,omitempty"`
}

type AliasInput struct {
	LocalPart   string `json:"localPart"`
	DomainID    string `json:"domainId,omitempty"`
	Domain      string `json:"domain,omitempty"`
	Enabled     *bool  `json:"enabled,omitempty"`
	Description string `json:"description,omitempty"`
}

type MailboxRecord struct {
	MailboxUID  string         `json:"mailboxUid"`
	Address     string         `json:"address"`
	DomainID    string         `json:"domainId"`
	AccountID   string         `json:"accountId"`
	UsedBytes   int64          `json:"usedBytes"`
	QuotaBytes  int64          `json:"quotaBytes"`
	Description string         `json:"description"`
	Aliases     []MailboxAlias `json:"aliases"`
}

type Entry struct {
	ID           string     `json:"id"`
	Name         string     `json:"name"`
	Enabled      bool       `json:"enabled"`
	CatchAll     string     `json:"catchAll"`
	DKIMCount    int        `json:"dkimCount"`
	MailboxCount int        `json:"mailboxCount"`
	CheckedAt    *time.Time `json:"checkedAt,omitempty"`
	Health       string     `json:"health"`
}

type DNSView struct {
	Records   []Record   `json:"records"`
	Checks    []Check    `json:"checks"`
	CheckedAt *time.Time `json:"checkedAt,omitempty"`
}

type Directory struct {
	pool          *pgxpool.Pool
	core          *domaincore.Client
	mx, addresses string
	excluded      map[string]bool
	changed       func(map[string]MailboxRecord)
	write         sync.Mutex
}

func NewDirectory(ctx context.Context, pool *pgxpool.Pool, core *domaincore.Client, mx, addresses, serviceUser string, excluded []string, changed func(map[string]MailboxRecord)) (*Directory, error) {
	if err := Migrate(ctx, pool); err != nil {
		return nil, err
	}
	directory := &Directory{pool: pool, core: core, mx: mx, addresses: addresses, excluded: map[string]bool{strings.ToLower(serviceUser): true}, changed: changed}
	for _, mailbox := range excluded {
		directory.excluded[strings.ToLower(mailbox)] = true
	}
	return directory, directory.notify(ctx)
}

func (directory *Directory) persist(ctx context.Context, tx pgx.Tx, item domaincore.Domain) error {
	keys := make([]Record, 0, len(item.Records))
	for _, record := range item.Records {
		if strings.EqualFold(record.Type, "TXT") && strings.Contains(strings.ToLower(record.Name), "._domainkey") {
			keys = append(keys, Record{Type: "TXT", Name: record.Name, Value: record.Value})
		}
	}
	slices.SortFunc(keys, func(first, second Record) int { return strings.Compare(first.Name, second.Name) })
	records, err := json.Marshal(Recommend(item.Name, directory.mx, directory.addresses, keys))
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `INSERT INTO mcms_managed_domain AS old (id,name,enabled,catch_all,dkim_count,records) VALUES ($1,$2,$3,$4,$5,$6::jsonb)
	ON CONFLICT(id) DO UPDATE SET name=excluded.name,enabled=excluded.enabled,catch_all=excluded.catch_all,dkim_count=excluded.dkim_count,records=excluded.records,
	checks=CASE WHEN old.records=excluded.records THEN old.checks ELSE '[]'::jsonb END,
	health=CASE WHEN old.records=excluded.records THEN old.health ELSE 'unchecked' END,
	checked_at=CASE WHEN old.records=excluded.records THEN old.checked_at END`, item.ID, item.Name, item.Enabled, item.CatchAll, len(keys), records)
	return err
}

func (directory *Directory) Reconcile(ctx context.Context) error {
	directory.write.Lock()
	defer directory.write.Unlock()
	domains, err := directory.core.List(ctx)
	if err != nil {
		return err
	}
	domainNames := make(map[string]string, len(domains))
	ids := make([]string, 0, len(domains))
	accounts := make(map[string][]domaincore.AccountInfo, len(domains))
	present := map[string]string{}
	for index, summary := range domains {
		item, err := directory.core.Get(ctx, summary.ID)
		if err != nil {
			return err
		}
		domains[index] = item
		domainNames[item.ID] = item.Name
		ids = append(ids, item.ID)
		accounts[item.ID], err = directory.core.ListAccounts(ctx, item.ID)
		if err != nil {
			return err
		}
		for _, acct := range accounts[item.ID] {
			if address := strings.ToLower(acct.EmailAddress); !directory.excluded[address] {
				present[address] = acct.ID
			}
		}
	}
	err = pgx.BeginFunc(ctx, directory.pool, func(tx pgx.Tx) error {
		// Keep the comparison and the subsequent upserts atomic across directory instances.
		if _, err := tx.Exec(ctx, `LOCK TABLE mcms_managed_mailbox IN SHARE ROW EXCLUSIVE MODE`); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `SELECT address FROM mcms_managed_mailbox WHERE account_id IS DISTINCT FROM ($1::jsonb ->> address)`, present)
		if err != nil {
			return err
		}
		obsolete, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return err
		}
		if err := clearIndex(ctx, tx, obsolete); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `DELETE FROM mcms_managed_domain WHERE NOT (id=ANY($1::text[]))`, ids); err != nil {
			return err
		}
		for _, item := range domains {
			if err := directory.persist(ctx, tx, item); err != nil {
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
					ON CONFLICT(address) DO UPDATE SET mailbox_uid=CASE WHEN mcms_managed_mailbox.account_id <> excluded.account_id THEN excluded.mailbox_uid ELSE mcms_managed_mailbox.mailbox_uid END,domain_id=excluded.domain_id,account_id=excluded.account_id,used_bytes=excluded.used_bytes,quota_bytes=excluded.quota_bytes,description=excluded.description,aliases=excluded.aliases`,
					address, item.ID, acct.ID, acct.UsedDiskQuota, acct.QuotaBytes, acct.Description, aliasesJSON); err != nil {
					return err
				}
			}
			if _, err := tx.Exec(ctx, `DELETE FROM mcms_managed_mailbox WHERE domain_id=$1 AND NOT(address=ANY($2::text[]))`, item.ID, addresses); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	return directory.notify(ctx)
}

func (directory *Directory) Mailboxes(ctx context.Context, id string) ([]string, error) {
	if id != "" {
		if _, err := directory.entry(ctx, id); err != nil {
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

func (directory *Directory) MXHost() string {
	return directory.mx
}

const entrySelect = `SELECT d.id, d.name, d.enabled, d.catch_all, d.dkim_count, COALESCE(m.cnt, 0)::int, d.checked_at, d.health
	FROM mcms_managed_domain d
	LEFT JOIN (SELECT domain_id, COUNT(*) AS cnt FROM mcms_managed_mailbox GROUP BY domain_id) m ON m.domain_id = d.id`

func (directory *Directory) List(ctx context.Context) ([]Entry, error) {
	rows, err := directory.pool.Query(ctx, entrySelect+` ORDER BY d.name`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[Entry])
}

func (directory *Directory) entry(ctx context.Context, id string) (Entry, error) {
	var item Entry
	err := directory.pool.QueryRow(ctx, entrySelect+` WHERE d.id=$1`, id).Scan(&item.ID, &item.Name, &item.Enabled, &item.CatchAll, &item.DKIMCount, &item.MailboxCount, &item.CheckedAt, &item.Health)
	if errors.Is(err, pgx.ErrNoRows) {
		return item, domaincore.ErrNotFound
	}
	return item, err
}

func (directory *Directory) save(ctx context.Context, item domaincore.Domain) (Entry, error) {
	err := pgx.BeginFunc(ctx, directory.pool, func(tx pgx.Tx) error { return directory.persist(ctx, tx, item) })
	if err != nil {
		return Entry{}, err
	}
	return directory.entry(ctx, item.ID)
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
	return directory.save(ctx, item)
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
	_, err := directory.entry(ctx, id)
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

func (directory *Directory) CreateMailbox(ctx context.Context, id, local, password string) (string, error) {
	local = strings.ToLower(strings.TrimSpace(local))
	if !localName.MatchString(local) || strings.Contains(local, "..") || strings.HasSuffix(local, ".") {
		return "", ErrMailbox
	}
	length := utf8.RuneCountInString(password)
	if length < 12 || length > 128 || strings.ContainsAny(password, "\r\n\x00") {
		return "", ErrPassword
	}
	directory.write.Lock()
	defer directory.write.Unlock()
	item, err := directory.entry(ctx, id)
	if err != nil {
		return "", err
	}
	if !item.Enabled {
		return "", ErrDisabled
	}
	address := local + "@" + item.Name
	if directory.excluded[address] {
		return "", domaincore.ErrConflict
	}
	accountID, err := directory.core.CreateMailbox(ctx, id, local, password)
	if err != nil {
		return "", err
	}
	err = pgx.BeginFunc(ctx, directory.pool, func(tx pgx.Tx) error {
		if err := clearIndex(ctx, tx, []string{address}); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `INSERT INTO mcms_managed_mailbox(address,domain_id,account_id,used_bytes,aliases) VALUES($1,$2,$3,0,'[]'::jsonb)
			ON CONFLICT(address) DO UPDATE SET mailbox_uid=excluded.mailbox_uid,domain_id=excluded.domain_id,account_id=excluded.account_id,aliases='[]'::jsonb,description='',used_bytes=0,quota_bytes=0`, address, id, accountID)
		return err
	})
	if err != nil {
		return "", err
	}
	return address, directory.notify(ctx)
}

func (directory *Directory) FindDomainByName(ctx context.Context, name string) (Entry, error) {
	normalized, err := Normalize(name)
	if err != nil {
		return Entry{}, err
	}
	var item Entry
	err = directory.pool.QueryRow(ctx, entrySelect+` WHERE d.name=$1`, normalized).Scan(&item.ID, &item.Name, &item.Enabled, &item.CatchAll, &item.DKIMCount, &item.MailboxCount, &item.CheckedAt, &item.Health)
	if errors.Is(err, pgx.ErrNoRows) {
		return item, domaincore.ErrNotFound
	}
	return item, err
}

func (directory *Directory) ListMailboxRecords(ctx context.Context) (map[string]MailboxRecord, error) {
	rows, err := directory.pool.Query(ctx, `SELECT address, mailbox_uid, domain_id, account_id, used_bytes, quota_bytes, description, aliases FROM mcms_managed_mailbox`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	records := make(map[string]MailboxRecord)
	for rows.Next() {
		var rec MailboxRecord
		var rawAliases []byte
		if err := rows.Scan(&rec.Address, &rec.MailboxUID, &rec.DomainID, &rec.AccountID, &rec.UsedBytes, &rec.QuotaBytes, &rec.Description, &rawAliases); err != nil {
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
	if quotaBytes != nil && *quotaBytes < 0 {
		return MailboxRecord{}, errors.New("配额不能为负数")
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
	_, accountID, err := directory.resolveManagedAccount(ctx, address)
	if err != nil {
		return MailboxRecord{}, err
	}
	if err := directory.core.UpdateMailboxSettings(ctx, accountID, quotaBytes, cleanDesc); err != nil {
		return MailboxRecord{}, err
	}
	if quotaBytes != nil {
		if _, err := directory.pool.Exec(ctx, `UPDATE mcms_managed_mailbox SET quota_bytes=$2 WHERE address=$1`, address, *quotaBytes); err != nil {
			return MailboxRecord{}, err
		}
	}
	if cleanDesc != nil {
		if _, err := directory.pool.Exec(ctx, `UPDATE mcms_managed_mailbox SET description=$2 WHERE address=$1`, address, *cleanDesc); err != nil {
			return MailboxRecord{}, err
		}
	}
	records, err := directory.ListMailboxRecords(ctx)
	if err != nil {
		return MailboxRecord{}, err
	}
	rec, ok := records[address]
	if !ok {
		return MailboxRecord{}, domaincore.ErrNotFound
	}
	return rec, nil
}

func (directory *Directory) resolveManagedAccount(ctx context.Context, address string) (string, string, error) {
	address = strings.ToLower(strings.TrimSpace(address))
	if directory.excluded[address] {
		return "", "", domaincore.ErrNotFound
	}
	var domainID, accountID string
	err := directory.pool.QueryRow(ctx, `SELECT domain_id, account_id FROM mcms_managed_mailbox WHERE address=$1`, address).Scan(&domainID, &accountID)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", "", domaincore.ErrNotFound
	}
	if err != nil {
		return "", "", err
	}
	if accountID != "" {
		return domainID, accountID, nil
	}
	accounts, err := directory.core.ListAccounts(ctx, domainID)
	if err != nil {
		return "", "", err
	}
	for _, acct := range accounts {
		if strings.EqualFold(acct.EmailAddress, address) && acct.ID != "" {
			tag, err := directory.pool.Exec(ctx, `UPDATE mcms_managed_mailbox SET account_id=$2, used_bytes=$3 WHERE address=$1 AND account_id=''`, address, acct.ID, acct.UsedDiskQuota)
			if err != nil {
				return "", "", err
			}
			if tag.RowsAffected() == 0 {
				return "", "", ErrChanged
			}
			return domainID, acct.ID, nil
		}
	}
	return "", "", domaincore.ErrNotFound
}

func (directory *Directory) ResetMailboxPassword(ctx context.Context, address, password string) error {
	length := utf8.RuneCountInString(password)
	if length < 12 || length > 128 || strings.ContainsAny(password, "\r\n\x00") {
		return ErrPassword
	}
	directory.write.Lock()
	defer directory.write.Unlock()
	_, accountID, err := directory.resolveManagedAccount(ctx, address)
	if err != nil {
		return err
	}
	return directory.core.ResetMailboxPassword(ctx, accountID, password)
}

func (directory *Directory) UpdateMailboxAliases(ctx context.Context, address string, inputs []AliasInput) ([]MailboxAlias, error) {
	address = strings.ToLower(strings.TrimSpace(address))
	if len(inputs) > 50 {
		return nil, errors.New("单个邮箱最多配置 50 个别名")
	}
	directory.write.Lock()
	defer directory.write.Unlock()
	defaultDomainID, accountID, err := directory.resolveManagedAccount(ctx, address)
	if err != nil {
		return nil, err
	}
	allDomains, err := directory.List(ctx)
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
	coreAliases := make([]domaincore.AliasInfo, 0, len(inputs))
	resolved := make([]MailboxAlias, 0, len(inputs))
	for _, in := range inputs {
		local := strings.ToLower(strings.TrimSpace(in.LocalPart))
		if !localName.MatchString(local) || strings.Contains(local, "..") || strings.HasSuffix(local, ".") {
			return nil, ErrMailbox
		}
		var targetDomain Entry
		switch {
		case in.DomainID != "":
			var ok bool
			targetDomain, ok = byID[in.DomainID]
			if !ok {
				return nil, domaincore.ErrNotFound
			}
		case in.Domain != "":
			var ok bool
			targetDomain, ok = byName[strings.ToLower(strings.TrimSpace(in.Domain))]
			if !ok {
				return nil, domaincore.ErrNotFound
			}
		default:
			targetDomain = byID[defaultDomainID]
		}
		full := local + "@" + targetDomain.Name
		if full == address {
			return nil, errors.New("别名不能与主邮箱地址相同")
		}
		if seen[full] {
			continue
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
		coreAliases = append(coreAliases, domaincore.AliasInfo{
			Name:        local,
			DomainID:    targetDomain.ID,
			Enable:      enabled,
			Description: desc,
		})
		resolved = append(resolved, MailboxAlias{
			Address:     full,
			LocalPart:   local,
			DomainID:    targetDomain.ID,
			DomainName:  targetDomain.Name,
			Enabled:     enabled,
			Description: desc,
		})
	}
	if err := directory.core.SetMailboxAliases(ctx, accountID, coreAliases); err != nil {
		return nil, err
	}
	encoded, err := json.Marshal(resolved)
	if err != nil {
		return nil, err
	}
	tag, err := directory.pool.Exec(ctx, `UPDATE mcms_managed_mailbox SET aliases=$2::jsonb WHERE address=$1 AND account_id=$3`, address, encoded, accountID)
	if err != nil {
		return nil, err
	}
	if tag.RowsAffected() == 0 {
		return nil, ErrChanged
	}
	return resolved, nil
}

func (directory *Directory) DeleteMailbox(ctx context.Context, address string) error {
	address = strings.ToLower(strings.TrimSpace(address))
	directory.write.Lock()
	defer directory.write.Unlock()
	_, accountID, err := directory.resolveManagedAccount(ctx, address)
	if err != nil {
		return err
	}
	if err := directory.core.DeleteMailbox(ctx, accountID); err != nil {
		return err
	}
	err = pgx.BeginFunc(ctx, directory.pool, func(tx pgx.Tx) error {
		if err := clearIndex(ctx, tx, []string{address}); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `DELETE FROM mcms_managed_mailbox WHERE address=$1`, address)
		return err
	})
	if err != nil {
		return err
	}
	return directory.notify(ctx)
}

func clearIndex(ctx context.Context, tx pgx.Tx, addresses []string) error {
	if len(addresses) == 0 {
		return nil
	}
	if _, err := tx.Exec(ctx, `SELECT 1 FROM mcms_inbox_sync WHERE mailbox_id=ANY($1::text[]) FOR UPDATE`, addresses); err != nil {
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
	err := directory.pool.QueryRow(ctx, `SELECT records,checks,checked_at FROM mcms_managed_domain WHERE id=$1`, id).Scan(&view.Records, &view.Checks, &view.CheckedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return view, domaincore.ErrNotFound
	}
	if err != nil || !check {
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
	err = directory.pool.QueryRow(ctx, `UPDATE mcms_managed_domain SET checks=$1,health=$2,checked_at=now() WHERE id=$3 AND records=$4::jsonb RETURNING checked_at`, view.Checks, health, id, view.Records).Scan(&view.CheckedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return view, ErrChanged
	}
	return view, err
}
