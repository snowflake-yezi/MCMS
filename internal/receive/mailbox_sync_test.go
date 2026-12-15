package receive

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"mcms/internal/auth"
	"mcms/internal/domain"
	"mcms/internal/inbox"
	"mcms/internal/receiveconfig"
	"mcms/internal/stalwart"
)

func TestSyncMailboxEndpoint(t *testing.T) {
	const box = "mail@authorized.test"
	var blocked atomic.Bool
	entered, release := make(chan struct{}, 1), make(chan struct{})
	upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if blocked.CompareAndSwap(true, false) {
			entered <- struct{}{}
			<-release
		}
		if r.Method == "GET" {
			fmt.Fprint(w, `{"apiUrl":"/api","downloadUrl":"/{accountId}/{blobId}","primaryAccounts":{"urn:ietf:params:jmap:mail":"acct"}}`)
			return
		}
		var call struct{ MethodCalls [][3]json.RawMessage }
		if err := json.NewDecoder(r.Body).Decode(&call); err != nil {
			t.Error(err)
			return
		}
		method := call.MethodCalls[0][0]
		fmt.Fprintf(w, `{"methodResponses":[[%s,{"accountId":"acct","state":"1","queryState":"q","newState":"1","ids":[],"list":[]},"mcms"]]}`, method)
	}))
	defer upstream.Close()
	defer func() {
		if release != nil {
			close(release)
		}
	}()
	old := http.DefaultTransport
	http.DefaultTransport = upstream.Client().Transport
	defer func() { http.DefaultTransport = old }()
	client, err := stalwart.New(upstream.URL, box, "test")
	if err != nil {
		t.Fatal(err)
	}
	pool := openAPITestDB(t)
	if err := domain.Migrate(t.Context(), pool); err != nil {
		t.Fatal(err)
	}
	const stale = "stale@authorized.test"
	api := API{Clients: map[string]clientEntry{box: {uid: "static:" + box, static: true, client: client}, stale: {uid: "replacement", client: client}}, Store: inbox.New(pool)}
	if _, err := pool.Exec(t.Context(), `INSERT INTO mcms_static_mailbox(address,account_id,mailbox_uid) VALUES ('mail@authorized.test','acct','static:mail@authorized.test');
	INSERT INTO mcms_managed_domain(id,name,enabled,records) VALUES ('d','authorized.test',true,'[]');
	INSERT INTO mcms_managed_mailbox(address,domain_id,account_id) VALUES ('stale@authorized.test','d','acct')`); err != nil {
		t.Fatal(err)
	}
	api.scheduler.SetMailboxes(map[string]string{box: "static:" + box, stale: "replacement"})
	if err := api.Store.Migrate(t.Context()); err != nil {
		t.Fatal(err)
	}
	router := chi.NewRouter()
	api.Register(router)
	active := session{identity: auth.SessionRecord{Role: auth.SuperAdmin, AuthSource: auth.DBUser, UserID: "test"}, user: receiveconfig.User{Admin: true}, expires: time.Now().Add(time.Hour)}
	api.sessions[sha256.Sum256([]byte("token"))] = active
	requestCtx := t.Context()
	sync := func(filter, cookie, key string, code int) string {
		t.Helper()
		req := httptest.NewRequestWithContext(requestCtx, "POST", "/api/v1/mailboxes/sync"+filter, nil)
		req.AddCookie(&http.Cookie{Name: "mcms_session", Value: cookie})
		if key != "" {
			req.Header.Set("X-MCMS-Session-Key", key)
		}
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		if w.Code != code {
			t.Fatal(w.Code, w.Body.String())
		}
		return w.Body.String()
	}
	sync("", "missing", "", 401)
	for _, key := range []string{"", "stale"} {
		if body := sync("", "token", key, 409); !strings.Contains(body, `"code":"session_changed"`) {
			t.Fatal(body)
		}
	}
	sync("?mailbox=other@test", "token", active.publicKey(), 404)
	sync("?mailbox="+box, "token", active.publicKey(), 429)
	api.syncRates.next = nil
	if body := sync("?mailbox="+box, "token", active.publicKey(), 200); !strings.Contains(body, `"synced":1`) {
		t.Fatal(body)
	}
	sync("", "token", active.publicKey(), 429)
	api.syncRates.next = nil
	body := sync("", "token", active.publicKey(), 200)
	for _, field := range []string{`"failed":1`, `"synced":1`, `"total":2`, `"partial":true`, `"ok":false`} {
		if !strings.Contains(body, field) {
			t.Fatal(body)
		}
	}
	api.syncRates.next = nil
	body = sync("?mailbox="+stale, "token", active.publicKey(), 502)
	for _, field := range []string{`"failed":1`, `"synced":0`, `"total":1`, `"error":"暂时无法同步邮箱，请稍后重试"`} {
		if !strings.Contains(body, field) {
			t.Fatal(body)
		}
	}
	// A request joins an already running worker. Its deadline only stops the wait.
	api.syncRates.next = nil
	blocked.Store(true)
	job := api.scheduleSync(box, "static:"+box)
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("worker did not start")
	}
	if again := api.scheduleSync(box, "static:"+box); again != job {
		t.Fatal("duplicate mailbox sync")
	}
	var cancel context.CancelFunc
	requestCtx, cancel = context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	body = sync("?mailbox="+box, "token", active.publicKey(), 503)
	if !strings.Contains(body, `"timedOut":1`) {
		t.Fatal(body)
	}
	close(release)
	<-job.done
	release = nil
	if job.err != nil {
		t.Fatalf("worker failed after waiter deadline: %v", job.err)
	}
	requestCtx = t.Context()
	api.syncRates.next = nil
	api.Clients = map[string]clientEntry{}
	wanted := map[string]string{}
	for i := range 100 {
		addr := fmt.Sprintf("box%02d@authorized.test", i)
		wanted[addr] = "static:" + addr
		api.Clients[addr] = clientEntry{uid: "static:" + addr, client: client, static: true}
	}
	if _, err := pool.Exec(t.Context(), `INSERT INTO mcms_static_mailbox(address,account_id,mailbox_uid) SELECT key,'acct',value FROM jsonb_each_text($1::jsonb)`, wanted); err != nil {
		t.Fatal(err)
	}
	api.scheduler.SetMailboxes(wanted)
	for _, m := range api.scheduler.boxes {
		m.backoff = time.Minute
		api.scheduler.backoffs++
	}
	body = sync("", "token", active.publicKey(), 200)
	if snap := api.scheduler.Snapshot(); snap.Hot != 64 || snap.Cold != 36 || snap.BackoffCount != 36 {
		t.Fatal(snap)
	}
	for _, field := range []string{`"synced":64`, `"total":100`, `"deferred":36`, `"failed":0`, `"partial":true`, `"ok":false`} {
		if !strings.Contains(body, field) {
			t.Fatal(body)
		}
	}
	for id := range wanted {
		api.scheduler.Promote(id)
	}
	if _, err := pool.Exec(t.Context(), `DELETE FROM mcms_inbox_sync`); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		api.syncRates.next = nil
		if body := sync("", "token", active.publicKey(), 200); !strings.Contains(body, `"synced":64`) {
			t.Fatal(body)
		}
	}
	var reached int
	if err := pool.QueryRow(t.Context(), `SELECT count(*) FROM mcms_inbox_sync`).Scan(&reached); err != nil || reached != 100 {
		t.Fatal(reached, err)
	}
}

func TestSyncCoordinatorDefersWhenQueueIsFull(t *testing.T) {
	api := &API{Clients: map[string]clientEntry{"box": {uid: "uid", client: new(stalwart.Client)}}, syncs: syncCoordinator{workers: 8, queue: make([]func(), 64)}}
	job := api.scheduleSync("box", "uid")
	select {
	case <-job.done:
		if !job.deferred || !job.more || len(api.syncs.inFlight) != 0 {
			t.Fatal("saturated coordinator admitted work")
		}
	default:
		t.Fatal("saturated coordinator queued waiter")
	}
}

func TestSchedulerShutdownDrain(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	pool := openAPITestDB(t)
	if err := domain.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	api := API{ShutdownCtx: ctx, Store: inbox.New(pool)}
	if err := api.Store.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	entered := make(chan struct{}, 1)
	upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		entered <- struct{}{}
		<-r.Context().Done()
	}))
	defer upstream.Close()
	old := http.DefaultTransport
	http.DefaultTransport = upstream.Client().Transport
	defer func() { http.DefaultTransport = old }()
	const box = "test@shutdown.test"
	client, err := stalwart.New(upstream.URL, box, "test")
	if err != nil {
		t.Fatal(err)
	}
	api.AddStaticClient(box, client)
	api.StartRuleWorkers(ctx)
	api.ManagedClients(ctx, "", "")(nil)
	drain, stop := context.WithTimeout(t.Context(), 5*time.Second)
	defer stop()
	select {
	case <-entered:
	case <-drain.Done():
		cancel()
		t.Fatal("scheduler did not start")
	}
	job := api.scheduleSync(box, "static:"+box)
	cancel()
	if err := api.Close(drain); err != nil {
		t.Fatal(err)
	}
	select {
	case <-job.done:
	default:
		t.Fatal("coordinator still active")
	}
	if api.scheduler.Snapshot().Running != 0 || api.syncs.workers != 0 || len(api.syncs.inFlight) != 0 || pool.Stat().AcquiredConns() != 0 {
		t.Fatal("workers not drained")
	}
	pool.Close()
	if !api.scheduleSync(box, "static:"+box).deferred {
		t.Fatal("admitted work after shutdown")
	}
}

func TestManualPriorityAcrossTiers(t *testing.T) {
	var s syncScheduler
	wanted := map[string]string{}
	for i := range 100 {
		wanted[fmt.Sprintf("%d@cold.test", i)] = "uid"
	}
	s.SetMailboxes(wanted)
	active := session{user: receiveconfig.User{Admin: true}}
	for range 2 {
		ids, total := s.priority(active, 64)
		if len(ids) != 64 || total != 100 {
			t.Fatal(len(ids), total)
		}
		s.Promote(ids...)
	}
	if got := s.Snapshot().Hot; got != 100 {
		t.Fatalf("only %d distinct mailboxes selected", got)
	}
}
