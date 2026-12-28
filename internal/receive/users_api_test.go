package receive

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/jackc/pgx/v5"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"mcms/internal/auth"
	"mcms/internal/domain"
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
		api.WebHost = "mail.console.test"
		api.SMTPProbeAddr = "stalwart:25"
		api.ProbeMXTLS = func(_ context.Context, addr, host string) domain.MXTLSReport {
			if addr != "stalwart:25" {
				t.Fatal("unexpected probe destination", addr)
			}
			return domain.MXTLSReport{MXHost: host, Status: "ok", Subject: api.WebHost, DNSNames: []string{api.WebHost, "mx1.example.test"}}
		}
		r := chi.NewRouter()
		api.Register(r)
		return r
	}
	router := restart()
	request := func(cookie *http.Cookie, method, path, body string, status int, keys ...string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, "/api/v1"+path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		for _, key := range keys {
			req.Header.Add("X-MCMS-Session-Key", key)
		}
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
	t.Run("dynamic ingress", func(t *testing.T) {
		const path = "/admin/ingress"
		var scoped map[string]any
		if err := json.Unmarshal(request(admin, "GET", path, "", 200).Body.Bytes(), &scoped); err != nil || len(scoped) != 4 {
			t.Fatal(scoped, err)
		}
		for _, field := range []string{"effectiveMxHost", "effectiveAddresses", "ipSource", "updatedAt"} {
			if _, ok := scoped[field]; !ok {
				t.Fatal(field, scoped)
			}
		}
		key := auth.TokenHash("session:" + auth.TokenHash(super.Value))
		for method, endpoint := range map[string]string{"PUT": path, "POST": path + "/detect"} {
			for _, keys := range [][]string{nil, {"wrong"}} {
				w := request(super, method, endpoint, "{}", 409, keys...)
				if !strings.Contains(w.Body.String(), `"code":"session_changed"`) {
					t.Fatal(w.Body.String())
				}
			}
		}
		request(super, "GET", path, "", 200)
		request(admin, "PUT", path, "{}", 403)
		request(admin, "POST", path+"/detect", "{}", 403)
		for _, body := range []string{`{"ipMode":"manual","manualAddresses":"8.8.8.8,bad"}`, `{"ipMode":"manual","manualAddresses":"fe80::1%eth0"}`, `{"mxHost":"not/valid","ipMode":"auto"}`, `{"ipMode":"invalid"}`, `{"unknown":1,"ipMode":"auto"}`} {
			request(super, "PUT", path, body, 400, key)
		}
		for _, address := range []string{"", ", ,", "0.0.0.0", "::", "224.0.0.1", "255.255.255.255", "127.0.0.1", "fe80::1%eth0"} {
			request(super, "PUT", path, `{"ipMode":"manual","manualAddresses":"`+address+`"}`, 400, key)
		}
		request(super, "PUT", path, `{"ipMode":"manual","mxHost":"mx.ingress.test","manualAddresses":"8.8.8.8"}`, 200, key)
		for _, tc := range []struct {
			cookie      *http.Cookie
			query, host string
		}{
			{super, "", "mx.ingress.test"}, {admin, "", "mx.ingress.test"}, {super, "?host=mx2.example.test", "mx2.example.test"},
		} {
			var report map[string]any
			if err := json.Unmarshal(request(tc.cookie, "GET", path+"/tls"+tc.query, "", 200).Body.Bytes(), &report); err != nil {
				t.Fatal(err)
			}
			if report["mxHost"] != tc.host || report["effectiveAddresses"] != "8.8.8.8" || report["status"] != "ok" {
				t.Fatal(report)
			}
			if tc.cookie == super {
				if report["webHost"] != "mail.console.test" || report["subject"] != "mail.console.test" || !reflect.DeepEqual(report["dnsNames"], []any{"mail.console.test", "mx1.example.test"}) {
					t.Fatal(report)
				}
			} else {
				for _, field := range []string{"webHost", "subject", "dnsNames"} {
					if _, present := report[field]; present {
						t.Fatalf("domain admin received %s: %v", field, report)
					}
				}
			}
		}
		request(super, "GET", path+"/tls?host=bad%20host!", "", 400)
		request(super, "PUT", path, `{"ipMode":"auto","expectedUpdatedAt":"2000-01-01T00:00:00Z"}`, 409, key)
		dir.IPDetector = func(context.Context) domain.IPProbe { return domain.IPProbe{} }
		request(super, "POST", path+"/detect", "{}", 502, key)
		dir.IPDetector = func(context.Context) domain.IPProbe {
			return domain.IPProbe{Addresses: []netip.Addr{netip.MustParseAddr("9.9.9.9")}}
		}
		request(super, "POST", path+"/detect", "{}", 200, key)
		for _, id := range []string{"dom_allowed", "dom_forbidden"} {
			w := request(super, "GET", "/admin/domains/"+id+"/dns", "", 200)
			if !strings.Contains(w.Body.String(), `"value":"8.8.8.8"`) || !strings.Contains(w.Body.String(), `"value":"10 mx.ingress.test."`) {
				t.Fatal(w.Body.String())
			}
		}
		// Make only the ingress store unavailable, leaving the audit store writable.
		if _, err := pool.Exec(ctx, `ALTER TABLE mcms_ingress_settings RENAME TO unavailable_ingress`); err != nil {
			t.Fatal(err)
		}
		request(super, "PUT", path, `{"ipMode":"auto"}`, 500, key)
		request(super, "POST", path+"/detect", "{}", 500, key)
		if _, err := pool.Exec(ctx, `ALTER TABLE unavailable_ingress RENAME TO mcms_ingress_settings`); err != nil {
			t.Fatal(err)
		}
		for _, check := range [][2]string{{"ingress.update", "database_error"}, {"ingress.detect_ip", "database_error"}, {"ingress.update", "invalid_request"}, {"ingress.detect_ip", "detection_failed"}, {"ingress.update", "settings_changed"}, {"ingress.update", "session_changed"}, {"ingress.detect_ip", "session_changed"}} {
			var count int
			if err := pool.QueryRow(ctx, `SELECT count(*) FROM mcms_audit_log WHERE action=$1 AND actor='bootstrap' AND ip_address='192.0.2.1' AND status='error' AND metadata->>'reason'=$2`, check[0], check[1]).Scan(&count); err != nil || count == 0 || check[1] == "session_changed" && count != 2 {
				t.Fatal(check, count, err)
			}
		}
		for _, action := range []string{"ingress.update", "ingress.detect_ip"} {
			var ok bool
			if err := pool.QueryRow(ctx, `SELECT EXISTS(SELECT FROM mcms_audit_log WHERE action=$1 AND resource_id='mx.ingress.test')`, action).Scan(&ok); err != nil || !ok {
				t.Fatal(action, err)
			}
		}
	})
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
	request(admin, "POST", "/admin/quarantine/release", `{"items":[{"mailboxId":"x@forbidden.test","mailboxUid":"other","emailId":"1"}]}`, 403)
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
	request(admin, "DELETE", "/admin/mailboxes/"+address+"?mailboxUid=", "", 400)
	request(admin, "DELETE", "/admin/mailboxes/"+address+"?mailboxUid=a&mailboxUid=b", "", 400)
	request(admin, "DELETE", "/admin/mailboxes/"+address+"?mailboxUid=stale", "", 409)
	check(true)
	request(admin, "DELETE", "/admin/mailboxes/"+address+"?mailboxUid="+rec.MailboxUID, "", 200)
	makeBox()
	request(admin, "DELETE", "/admin/mailboxes/"+address+"?mailboxUid="+rec.MailboxUID, "", 409)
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

func TestIngressTLSConcurrentProbeLimit(t *testing.T) {
	dir, _, _, _ := aliasTestDirectory(t, openAPITestDB(t))
	entered := make(chan struct{}, 3)
	release := make(chan struct{})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	api := API{Directory: dir, ProbeMXTLS: func(ctx context.Context, _, host string) domain.MXTLSReport {
		entered <- struct{}{}
		select {
		case <-release:
		case <-ctx.Done():
		}
		return domain.MXTLSReport{MXHost: host}
	}}
	request := func() <-chan *httptest.ResponseRecorder {
		result := make(chan *httptest.ResponseRecorder, 1)
		go func() {
			w := httptest.NewRecorder()
			api.getIngressTLS(w, httptest.NewRequestWithContext(ctx, http.MethodGet, "/api/v1/admin/ingress/tls", nil))
			result <- w
		}()
		return result
	}
	first, second := request(), request()
	for range 2 {
		select {
		case <-entered:
		case <-time.After(5 * time.Second):
			t.Fatal("two concurrent requests did not reach the probe")
		}
	}
	select {
	case w := <-request():
		if w.Code != http.StatusTooManyRequests || w.Header().Get("Retry-After") != "2" || !strings.Contains(w.Body.String(), "证书检测请求过多，请稍后重试") {
			t.Fatalf("unexpected limit response: %d %v %s", w.Code, w.Header(), w.Body)
		}
	case <-time.After(time.Second):
		t.Fatal("third request waited for a probe slot")
	}
	close(release)
	if (<-first).Code != http.StatusOK || (<-second).Code != http.StatusOK || (<-request()).Code != http.StatusOK {
		t.Fatal("expected admitted probes to succeed and release their slots")
	}
}
