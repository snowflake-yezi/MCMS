package receive

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"mcms/internal/domain"

	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"mcms/internal/ops"
	"mcms/internal/receiveconfig"
)

func TestSendAPI(t *testing.T) {
	router := chi.NewRouter()
	api := &API{Config: receiveconfig.Config{Mailboxes: []receiveconfig.Mailbox{{Address: "owner@example.org"}}}, Ops: ops.New(nil)}
	api.Register(router)
	token := "mail-session"
	api.sessions[sha256.Sum256([]byte(token))] = session{MailboxUIDs: map[string]string{"owner@example.org": "static:owner@example.org"}, user: receiveconfig.User{Name: "member", Mailboxes: []string{"owner@example.org"}}, expires: time.Now().Add(time.Hour)}
	const send = "/api/v1/messages/send"
	for _, tc := range []struct {
		name, method, path, body string
		member, crossSite        bool
		want                     int
	}{
		{"anonymous send", "POST", send, "{}", false, false, 401},
		{"anonymous capabilities", "GET", "/api/v1/send/capabilities", "", false, false, 401},
		{"anonymous list", "GET", "/api/v1/sent", "", false, false, 401},
		{"anonymous detail", "GET", "/api/v1/sent/msg", "", false, false, 401},
		{"anonymous delete", "DELETE", "/api/v1/sent/msg", "", false, false, 401},
		{"cross-site send", "POST", send, "{}", true, true, 403},
		{"cross-site delete", "DELETE", "/api/v1/sent/msg", "", true, true, 403},
		{"foreign mailbox", "POST", send, `{"fromMailbox":"other@example.org"}`, true, false, 403},
		{"unowned alias", "POST", send, `{"fromAddress":"Other <other@example.org>"}`, true, false, 403},
		{"relay override", "POST", send, `{"relayId":"admin-relay"}`, true, false, 403},
		{"foreign history", "GET", "/api/v1/sent?mailbox=other%40example.org", "", true, false, 404},
		{"invalid limit", "GET", "/api/v1/sent?limit=101", "", true, false, 400},
		{"invalid offset", "GET", "/api/v1/sent?offset=-1", "", true, false, 400},
		{"unknown field", "POST", send, `{"actor":"admin"}`, true, false, 400},
		{"multiple objects", "POST", send, `{} {}`, true, false, 400},
		{"invalid sender", "POST", send, `{"fromAddress":"bad"}`, true, false, 400},
		{"missing recipient", "POST", send, `{"subject":"ok"}`, true, false, 400},
		{"invalid recipient", "POST", send, `{"fromAddress":"Owner <OWNER@example.org>","subject":"ok","to":["bad"]}`, true, false, 400},
		{"injected header", "POST", send, `{"subject":"ok\r\nBcc: other@example.org","to":["to@example.org"]}`, true, false, 400},
		{"large send reader", "POST", send, `{"text":"` + strings.Repeat("a", 17<<10) + `","relayId":"admin-relay"}`, true, false, 403},
		{"ordinary reader limit", "POST", "/api/v1/login", `{"username":"` + strings.Repeat("a", 17<<10) + `"}`, false, false, 400},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
			req.Header.Set("Content-Type", "application/json")
			if tc.member {
				req.AddCookie(&http.Cookie{Name: "mcms_session", Value: token})
			}
			if tc.crossSite {
				req.Header.Set("Sec-Fetch-Site", "cross-site")
			}
			w := httptest.NewRecorder()
			router.ServeHTTP(w, req)
			if w.Code != tc.want {
				t.Fatalf("got %d %s, want %d", w.Code, w.Body.String(), tc.want)
			}
		})
	}
}

func TestMailboxLoginChecksPrimaryAccount(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			_, _ = w.Write([]byte(`{"methodResponses":[["Email/get",{"accountId":"replacement","state":"ok"},"mcms"]]}`))
			return
		}
		_, _ = w.Write([]byte(`{"apiUrl":"/api","downloadUrl":"/{accountId}/{blobId}","primaryAccounts":{"urn:ietf:params:jmap:mail":"replacement"}}`))
	}))
	defer srv.Close()
	old := http.DefaultTransport
	http.DefaultTransport = srv.Client().Transport
	defer func() { http.DefaultTransport = old }()
	api := API{JMAPURL: srv.URL}
	for expected, want := range map[string]bool{"predecessor": false, "replacement": true, "": true} {
		if got := api.mailboxLogin(t.Context(), "owner@example.org", "password", expected); (got == nil) != want {
			t.Fatalf("expected ID %q: got %v", expected, got)
		}
	}
}

func TestRejectTrailingArrayWithoutReadingPayload(t *testing.T) {
	body := strings.NewReader(`{} [` + strings.Repeat(`{},`, 200000) + `]`)
	r := httptest.NewRequest("POST", "/", body)
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	if readLimitedJSON(w, r, &struct{}{}, 1<<20) || w.Code != 400 || body.Len() < 500000 {
		t.Fatalf("status %d, unread %d", w.Code, body.Len())
	}
}

func TestSendReplayResponse(t *testing.T) {
	for _, state := range []string{"sent", "failed", "partial", "pending", "unknown"} {
		w := httptest.NewRecorder()
		audit := sendResponse(w, ops.SentMessage{ID: "receipt", Status: state, ErrorMessage: "delivery detail"}, nil)
		if state == "sent" {
			if w.Code != 200 || audit != "ok" {
				t.Fatal(state, w.Code, audit)
			}
		} else if w.Code != 502 || audit != "error" || !strings.Contains(w.Body.String(), `"error":"delivery detail"`) || !strings.Contains(w.Body.String(), `"id":"receipt"`) {
			t.Fatal(state, w.Code, audit, w.Body.String())
		}
	}
	w := httptest.NewRecorder()
	if sendResponse(w, ops.SentMessage{}, ops.ErrDuplicateClientKey) != "error" || w.Code != 409 {
		t.Fatal(w.Code)
	}
	w = httptest.NewRecorder()
	sentError(w, ops.ErrDeletePending)
	if w.Code != 409 {
		t.Fatal(w.Code)
	}
}

func TestSendAdmission(t *testing.T) {
	var l sendLimiter
	if !l.acquire("a") || !l.acquire("a") || l.acquire("a") || !l.acquire("b") || !l.acquire("c") || l.acquire("d") {
		t.Fatal("admission bounds")
	}
	l.release("a")
	if !l.acquire("d") {
		t.Fatal("slot not released")
	}
	for _, u := range []string{"a", "b", "c", "d"} {
		l.release(u)
	}
	if l.total != 0 || len(l.users) != 0 {
		t.Fatal("leaked admission")
	}
}
func TestAuthorizedSenderDomains(t *testing.T) {
	records := map[string]domain.MailboxRecord{"a@example.org": {Aliases: []domain.MailboxAlias{{Address: "user@alias.org", Enabled: true}, {Address: "disabled@private.org"}}}, "foreign@other.org": {Aliases: []domain.MailboxAlias{{Address: "user@secret.org", Enabled: true}}}}
	if got := senderDomains([]string{"a@example.org"}, records); !slices.Equal(got, []string{"example.org", "alias.org"}) {
		t.Fatal(got)
	}
}

func TestManagedMailboxSessionBinding(t *testing.T) {
	const addr = "team@example.org"
	api := &API{Config: receiveconfig.Config{Mailboxes: []receiveconfig.Mailbox{{Address: addr}}}, Clients: map[string]clientEntry{}}
	router := chi.NewRouter()
	api.Register(router)
	ctx, cancel := context.WithCancel(t.Context())
	cancel() // workers exit before syncing
	api.JMAPURL = "https://localhost/jmap"
	reconcile := api.ManagedClients(ctx, "sync", "password")
	records := map[string]domain.MailboxRecord{addr: {MailboxUID: "first", AccountID: "acct-first"}}
	reconcile(records)
	oldClient := api.client(addr)
	if oldClient == nil {
		t.Fatal("missing client")
	}
	key := sha256.Sum256([]byte("bound"))
	active := session{user: receiveconfig.User{Name: "member", Mailboxes: []string{addr}}, MailboxUIDs: map[string]string{addr: "first"}, expires: time.Now().Add(time.Hour)}
	api.sessions[key] = active
	if !api.bindingsMatch(active, records) || api.bindingsMatch(active, nil) {
		t.Fatal("managed row must exist even for a configured address")
	}
	for _, path := range []string{"/api/v1/messages", "/api/v1/sent", "/api/v1/sent/id", "/api/v1/send/capabilities", "/api/v1/messages/send"} {
		method := "GET"
		if strings.HasSuffix(path, "/send") {
			method = "POST"
		}
		r := httptest.NewRequest(method, path, nil)
		r.AddCookie(&http.Cookie{Name: "mcms_session", Value: "bound"})
		w := httptest.NewRecorder()
		router.ServeHTTP(w, r)
		if w.Code != 403 {
			t.Fatalf("%s: %d", path, w.Code)
		}
	}
	records[addr] = domain.MailboxRecord{MailboxUID: "replacement", AccountID: "acct-replacement"}
	reconcile(records)
	if api.clientForUID(addr, "first") != nil || api.clientForUID(addr, "replacement") == nil {
		t.Fatal("client lookup ignored incarnation")
	}
	if _, ok := api.sessions[key]; ok || api.client(addr) == oldClient {
		t.Fatal("replacement retained stale session or client")
	}
	// Legacy managed row with empty AccountID must NOT publish an unpinned client.
	records[addr] = domain.MailboxRecord{MailboxUID: "unpinned", AccountID: ""}
	reconcile(records)
	if api.client(addr) != nil || api.clientForUID(addr, "unpinned") != nil {
		t.Fatal("published unpinned client for managed row with empty AccountID")
	}
}

type deadlineRecorder struct {
	*httptest.ResponseRecorder
	deadlines []time.Time
}

func (w *deadlineRecorder) SetReadDeadline(d time.Time) error {
	w.deadlines = append(w.deadlines, d)
	return nil
}
func TestSendBodyLimits(t *testing.T) {
	const owner = "owner@example.org"
	api := &API{Config: receiveconfig.Config{Mailboxes: []receiveconfig.Mailbox{{Address: owner}}}}
	router := chi.NewRouter()
	api.Register(router)
	api.sessions[sha256.Sum256([]byte("static"))] = session{user: receiveconfig.User{Mailboxes: []string{owner}}, MailboxUIDs: map[string]string{owner: "static:" + owner}, expires: time.Now().Add(time.Hour)}
	for _, attachments := range []string{`[{},{},{},{},{},{}]`, `[{"contentBase64":"` + strings.Repeat("A", 7<<20) + `"},{"contentBase64":"` + strings.Repeat("A", 7<<20) + `A"}]`} {
		req := httptest.NewRequest("POST", "/api/v1/messages/send", strings.NewReader(`{"attachments":`+attachments+`}`))
		req.Header.Set("Content-Type", "application/json")
		req.AddCookie(&http.Cookie{Name: "mcms_session", Value: "static"})
		w := &deadlineRecorder{ResponseRecorder: httptest.NewRecorder()}
		start := time.Now()
		router.ServeHTTP(w, req)
		if w.Code != 400 || len(w.deadlines) != 2 || w.deadlines[0].Before(start.Add(30*time.Second)) || !w.deadlines[1].IsZero() || api.sends.total != 0 {
			t.Fatal(w.Code, w.deadlines)
		}
	}
}

func TestBoundedAddresses(t *testing.T) {
	for _, tc := range []struct {
		n, size int
		ok      bool
	}{{50, 320, true}, {51, 5, false}, {1, 321, false}} {
		addresses := make([]string, tc.n)
		for i := range addresses {
			addresses[i] = strings.Repeat("x", tc.size)
		}
		raw, _ := json.Marshal(addresses)
		var got boundedAddresses
		if err := json.Unmarshal(raw, &got); (err == nil) != tc.ok {
			t.Fatal(tc, err)
		}
	}
}
