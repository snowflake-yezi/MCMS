package receive

import (
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"mcms/internal/auth"
	"mcms/internal/ops"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
	"testing/iotest"
	"testing/synctest"
	"time"

	"github.com/go-chi/chi/v5"
	"mcms/internal/receiveconfig"
)

func TestMemberCanOnlyAccessGrantedMailbox(t *testing.T) {
	router := chi.NewRouter()
	api := &API{Config: receiveconfig.Config{Mailboxes: []receiveconfig.Mailbox{{Address: "team@example.org"}, {Address: "private@example.org"}}}}
	api.Register(router)
	token := "member-session"
	installTestSession(api, token, session{MailboxUIDs: map[string]string{"team@example.org": "static:team@example.org"}, user: receiveconfig.User{Name: "member", Mailboxes: []string{"team@example.org"}}, expires: time.Now().Add(time.Hour)})
	for _, test := range []struct {
		path   string
		status int
	}{
		{"/api/v1/mailboxes", 200}, {"/api/v1/messages?mailbox=private%40example.org", 404},
		{"/api/v1/mailboxes/private%40example.org/messages/msg/attachments/blob", 404},
		{"/api/v1/mailboxes/private%40example.org/messages/msg/raw", 404},
		{"/api/v1/mailboxes/team%40example.org/messages/msg", 409},
	} {
		request := httptest.NewRequest(http.MethodGet, test.path, nil)
		request.AddCookie(&http.Cookie{Name: "mcms_session", Value: token})
		response := httptest.NewRecorder()
		router.ServeHTTP(response, request)
		if response.Code != test.status || strings.Contains(response.Body.String(), "private@example.org") {
			t.Fatalf("%s: %d %s", test.path, response.Code, response.Body.String())
		}
	}
	request := httptest.NewRequest(http.MethodPost, "/api/v1/logout", nil)
	request.Header.Set("Sec-Fetch-Site", "cross-site")
	request.AddCookie(&http.Cookie{Name: "mcms_session", Value: token})
	response := httptest.NewRecorder()
	router.ServeHTTP(response, request)
	if response.Code != 403 {
		t.Fatalf("cross-origin logout returned %d", response.Code)
	}
	request = httptest.NewRequest(http.MethodGet, "/api/v1/mailboxes", nil)
	response = httptest.NewRecorder()
	router.ServeHTTP(response, request)
	if response.Code != 401 {
		t.Fatalf("anonymous list returned %d", response.Code)
	}
	for _, path := range []string{"/api/v1/admin/overview", "/api/v1/admin/domains", "/api/v1/admin/domains/id/mailboxes", "/api/v1/admin/registration?name=example.com", "/api/v1/admin/api-keys", "/api/v1/admin/webhooks", "/api/v1/admin/webhook-deliveries"} {
		for _, member := range []bool{false, true} {
			adminReq := httptest.NewRequest(http.MethodGet, path, nil)
			want := http.StatusUnauthorized
			if member {
				adminReq.AddCookie(&http.Cookie{Name: "mcms_session", Value: token})
				want = http.StatusForbidden
			}
			out := httptest.NewRecorder()
			router.ServeHTTP(out, adminReq)
			if out.Code != want {
				t.Fatalf("%s member=%v: %d", path, member, out.Code)
			}
		}
	}
}

func TestAuthWindowsIsolateSourceAndAccount(t *testing.T) {
	api := &API{}
	req := httptest.NewRequest("POST", "/", nil)
	req.RemoteAddr = "127.0.0.1:1234"
	for range 30 {
		api.authFailure(req, " Alice ")
	}
	check := func(ip, name string, want bool) {
		t.Helper()
		req.RemoteAddr = ip
		w := httptest.NewRecorder()
		if got := api.admitAuth(w, req, name); got != want || !got && w.Code != 429 {
			t.Fatal(ip, name, w.Code)
		}
	}
	check("127.0.0.2:42", "ALICE", false)
	check("127.0.0.1:91", "bob", false)
	check("127.0.0.2:42", "bob", true)
	api.failures["stale"] = failureWindow{}
	api.sweep = time.Time{}
	check("127.0.0.2:42", "bob", true)
	if _, ok := api.failures["stale"]; ok {
		t.Fatal("stale window retained")
	}
}

func TestLoginThroughProxy(t *testing.T) {
	hash := receiveconfig.HashPassword("valid")
	for _, trusted := range []bool{true, false} {
		t.Run(fmt.Sprintf("trusted=%t", trusted), func(t *testing.T) {
			api := &API{Config: receiveconfig.Config{Users: []receiveconfig.User{{Name: "bob", Hash: hash, Admin: true}}}}
			if trusted {
				api.TrustedProxies = []netip.Prefix{netip.MustParsePrefix("172.16.0.0/12")}
			}
			api.Register(chi.NewRouter())
			login := func(name, real, forwarded string, want int) {
				t.Helper()
				req := httptest.NewRequest("POST", "/api/v1/login", strings.NewReader(fmt.Sprintf(`{"username":%q,"password":"valid"}`, name)))
				req.RemoteAddr = "172.20.0.2:4444"
				req.Header.Set("Content-Type", "application/json")
				req.Header.Set("X-Real-IP", real)
				req.Header.Set("X-Forwarded-For", forwarded)
				w := httptest.NewRecorder()
				api.login(w, req)
				if w.Code != want {
					t.Fatalf("login %s %s %s: HTTP %d, want %d", name, real, forwarded, w.Code, want)
				}
			}
			for range 30 {
				login("absent", "192.0.2.1", "", 401)
			}
			login("bob", "192.0.2.1", "192.0.2.2", 429)
			want := 429
			if trusted {
				want = 200
			}
			login("bob", "192.0.2.2", "192.0.2.1", want)
			login("bob", "", "192.0.2.1, 192.0.2.2, 172.20.0.3", want)
		})
	}
}

func TestTrustedProxyHostname(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		caddy := netip.MustParseAddr("172.18.0.5")
		gateway := netip.MustParseAddr("172.18.0.1")
		answer := caddy
		calls := 0
		api := &API{TrustedProxyHosts: []string{"caddy"}, LookupIP: func(ctx context.Context, network, host string) ([]netip.Addr, error) {
			if host != "caddy" || network != "ip" {
				t.Errorf("unexpected lookup %s %s", network, host)
			}
			calls++
			return []netip.Addr{answer}, nil
		}}
		api.Register(chi.NewRouter())
		if !api.trusted(caddy) || api.trusted(gateway) || api.trusted(netip.IPv6Loopback()) {
			t.Fatal("unexpected proxy trust")
		}
		synctest.Wait()
		if calls != 1 {
			t.Fatal("repeated DNS query on miss")
		}
		answer = netip.MustParseAddr("172.18.0.6")
		time.Sleep(5 * time.Second)
		if api.trusted(answer) {
			t.Fatal("trusted before resolution")
		}
		synctest.Wait()
		if calls != 2 || !api.trusted(answer) || api.trusted(caddy) {
			t.Fatal("failed to rotate proxy address")
		}
	})
}

func TestAuditUsesTrustedClientIP(t *testing.T) {
	api := &API{Ops: ops.New(openAPITestDB(t)), TrustedProxies: []netip.Prefix{netip.MustParsePrefix("172.18.0.5/32")}}
	if err := api.Ops.Migrate(t.Context()); err != nil {
		t.Fatal(err)
	}
	for peer, want := range map[string]string{"172.18.0.1": "172.18.0.1", "172.18.0.5": "192.0.2.10"} {
		r := httptest.NewRequest("GET", "/", nil)
		r.RemoteAddr = peer + ":44321"
		r.Header.Set("X-Real-IP", "192.0.2.10")
		r.Header.Set("X-Forwarded-For", "192.0.2.99")
		api.audit(r, "operator", "admin", "test", "peer", peer, "", "ok", nil)
		entries, err := api.Ops.ListAudit(t.Context(), "admin", "test", peer, 2)
		if err != nil || len(entries) != 1 || entries[0].IPAddress != want {
			t.Fatalf("peer %s: entries=%v err=%v", peer, entries, err)
		}
	}
}

func TestDownloadAbortsAfterPartialRead(t *testing.T) {
	w := httptest.NewRecorder()
	defer func() {
		if got := recover(); got != http.ErrAbortHandler || w.Body.String() != "partial" {
			t.Fatalf("body=%q panic=%v", w.Body.String(), got)
		}
	}()
	copyDownload(w, io.MultiReader(strings.NewReader("partial"), iotest.ErrReader(io.ErrUnexpectedEOF)))
}

func installTestSession(api *API, token string, s session) {
	api.Config.Users = append(api.Config.Users, s.user)
	s.identity = auth.SessionRecord{AuthSource: auth.ConfigUser, TokenHash: auth.TokenHash(token), TokenVersion: configVersion(s.user)}
	api.sessions[sha256.Sum256([]byte(token))] = s
}
