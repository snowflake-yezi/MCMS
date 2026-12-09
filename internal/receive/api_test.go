package receive

import (
	"crypto/sha256"
	"mcms/internal/auth"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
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

func installTestSession(api *API, token string, s session) {
	api.Config.Users = append(api.Config.Users, s.user)
	s.identity = auth.SessionRecord{AuthSource: auth.ConfigUser, TokenHash: auth.TokenHash(token), TokenVersion: configVersion(s.user)}
	api.sessions[sha256.Sum256([]byte(token))] = s
}
