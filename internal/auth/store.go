package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"errors"
	"log/slog"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"mcms/internal/domain"
	"mcms/internal/receiveconfig"
)

//go:embed schema.sql
var schema string

type Store struct{ pool *pgxpool.Pool }

func New(pool *pgxpool.Pool) *Store { return &Store{pool} }
func (s *Store) Migrate(ctx context.Context) error {
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(742303)`); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, schema)
		return err
	})
}

const (
	Member      = "member"
	DomainAdmin = "domain_admin"
	SuperAdmin  = "super_admin"
	DBUser      = "db_user"
	ConfigUser  = "config_user"
	Mailbox     = "mailbox"
)

var ErrCredentials = errors.New("账号或密码错误")
var ErrResetPending = errors.New("邮箱密码正在重置或状态未确认，请重新重置密码后再登录")
var ErrInput = errors.New("账号、角色、密码或授权范围无效")
var usernamePattern = regexp.MustCompile(`^[a-z0-9._-]{2,64}$`)

func validRole(r string) bool { return r == Member || r == DomainAdmin || r == SuperAdmin }
func validPassword(v string) bool {
	n := utf8.RuneCountInString(v)
	return n >= 12 && n <= 128 && strings.IndexFunc(v, unicode.IsControl) < 0
}

type User struct {
	ID             string            `json:"id"`
	Username       string            `json:"username"`
	DisplayName    string            `json:"displayName"`
	Role           string            `json:"role"`
	Enabled        bool              `json:"enabled"`
	TokenVersion   int64             `json:"-"`
	LastLoginAt    *time.Time        `json:"lastLoginAt"`
	DomainGrants   []string          `json:"domainGrants"`
	MailboxGrants  map[string]string `json:"mailboxGrants"`
	ActiveSessions int               `json:"activeSessions"`
}
type CreateUserInput struct {
	Username, DisplayName, Role, Password string
	DomainGrants, MailboxGrants           []string
}
type UpdateUserInput struct {
	DisplayName, Role           *string
	Enabled                     *bool
	DomainGrants, MailboxGrants *[]string
}
type Resolver func(string) (string, bool)

const domainsSQL = `ARRAY(SELECT domain_name FROM mcms_user_domain_grant WHERE user_id=u.id ORDER BY domain_name)`
const bindingsSQL = `COALESCE((SELECT jsonb_object_agg(mailbox_address,mailbox_uid) FROM mcms_user_mailbox_grant WHERE user_id=u.id),'{}')`
const usersSQL = `SELECT u.id,u.username,u.display_name,u.role,u.enabled,u.token_version,u.last_login_at,` + domainsSQL + `,` + bindingsSQL + `,(SELECT count(*) FROM mcms_session WHERE user_id=u.id AND revoked_at IS NULL AND expires_at>now() AND token_version=u.token_version) FROM mcms_user u`

func (s *Store) ListUsers(ctx context.Context) ([]User, error) {
	rows, err := s.pool.Query(ctx, usersSQL+` ORDER BY username`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[User])
}
func getUser(ctx context.Context, tx pgx.Tx, id string) (User, error) {
	var u User
	err := tx.QueryRow(ctx, usersSQL+` WHERE u.id=$1`, id).Scan(&u.ID, &u.Username, &u.DisplayName, &u.Role, &u.Enabled, &u.TokenVersion, &u.LastLoginAt, &u.DomainGrants, &u.MailboxGrants, &u.ActiveSessions)
	return u, err
}
func grants(ctx context.Context, tx pgx.Tx, id string, domains, boxes []string, resolve Resolver) error {
	if domains != nil {
		if _, err := tx.Exec(ctx, `DELETE FROM mcms_user_domain_grant WHERE user_id=$1`, id); err != nil {
			return err
		}
		for _, raw := range domains {
			name, err := domain.Normalize(raw)
			if err != nil {
				return ErrInput
			}
			if _, err = tx.Exec(ctx, `INSERT INTO mcms_user_domain_grant VALUES($1,$2) ON CONFLICT DO NOTHING`, id, name); err != nil {
				return err
			}
		}
	}
	if boxes != nil {
		// Keep the original UID of retained grants when an unrelated grant changes.
		addresses := make([]string, len(boxes))
		for i, raw := range boxes {
			addresses[i] = strings.ToLower(strings.TrimSpace(raw))
		}
		if _, err := tx.Exec(ctx, `DELETE FROM mcms_user_mailbox_grant WHERE user_id=$1 AND NOT(mailbox_address=ANY($2::text[]))`, id, addresses); err != nil {
			return err
		}
		for _, addr := range addresses {
			if resolve == nil {
				return ErrInput
			}
			uid, ok := resolve(addr)
			if !ok || uid == "" {
				return ErrInput
			}
			if _, err := tx.Exec(ctx, `INSERT INTO mcms_user_mailbox_grant(user_id,mailbox_address,mailbox_uid) VALUES($1,$2,$3) ON CONFLICT DO NOTHING`, id, addr, uid); err != nil {
				return err
			}
		}
	}
	return nil
}
func (s *Store) CreateUser(ctx context.Context, in CreateUserInput, resolve Resolver) (u User, err error) {
	name := strings.ToLower(strings.TrimSpace(in.Username))
	if in.Role == "" {
		in.Role = Member
	}
	if !usernamePattern.MatchString(name) || !validRole(in.Role) || !validPassword(in.Password) {
		return u, ErrInput
	}
	var b [8]byte
	rand.Read(b[:])
	id := "usr_" + hex.EncodeToString(b[:])
	hash := receiveconfig.HashPassword(in.Password)
	err = pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if _, e := tx.Exec(ctx, `INSERT INTO mcms_user(id,username,display_name,role,password_hash) VALUES($1,$2,$3,$4,$5)`, id, name, in.DisplayName, in.Role, hash); e != nil {
			return e
		}
		if e := grants(ctx, tx, id, in.DomainGrants, in.MailboxGrants, resolve); e != nil {
			return e
		}
		var e error
		u, e = getUser(ctx, tx, id)
		return e
	})
	return
}

const revokeSQL = `UPDATE mcms_session SET revoked_at=now() WHERE user_id=$1 AND token_hash<>$2 AND revoked_at IS NULL`

type AdminActor struct {
	ID             string
	BootstrapAdmin bool
}

var ErrSelfAdmin = errors.New("不能停用、降级或删除当前登录的超级管理员账号")
var ErrLastAdmin = errors.New("必须保留至少一个启用的超级管理员账号")

func guardAdmin(ctx context.Context, tx pgx.Tx, id string, actor AdminActor) error {
	if actor.ID == id {
		return ErrSelfAdmin
	}
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(742304)`); err != nil {
		return err
	}
	if actor.BootstrapAdmin {
		return nil
	}
	var last bool
	err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT FROM mcms_user WHERE id=$1 AND enabled AND role='super_admin') AND NOT EXISTS(SELECT FROM mcms_user WHERE id<>$1 AND enabled AND role='super_admin')`, id).Scan(&last)
	if last {
		return ErrLastAdmin
	}
	return err
}
func grantPatch(v *[]string) []string {
	if v == nil {
		return nil
	}
	return *v
}
func (s *Store) UpdateUser(ctx context.Context, id string, in UpdateUserInput, resolve Resolver, actor AdminActor) (u User, err error) {
	if in.Role != nil && !validRole(*in.Role) {
		return u, ErrInput
	}
	err = pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if in.Enabled != nil && !*in.Enabled || in.Role != nil && *in.Role != SuperAdmin {
			if err := guardAdmin(ctx, tx, id, actor); err != nil {
				return err
			}
		}
		var enabled bool
		if e := tx.QueryRow(ctx, `SELECT enabled FROM mcms_user WHERE id=$1 FOR UPDATE`, id).Scan(&enabled); e != nil {
			return e
		}
		disable := enabled && in.Enabled != nil && !*in.Enabled
		if _, e := tx.Exec(ctx, `UPDATE mcms_user SET display_name=COALESCE($2,display_name),role=COALESCE($3,role),enabled=COALESCE($4,enabled),token_version=token_version+CASE WHEN $5 THEN 1 ELSE 0 END,updated_at=now() WHERE id=$1`, id, in.DisplayName, in.Role, in.Enabled, disable); e != nil {
			return e
		}
		if disable {
			if _, e := tx.Exec(ctx, revokeSQL, id, ""); e != nil {
				return e
			}
		}
		if e := grants(ctx, tx, id, grantPatch(in.DomainGrants), grantPatch(in.MailboxGrants), resolve); e != nil {
			return e
		}
		var e error
		u, e = getUser(ctx, tx, id)
		return e
	})
	return
}

// rotateSessions runs under the user row lock. The replacement inherits the retained expiry.
func rotateSessions(ctx context.Context, tx pgx.Tx, id, keep, newToken string, version int64) error {
	if keep != "" {
		var hash string
		err := tx.QueryRow(ctx, `INSERT INTO mcms_session(token_hash,auth_source,user_id,username,role,token_version,expires_at) SELECT $3,auth_source,user_id,username,role,$4,expires_at FROM mcms_session WHERE user_id=$1 AND token_hash=$2 AND token_version=$4::bigint-1 AND revoked_at IS NULL AND expires_at>now() RETURNING token_hash`, id, keep, TokenHash(newToken), version).Scan(&hash)
		if err != nil {
			return err
		}
	}
	except := ""
	if keep != "" {
		except = TokenHash(newToken)
	}
	_, err := tx.Exec(ctx, revokeSQL, id, except)
	return err
}
func (s *Store) ResetUserPassword(ctx context.Context, id, password string) error {
	if !validPassword(password) {
		return ErrInput
	}
	hash := receiveconfig.HashPassword(password)
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		var version int64
		if err := tx.QueryRow(ctx, `UPDATE mcms_user SET password_hash=$2,token_version=token_version+1,updated_at=now() WHERE id=$1 RETURNING token_version`, id, hash).Scan(&version); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, revokeSQL, id, "")
		return err
	})
}
func (s *Store) ChangeOwnPassword(ctx context.Context, id, current, password, keep string) (string, error) {
	if !validPassword(password) || keep == "" {
		return "", ErrInput
	}
	var old string
	if err := s.pool.QueryRow(ctx, `SELECT password_hash FROM mcms_user WHERE id=$1 AND enabled`, id).Scan(&old); err != nil {
		return "", err
	}
	if !receiveconfig.Verify(current, old) {
		return "", ErrCredentials
	}
	hash := receiveconfig.HashPassword(password)
	token := receiveconfig.RandomString(32)
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		var locked string
		if err := tx.QueryRow(ctx, `SELECT password_hash FROM mcms_user WHERE id=$1 AND enabled FOR UPDATE`, id).Scan(&locked); err != nil {
			return err
		}
		if locked != old {
			return ErrCredentials
		}
		var version int64
		if err := tx.QueryRow(ctx, `UPDATE mcms_user SET password_hash=$2,token_version=token_version+1,updated_at=now() WHERE id=$1 RETURNING token_version`, id, hash).Scan(&version); err != nil {
			return err
		}
		return rotateSessions(ctx, tx, id, keep, token, version)
	})
	return token, err
}
func (s *Store) DeleteUser(ctx context.Context, id string, actor AdminActor) error {
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if err := guardAdmin(ctx, tx, id, actor); err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, `DELETE FROM mcms_user WHERE id=$1 RETURNING id`, id).Scan(&id); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, revokeSQL, id, "")
		return err
	})
}
func (s *Store) AuthenticateUser(ctx context.Context, username, password string) (u User, err error) {
	var id, hash string
	var enabled bool
	var version int64
	err = s.pool.QueryRow(ctx, `SELECT id,password_hash,enabled,token_version FROM mcms_user WHERE username=$1`, strings.ToLower(strings.TrimSpace(username))).Scan(&id, &hash, &enabled, &version)
	if errors.Is(err, pgx.ErrNoRows) {
		receiveconfig.Verify(password, "missing-user-salt.AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA")
		return u, err
	}
	if err != nil {
		return u, err
	}
	if !receiveconfig.Verify(password, hash) || !enabled {
		return u, ErrCredentials
	}
	err = pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		tag, e := tx.Exec(ctx, `UPDATE mcms_user SET last_login_at=now() WHERE id=$1 AND token_version=$2 AND enabled`, id, version)
		if e != nil {
			return e
		}
		if tag.RowsAffected() != 1 {
			return ErrCredentials
		}
		u, e = getUser(ctx, tx, id)
		return e
	})
	return
}

type SessionRecord struct {
	CredVersion                                                int64
	TokenHash, AuthSource, UserID, Username, DisplayName, Role string
	TokenVersion                                               int64
	DomainGrants                                               []string
	MailboxBindings                                            map[string]string
	ExpiresAt                                                  time.Time
	Refreshed                                                  bool
}

func TokenHash(raw string) string {
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:])
}
func (s *Store) CreateSession(ctx context.Context, r SessionRecord) error {
	if r.MailboxBindings == nil {
		r.MailboxBindings = map[string]string{}
	}
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if _, e := tx.Exec(ctx, `DELETE FROM mcms_session WHERE expires_at<=now()`); e != nil {
			return e
		}
		if r.AuthSource == DBUser {
			var inserted string
			return tx.QueryRow(ctx, `INSERT INTO mcms_session(token_hash,auth_source,user_id,username,role,token_version,mailbox_bindings,expires_at) SELECT $1,'db_user',id,username,role,token_version,$4,$5 FROM mcms_user WHERE id=$2 AND enabled AND token_version=$3 FOR SHARE RETURNING user_id`, r.TokenHash, r.UserID, r.TokenVersion, r.MailboxBindings, r.ExpiresAt).Scan(&inserted)
		}
		if r.AuthSource == Mailbox {
			var uid string
			var version int64
			var pending bool
			err := tx.QueryRow(ctx, `SELECT mailbox_uid, cred_version, cred_reset_pending FROM mcms_managed_mailbox WHERE address=$1 FOR SHARE`, r.Username).Scan(&uid, &version, &pending)
			if errors.Is(err, pgx.ErrNoRows) && r.CredVersion == 0 {
				err = tx.QueryRow(ctx, `SELECT mailbox_uid FROM mcms_static_mailbox WHERE address=$1 FOR SHARE`, r.Username).Scan(&uid)
				if errors.Is(err, pgx.ErrNoRows) {
					uid, err = "static:"+r.Username, nil
				}
			}
			if err != nil {
				return err
			}
			if pending {
				return ErrResetPending
			}
			if version != r.CredVersion {
				return pgx.ErrNoRows
			}
			if uid != r.MailboxBindings[r.Username] {
				return ErrCredentials
			}
		}
		_, e := tx.Exec(ctx, `INSERT INTO mcms_session(token_hash,auth_source,user_id,username,role,token_version,mailbox_bindings,expires_at,cred_version) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9)`, r.TokenHash, r.AuthSource, r.UserID, r.Username, r.Role, r.TokenVersion, r.MailboxBindings, r.ExpiresAt, r.CredVersion)
		return e
	})
}
func (s *Store) LoadSession(ctx context.Context, raw string) (SessionRecord, error) {
	return s.readSession(ctx, raw, true)
}

// CheckSession revalidates a long-lived connection without extending its login lifetime.
func (s *Store) CheckSession(ctx context.Context, raw string) (SessionRecord, error) {
	return s.readSession(ctx, raw, false)
}

func (s *Store) readSession(ctx context.Context, raw string, refresh bool) (r SessionRecord, err error) {
	r.TokenHash = TokenHash(raw)

	err = s.pool.QueryRow(ctx, `SELECT s.auth_source,s.user_id,s.username,
 COALESCE(u.display_name,''),COALESCE(u.role,s.role),s.token_version,`+domainsSQL+`,CASE WHEN s.auth_source='db_user' THEN `+bindingsSQL+` ELSE s.mailbox_bindings END,
 s.cred_version,s.expires_at,s.last_seen_at < now()-interval '15 minutes'
 FROM mcms_session s LEFT JOIN mcms_user u ON s.auth_source='db_user' AND u.id=s.user_id AND u.enabled AND u.token_version=s.token_version
 LEFT JOIN mcms_managed_mailbox m ON s.auth_source='mailbox' AND m.address=s.username
 WHERE (s.auth_source='db_user' OR NOT EXISTS(SELECT FROM jsonb_each_text(s.mailbox_bindings) b LEFT JOIN mcms_managed_mailbox mb ON mb.address=b.key LEFT JOIN mcms_static_mailbox st ON st.address=b.key WHERE b.value IS DISTINCT FROM coalesce(mb.mailbox_uid,st.mailbox_uid,'static:'||b.key)))
 AND (s.auth_source<>'mailbox' OR coalesce(m.cred_version,0)=s.cred_version AND (m.address IS NULL OR NOT m.cred_reset_pending AND m.mailbox_uid=s.mailbox_bindings->>s.username))
 AND s.token_hash=$1 AND s.revoked_at IS NULL AND s.expires_at>now() AND (s.auth_source<>'db_user' OR u.id IS NOT NULL)`, r.TokenHash).Scan(&r.AuthSource, &r.UserID, &r.Username, &r.DisplayName, &r.Role, &r.TokenVersion, &r.DomainGrants, &r.MailboxBindings, &r.CredVersion, &r.ExpiresAt, &r.Refreshed)
	if !refresh {
		r.Refreshed = false
	}
	if err == nil && r.Refreshed {
		err = s.pool.QueryRow(ctx, `UPDATE mcms_session SET last_seen_at=now(),expires_at=now()+interval '12 hours' WHERE token_hash=$1 AND revoked_at IS NULL AND expires_at>now() AND last_seen_at<now()-interval '15 minutes' RETURNING expires_at`, r.TokenHash).Scan(&r.ExpiresAt)
		if errors.Is(err, pgx.ErrNoRows) {
			return s.readSession(ctx, raw, false)
		}
		r.Refreshed = err == nil
	}
	return
}
func (s *Store) RevokeSession(ctx context.Context, raw string) error {
	_, err := s.pool.Exec(ctx, `UPDATE mcms_session SET revoked_at=now() WHERE token_hash=$1 AND revoked_at IS NULL`, TokenHash(raw))
	return err
}
func (s *Store) RevokeUserSessions(ctx context.Context, id, except string) (string, error) {
	if id == "" {
		return "", ErrInput
	}
	token := ""
	if except != "" {
		token = receiveconfig.RandomString(32)
	}
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		var version int64
		if err := tx.QueryRow(ctx, `UPDATE mcms_user SET token_version=token_version+1,updated_at=now() WHERE id=$1 RETURNING token_version`, id).Scan(&version); err != nil {
			return err
		}
		return rotateSessions(ctx, tx, id, except, token, version)
	})
	return token, err
}
func (s *Store) RevokeStaleMailboxSessions(ctx context.Context, valid map[string]string) error {
	_, err := s.pool.Exec(ctx, `UPDATE mcms_session SET revoked_at=now() WHERE auth_source IN ('mailbox','config_user') AND revoked_at IS NULL AND EXISTS (SELECT FROM jsonb_each_text(mailbox_bindings) b WHERE b.value IS DISTINCT FROM ($1::jsonb ->> b.key))`, valid)
	return err
}
func (s *Store) PruneExpiredSessions(ctx context.Context) error {
	_, err := s.pool.Exec(ctx, `DELETE FROM mcms_session WHERE expires_at<=now()`)
	return err
}
func (s *Store) Run(ctx context.Context) {
	ticker := time.NewTicker(time.Hour)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if err := s.PruneExpiredSessions(ctx); err != nil {
				slog.Warn("session cleanup failed", "error", err)
			}
		}
	}
}

// StaticIdentity changes the UID and clears the previous account's index atomically.
func (s *Store) StaticIdentity(ctx context.Context, address, accountID string) (string, error) {
	var uid string
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		err := tx.QueryRow(ctx, `INSERT INTO mcms_static_mailbox(address,account_id) VALUES($1,$2) ON CONFLICT(address) DO UPDATE SET account_id=excluded.account_id,mailbox_uid=excluded.mailbox_uid WHERE mcms_static_mailbox.account_id<>excluded.account_id RETURNING mailbox_uid`, address, accountID).Scan(&uid)
		if errors.Is(err, pgx.ErrNoRows) {
			return tx.QueryRow(ctx, `SELECT mailbox_uid FROM mcms_static_mailbox WHERE address=$1`, address).Scan(&uid)
		}
		if err != nil {
			return err
		}
		return domain.ClearMailboxIndex(ctx, tx, []string{address})
	})
	return uid, err
}
