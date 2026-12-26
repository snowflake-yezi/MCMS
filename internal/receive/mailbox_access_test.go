package receive

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"mcms/internal/auth"
	"mcms/internal/domain"
	"mcms/internal/domaincore"
	"mcms/internal/ops"
	"mcms/internal/receiveconfig"
)

func TestMailboxAccessAdminBoundary(t *testing.T) {
	api := &API{Directory: new(domain.Directory)}
	router := chi.NewRouter()
	api.Register(router)
	for _, name := range []string{"owner", "member", "scoped"} {
		installTestSession(api, name, session{user: receiveconfig.User{Name: name, Admin: name == "owner"}, expires: time.Now().Add(time.Hour)})
	}
	scoped := sha256.Sum256([]byte("scoped"))
	s := api.sessions[scoped]
	s.identity.Role = auth.DomainAdmin
	s.identity.DomainGrants = []string{"example.org"}
	api.sessions[scoped] = s
	const uid = "mbx_01234567890123456789012345678901"
	const path = "/api/v1/admin/mailboxes/"
	const read = path + "access?uid=" + uid
	const write = path + "box%40example.org/access"
	const body = `{"mailboxUid":"` + uid + `","enabled":false}`
	for _, tc := range []struct {
		actor, method, url, body string
		key                      bool
		code                     int
	}{
		{"", "GET", read, "", false, 401},
		{"member", "GET", read, "", false, 403},
		{"scoped", "GET", read, "", false, 403},
		{"member", "PUT", write, body, true, 403},
		{"scoped", "PUT", write, body, true, 403},
		{"owner", "GET", path + "access", "", false, 400},
		{"owner", "GET", read + strings.Repeat("&uid="+uid, 50), "", false, 400},
		{"owner", "GET", path + "access?uid=static:box", "", false, 400},
		{"owner", "PUT", write, body, false, 409},
		{"owner", "PUT", write, `{"enabled":false}`, true, 400},
		{"owner", "PUT", write, `{"mailboxUid":"` + uid + `"}`, true, 400},
		{"owner", "PUT", write, `{"mailboxUid":"` + uid + `","enabled":null}`, true, 400},
		{"owner", "PUT", write, `{"mailboxUid":"` + uid + `","enabled":false,"destroy":true}`, true, 400},
		{"owner", "PUT", write, body, true, 503},
	} {
		req := httptest.NewRequest(tc.method, tc.url, strings.NewReader(tc.body))
		req.Header.Set("Content-Type", "application/json")
		if tc.actor != "" {
			req.AddCookie(&http.Cookie{Name: "mcms_session", Value: tc.actor})
		}
		if tc.key {
			req.Header.Set("X-MCMS-Session-Key", api.sessions[sha256.Sum256([]byte(tc.actor))].publicKey())
		}
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		if w.Code != tc.code {
			t.Fatalf("%s %s %s: got %d %s want %d", tc.actor, tc.method, tc.url, w.Code, w.Body.String(), tc.code)
		}
	}
}

func TestMailboxAccessPostgres(t *testing.T) {
	pool := openAPITestDB(t)
	ctx := t.Context()
	const address = "box@example.org"
	var suspended, ignore, reject atomic.Bool
	var writes atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct{ MethodCalls [][3]json.RawMessage }
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || len(req.MethodCalls) != 1 {
			t.Errorf("invalid JMAP call: %v", err)
			return
		}
		call := req.MethodCalls[0]
		switch string(call[0]) {
		case `"x:Account/get"`:
			policy := `{"@type":"Inherit"}`
			if suspended.Load() {
				policy = `{"@type":"Merge","enabledPermissions":{},"disabledPermissions":{"emailSend":true,"emailReceive":true,"authenticate":true}}`
			}
			fmt.Fprintf(w, `{"methodResponses":[["x:Account/get",{"list":[{"id":"a","@type":"User","emailAddress":%q,"domainId":"d","roles":{"@type":"User"},"permissions":%s}]},"mcms"]]}`, address, policy)
		case `"x:Account/set"`:
			writes.Add(1)
			if reject.Load() {
				fmt.Fprint(w, `{"methodResponses":[["x:Account/set",{"notUpdated":{"a":{"type":"forbidden"}}},"mcms"]]}`)
				return
			}
			if !ignore.Load() {
				suspended.Store(strings.Contains(string(call[1]), "disabledPermissions"))
			}
			fmt.Fprint(w, `{"methodResponses":[["x:Account/set",{"updated":{"a":null}},"mcms"]]}`)
		default:
			t.Errorf("unexpected call %s", call[0])
		}
	}))
	defer upstream.Close()
	core, err := domaincore.New(upstream.URL, "test", "test")
	if err != nil {
		t.Fatal(err)
	}
	sessions := auth.New(pool)
	if err := sessions.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if err := ops.New(pool).Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if err := domain.MigrateMailboxAccess(ctx, pool); err != nil {
		t.Fatal(err)
	}
	dir, err := domain.NewDirectory(ctx, pool, core, "mx.example.org", "", "service@example.org", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := dir.Close(ctx); err != nil {
			t.Error(err)
		}
	}()
	if _, err := pool.Exec(ctx, `INSERT INTO mcms_managed_domain(id,name,enabled,records) VALUES ('d','example.org',true,'[]')`); err != nil {
		t.Fatal(err)
	}
	var uid string
	if err := pool.QueryRow(ctx, `INSERT INTO mcms_managed_mailbox(address,domain_id,account_id,used_bytes,aliases)
        VALUES ($1,'d','a',42,'[{"address":"alias@example.org","enabled":true}]') RETURNING mailbox_uid`, address).Scan(&uid); err != nil {
		t.Fatal(err)
	}
	if !validMailboxUID(uid) {
		t.Fatal("managed uid rejected")
	}
	const send = `INSERT INTO mcms_sent_message(id,mailbox_uid,mailbox_id,from_address,status,subject) VALUES ($1,$2,$3,'alias@example.org',$4,'preserved')`
	if _, err := pool.Exec(ctx, send, "old", uid, address, "sent"); err != nil {
		t.Fatal(err)
	}
	login := func(token string) error {
		var version int64
		if err := pool.QueryRow(ctx, `SELECT cred_version FROM mcms_managed_mailbox WHERE mailbox_uid=$1`, uid).Scan(&version); err != nil {
			return err
		}
		return sessions.CreateSession(ctx, auth.SessionRecord{AuthSource: auth.Mailbox, Username: address, TokenHash: auth.TokenHash(token), Role: auth.Member, MailboxBindings: map[string]string{address: uid}, CredVersion: version, ExpiresAt: time.Now().Add(time.Hour)})
	}
	check := func(want domain.MailboxAccess) {
		t.Helper()
		got, err := dir.MailboxAccesses(ctx, []string{uid})
		if err != nil || got[uid] != want {
			t.Fatalf("got %v want %s: %v", got, want, err)
		}
		var preserved bool
		err = pool.QueryRow(ctx, `SELECT EXISTS(SELECT FROM mcms_managed_mailbox m JOIN mcms_sent_message s USING(mailbox_uid)
            WHERE m.mailbox_uid=$1 AND m.account_id='a' AND m.used_bytes=42 AND NOT m.cred_reset_pending
            AND m.aliases->0->>'address'='alias@example.org' AND s.id='old' AND s.subject='preserved' AND s.deleted_at IS NULL)`, uid).Scan(&preserved)
		if err != nil || !preserved {
			t.Fatal("history or mailbox changed", err)
		}
	}
	assertBlocked := func(err error) {
		t.Helper()
		var problem *pgconn.PgError
		if !errors.As(err, &problem) || problem.Code != "42501" {
			t.Fatalf("expected suspension guard, got %v", err)
		}
	}
	check(domain.MailboxEnabled)
	if err := dir.SetMailboxEnabled(ctx, address, "stale", false); !errors.Is(err, domain.ErrChanged) {
		t.Fatal(err)
	}
	suspended.Store(true)
	if err := dir.SetMailboxEnabled(ctx, address, uid, true); !errors.Is(err, domaincore.ErrMailboxPolicy) {
		t.Fatal(err)
	}
	if writes.Load() != 0 {
		t.Fatal("changed an externally restricted account")
	}
	suspended.Store(false)
	reject.Store(true)
	if err := dir.SetMailboxEnabled(ctx, address, uid, false); !errors.Is(err, domaincore.ErrInvalidRequest) {
		t.Fatal(err)
	}
	check(domain.MailboxEnabled)
	reject.Store(false)
	if err := login("before"); err != nil {
		t.Fatal(err)
	}
	ignore.Store(true)
	if err := dir.SetMailboxEnabled(ctx, address, uid, false); !errors.Is(err, domain.ErrPartialMutation) {
		t.Fatal(err)
	}
	check(domain.MailboxPending)
	if _, err := sessions.CheckSession(ctx, "before"); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatal("old session remained valid", err)
	}
	assertBlocked(login("pending"))
	ignore.Store(false)
	for range 2 {
		if err := dir.SetMailboxEnabled(ctx, address, uid, false); err != nil {
			t.Fatal(err)
		}
		if err := domain.MigrateMailboxAccess(ctx, pool); err != nil {
			t.Fatal(err)
		}
		check(domain.MailboxDisabled)
	}
	assertBlocked(login("during"))
	_, err = pool.Exec(ctx, send, "during", uid, address, "pending")
	assertBlocked(err)
	for range 2 {
		if err := dir.SetMailboxEnabled(ctx, address, uid, true); err != nil {
			t.Fatal(err)
		}
		check(domain.MailboxEnabled)
	}
	if writes.Load() != 4 {
		t.Fatalf("unexpected update count %d", writes.Load())
	}
	if err := login("after"); err != nil {
		t.Fatal(err)
	}
	if _, err := sessions.CheckSession(ctx, "before"); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatal("old session revived", err)
	}
	if _, err := pool.Exec(ctx, send, "after", uid, address, "pending"); err != nil {
		t.Fatal(err)
	}
}
