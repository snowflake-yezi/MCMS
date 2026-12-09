package receive

import (
	"encoding/json"
	"errors"
	"github.com/jackc/pgx/v5"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"mcms/internal/auth"
	"mcms/internal/ops"
	"mcms/internal/receiveconfig"
)

func TestPersistentRolesAndMailboxOwnership(t *testing.T) {
	pool := openAPITestDB(t)
	ctx := t.Context()
	dir, _, _, _ := aliasTestDirectory(t, pool)
	store := auth.New(pool)
	if err := store.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	opStore := ops.New(pool)
	if err := opStore.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	const address = "team@allowed.test"
	config := receiveconfig.Config{Users: []receiveconfig.User{{Name: "bootstrap", Hash: receiveconfig.HashPassword("bootstrap-pass"), Admin: true}}, Mailboxes: []receiveconfig.Mailbox{{Address: address}, {Address: "external@forbidden.test"}}}
	restart := func() http.Handler {
		api := API{Config: config, Auth: auth.New(pool), Directory: dir, Ops: opStore}
		r := chi.NewRouter()
		api.Register(r)
		return r
	}
	router := restart()
	request := func(cookie *http.Cookie, method, path, body string, status int) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, "/api/v1"+path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		if cookie != nil {
			req.AddCookie(cookie)
		}
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		if w.Code != status {
			t.Fatalf("%s %s got %d, want %d: %s", method, path, w.Code, status, w.Body.String())
		}
		return w
	}
	sessions := map[string]string{}
	login := func(name, pwd string) *http.Cookie {
		t.Helper()
		body, _ := json.Marshal(map[string]string{"username": name, "password": pwd})
		response := request(nil, "POST", "/login", string(body), 200)
		cookie := response.Result().Cookies()[0]
		keys := func(w *httptest.ResponseRecorder) [2]string {
			var envelope struct {
				User struct{ PrincipalKey, SessionKey string }
			}
			if err := json.Unmarshal(w.Body.Bytes(), &envelope); err != nil {
				t.Fatal(err)
			}
			if len(envelope.User.PrincipalKey) != 64 || len(envelope.User.SessionKey) != 64 || strings.Contains(w.Body.String(), cookie.Value) || strings.Contains(w.Body.String(), config.Users[0].Hash) {
				t.Fatal("missing or unsafe public identity")
			}
			return [2]string{envelope.User.PrincipalKey, envelope.User.SessionKey}
		}
		loginKeys := keys(response)
		sessionKeys := keys(request(cookie, "GET", "/session", "", 200))
		if loginKeys != sessionKeys {
			t.Fatal("login and session identity differ")
		}
		if previous, ok := sessions[loginKeys[0]]; ok && previous == loginKeys[1] {
			t.Fatal("session key reused")
		}
		sessions[loginKeys[0]] = loginKeys[1]
		return cookie
	}
	super := login("BOOTSTRAP", "bootstrap-pass")
	create := func(body string) string {
		t.Helper()
		resp := request(super, "POST", "/admin/users", body, 201)
		var out struct{ User auth.User }
		if err := json.Unmarshal(resp.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		return out.User.ID
	}
	for _, name := range []string{" Bootstrap ", "team@allowed.test"} {
		request(super, "POST", "/admin/users", `{"username":"`+name+`","password":"member-password"}`, 400)
	}
	selfID := create(`{"username":"second-admin","password":"another-password","role":"super_admin"}`)
	self := login("second-admin", "another-password")
	for _, body := range []string{`{"enabled":false}`, `{"role":"member"}`} {
		request(self, "PATCH", "/admin/users/"+selfID, body, 400)
	}
	request(self, "DELETE", "/admin/users/"+selfID, "", 400)
	adminID := create(`{"username":"scoped","password":"domain-password","role":"domain_admin","domainGrants":["allowed.test"]}`)
	admin := login("scoped", "domain-password")
	router = restart()
	info := request(admin, "GET", "/session", "", 200)
	if !strings.Contains(info.Body.String(), `"admin":false`) || !strings.Contains(info.Body.String(), `"domainAdmin":true`) {
		t.Fatal(info.Body.String())
	}
	for _, path := range []string{"/users", "/relays", "/api-keys", "/webhooks", "/logs/audit", "/domains/dom_forbidden/dns", "/domains/dom_forbidden/mailboxes"} {
		request(admin, "GET", "/admin"+path, "", 403)
	}
	for _, path := range []string{"/domains", "/overview"} {
		if w := request(admin, "GET", "/admin"+path, "", 200); strings.Contains(w.Body.String(), "forbidden.test") {
			t.Fatal(w.Body.String())
		}
	}
	request(super, "PATCH", "/admin/users/"+adminID, `{"mailboxGrants":["external@forbidden.test"]}`, 200)
	if w := request(admin, "GET", "/mailboxes", "", 200); !strings.Contains(w.Body.String(), "external@forbidden.test") {
		t.Fatal("missing explicit mailbox grant")
	}
	request(admin, "PATCH", "/admin/mailboxes/external@forbidden.test/settings", `{"description":"test"}`, 403)
	request(admin, "POST", "/admin/domains", "{}", 403)
	request(admin, "DELETE", "/admin/domains/dom_allowed", "", 403)
	request(admin, "POST", "/admin/quarantine/release", `{"items":[{"mailboxId":"x@forbidden.test","id":"1"}]}`, 403)
	makeBox := func() {
		request(admin, "POST", "/admin/domains/dom_allowed/mailboxes", `{"localPart":"team","password":"mailbox-password"}`, 201)
	}
	makeBox()
	request(admin, "PUT", "/admin/mailboxes/"+address+"/aliases", `{"aliases":[{"localPart":"sales","domain":"allowed.test"}]}`, 200)
	request(admin, "PUT", "/admin/mailboxes/"+address+"/aliases", `{"aliases":[{"localPart":"sales","domain":"forbidden.test"}]}`, 403)
	request(admin, "PUT", "/admin/mailboxes/existing@allowed.test/aliases", `{"aliases":[]}`, 403)
	request(admin, "PATCH", "/admin/mailboxes/existing@allowed.test/password", `{"password":"not-permitted"}`, 403)
	request(super, "PUT", "/admin/mailboxes/"+address+"/aliases", `{"aliases":[{"localPart":"private","domain":"forbidden.test"}]}`, 200)
	for _, path := range []string{"/mailboxes", "/send/capabilities"} {
		w := request(admin, "GET", path, "", 200)
		if strings.Contains(w.Body.String(), "private@forbidden.test") || path == "/send/capabilities" && strings.Contains(w.Body.String(), "forbidden.test") {
			t.Fatal(w.Body.String())
		}
	}
	request(admin, "POST", "/messages/send", `{"fromMailbox":"team@allowed.test","fromAddress":"private@forbidden.test"}`, 403)
	if _, err := pool.Exec(ctx, `INSERT INTO mcms_sent_message(id,mailbox_id,mailbox_uid,from_address,status) SELECT 'private',address,mailbox_uid,'private@forbidden.test','sent' FROM mcms_managed_mailbox WHERE address=$1`, address); err != nil {
		t.Fatal(err)
	}
	if w := request(admin, "GET", "/sent", "", 200); strings.Contains(w.Body.String(), "private") {
		t.Fatal(w.Body.String())
	}
	request(admin, "GET", "/sent/private", "", 404)
	request(admin, "DELETE", "/sent/private", "", 404)
	request(super, "GET", "/sent/private", "", 200)
	request(super, "PUT", "/admin/mailboxes/"+address+"/aliases", `{"aliases":[]}`, 200)
	id := create(`{"username":"member","password":"member-password","mailboxGrants":["team@allowed.test"]}`)
	member := login("member", "member-password")
	check := func(contains bool) {
		t.Helper()
		w := request(member, "GET", "/mailboxes", "", 200)
		if strings.Contains(w.Body.String(), address) != contains {
			t.Fatal(w.Body.String())
		}
		if !contains {
			request(member, "GET", "/messages?mailbox="+address, "", 404)
			request(member, "POST", "/messages/send", `{"fromMailbox":"team@allowed.test"}`, 403)
		}
	}
	check(true)
	records, err := dir.ListMailboxRecords(ctx)
	if err != nil {
		t.Fatal(err)
	}
	rec := records[address]
	direct := auth.SessionRecord{AuthSource: auth.Mailbox, Role: auth.Member, Username: address, TokenHash: auth.TokenHash("direct"), CredVersion: rec.CredVersion, MailboxBindings: map[string]string{address: rec.MailboxUID}, ExpiresAt: time.Now().Add(time.Hour)}
	if err := store.CreateSession(ctx, direct); err != nil {
		t.Fatal(err)
	}
	if _, err := store.LoadSession(ctx, "direct"); err != nil {
		t.Fatal(err)
	}
	request(admin, "PATCH", "/admin/mailboxes/"+address+"/password", `{"password":"updated-password"}`, 200)
	if _, err := store.LoadSession(ctx, "direct"); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatal(err)
	}
	direct.TokenHash = auth.TokenHash("stale-login")
	if err := store.CreateSession(ctx, direct); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatal(err)
	}
	request(super, "PATCH", "/admin/users/"+id, `{"displayName":"edited"}`, 200)
	check(true)

	request(super, "PATCH", "/admin/users/"+id, `{"mailboxGrants":[]}`, 200)
	check(false)
	request(super, "PATCH", "/admin/users/"+id, `{"mailboxGrants":["team@allowed.test"]}`, 200)
	check(true)
	request(admin, "DELETE", "/admin/mailboxes/"+address, "", 200)
	makeBox()
	check(false)
	other := login("member", "member-password")
	rotate := func(path, body string) *http.Cookie {
		t.Helper()
		w := request(member, "POST", path, body, 200)
		next := w.Result().Cookies()[0]
		var res struct{ User struct{ SessionKey string } }
		if err := json.Unmarshal(w.Body.Bytes(), &res); err != nil || next.Value == member.Value || res.User.SessionKey != auth.TokenHash("session:"+auth.TokenHash(next.Value)) {
			t.Fatal("incorrect rotated session", err)
		}
		return next
	}
	old := member
	member = rotate("/account/password", `{"currentPassword":"member-password","newPassword":"changed-password"}`)
	request(old, "GET", "/mailboxes", "", 401)
	check(false)
	request(other, "GET", "/mailboxes", "", 401)
	other = login("member", "changed-password")
	old = member
	member = rotate("/account/sessions/revoke-others", "{}")
	request(old, "GET", "/mailboxes", "", 401)
	request(other, "GET", "/mailboxes", "", 401)
	request(super, "PATCH", "/admin/users/"+id+"/password", `{"password":"reset-password"}`, 200)
	request(member, "GET", "/mailboxes", "", 401)
	member = login("member", "reset-password")
	request(super, "PATCH", "/admin/users/"+id, `{"enabled":false}`, 200)
	request(member, "GET", "/mailboxes", "", 401)
	request(super, "PATCH", "/admin/users/"+adminID, `{"domainGrants":[]}`, 200)
	if _, err := pool.Exec(ctx, `INSERT INTO mcms_sent_message(id,mailbox_id,mailbox_uid,from_address,status) VALUES('outside','external@forbidden.test','static:external@forbidden.test','external@forbidden.test','sent')`); err != nil {
		t.Fatal(err)
	}
	request(admin, "GET", "/sent/outside", "", 404)
	request(admin, "DELETE", "/sent/outside", "", 404)
	request(super, "GET", "/sent/outside", "", 200)
	request(admin, "GET", "/admin/domains/dom_allowed/dns", "", 403)
	request(super, "POST", "/admin/users/"+adminID+"/revoke-sessions", "{}", 200)
	request(admin, "GET", "/admin/domains", "", 401)
	request(super, "DELETE", "/admin/users/"+id, "", 200)
	request(super, "GET", "/admin/users", "", 200)
	for _, action := range []string{"user.create", "user.update", "user.password.reset", "user.sessions.revoke", "user.delete", "account.password.change"} {
		var found bool
		if err := pool.QueryRow(ctx, `SELECT EXISTS(SELECT FROM mcms_audit_log WHERE action=$1 AND resource_id=$2)`, action, id).Scan(&found); err != nil || !found {
			t.Fatalf("missing audit %s: %v", action, err)
		}
	}
	var audited bool
	if err := pool.QueryRow(ctx, `SELECT EXISTS(SELECT FROM mcms_audit_log WHERE action='auth.login' AND metadata->>'principalId'=$1 AND metadata->>'authSource'='db_user')`, id).Scan(&audited); err != nil || !audited {
		t.Fatal("missing principal identity", err)
	}
	config.Users[0].Admin = false
	router = restart()
	request(super, "GET", "/admin/users", "", 401)
}
