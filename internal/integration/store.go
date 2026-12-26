package integration

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"errors"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"mcms/internal/secretbox"
)

//go:embed schema.sql
var schema string

var (
	ErrNotFound           = errors.New("未找到指定的集成配置")
	ErrInvalidInput       = errors.New("参数无效")
	ErrInvalidAPIKey      = errors.New("API 密钥无效或已停用")
	ErrDeliveryInProgress = errors.New("该 Webhook 推送正在投递中，请稍后再试")
)

var AllScopes = []string{
	"domains:read",
	"domains:write",
	"mailboxes:read",
	"mailboxes:write",
	"messages:read",
	"messages:send",
	"webhooks:manage",
}

type APIKey struct {
	ID             string     `json:"id"`
	Name           string     `json:"name"`
	KeyPrefix      string     `json:"keyPrefix"`
	Scopes         []string   `json:"scopes"`
	AllowedDomains []string   `json:"allowedDomains"`
	Enabled        bool       `json:"enabled"`
	CreatedAt      time.Time  `json:"createdAt"`
	LastUsedAt     *time.Time `json:"lastUsedAt,omitempty"`
}

type CreatedAPIKey struct {
	APIKey
	Token string `json:"token"`
}

type CreateKeyInput struct {
	Name           string   `json:"name"`
	Scopes         []string `json:"scopes"`
	AllowedDomains []string `json:"allowedDomains"`
}

func (key APIKey) HasScope(scope string) bool {
	return slices.Contains(key.Scopes, scope)
}

func (key APIKey) AllowsDomain(domainName string) bool {
	if len(key.AllowedDomains) == 0 {
		return true
	}
	domainName = strings.ToLower(strings.TrimSpace(domainName))
	for _, allowed := range key.AllowedDomains {
		if strings.EqualFold(allowed, domainName) {
			return true
		}
	}
	return false
}

func (key APIKey) AllowsAddress(address string) bool {
	if len(key.AllowedDomains) == 0 {
		return true
	}
	_, dom, ok := strings.Cut(strings.ToLower(strings.TrimSpace(address)), "@")
	if !ok {
		return false
	}
	return key.AllowsDomain(dom)
}

type Store struct {
	runtime           runtimeCache
	workers           sync.WaitGroup
	closing           bool
	touchMu           sync.Mutex
	lastTouch         map[string]time.Time
	touchSlots        chan struct{}
	nextSweep         time.Time
	box               *secretbox.Box
	pool              *pgxpool.Pool
	httpClient        *http.Client
	privateHTTPClient *http.Client
	wake              chan struct{}
}

func New(pool *pgxpool.Pool) *Store {
	return &Store{
		pool:              pool,
		lastTouch:         make(map[string]time.Time),
		touchSlots:        make(chan struct{}, 4),
		httpClient:        newWebhookHTTPClient(false),
		privateHTTPClient: newWebhookHTTPClient(true),
		wake:              make(chan struct{}, 1),
	}
}

func (store *Store) SetSecretBox(box *secretbox.Box) {
	store.box = box
}

func (store *Store) EncryptLegacySecrets(ctx context.Context) error {
	if store.box == nil {
		var hasEncrypted bool
		if err := store.pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM mcms_webhook_subscription WHERE secret LIKE 'enc:v1:%')`).Scan(&hasEncrypted); err != nil {
			return err
		}
		if hasEncrypted {
			return errors.New("mcms_webhook_subscription contains encrypted secrets, but MCMS_SECRETS_KEY is not configured")
		}
		return nil
	}
	return pgx.BeginFunc(ctx, store.pool, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT id, secret FROM mcms_webhook_subscription WHERE secret <> '' ORDER BY id FOR UPDATE`)
		if err != nil {
			return err
		}
		type item struct {
			ID     string
			Stored string
		}
		items, err := pgx.CollectRows(rows, pgx.RowToStructByPos[item])
		if err != nil {
			return err
		}
		for _, it := range items {
			plain, rotate, err := store.box.Decrypt(it.Stored)
			if err != nil {
				return err
			}
			if !rotate {
				continue
			}
			sealed, err := store.box.Encrypt(plain)
			if err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `UPDATE mcms_webhook_subscription SET secret = $2 WHERE id = $1`, it.ID, sealed); err != nil {
				return err
			}
		}
		return nil
	})
}

func (store *Store) Migrate(ctx context.Context) error {
	return pgx.BeginFunc(ctx, store.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(50478162703899)`); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, schema)
		return err
	})
}

func randomHex(bytesLen int) string {
	buf := make([]byte, bytesLen)
	_, _ = rand.Read(buf)
	return hex.EncodeToString(buf)
}

func hashToken(raw string) string {
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:])
}

func normalizeStringList(items []string, lower bool) []string {
	seen := make(map[string]bool, len(items))
	out := make([]string, 0, len(items))
	for _, raw := range items {
		val := strings.TrimSpace(raw)
		if lower {
			val = strings.ToLower(val)
		}
		if val == "" || seen[val] {
			continue
		}
		seen[val] = true
		out = append(out, val)
	}
	return out
}

func (store *Store) CreateKey(ctx context.Context, input CreateKeyInput) (CreatedAPIKey, error) {
	name := strings.TrimSpace(input.Name)
	if name == "" || len(name) > 80 {
		return CreatedAPIKey{}, errors.New("请输入 1–80 个字符的密钥名称")
	}
	rawScopes := normalizeStringList(input.Scopes, false)
	if len(rawScopes) == 0 {
		return CreatedAPIKey{}, errors.New("请至少选择一个权限 Scope")
	}
	for _, sc := range rawScopes {
		if !slices.Contains(AllScopes, sc) {
			return CreatedAPIKey{}, errors.New("包含无效的权限 Scope：" + sc)
		}
	}
	allowedDomains := normalizeStringList(input.AllowedDomains, true)
	id := "key_" + randomHex(8)
	token := "mcms_live_" + randomHex(20)
	prefix := token[:18]
	digest := hashToken(token)

	var created APIKey
	err := store.pool.QueryRow(ctx, `
		INSERT INTO mcms_api_key (id, name, key_prefix, key_hash, scopes, allowed_domains, enabled)
		VALUES ($1, $2, $3, $4, $5, $6, true)
		RETURNING id, name, key_prefix, scopes, allowed_domains, enabled, created_at, last_used_at`,
		id, name, prefix, digest, rawScopes, allowedDomains,
	).Scan(&created.ID, &created.Name, &created.KeyPrefix, &created.Scopes, &created.AllowedDomains, &created.Enabled, &created.CreatedAt, &created.LastUsedAt)
	if err != nil {
		return CreatedAPIKey{}, err
	}
	return CreatedAPIKey{APIKey: created, Token: token}, nil
}

func (store *Store) ListKeys(ctx context.Context) ([]APIKey, error) {
	rows, err := store.pool.Query(ctx, `
		SELECT id, name, key_prefix, scopes, allowed_domains, enabled, created_at, last_used_at
		FROM mcms_api_key
		ORDER BY created_at DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	list := []APIKey{}
	for rows.Next() {
		var k APIKey
		if err := rows.Scan(&k.ID, &k.Name, &k.KeyPrefix, &k.Scopes, &k.AllowedDomains, &k.Enabled, &k.CreatedAt, &k.LastUsedAt); err != nil {
			return nil, err
		}
		if k.Scopes == nil {
			k.Scopes = []string{}
		}
		if k.AllowedDomains == nil {
			k.AllowedDomains = []string{}
		}
		list = append(list, k)
	}
	return list, rows.Err()
}

func (store *Store) SetKeyEnabled(ctx context.Context, id string, enabled bool) (APIKey, error) {
	var k APIKey
	err := store.pool.QueryRow(ctx, `
		UPDATE mcms_api_key SET enabled = $2 WHERE id = $1
		RETURNING id, name, key_prefix, scopes, allowed_domains, enabled, created_at, last_used_at`,
		id, enabled,
	).Scan(&k.ID, &k.Name, &k.KeyPrefix, &k.Scopes, &k.AllowedDomains, &k.Enabled, &k.CreatedAt, &k.LastUsedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return k, ErrNotFound
	}
	return k, err
}

func (store *Store) CountActiveKeys(ctx context.Context) (int, error) {
	var n int
	err := store.pool.QueryRow(ctx, `SELECT count(*) FROM mcms_api_key WHERE enabled`).Scan(&n)
	return n, err
}

func (store *Store) CountActiveWebhooks(ctx context.Context) (int, error) {
	var n int
	err := store.pool.QueryRow(ctx, `SELECT count(*) FROM mcms_webhook_subscription WHERE enabled`).Scan(&n)
	return n, err
}

func (store *Store) DeleteKey(ctx context.Context, id string) error {
	tag, err := store.pool.Exec(ctx, `DELETE FROM mcms_api_key WHERE id = $1`, id)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

func (store *Store) Authenticate(ctx context.Context, rawToken string) (APIKey, error) {
	rawToken = strings.TrimSpace(rawToken)
	if !strings.HasPrefix(rawToken, "mcms_live_") || len(rawToken) < 24 {
		return APIKey{}, ErrInvalidAPIKey
	}
	digest := hashToken(rawToken)
	var k APIKey
	err := store.pool.QueryRow(ctx, `
		SELECT id, name, key_prefix, scopes, allowed_domains, enabled, created_at, last_used_at
		FROM mcms_api_key
		WHERE key_hash = $1 AND enabled = true`, digest,
	).Scan(&k.ID, &k.Name, &k.KeyPrefix, &k.Scopes, &k.AllowedDomains, &k.Enabled, &k.CreatedAt, &k.LastUsedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return APIKey{}, ErrInvalidAPIKey
	}
	if err != nil {
		return APIKey{}, err
	}
	return k, nil
}

// TouchKeyUsed is best effort. Saturation drops a touch instead of queueing work.
func (store *Store) TouchKeyUsed(keyID string) {
	now := time.Now()
	store.touchMu.Lock()
	defer store.touchMu.Unlock()
	if store.closing {
		return
	}
	if now.After(store.nextSweep) {
		for id, last := range store.lastTouch {
			if now.Sub(last) >= 30*time.Second {
				delete(store.lastTouch, id)
			}
		}
		store.nextSweep = now.Add(30 * time.Second)
	}
	if now.Sub(store.lastTouch[keyID]) < 30*time.Second {
		return
	}
	select {
	case store.touchSlots <- struct{}{}:
	default:
		return
	}
	store.lastTouch[keyID] = now
	store.workers.Go(func() {
		defer func() { <-store.touchSlots }()
		touchCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_, _ = store.pool.Exec(touchCtx, `UPDATE mcms_api_key SET last_used_at = now() WHERE id = $1`, keyID)
	})
}

var (
	ErrIdempotencyMismatch   = errors.New("Idempotency-Key 已被其他请求使用")
	ErrIdempotencyInProgress = errors.New("请求正在处理中")
	ErrLeaseLost             = errors.New("幂等请求租约已失效")
)

type IdempotencyReservation struct {
	Acquired, Replayed bool
	LeaseUntil         time.Time
	Status             int
	Body               []byte
}

func (store *Store) ReserveIdempotency(ctx context.Context, keyID, idemKey, method, path, requestHash string) (IdempotencyReservation, error) {
	var res IdempotencyReservation
	err := pgx.BeginFunc(ctx, store.pool, func(tx pgx.Tx) error {
		err := tx.QueryRow(ctx, `INSERT INTO mcms_idempotency (key_id,idem_key,method,path,request_hash,state,lease_until)
 VALUES ($1,$2,$3,$4,$5,'in_progress',now()+CASE WHEN $3='POST' AND $4 IN ('/open/v1/messages/send','/open/v1/mailboxes/batch','/api/v1/admin/mailboxes/batch') THEN interval '120 seconds' ELSE interval '60 seconds' END)
 ON CONFLICT (key_id,idem_key) DO UPDATE SET method=excluded.method,path=excluded.path,
 request_hash=excluded.request_hash,state='in_progress',status_code=0,response_body='{}',
 lease_until=excluded.lease_until,created_at=now(),expires_at=excluded.expires_at
 WHERE mcms_idempotency.expires_at <= now() OR (mcms_idempotency.state='in_progress' AND mcms_idempotency.status_code=0 AND
 mcms_idempotency.method=excluded.method AND mcms_idempotency.path=excluded.path AND
 mcms_idempotency.request_hash<>'' AND mcms_idempotency.request_hash=excluded.request_hash AND
 (mcms_idempotency.lease_until IS NULL OR mcms_idempotency.lease_until <= now())) RETURNING lease_until`, keyID, idemKey, method, path, requestHash).Scan(&res.LeaseUntil)
		if err == nil {
			res.Acquired = true
			return nil
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		// ON CONFLICT holds the active row lock until this transaction returns.
		var m, p, h, state string
		var leaseExpired bool
		if err = tx.QueryRow(ctx, `SELECT method,path,request_hash,state,status_code,response_body,coalesce(lease_until<=now(),true)
 FROM mcms_idempotency WHERE key_id=$1 AND idem_key=$2`, keyID, idemKey).Scan(&m, &p, &h, &state, &res.Status, &res.Body, &leaseExpired); err != nil {
			return err
		}
		if m != method || p != path || h == "" || h != requestHash {
			return ErrIdempotencyMismatch
		}
		if state == "in_progress" {
			if !leaseExpired || res.Status == 0 {
				return ErrIdempotencyInProgress
			}
			// A checkpointed batch may already have committed accounts. Seal
			// the last password-free receipt instead of allocating another batch.
			if _, err = tx.Exec(ctx, `UPDATE mcms_idempotency SET state='completed',lease_until=NULL WHERE key_id=$1 AND idem_key=$2`, keyID, idemKey); err != nil {
				return err
			}
		}
		res.Replayed = true
		return nil
	})
	return res, err
}

// PreviousBatchReceipt requires the original request and its preceding page
// to have completed under the same principal within the original replay window.
// It never creates a reservation or takes over an in-progress page.
func (store *Store) PreviousBatchReceipt(ctx context.Context, keyID, root, previous, path, hash string) (IdempotencyReservation, error) {
	var res IdempotencyReservation
	err := store.pool.QueryRow(ctx, `SELECT p.status_code, p.response_body
 FROM mcms_idempotency p JOIN mcms_idempotency b ON b.key_id=p.key_id AND b.idem_key=$2
 WHERE p.key_id=$1 AND p.idem_key=$3 AND p.method='POST' AND b.method='POST'
 AND p.path=$4 AND b.path=$4 AND p.request_hash=$5 AND b.request_hash=$5
 AND p.state='completed' AND b.state='completed' AND b.status_code=200
 AND p.created_at>=b.created_at AND b.expires_at>now() AND p.expires_at>now()`,
		keyID, root, previous, path, hash).Scan(&res.Status, &res.Body)
	if errors.Is(err, pgx.ErrNoRows) {
		return res, ErrIdempotencyMismatch
	}
	return res, err
}

// CheckpointIdempotency saves a replay-safe result without admitting a second
// writer. Pass the ownership transaction when recording a committed item.
func (store *Store) CheckpointIdempotency(ctx context.Context, tx pgx.Tx, keyID, idemKey string, lease time.Time, body []byte) error {
	var db interface {
		Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
	} = store.pool
	if tx != nil {
		db = tx
	}
	tag, err := db.Exec(ctx, `UPDATE mcms_idempotency SET status_code=200,response_body=$4::jsonb
 WHERE key_id=$1 AND idem_key=$2 AND state='in_progress' AND lease_until=$3 AND lease_until>now()`, keyID, idemKey, lease, body)
	if err == nil && tag.RowsAffected() != 1 {
		return ErrLeaseLost
	}
	return err
}

func (store *Store) CompleteIdempotency(ctx context.Context, keyID, idemKey string, lease time.Time, status int, body []byte) error {
	_, err := completeIdempotency(ctx, store.pool, keyID, idemKey, lease, status, body)
	return err
}

// CompleteIdempotencyTx returns the JSONB representation used for subsequent replays.
func CompleteIdempotencyTx(ctx context.Context, tx pgx.Tx, keyID, idemKey string, lease time.Time, status int, body []byte) ([]byte, error) {
	return completeIdempotency(ctx, tx, keyID, idemKey, lease, status, body)
}
func completeIdempotency(ctx context.Context, db interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}, keyID, idemKey string, lease time.Time, status int, body []byte) ([]byte, error) {
	var stored []byte
	err := db.QueryRow(ctx, `UPDATE mcms_idempotency SET state='completed',lease_until=NULL,status_code=$4,response_body=$5::jsonb WHERE key_id=$1 AND idem_key=$2 AND state='in_progress' AND lease_until=$3 RETURNING response_body`, keyID, idemKey, lease, status, body).Scan(&stored)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrLeaseLost
	}
	return stored, err
}
func (store *Store) ReleaseIdempotency(ctx context.Context, keyID, idemKey string, lease time.Time) error {
	// Checkpointed work may have side effects even if the caller failed.
	tag, err := store.pool.Exec(ctx, `DELETE FROM mcms_idempotency WHERE key_id=$1 AND idem_key=$2 AND state='in_progress' AND status_code=0 AND lease_until=$3`, keyID, idemKey, lease)
	if err == nil && tag.RowsAffected() != 1 {
		return ErrLeaseLost
	}
	return err
}
func (store *Store) PruneExpiredIdempotency(ctx context.Context) error {
	_, err := store.pool.Exec(ctx, `DELETE FROM mcms_idempotency WHERE expires_at <= now()`)
	return err
}
