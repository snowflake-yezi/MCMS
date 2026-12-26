package receive

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"mcms/internal/domain"
	"mcms/internal/integration"
	"mcms/internal/ops"
)

func TestOpenDirectMailboxDomainSelection(t *testing.T) {
	entries := []domain.Entry{
		{ID: "off", Name: "off.test", AllocationEnabled: true},
		{ID: "closed", Name: "closed.test", Enabled: true},
		{ID: "other", Name: "other.test", Enabled: true, AllocationEnabled: true},
		{ID: "busy", Name: "busy.test", Enabled: true, AllocationEnabled: true, MailboxCount: 8},
		{ID: "b", Name: "b.test", Enabled: true, AllocationEnabled: true, MailboxCount: 2},
		{ID: "a", Name: "a.test", Enabled: true, AllocationEnabled: true, MailboxCount: 2},
	}
	key := integration.APIKey{AllowedDomains: []string{"off.test", "closed.test", "busy.test", "B.TEST", "a.test"}}
	for _, tc := range []struct {
		name, want string
	}{
		{"", "a"}, {"busy.test", "busy"}, {"b.test", "b"},
		{"off.test", ""}, {"closed.test", ""}, {"other.test", ""}, {"missing.test", ""},
	} {
		got, ok := selectDirectMailboxDomain(entries, key, tc.name)
		if ok != (tc.want != "") || got.ID != tc.want {
			t.Errorf("domain %q: got %q, %v, want %q", tc.name, got.ID, ok, tc.want)
		}
	}
	if _, ok := selectDirectMailboxDomain(entries[:3], key, ""); ok {
		t.Fatal("allocated outside the eligible pool")
	}
	if got, ok := selectDirectMailboxDomain(entries, integration.APIKey{}, ""); !ok || got.ID != "other" {
		t.Fatal("unrestricted key did not select the empty enabled domain")
	}
}

func TestOpenDirectMailboxValidation(t *testing.T) {
	api := &API{Directory: new(domain.Directory), Integrations: integration.New(nil)}
	router := chi.NewRouter()
	api.registerOpenAPI(router)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, httptest.NewRequest("POST", "/open/v1/mailboxes/direct", strings.NewReader("{}")))
	if w.Code != 401 {
		t.Fatalf("missing authorization: got %d", w.Code)
	}
	key := integration.APIKey{AllowedDomains: []string{"allowed.test"}}
	post := func(path, body string, want int) {
		t.Helper()
		req := httptest.NewRequest("POST", "/open/v1/mailboxes"+path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req = req.WithContext(context.WithValue(req.Context(), openKeyCtxKey{}, key))
		w := httptest.NewRecorder()
		handler := api.openCreateDirectMailbox
		if path == "" {
			handler = api.openCreateMailbox
		}
		api.requireScope("mailboxes:write", handler)(w, req)
		if w.Code != want {
			t.Fatalf("request (%d bytes): got %d, want %d", len(body), w.Code, want)
		}
	}
	post("/direct", "{}", 403)
	key.Scopes = []string{"mailboxes:write"}
	post("", "{}", 400)
	post("", `{"domain":"allowed.test","localPart":"fixed","autoGeneratePassword":true,"direct":true}`, 400)
	post("/direct", `{"domain":"OTHER.Test."}`, 403)
	post("/direct", strings.Repeat(" ", 16<<10)+"{}", 413)
	for _, body := range []string{
		"", "null", "[]", "{} {}", `{"domain":null}`, `{"domain":42}`, `{"domain":""}`,
		`{"domain":" "}`, `{"domain":"a@b.test"}`, `{"domainId":"allowed"}`, `{"localPart":"fixed"}`,
		`{"domain":"allowed.test","password":"fixed"}`, `{"autoGeneratePassword":true}`,
	} {
		post("/direct", body, 400)
	}
}

func TestOpenDirectMailboxReplay(t *testing.T) {
	const body = `{"mailbox":{"address":"abc@a.test","domain":"a.test"},"passwordOnlyReturnedOnce":true}`
	for _, tc := range []struct {
		allowed, receipt string
		status, want     int
	}{
		{"a.test", body, 201, 201},
		{"b.test", body, 201, 403},
		{"a.test", `{}`, 201, 409},
		{"a.test", strings.Replace(body, "abc@a.test", "abc@b.test", 1), 201, 409},
		{"a.test", strings.Replace(body, "{", `{"password":"sensitive",`, 1), 201, 409},
		{"a.test", `{"error":"failed"}`, 502, 502},
	} {
		req := httptest.NewRequest("POST", "/open/v1/mailboxes/direct", nil)
		w := httptest.NewRecorder()
		audit := new(API).mutationAudit(w, req, "open.mailbox.create", "mailbox")
		key := integration.APIKey{AllowedDomains: []string{tc.allowed}}
		replayDirectMailbox(audit, key, integration.IdempotencyReservation{Status: tc.status, Body: []byte(tc.receipt)})
		if w.Code != tc.want || strings.Contains(w.Body.String(), `"password"`) {
			t.Errorf("unexpected replay for %s: got %d, want %d", tc.allowed, w.Code, tc.want)
		}
		if tc.want == 201 {
			if audit.id != "abc@a.test" || strings.TrimSpace(w.Body.String()) != body {
				t.Fatal("missing replay address or changed receipt")
			}
		} else if audit.id != "" || strings.Contains(w.Body.String(), "abc@") {
			t.Fatal("disclosed inaccessible mailbox")
		}
	}
}

func TestOpenDirectMailboxCreate(t *testing.T) {
	pool := openAPITestDB(t)
	ctx := t.Context()
	dir, _, created, _ := aliasTestDirectory(t, pool)
	api := &API{Directory: dir, Integrations: integration.New(pool), Ops: ops.New(pool)}
	t.Cleanup(func() {
		drain, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := api.Close(drain); err != nil {
			t.Error(err)
		}
	})
	if err := api.Integrations.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if err := api.Ops.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	key, err := api.Integrations.CreateKey(ctx, integration.CreateKeyInput{
		Name: "direct", Scopes: []string{"mailboxes:write"}, AllowedDomains: []string{"allowed.test"},
	})
	if err != nil {
		t.Fatal(err)
	}
	router := chi.NewRouter()
	api.registerOpenAPI(router)
	const direct = "/open/v1/mailboxes/direct"
	post := func(path, body, idem string, want int) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequestWithContext(ctx, http.MethodPost, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+key.Token)
		req.Header.Set("Idempotency-Key", idem)
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		if w.Code != want || w.Header().Get("X-RateLimit-Limit") != "30" {
			t.Fatalf("%s: got %d, want %d with write quota", path, w.Code, want)
		}
		return w
	}
	post("/open/v1/mailboxes", `{"domain":"allowed.test","autoGeneratePassword":true}`, "", 400)
	post("/open/v1/mailboxes", `{"domain":"allowed.test","localPart":"fixed"}`, "", 400)
	post(direct, `{"domain":"forbidden.test"}`, "", 403)
	first := post(direct, "{}", "auto", 201)
	var result struct {
		Mailbox                  struct{ Address, Domain string }
		Password                 string
		PasswordOnlyReturnedOnce bool
	}
	if err := json.Unmarshal(first.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	addr := result.Mailbox.Address
	if result.Mailbox.Domain != "allowed.test" || !strings.HasSuffix(addr, "@allowed.test") || len(result.Password) < 12 || !result.PasswordOnlyReturnedOnce {
		t.Fatal("unexpected direct mailbox or generated password response")
	}
	var stored string
	if err := pool.QueryRow(ctx, `SELECT response_body::text FROM mcms_idempotency WHERE idem_key='auto'`).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(stored, result.Password) || strings.Contains(stored, `"password"`) {
		t.Fatal("password stored in receipt")
	}
	post(direct, "{ }", "auto", 409)
	if _, err := dir.UpdateAllocationEnabled(ctx, "dom_allowed", false, nil); err != nil {
		t.Fatal(err)
	}
	post(direct, "{}", "new", 409)
	const explicit = `{"domain":"ALLOWED.Test."}`
	post(direct, explicit, "named", 409)
	replay := post(direct, "{}", "auto", 201)
	if replay.Header().Get("X-Idempotency-Replayed") != "true" || !strings.Contains(replay.Body.String(), addr) || strings.Contains(replay.Body.String(), `"password"`) {
		t.Fatal("expected original redacted receipt when the pool is unavailable")
	}
	if _, err := dir.UpdateAllocationEnabled(ctx, "dom_allowed", true, nil); err != nil {
		t.Fatal(err)
	}
	named := post(direct, explicit, "named", 201)
	if strings.Contains(named.Body.String(), addr) || !strings.Contains(named.Body.String(), "@allowed.test") || strings.Contains(named.Body.String(), result.Password) {
		t.Fatal("expected fresh random credentials on the requested domain")
	}
	if _, err := pool.Exec(ctx, `UPDATE mcms_api_key SET allowed_domains=ARRAY['forbidden.test'] WHERE id=$1`, key.ID); err != nil {
		t.Fatal(err)
	}
	denied := post(direct, "{}", "auto", 403)
	if strings.Contains(denied.Body.String(), addr) || created.Load() != 2 {
		t.Fatal("replay disclosed the original mailbox or created another account")
	}
	var count int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM mcms_audit_log WHERE actor_type='open_api' AND action='open.mailbox.create' AND resource_id=$1 AND status='ok'`, addr).Scan(&count); err != nil || count != 2 {
		t.Fatalf("create and replay audit count: %d, %v", count, err)
	}
}
