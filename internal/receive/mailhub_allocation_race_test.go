package receive

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
	"mcms/internal/integration"
	"mcms/internal/ops"
)

// Simulate a second operator stopping allocation after the adapter selected
// a domain but before the directory can create the account in Stalwart.
func TestMailHubDirectAllocationRace(t *testing.T) {
	pool := openAPITestDB(t)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	dir, _, created, _ := aliasTestDirectory(t, pool)
	api := &API{MailHubCompat: true, Directory: dir, Integrations: integration.New(pool), Ops: ops.New(pool)}
	var requests sync.WaitGroup
	defer func() {
		cancel()
		requests.Wait()
		drain, stop := context.WithTimeout(context.Background(), 5*time.Second)
		defer stop()
		if err := api.Close(drain); err != nil {
			t.Error(err)
		}
	}()
	if err := api.Integrations.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if err := api.Ops.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	key, err := api.Integrations.CreateKey(ctx, integration.CreateKeyInput{
		Name: "direct race", Scopes: []string{"mailboxes:write"}, AllowedDomains: []string{"allowed.test"},
	})
	if err != nil {
		t.Fatal(err)
	}
	router := chi.NewRouter()
	api.Register(router)
	post := func() *httptest.ResponseRecorder {
		req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/api/v1/mailboxes/direct", nil)
		req.Header.Set("Authorization", "Bearer "+key.Token)
		req.Header.Set("Idempotency-Key", "legacy-retry")
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		return w
	}

	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := tx.Rollback(t.Context()); err != nil && !errors.Is(err, pgx.ErrTxClosed) {
			t.Error(err)
		}
	}()
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('allowed.test',3))`); err != nil {
		t.Fatal(err)
	}
	first := make(chan *httptest.ResponseRecorder, 1)
	requests.Go(func() { first <- post() })
	for {
		var waiting bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT FROM pg_locks WHERE NOT granted
			AND locktype='advisory' AND pg_backend_pid()=ANY(pg_blocking_pids(pid)))`).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting {
			break
		}
		select {
		case w := <-first:
			t.Fatalf("creation bypassed the allocation lock, status %d", w.Code)
		case <-time.After(10 * time.Millisecond):
		}
	}
	if duplicate := post(); duplicate.Code != http.StatusConflict || duplicate.Header().Get("Retry-After") == "" {
		t.Fatalf("expected a retryable conflict for a pending request, got %d", duplicate.Code)
	}
	if _, err := tx.Exec(ctx, `UPDATE mcms_managed_domain SET allocation_enabled=false WHERE id='dom_allowed'`); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case w := <-first:
		if w.Code != http.StatusConflict || created.Load() != 0 {
			t.Fatalf("expected conflict without provisioning, status %d, created %d", w.Code, created.Load())
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}

	if _, err := dir.UpdateAllocationEnabled(ctx, "dom_allowed", true, nil); err != nil {
		t.Fatal(err)
	}
	var result struct {
		Code int
		Data struct {
			Address  string `json:"email_address"`
			Password string
		}
	}
	w := post()
	if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if w.Code != http.StatusCreated || result.Code != 0 || !strings.HasSuffix(result.Data.Address, "@allowed.test") || len(result.Data.Password) < 12 {
		t.Fatalf("retry did not produce a usable mailbox, status %d", w.Code)
	}
	replay := post()
	if replay.Code != http.StatusCreated || replay.Header().Get("X-Idempotency-Replayed") != "true" ||
		!strings.Contains(replay.Body.String(), result.Data.Address) || strings.Contains(replay.Body.String(), `"password"`) ||
		strings.Contains(replay.Body.String(), result.Data.Password) || created.Load() != 1 {
		t.Fatalf("invalid replay, status %d, created %d", replay.Code, created.Load())
	}
}
