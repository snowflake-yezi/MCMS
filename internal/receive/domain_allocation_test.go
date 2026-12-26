package receive

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"mcms/internal/auth"
	"mcms/internal/domain"
	"mcms/internal/integration"
)

func TestDomainAllocationPatchValidation(t *testing.T) {
	for _, body := range []string{
		`{}`,
		`{"allocationEnabled":null}`,
		`{"allocationEnabled":"false"}`,
		`{"allocationEnabled":0}`,
		`{"allocationEnabled":false,"enabled":true}`,
		`{"allocationEnabled":true,"catchAll":""}`,
		`{"allocationEnabled":false,"defaultQuotaBytes":null}`,
		`{"allocationEnabled":null,"defaultQuotaBytes":0}`,
	} {
		req := httptest.NewRequest(http.MethodPatch, "/", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		new(API).updateDomain(w, req)
		if w.Code != http.StatusBadRequest {
			t.Errorf("%s: got %d", body, w.Code)
		}
	}
	if status, msg := directoryFailure(domain.ErrAllocationDisabled); status != http.StatusBadRequest || msg != domain.ErrAllocationDisabled.Error() {
		t.Fatal(status, msg)
	}
}

func TestDomainAllocationAdminAndOpenAPI(t *testing.T) {
	pool := openAPITestDB(t)
	dir, _, created, deleted := aliasTestDirectory(t, pool)
	api := &API{Directory: dir}
	defer func() {
		if err := dir.Close(t.Context()); err != nil {
			t.Error(err)
		}
	}()
	router := chi.NewRouter()
	router.Route("/admin", api.registerAdmin)
	router.Post("/open/v1/mailboxes", api.openCreateMailbox)
	scope := []string{"allowed.test"}
	admin := session{identity: auth.SessionRecord{Role: auth.DomainAdmin, DomainGrants: scope}, expires: time.Now().Add(time.Hour)}
	adminCtx := context.WithValue(t.Context(), sessionKey{}, admin)
	openCtx := context.WithValue(t.Context(), openKeyCtxKey{}, integration.APIKey{AllowedDomains: scope})
	request := func(ctx context.Context, method, path, body string, status int) string {
		t.Helper()
		req := httptest.NewRequestWithContext(ctx, method, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		if w.Code != status {
			t.Fatalf("%s %s: got %d %s, want %d", method, path, w.Code, w.Body.String(), status)
		}
		return w.Body.String()
	}
	const target = "/admin/domains/dom_allowed"
	const disable = `{"allocationEnabled":false}`
	const openCreate = `{"domain":"allowed.test","localPart":"new","autoGeneratePassword":true}`
	request(adminCtx, "PATCH", "/admin/domains/dom_forbidden", disable, 403)
	request(adminCtx, "PATCH", target, `{"defaultQuotaBytes":1024}`, 200)
	for range 2 {
		body := request(adminCtx, "PATCH", target, disable, 200)
		if !strings.Contains(body, `"allocationEnabled":false`) || !strings.Contains(body, `"enabled":true`) || !strings.Contains(body, `"defaultQuotaBytes":1024`) {
			t.Fatal(body)
		}
	}
	if body := request(adminCtx, "GET", "/admin/domains", "", 200); strings.Contains(body, "forbidden.test") || !strings.Contains(body, `"allocationEnabled":false`) {
		t.Fatal(body)
	}
	if body := request(adminCtx, "GET", target+"/mailboxes", "", 200); !strings.Contains(body, "existing@allowed.test") {
		t.Fatal(body)
	}
	request(adminCtx, "POST", target+"/mailboxes", `{"localPart":"new","password":"test-password"}`, 400)
	request(openCtx, "POST", "/open/v1/mailboxes", openCreate, 400)
	request(openCtx, "POST", "/open/v1/mailboxes", `{"domainId":"dom_forbidden","localPart":"new","autoGeneratePassword":true}`, 403)
	if created.Load() != 0 || deleted.Load() != 0 {
		t.Fatal("blocked creation reached the mail core")
	}
	request(adminCtx, "PATCH", target, `{"allocationEnabled":true}`, 200)
	request(openCtx, "POST", "/open/v1/mailboxes", openCreate, 201)
	if created.Load() != 1 {
		t.Fatal(created.Load())
	}
}
