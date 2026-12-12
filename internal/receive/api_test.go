package receive

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"mcms/internal/auth"
	"mcms/internal/domain"
	"mcms/internal/inbox"
	"mcms/internal/integration"
	"mcms/internal/ops"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"slices"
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

func TestMailboxListPages(t *testing.T) {
	api := &API{Config: receiveconfig.Config{Mailboxes: []receiveconfig.Mailbox{{Address: "z@example.org"}, {Address: "a@example.org"}, {Address: "b@other.org"}, {Address: "hidden@private.org"}}}}
	router := chi.NewRouter()
	api.Register(router)
	ids := []string{"z@example.org", "a@example.org", "b@other.org"}
	uids := map[string]string{}
	for _, id := range ids {
		uids[id] = "static:" + id
	}
	installTestSession(api, "member", session{user: receiveconfig.User{Name: "member", Mailboxes: ids}, MailboxUIDs: uids, expires: time.Now().Add(time.Hour)})
	for _, tc := range []struct {
		query       string
		code, total int
		more        bool
		ids         []string
	}{
		{"", 200, 3, false, []string{"a@example.org", "b@other.org", "z@example.org"}},
		{"?domain=EXAMPLE.ORG&limit=1", 200, 2, true, []string{"a@example.org"}},
		{"?q=ExAmPle&offset=1&sort=recent", 200, 2, false, []string{"z@example.org"}},
		{"?unreadOnly=true", 200, 0, false, []string{}},
		{"?offset=200", 200, 3, false, []string{}},
		{"?sort=invalid", 400, 0, false, nil}, {"?limit=0", 400, 0, false, nil}, {"?limit=201", 400, 0, false, nil}, {"?offset=-1", 400, 0, false, nil}, {"?limit=", 400, 0, false, nil},
	} {
		req := httptest.NewRequest("GET", "/api/v1/mailboxes"+tc.query, nil)
		req.AddCookie(&http.Cookie{Name: "mcms_session", Value: "member"})
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		if w.Code != tc.code {
			t.Fatal(tc.query, w.Code, w.Body.String())
		}
		if tc.code != 200 {
			continue
		}
		var result struct {
			Mailboxes                          []mailboxSummary
			Domains                            []domainSummary
			Total, TotalAll, DefaultQuotaBytes int
			HasMore                            bool
			Summary                            map[string]int64
		}
		if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, b := range result.Mailboxes {
			got = append(got, b.ID)
		}
		if result.Mailboxes == nil || !slices.Equal(got, tc.ids) || result.Total != tc.total || result.TotalAll != 3 || result.HasMore != tc.more || result.Summary["mailboxCount"] != 3 || !slices.Equal(result.Domains, []domainSummary{{Name: "example.org", Count: 2}, {Name: "other.org", Count: 1}}) {
			t.Fatalf("%s: %s", tc.query, w.Body.String())
		}
	}
}
func TestMailboxExactAndManagedScope(t *testing.T) {
	const external = "a@external.test"
	const first = "b@managed.test"
	const second = "c@managed.test"
	api := &API{Config: receiveconfig.Config{Mailboxes: []receiveconfig.Mailbox{{Address: external}, {Address: first}, {Address: second}, {Address: "hidden@external.test"}}}}
	router := chi.NewRouter()
	api.Register(router)
	api.sessions[sha256.Sum256([]byte("operator"))] = session{
		identity: auth.SessionRecord{Role: auth.DomainAdmin, AuthSource: auth.DBUser, UserID: "operator", DomainGrants: []string{"managed.test"}},
		user:     receiveconfig.User{Name: "operator"}, MailboxUIDs: map[string]string{external: "static:" + external}, expires: time.Now().Add(time.Hour),
	}
	for _, tc := range []struct {
		query string
		want  []string
		total int
		more  bool
	}{
		{"limit=1", []string{external}, 3, true},
		{"managed=true&limit=1", []string{first}, 2, true},
		{"managed=true&limit=1&offset=1", []string{second}, 2, false},
		{"managed=true&address=+B%40MANAGED.TEST+", []string{first}, 1, false},
		{"address=a%40external.test", []string{external}, 1, false},
		{"managed=true&address=a%40external.test", []string{}, 0, false},
		{"address=hidden%40external.test", []string{}, 0, false},
		{"address=managed.test", []string{}, 0, false},
	} {
		r := httptest.NewRequest("GET", "/api/v1/mailboxes?"+tc.query, nil)
		r.AddCookie(&http.Cookie{Name: "mcms_session", Value: "operator"})
		w := httptest.NewRecorder()
		router.ServeHTTP(w, r)
		var got struct {
			Mailboxes       []mailboxSummary
			Total, TotalAll int
			Summary         struct{ MailboxCount int }
			Domains         []domainSummary
			HasMore         bool
		}
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &got) != nil || got.Mailboxes == nil || len(got.Mailboxes) != len(tc.want) || got.Total != tc.total || got.TotalAll != tc.total || got.Summary.MailboxCount != tc.total || got.HasMore != tc.more {
			t.Fatalf("%s: %s", tc.query, w.Body.String())
		}
		for i, id := range tc.want {
			if got.Mailboxes[i].ID != id {
				t.Fatalf("%s: got %s, want %s", tc.query, got.Mailboxes[i].ID, id)
			}
		}
		if strings.HasPrefix(tc.query, "managed=true&limit") && !slices.Equal(got.Domains, []domainSummary{{Name: "managed.test", Count: 2}}) {
			t.Fatalf("%s facets: %+v", tc.query, got.Domains)
		}
	}
}

func TestMailboxAliasAuthority(t *testing.T) {
	ctx := t.Context()
	pool := openAPITestDB(t)
	dir, err := domain.NewDirectory(ctx, pool, nil, "mx.a.test", "", "", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	api := API{Directory: dir, Store: inbox.New(pool), Ops: ops.New(pool), Integrations: integration.New(pool)}
	for _, migrate := range []func(context.Context) error{api.Store.Migrate, api.Ops.Migrate, api.Integrations.Migrate} {
		if err := migrate(ctx); err != nil {
			t.Fatal(err)
		}
	}
	ln, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	if _, err := pool.Exec(ctx, `INSERT INTO mcms_outbound_relay(id,name,host,port,security) VALUES('smtp','test','127.0.0.1',$1,'plain')`, ln.Addr().(*net.TCPAddr).Port); err != nil {
		t.Fatal(err)
	}
	const addr = "support@a.test"
	var uid string
	if _, err := pool.Exec(ctx, `INSERT INTO mcms_managed_domain(id,name,enabled,records) VALUES ('a','a.test',true,'[]'); INSERT INTO mcms_managed_mailbox(address,domain_id,account_id) VALUES ('other@a.test','a','other')`); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, `INSERT INTO mcms_managed_mailbox(address,domain_id,account_id,aliases) VALUES ($1,'a','support','[{"address":"help@b.test","enabled":true}]') RETURNING mailbox_uid`, addr).Scan(&uid); err != nil {
		t.Fatal(err)
	}
	router := chi.NewRouter()
	api.Register(router)
	for _, name := range []string{"member", "mailbox", "domain", "restricted key", "unrestricted key"} {
		t.Run(name, func(t *testing.T) {
			restricted := name == "domain" || name == "restricted key"
			var domains []string
			if restricted {
				domains = []string{"a.test"}
			}
			prefix, token := "/api/v1", ""
			if strings.HasSuffix(name, "key") {
				k, err := api.Integrations.CreateKey(ctx, integration.CreateKeyInput{Name: name, Scopes: []string{"messages:send", "mailboxes:read"}, AllowedDomains: domains})
				if err != nil {
					t.Fatal(err)
				}
				prefix, token = "/open/v1", k.Token
			} else {
				rec := auth.SessionRecord{Username: name, UserID: name, Role: auth.Member, AuthSource: auth.DBUser, MailboxBindings: map[string]string{addr: uid}, ExpiresAt: time.Now().Add(time.Hour)}
				if name == "mailbox" {
					rec.Username, rec.AuthSource, rec.CredVersion = addr, auth.Mailbox, 1
				}
				if name == "domain" {
					rec.Role, rec.DomainGrants = auth.DomainAdmin, domains
				}
				api.sessions[sha256.Sum256([]byte(name))] = sessionFromRecord(rec)
			}
			request := func(path, body string) *httptest.ResponseRecorder {
				method := "GET"
				if body != "" {
					method = "POST"
				}
				r := httptest.NewRequest(method, prefix+path, strings.NewReader(body))
				r.Header.Set("Content-Type", "application/json")
				if token != "" {
					r.Header.Set("Authorization", "Bearer "+token)
				} else {
					r.AddCookie(&http.Cookie{Name: "mcms_session", Value: name})
				}
				w := httptest.NewRecorder()
				router.ServeHTTP(w, r)
				return w
			}
			for _, q := range []string{"", "?q=help", "?address=support@a.test&limit=1"} {
				w := request("/mailboxes"+q, "")
				var p struct {
					Total, TotalAll int
					Summary         inbox.MailboxTotals
					Domains         []domainSummary
				}
				if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &p) != nil || strings.Contains(w.Body.String(), "help@b.test") == restricted {
					t.Fatal(q, w.Code, w.Body)
				}
				if q == "?q=help" && (p.Total == 0) != restricted {
					t.Fatal(w.Body)
				}
				if strings.Contains(q, "address=") && (p.TotalAll != 1 || p.Summary.MailboxCount != 1 || len(p.Domains) != 1 || p.Domains[0].Count != 1) {
					t.Fatal(w.Body)
				}
			}
			if token == "" {
				if w := request("/send/capabilities", ""); w.Code != 200 || strings.Contains(w.Body.String(), "b.test") == restricted {
					t.Fatal(w.Code, w.Body)
				}
			}
			send := func() *httptest.ResponseRecorder {
				return request("/messages/send", `{"fromMailbox":"support@a.test","fromAddress":"help@b.test","to":["to@other.test"],"subject":"test"}`)
			}
			if restricted {
				if w := send(); w.Code != 403 {
					t.Fatal(w.Code, w.Body)
				}
				return
			}
			done := make(chan *httptest.ResponseRecorder, 1)
			go func() { done <- send() }()
			ln.SetDeadline(time.Now().Add(5 * time.Second))
			conn, err := ln.Accept()
			if err != nil {
				select {
				case w := <-done:
					t.Fatal(w.Code, w.Body)
				default:
					t.Fatal(err)
				}
			}
			defer conn.Close()
			acceptAliasMail(t, conn, "help@b.test")
			if w := <-done; w.Code != 200 {
				t.Fatal(w.Code, w.Body)
			}
		})
	}
}

func TestMailboxListRejectsReplacementStats(t *testing.T) {
	pool := openAPITestDB(t)
	ctx := t.Context()
	index := inbox.New(pool)
	if err := domain.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	if err := index.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	const box = "box@test.org"
	api := &API{Store: index, Config: receiveconfig.Config{Mailboxes: []receiveconfig.Mailbox{{Address: box}}}}
	r := chi.NewRouter()
	api.Register(r)
	installTestSession(api, "member", session{user: receiveconfig.User{Name: "member", Mailboxes: []string{box}}, MailboxUIDs: map[string]string{box: "static:" + box}, expires: time.Now().Add(time.Hour)})
	request := func(want int) {
		t.Helper()
		req := httptest.NewRequest("GET", "/api/v1/mailboxes", nil)
		req.AddCookie(&http.Cookie{Name: "mcms_session", Value: "member"})
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		if w.Code != want {
			t.Fatal(w.Code, w.Body.String())
		}
	}
	request(200)
	if _, err := pool.Exec(ctx, `INSERT INTO mcms_static_mailbox(address,account_id,mailbox_uid) VALUES ($1,'replacement','new-uid')`, box); err != nil {
		t.Fatal(err)
	}
	request(409)
}

func TestDomainPatchNullPresence(t *testing.T) {
	for _, body := range []string{`{"enabled":null,"defaultQuotaBytes":0}`, `{"catchAll":null,"defaultQuotaBytes":null}`, `{"enabled":true,"catchAll":null}`} {
		r := httptest.NewRequest("PATCH", "/", strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		new(API).updateDomain(w, r)
		if w.Code != 400 {
			t.Fatal(body, w.Code)
		}
	}
}

func TestMailboxListOrdering(t *testing.T) {
	now := time.Now()
	past := now.Add(-time.Hour)
	boxes := []mailboxSummary{{Address: "a", UsedBytes: 200}, {Address: "b", UsedBytes: 60, QuotaBytes: 100, LastReceivedAt: &past, UnreadCount: 3}, {Address: "c", UsedBytes: 90, QuotaBytes: 200, LastReceivedAt: &now, UnreadCount: 3}, {Address: "d", UsedBytes: 120, QuotaBytes: 200, Description: "SALES", Aliases: []domain.MailboxAlias{{Address: "Info@example.org"}}}}
	for _, tc := range []struct{ order, want string }{{"usage", "dbca"}, {"unread", "bcad"}, {"recent", "cbad"}, {"address", "abcd"}} {
		sorted := slices.Clone(boxes)
		slices.SortFunc(sorted, (mailboxPage{order: tc.order}).compare)
		got := ""
		for _, b := range sorted {
			got += b.Address
		}
		if got != tc.want {
			t.Fatal(tc.order, got)
		}
	}
	for _, term := range []string{"sales", "info"} {
		if !(mailboxPage{term: term}).matches(boxes[3]) {
			t.Fatal(term)
		}
	}
}
func TestMailboxDefaultsAndCreation(t *testing.T) {
	pool := openAPITestDB(t)
	ctx := t.Context()
	store := inbox.New(pool)
	if err := store.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	dir, failUpstream, created, deleted := aliasTestDirectory(t, pool)
	api := &API{Directory: dir, Store: store, Ops: ops.New(pool)}
	if err := api.Ops.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	router := chi.NewRouter()
	api.Register(router)
	admin := session{identity: auth.SessionRecord{Role: auth.SuperAdmin, AuthSource: auth.DBUser, UserID: "root", TokenHash: "root"}, user: receiveconfig.User{Name: "root", Admin: true}, expires: time.Now().Add(time.Hour)}
	api.sessions[sha256.Sum256([]byte("root"))] = admin
	scoped := session{identity: auth.SessionRecord{Role: auth.DomainAdmin, AuthSource: auth.DBUser, UserID: "scoped", TokenHash: "scoped", DomainGrants: []string{"allowed.test"}}, user: receiveconfig.User{Name: "scoped"}, expires: admin.expires}
	api.sessions[sha256.Sum256([]byte("scoped"))] = scoped
	request := func(method, path, token, key, body string, status int) string {
		t.Helper()
		req := httptest.NewRequest(method, "/api/v1/admin/"+path, strings.NewReader(body))
		req.AddCookie(&http.Cookie{Name: "mcms_session", Value: token})
		req.Header.Set("Content-Type", "application/json")
		if key != "" {
			req.Header.Set("X-MCMS-Session-Key", key)
		}
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		if w.Code != status {
			t.Fatalf("%s %s: %d %s", method, path, w.Code, w.Body.String())
		}
		return w.Body.String()
	}
	const defaults = "mailbox-defaults"
	const policy = `{"defaultQuotaBytes":4096}`
	request("PUT", defaults, "root", "stale", policy, 409)
	var reason string
	if err := pool.QueryRow(ctx, `SELECT metadata->>'reason' FROM mcms_audit_log WHERE action='mailbox.defaults.update'`).Scan(&reason); err != nil || reason != "session_changed" {
		t.Fatal(reason, err)
	}
	request("PUT", defaults, "scoped", scoped.publicKey(), policy, 403)
	request("PUT", defaults, "root", admin.publicKey(), `{"defaultQuotaBytes":-1}`, 400)
	request("PUT", defaults, "root", admin.publicKey(), policy, 200)
	if body := request("GET", defaults, "scoped", "", "", 200); !strings.Contains(body, `"defaultQuotaBytes":4096`) {
		t.Fatal(body)
	}
	const dom = "domains/dom_allowed"
	request("PATCH", dom, "scoped", "", `{"defaultQuotaBytes":0,"enabled":true}`, 400)
	request("PATCH", "domains/dom_forbidden", "scoped", "", policy, 403)
	for _, tc := range []struct {
		patch string
		want  int64
	}{{`{"defaultQuotaBytes":0}`, 0}, {`{"defaultQuotaBytes":99}`, 99}, {`{"defaultQuotaBytes":null}`, 4096}} {
		request("PATCH", dom, "scoped", "", tc.patch, 200)
		e, err := dir.FindDomainByName(ctx, "allowed.test")
		if err != nil || e.EffectiveDefaultQuotaBytes != tc.want || (e.DefaultQuotaBytes == nil) != (tc.want == 4096) {
			t.Fatal(e, err)
		}
	}
	create := func(name, extra string, status int) string {
		return request("POST", dom+"/mailboxes", "root", "", `{"localPart":"`+name+`","password":"valid-passphrase"`+extra+`}`, status)
	}
	note := strings.Repeat("字", 125)
	body := create("inherit", `,"description":" `+note+` "`, 201)
	if !strings.Contains(body, `"quotaBytes":4096`) || !strings.Contains(body, `"description":"`+strings.Repeat("字", 120)+`"`) {
		t.Fatal(body)
	}
	body = create("unlimited", `,"quotaBytes":0`, 201)
	if !strings.Contains(body, `"quotaBytes":0`) {
		t.Fatal(body)
	}
	create("invalid", `,"quotaBytes":10995116277761`, 400)
	failUpstream.Store(true)
	create("rollback", "", 502)
	if created.Load() != 3 || deleted.Load() != 1 {
		t.Fatal(created.Load(), deleted.Load())
	}
}
