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
	api := API{Config: receiveconfig.Config{Mailboxes: []receiveconfig.Mailbox{{Address: box}, {Address: stale}}}, Clients: map[string]clientEntry{box: {uid: "static:" + box, client: client}, stale: {uid: "replacement", client: client}}, Store: inbox.New(pool)}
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
	api.Config.Mailboxes = nil
	api.Clients = map[string]clientEntry{}
	for i := range 65 {
		addr := fmt.Sprintf("box%02d@authorized.test", i)
		api.Config.Mailboxes = append(api.Config.Mailboxes, receiveconfig.Mailbox{Address: addr})
		api.Clients[addr] = clientEntry{uid: "static:" + addr, client: client}
	}
	body = sync("", "token", active.publicKey(), 200)
	for _, field := range []string{`"synced":64`, `"total":65`, `"deferred":1`, `"failed":0`, `"partial":true`, `"ok":false`} {
		if !strings.Contains(body, field) {
			t.Fatal(body)
		}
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
