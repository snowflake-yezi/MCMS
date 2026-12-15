package auth

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"mcms/internal/domain"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

func TestPasswordPolicy(t *testing.T) {
	for _, s := range []string{"", strings.Repeat("a", 11), strings.Repeat("界", 129), "password-with-\x7f"} {
		if validPassword(s) {
			t.Errorf("accepted invalid password")
		}
	}
	if !validPassword(strings.Repeat("界", 128)) {
		t.Error("rejected valid unicode password")
	}
}
func TestSessionStore(t *testing.T) {
	ctx := t.Context()
	dsn := os.Getenv("MCMS_TEST_POSTGRES")
	if dsn == "" {
		t.Skip("requires MCMS_TEST_POSTGRES")
	}
	cfg, err := pgxpool.ParseConfig(dsn)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(err)
	conn, err := pgx.ConnectConfig(ctx, cfg.ConnConfig.Copy())
	must(err)
	defer conn.Close(context.Background())
	name := "auth_" + strings.ToLower(rand.Text())
	_, err = conn.Exec(ctx, "CREATE SCHEMA "+name)
	must(err)
	defer conn.Exec(context.Background(), "DROP SCHEMA "+name+" CASCADE")
	cfg.ConnConfig.RuntimeParams["search_path"] = name
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	must(err)
	defer pool.Close()
	must(domain.Migrate(ctx, pool))
	s := New(pool)
	must(s.Migrate(ctx))
	must(s.Migrate(ctx))
	in := CreateUserInput{Username: " User ", Password: "member-password", DomainGrants: []string{"example.org"}, MailboxGrants: []string{"user@example.org"}}
	_, err = s.CreateUser(ctx, in, nil)
	if !errors.Is(err, ErrInput) {
		t.Fatal(err)
	}
	list, err := s.ListUsers(ctx)
	must(err)
	if len(list) != 0 {
		t.Fatal("partial create")
	}
	u, err := s.CreateUser(ctx, in, func(string) (string, bool) { return "uid", true })
	must(err)
	_, err = s.AuthenticateUser(ctx, u.Username, "wrong")
	if !errors.Is(err, ErrCredentials) {
		t.Fatal(err)
	}
	list, err = s.ListUsers(ctx)
	must(err)
	if list[0].LastLoginAt != nil {
		t.Fatal("failed login counted")
	}
	u, err = s.AuthenticateUser(ctx, "USER", in.Password)
	must(err)
	if u.Username != "user" || u.LastLoginAt == nil {
		t.Fatal(u)
	}
	session := SessionRecord{TokenHash: TokenHash("raw"), Role: Member, AuthSource: DBUser, UserID: u.ID, TokenVersion: u.TokenVersion, Username: u.Username, ExpiresAt: time.Now().Add(time.Hour)}
	must(s.CreateSession(ctx, session))
	t.Run("rotation while renewing", func(t *testing.T) {
		old := session
		old.TokenHash = TokenHash("old")
		must(s.CreateSession(ctx, old))
		defer pool.Exec(ctx, `DELETE FROM mcms_session WHERE token_hash=$1`, old.TokenHash)
		_, err := pool.Exec(ctx, `UPDATE mcms_session SET last_seen_at=now()-interval '1 hour' WHERE token_hash=$1`, old.TokenHash)
		must(err)
		tx, err := pool.Begin(ctx)
		must(err)
		defer tx.Rollback(ctx)
		_, err = tx.Exec(ctx, `UPDATE mcms_session SET revoked_at=now() WHERE token_hash=$1`, old.TokenHash)
		must(err)
		result := make(chan SessionRecord, 1)
		go func() { r, _ := s.LoadSession(ctx, "old"); result <- r }()
		select {
		case <-result:
			t.Fatal("renewal did not wait for rotation")
		case <-time.After(50 * time.Millisecond):
		}
		must(tx.Commit(ctx))
		if r := <-result; r.Refreshed {
			t.Fatal("revoked token refreshed")
		}
	})
	list, err = s.ListUsers(ctx)
	must(err)
	b, err := json.Marshal(list)
	must(err)
	if strings.Contains(string(b), "password") || list[0].ActiveSessions != 1 {
		t.Fatal(string(b))
	}
	disabled := false
	_, err = s.UpdateUser(ctx, u.ID, UpdateUserInput{Enabled: &disabled, MailboxGrants: &[]string{"invalid"}}, nil, AdminActor{})
	if !errors.Is(err, ErrInput) {
		t.Fatal(err)
	}
	active, err := s.LoadSession(ctx, "raw")
	must(err)
	if active.MailboxBindings["user@example.org"] != "uid" {
		t.Fatal(active)
	}
	var seen time.Time
	must(pool.QueryRow(ctx, `SELECT last_seen_at FROM mcms_session`).Scan(&seen))
	_, err = s.LoadSession(ctx, "raw")
	must(err)
	var unchanged time.Time
	must(pool.QueryRow(ctx, `SELECT last_seen_at FROM mcms_session`).Scan(&unchanged))
	if !unchanged.Equal(seen) {
		t.Fatal("fresh session was rewritten")
	}
	_, err = pool.Exec(ctx, `UPDATE mcms_session SET last_seen_at=now()-interval '16 minutes'`)
	must(err)
	_, err = s.LoadSession(ctx, "raw")
	must(err)
	var slid bool
	must(pool.QueryRow(ctx, `SELECT expires_at>now()+interval '11 hours' FROM mcms_session`).Scan(&slid))
	if !slid {
		t.Fatal("expiry not extended")
	}
	for _, source := range []string{ConfigUser, Mailbox} {
		rec := SessionRecord{TokenHash: TokenHash(source), AuthSource: source, Role: Member, Username: "user@example.org", MailboxBindings: map[string]string{"user@example.org": "static:user@example.org"}, ExpiresAt: time.Now().Add(time.Hour)}
		must(s.CreateSession(ctx, rec))
	}
	must(s.RevokeStaleMailboxSessions(ctx, map[string]string{"user@example.org": "static:user@example.org"}))
	_, err = s.LoadSession(ctx, Mailbox)
	must(err)
	must(s.RevokeStaleMailboxSessions(ctx, map[string]string{"user@example.org": "new"}))
	for _, raw := range []string{ConfigUser, Mailbox} {
		_, err = s.LoadSession(ctx, raw)
		if !errors.Is(err, pgx.ErrNoRows) {
			t.Fatal(err)
		}
	}
	_, err = s.LoadSession(ctx, "raw")
	must(err)
	// Invalid credentials must be rejected even while another transaction holds the row lock.
	locked, err := pool.Begin(ctx)
	must(err)
	_, err = locked.Exec(ctx, `SELECT id FROM mcms_user WHERE id=$1 FOR UPDATE`, u.ID)
	must(err)
	probe, cancel := context.WithTimeout(ctx, 2*time.Second)
	_, verifyErr := s.ChangeOwnPassword(probe, u.ID, "wrong", "another-password", TokenHash("raw"))
	cancel()
	must(locked.Rollback(ctx))
	if !errors.Is(verifyErr, ErrCredentials) {
		t.Fatal(verifyErr)
	}
	token, err := s.ChangeOwnPassword(ctx, u.ID, in.Password, "another-password", TokenHash("raw"))
	must(err)
	_, err = s.LoadSession(ctx, "raw")
	if !errors.Is(err, pgx.ErrNoRows) {
		t.Fatal(err)
	}
	active, err = s.LoadSession(ctx, token)
	must(err)
	if active.TokenVersion != u.TokenVersion+1 {
		t.Fatal(active)
	}
	// A login authenticated before revocation may attempt insertion after commit.
	previous := session
	previous.TokenVersion = active.TokenVersion
	previous.TokenHash = TokenHash("in-flight")
	rotated, err := s.RevokeUserSessions(ctx, u.ID, TokenHash(token))
	must(err)
	_, err = s.LoadSession(ctx, token)
	if !errors.Is(err, pgx.ErrNoRows) {
		t.Fatal(err)
	}
	active, err = s.LoadSession(ctx, rotated)
	must(err)
	if err = s.CreateSession(ctx, previous); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatal(err)
	}
	must(s.ResetUserPassword(ctx, u.ID, "reset-password"))
	_, err = s.LoadSession(ctx, rotated)
	if !errors.Is(err, pgx.ErrNoRows) {
		t.Fatal(err)
	}
	u, err = s.AuthenticateUser(ctx, "user", "reset-password")
	must(err)
	if u.TokenVersion != active.TokenVersion+1 {
		t.Fatal(u)
	}
	adminIDs := []string{}
	for _, name := range []string{"one", "two"} {
		admin, e := s.CreateUser(ctx, CreateUserInput{Username: name, Role: SuperAdmin, Password: "admin-password"}, nil)
		must(e)
		adminIDs = append(adminIDs, admin.ID)
	}
	results := make(chan error, 2)
	for _, id := range adminIDs {
		go func() { results <- s.DeleteUser(ctx, id, AdminActor{}) }()
	}
	first, second := <-results, <-results
	if !(first == nil && errors.Is(second, ErrLastAdmin) || second == nil && errors.Is(first, ErrLastAdmin)) {
		t.Fatalf("concurrent last-admin deletes: %v, %v", first, second)
	}
	_, err = pool.Exec(ctx, `UPDATE mcms_session SET expires_at=now()`)
	must(err)
	must(s.PruneExpiredSessions(ctx))
	var count int
	must(pool.QueryRow(ctx, `SELECT count(*) FROM mcms_session`).Scan(&count))
	if count != 0 {
		t.Fatal(count)
	}
}
