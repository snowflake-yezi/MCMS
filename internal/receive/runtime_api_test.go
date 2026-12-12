package receive

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"mcms/internal/auth"
	"mcms/internal/inbox"
	"mcms/internal/integration"
	"mcms/internal/ops"
	"mcms/internal/stalwart"
)

func TestAdminRuntime(t *testing.T) {
	pool := openAPITestDB(t)
	api := API{Integrations: integration.New(pool)}
	if err := api.Integrations.Migrate(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(t.Context(), `INSERT INTO mcms_webhook_subscription(id,name,target_url,secret) VALUES ('a','a','https://example.org','x');
	INSERT INTO mcms_webhook_delivery(id,subscription_id,event_type,payload,status,next_retry_at,completed_at)
	SELECT status,'a','message.received','{}',status,now()-interval '1 minute',now() FROM unnest(ARRAY['pending','retrying','delivering','failed']) AS status`); err != nil {
		t.Fatal(err)
	}
	router := chi.NewRouter()
	api.Register(router)
	api.scheduler.SetMailboxes(map[string]string{"a": "1", "b": "2"})
	api.rules.queue = make(chan inbox.Item, 256)
	for range 260 {
		api.QueueInboundRules(inbox.NewMessageEvent{})
	}
	for _, role := range []string{auth.DomainAdmin, auth.SuperAdmin} {
		api.sessions[sha256.Sum256([]byte(role))] = sessionFromRecord(auth.SessionRecord{AuthSource: auth.DBUser, UserID: role, Role: role, ExpiresAt: time.Now().Add(time.Hour)})
	}
	request := func(role string, code int) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest("GET", "/api/v1/admin/runtime", nil)
		r.AddCookie(&http.Cookie{Name: "mcms_session", Value: role})
		w := httptest.NewRecorder()
		router.ServeHTTP(w, r)
		if w.Code != code {
			t.Fatal(w.Code, w.Body.String())
		}
		return w
	}
	request("none", 401)
	request(auth.DomainAdmin, 403)
	request(auth.SuperAdmin, 200)
	start := time.Now()
	w := request(auth.SuperAdmin, 200)
	t.Logf("warm runtime endpoint: %s", time.Since(start))
	var report struct {
		Scheduler SchedulerSnapshot
		Rules     struct{ Queued, Dropped int }
		Webhooks  integration.WebhookSnapshot
		Database  integration.DatabaseSnapshot
	}
	if err := json.Unmarshal(w.Body.Bytes(), &report); err != nil {
		t.Fatal(err)
	}
	h := report.Webhooks
	if report.Scheduler.Cold != 2 || report.Rules.Queued != 256 || report.Rules.Dropped != 4 || h.Pending != 1 || h.Retrying != 1 || h.Delivering != 1 || h.Failed24h != 1 || h.OldestDueSec < 60 || report.Database.PoolMax == 0 || len(report.Database.LargestTables) == 0 {
		t.Fatal(w.Body.String())
	}
}

func TestRuleWorkersBoundAndDrain(t *testing.T) {
	t.Run("graceful", func(t *testing.T) { testRuleDrain(t, false) })
	t.Run("deadline", func(t *testing.T) { testRuleDrain(t, true) })
}

func testRuleDrain(t *testing.T, expire bool) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	pool := openAPITestDB(t)
	api := API{Store: inbox.New(pool), Ops: ops.New(pool), ShutdownCtx: ctx}
	if err := api.Ops.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context())
	if _, err := tx.Exec(ctx, `LOCK TABLE mcms_mail_rule IN ACCESS EXCLUSIVE MODE`); err != nil {
		t.Fatal(err)
	}
	api.StartRuleWorkers(ctx)
	ev := inbox.NewMessageEvent{Item: inbox.Item{MailboxID: "a", MailboxUID: "uid"}}
	for range 2 {
		api.QueueInboundRules(ev)
	}
	for deadline := time.Now().Add(time.Second); len(api.rules.queue) > 0; {
		if time.Now().After(deadline) {
			t.Fatal("workers failed to start")
		}
		time.Sleep(time.Millisecond)
	}
	for range 260 {
		api.QueueInboundRules(ev)
	}
	if len(api.rules.queue) != 256 || api.rules.dropped.Load() != 4 {
		t.Fatal("unexpected rule admission")
	}
	cancel()
	api.QueueInboundRules(ev)
	budget := 3 * time.Second
	if expire {
		budget = 50 * time.Millisecond
	}
	drain, stop := context.WithTimeout(t.Context(), budget)
	defer stop()
	done := make(chan error, 1)
	go func() { done <- api.Close(drain) }()
	if expire {
		if err := <-done; !errors.Is(err, context.DeadlineExceeded) {
			t.Fatal(err)
		}
		api.rules.wg.Wait()
		if api.rules.executed.Load() != 2 || api.rules.errors.Load() != 2 || api.rules.dropped.Load() != 261 || len(api.rules.queue) != 0 {
			t.Fatal("unaccounted jobs after drain deadline")
		}
		return
	}
	if err := tx.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil || api.rules.executed.Load() != 258 || api.rules.errors.Load() != 0 || api.rules.dropped.Load() != 5 {
		t.Fatal(err, api.rules.executed.Load(), api.rules.errors.Load(), api.rules.dropped.Load())
	}
}

func TestCloseJoinsAllSubsystems(t *testing.T) {
	api := API{}
	api.scheduler.done = make(chan struct{})
	defer close(api.scheduler.done)
	api.background.Add(1)
	defer api.background.Done()
	api.syncs.wg.Add(1)
	defer api.syncs.wg.Done()
	api.rules.wg.Add(1)
	defer api.rules.wg.Done()
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	err := api.Close(ctx)
	if !errors.Is(err, context.DeadlineExceeded) || !api.syncs.closed || !api.rules.closed {
		t.Fatal(err)
	}
	for _, name := range []string{"scheduler", "coordinator", "static refresh", "inbound rules"} {
		if !strings.Contains(err.Error(), name) {
			t.Errorf("missing join for %s: %v", name, err)
		}
	}
}

func TestDiscoveryWaitRespectsDeadline(t *testing.T) {
	entered := make(chan struct{})
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(entered)
		<-r.Context().Done()
	}))
	defer server.Close()
	old := http.DefaultTransport
	http.DefaultTransport = server.Client().Transport
	defer func() { http.DefaultTransport = old }()
	c, err := stalwart.New(server.URL, "user", "password")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	done := make(chan struct{})
	go func() { defer close(done); _, _ = c.AccountID(ctx) }()
	defer func() { cancel(); <-done }()
	select {
	case <-entered:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	short, stop := context.WithTimeout(ctx, 40*time.Millisecond)
	defer stop()
	start := time.Now()
	if _, err := c.AccountID(short); !errors.Is(err, context.DeadlineExceeded) || time.Since(start) > time.Second {
		t.Fatal(err, time.Since(start))
	}
}
