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
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"mcms/internal/secretbox"
)

//go:embed schema.sql
var schema string

var (
	ErrNotFound           = errors.New("未找到指定的集成配置")
	ErrInvalidInput       = errors.New("参数无效")
	ErrUnauthorized       = errors.New("API 密钥无效或已停用")
	ErrDeliveryInProgress = errors.New("该 Webhook 推送正在投递中，请稍后再试")
)

var AllScopes = []string{
	"domains:read",
	"domains:write",
	"mailboxes:read",
	"mailboxes:write",
	"messages:read",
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
	box               *secretbox.Box
	pool              *pgxpool.Pool
	httpClient        *http.Client
	privateHTTPClient *http.Client
	wake              chan struct{}
}

func New(pool *pgxpool.Pool) *Store {
	return &Store{
		pool:              pool,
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
		return APIKey{}, ErrUnauthorized
	}
	digest := hashToken(rawToken)
	var k APIKey
	err := store.pool.QueryRow(ctx, `
		SELECT id, name, key_prefix, scopes, allowed_domains, enabled, created_at, last_used_at
		FROM mcms_api_key
		WHERE key_hash = $1 AND enabled = true`, digest,
	).Scan(&k.ID, &k.Name, &k.KeyPrefix, &k.Scopes, &k.AllowedDomains, &k.Enabled, &k.CreatedAt, &k.LastUsedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return APIKey{}, ErrUnauthorized
	}
	if err != nil {
		return APIKey{}, err
	}
	go func(keyID string) {
		touchCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_, _ = store.pool.Exec(touchCtx, `UPDATE mcms_api_key SET last_used_at = now() WHERE id = $1`, keyID)
	}(k.ID)
	return k, nil
}

func (store *Store) CheckIdempotency(ctx context.Context, keyID, idemKey, method, path string) (int, []byte, bool, error) {
	if idemKey == "" {
		return 0, nil, false, nil
	}
	var status int
	var body []byte
	var savedMethod, savedPath string
	err := store.pool.QueryRow(ctx, `
		SELECT method, path, status_code, response_body
		FROM mcms_idempotency
		WHERE key_id = $1 AND idem_key = $2 AND created_at > now() - interval '24 hours'`,
		keyID, idemKey,
	).Scan(&savedMethod, &savedPath, &status, &body)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, nil, false, nil
	}
	if err != nil {
		return 0, nil, false, err
	}
	if savedMethod != method || savedPath != path {
		return 0, nil, false, errors.New("Idempotency-Key 已被其他接口使用")
	}
	return status, body, true, nil
}

func (store *Store) SaveIdempotency(ctx context.Context, keyID, idemKey, method, path string, status int, body []byte) error {
	if idemKey == "" {
		return nil
	}
	_, err := store.pool.Exec(ctx, `
		INSERT INTO mcms_idempotency (key_id, idem_key, method, path, status_code, response_body, created_at)
		VALUES ($1, $2, $3, $4, $5, $6::jsonb, now())
		ON CONFLICT (key_id, idem_key) DO UPDATE
		SET method = excluded.method, path = excluded.path, status_code = excluded.status_code,
		    response_body = excluded.response_body, created_at = excluded.created_at
		WHERE mcms_idempotency.created_at <= now() - interval '24 hours'`,
		keyID, idemKey, method, path, status, string(body))
	return err
}

func (store *Store) PruneExpiredIdempotency(ctx context.Context) error {
	_, err := store.pool.Exec(ctx, `DELETE FROM mcms_idempotency WHERE created_at <= now() - interval '24 hours'`)
	return err
}
