package receive

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
	"mcms/internal/auth"
	"mcms/internal/domain"
	"mcms/internal/domaincore"
	"mcms/internal/inbox"
	"mcms/internal/ops"
	"mcms/internal/receiveconfig"
	"mcms/internal/stalwart"
)

func TestPasswordResetLoginFence(t *testing.T) {
	for _, outcome := range []string{"success", "memory", "unavailable", "conflict", "invalid", "post-bump failure", "missing state"} {
		t.Run(outcome, func(t *testing.T) {
			pool := openAPITestDB(t)
			ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
			started, commit := make(chan struct{}), make(chan struct{})
			authed, respond := make(chan struct{}), make(chan struct{})
			const address = "box@example.test"
			var holdLogin, changed atomic.Bool
			var attempts atomic.Int32
			srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				user, password, _ := r.BasicAuth()
				wantPassword := "old-password"
				if changed.Load() {
					wantPassword = "new-password"
				}
				switch {
				case user == "manager":
					var in struct{ MethodCalls [][3]json.RawMessage }
					if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
						t.Error(err)
						return
					}
					call := in.MethodCalls[0]
					switch string(call[0]) {
					case `"x:Account/query"`:
						fmt.Fprint(w, `{"methodResponses":[["x:Account/query",{"ids":["acct"],"total":1},"mcms"]]}`)
						return
					case `"x:Account/get"`:
						state := "s1"
						if outcome == "missing state" {
							state = ""
						}
						fmt.Fprintf(w, `{"methodResponses":[["x:Account/get",{"state":%q,"list":[{"id":"acct","domainId":"d","@type":"User","emailAddress":%q}]},"mcms"]]}`, state, address)
						return
					}
					if !strings.Contains(string(call[1]), `"ifInState":"s1"`) {
						t.Error("missing conditional state")
					}
					attempt := attempts.Add(1)
					if attempt == 2 && outcome == "unavailable" {
						fmt.Fprint(w, `{"methodResponses":[["error",{"type":"stateMismatch"},"mcms"]]}`)
						return
					}
					if attempt == 1 {
						close(started)
						select {
						case <-commit:
						case <-ctx.Done():
							return
						}
						switch outcome {
						case "unavailable":
							w.WriteHeader(503)
							return
						case "conflict":
							fmt.Fprint(w, `{"methodResponses":[["error",{"type":"stateMismatch"},"mcms"]]}`)
							return
						case "invalid":
							fmt.Fprint(w, `{"methodResponses":[["x:Account/set",{"notUpdated":{"acct":{"type":"invalidProperties"}}},"mcms"]]}`)
							return
						}
					}
					changed.Store(true)
					fmt.Fprint(w, `{"methodResponses":[["x:Account/set",{"updated":{"acct":null}},"mcms"]]}`)
				case user != address || password != wantPassword:
					w.WriteHeader(401)
				case r.Method == "GET":
					fmt.Fprint(w, `{"apiUrl":"/api","downloadUrl":"/{accountId}/{blobId}","primaryAccounts":{"urn:ietf:params:jmap:mail":"acct"}}`)
				default:
					if holdLogin.Swap(false) {
						close(authed)
						select {
						case <-respond:
						case <-ctx.Done():
							return
						}
					}
					fmt.Fprint(w, `{"methodResponses":[["Email/get",{"accountId":"acct","state":"s1"},"mcms"]]}`)
				}
			}))
			defer srv.Close()
			defer cancel()
			old := http.DefaultTransport
			http.DefaultTransport = srv.Client().Transport
			defer func() { http.DefaultTransport = old }()
			core, err := domaincore.New(srv.URL, "manager", "test")
			if err != nil {
				t.Fatal(err)
			}
			dir, err := domain.NewDirectory(ctx, pool, core, "mx.example.test", "", "", nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			api := API{Directory: dir, Auth: auth.New(pool), JMAPURL: srv.URL, loginSlots: make(chan struct{}, 1)}
			if err := api.Auth.Migrate(ctx); err != nil {
				t.Fatal(err)
			}
			if _, err := pool.Exec(ctx, `INSERT INTO mcms_managed_domain(id,name,enabled,records) VALUES('d','example.test',true,'[]'); INSERT INTO mcms_managed_mailbox(address,domain_id,account_id) VALUES('box@example.test','d','acct')`); err != nil {
				t.Fatal(err)
			}
			client, err := stalwart.New(srv.URL, address, "old-password")
			if err != nil {
				t.Fatal(err)
			}
			api.Clients = map[string]clientEntry{address: {client: client}}
			if outcome == "memory" {
				api.Auth = nil
				api.sessions = make(map[[32]byte]session)
			}
			allow := func(d string) bool { return d == "example.test" }
			change := func() error { return dir.ResetMailboxPasswordScoped(ctx, address, "new-password", allow) }
			if outcome == "missing state" {
				if err := change(); !errors.Is(err, domaincore.ErrIncompleteSnapshot) {
					t.Fatal(err)
				}
				if _, err := dir.UpdateMailboxAliasesScoped(ctx, address, nil, allow); !errors.Is(err, domaincore.ErrIncompleteSnapshot) {
					t.Fatal(err)
				}
				if attempts.Load() != 0 {
					t.Fatal("mutation sent without state")
				}
				return
			}
			login := func(password string) *httptest.ResponseRecorder {
				r := httptest.NewRequestWithContext(ctx, "POST", "/api/v1/login", strings.NewReader(fmt.Sprintf(`{"username":%q,"password":%q}`, address, password)))
				r.Header.Set("Content-Type", "application/json")
				w := httptest.NewRecorder()
				api.login(w, r)
				return w
			}
			prior := login("old-password")
			if prior.Code != 200 {
				t.Fatal(prior.Body.String())
			}
			next := httptest.NewRequestWithContext(ctx, "GET", "/api/v1/mailboxes", nil)
			cookie := prior.Result().Cookies()[0]
			next.AddCookie(cookie)
			active, ok := api.currentSession(next)
			if !ok {
				t.Fatal("initial session missing")
			}
			holdLogin.Store(true)
			done := make(chan *httptest.ResponseRecorder, 1)
			go func() { done <- login("old-password") }()
			select {
			case <-authed:
			case w := <-done:
				t.Fatal(w.Body.String())
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			reset := make(chan error, 1)
			go func() { reset <- change() }()
			select {
			case <-started:
			case err := <-reset:
				t.Fatal(err)
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			blocked := func() {
				t.Helper()
				w := login("old-password")
				if w.Code != 401 || !strings.Contains(w.Body.String(), auth.ErrResetPending.Error()) || len(w.Result().Cookies()) != 0 {
					t.Fatal(w.Code, w.Body.String())
				}
			}
			blocked()
			if api.Auth != nil {
				candidate := active.identity
				candidate.CredVersion++
				candidate.TokenHash = auth.TokenHash("during")
				if err := api.Auth.CreateSession(ctx, candidate); !errors.Is(err, auth.ErrResetPending) {
					t.Fatal(err)
				}
				// Simulate an otherwise current session to isolate the pending check.
				if _, err := pool.Exec(ctx, `UPDATE mcms_session SET cred_version=cred_version+1`); err != nil {
					t.Fatal(err)
				}
				for _, read := range []func(context.Context, string) (auth.SessionRecord, error){api.Auth.LoadSession, api.Auth.CheckSession} {
					if _, err := read(ctx, cookie.Value); !errors.Is(err, pgx.ErrNoRows) {
						t.Fatal(err)
					}
				}
				if _, err := pool.Exec(ctx, `UPDATE mcms_session SET cred_version=cred_version-1`); err != nil {
					t.Fatal(err)
				}
			}
			if outcome == "post-bump failure" {
				if _, err := pool.Exec(ctx, `ALTER TABLE mcms_managed_mailbox ADD CONSTRAINT stay_pending CHECK(cred_reset_pending)`); err != nil {
					t.Fatal(err)
				}
			}
			close(commit)
			err = <-reset
			close(respond)
			if w := <-done; w.Code != 401 || len(w.Result().Cookies()) != 0 {
				t.Fatal(w.Code, w.Body.String())
			}
			if _, ok := api.currentSession(next); ok {
				t.Fatal("old password session survived reset")
			}
			password := "new-password"
			switch outcome {
			case "post-bump failure", "unavailable":
				if err == nil || outcome == "post-bump failure" && !errors.Is(err, domain.ErrPartialMutation) {
					t.Fatal(err)
				}
				blocked()
				if outcome == "unavailable" {
					if err := change(); !errors.Is(err, domaincore.ErrConflict) {
						t.Fatal(err)
					}
					blocked()
				}
				if outcome == "post-bump failure" {
					if _, err := pool.Exec(ctx, `ALTER TABLE mcms_managed_mailbox DROP CONSTRAINT stay_pending`); err != nil {
						t.Fatal(err)
					}
				}
				if err := change(); err != nil {
					t.Fatal(err)
				}
			case "conflict", "invalid":
				want := domaincore.ErrConflict
				if outcome == "invalid" {
					want = domaincore.ErrInvalidRequest
				}
				if !errors.Is(err, want) {
					t.Fatal(err)
				}
				password = "old-password"
			default:
				if err != nil {
					t.Fatal(err)
				}
			}
			if w := login(password); w.Code != 200 {
				t.Fatal(w.Code, w.Body.String())
			}
		})
	}
}

func TestSlidingSessionGETDoesNotWriteCookie(t *testing.T) {
	ctx := t.Context()
	pool := openAPITestDB(t)
	api := API{Auth: auth.New(pool)}
	if err := domain.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	if err := api.Auth.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO mcms_user(id,username,role,password_hash) VALUES ('op','op','super_admin','fixture')`); err != nil {
		t.Fatal(err)
	}
	if err := api.Auth.CreateSession(ctx, auth.SessionRecord{AuthSource: auth.DBUser, UserID: "op", TokenVersion: 1, TokenHash: auth.TokenHash("old"), ExpiresAt: time.Now().Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE mcms_session SET last_seen_at=now()-interval '1 hour'`); err != nil {
		t.Fatal(err)
	}
	router := chi.NewRouter()
	api.Register(router)
	r := httptest.NewRequest("GET", "/api/v1/session", nil)
	r.AddCookie(&http.Cookie{Name: "mcms_session", Value: "old"})
	w := httptest.NewRecorder()
	router.ServeHTTP(w, r)
	rec, err := api.Auth.CheckSession(ctx, "old")
	if err != nil || rec.ExpiresAt.Before(time.Now().Add(11*time.Hour)) || w.Code != 200 || len(w.Result().Header.Values("Set-Cookie")) != 0 {
		t.Fatal(w.Code, w.Header(), rec.ExpiresAt, err)
	}
}

func TestMailboxResetAfterMiddleware(t *testing.T) {
	ctx := t.Context()
	pool := openAPITestDB(t)
	dir, err := domain.NewDirectory(ctx, pool, nil, "mx.a.test", "", "", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	api := API{Directory: dir, Store: inbox.New(pool), Ops: ops.New(pool), Auth: auth.New(pool)}
	for _, migrate := range []func(context.Context) error{api.Auth.Migrate, api.Store.Migrate, api.Ops.Migrate} {
		if err := migrate(ctx); err != nil {
			t.Fatal(err)
		}
	}
	const addr = "box@a.test"
	var uid string
	if err := pool.QueryRow(ctx, `WITH d AS (INSERT INTO mcms_managed_domain(id,name,enabled,records) VALUES ('a','a.test',true,'[]') RETURNING id)
 INSERT INTO mcms_managed_mailbox(address,domain_id,account_id) SELECT $1,id,'acct' FROM d RETURNING mailbox_uid`, addr).Scan(&uid); err != nil {
		t.Fatal(err)
	}
	rec := auth.SessionRecord{Username: addr, Role: auth.Member, AuthSource: auth.Mailbox, MailboxBindings: map[string]string{addr: uid}, CredVersion: 1, ExpiresAt: time.Now().Add(time.Hour), TokenHash: auth.TokenHash("token")}
	if err := api.Auth.CreateSession(ctx, rec); err != nil {
		t.Fatal(err)
	}
	rec, err = api.Auth.LoadSession(ctx, "token")
	if err != nil {
		t.Fatal(err)
	}
	cached := context.WithValue(ctx, sessionKey{}, sessionFromRecord(rec))
	router := chi.NewRouter()
	router.HandleFunc("/mailboxes/{mailbox}/messages/{id}", api.message)
	if _, found, err := api.Store.ResolveMailbox(ctx, api.sessionMailboxScope(sessionFromRecord(rec), false), addr); err != nil || !found {
		t.Fatal("valid session was rejected", err)
	}
	for _, reset := range []string{"cred_reset_pending=true", "cred_version=2,cred_reset_pending=false"} {
		if _, err := pool.Exec(ctx, `UPDATE mcms_managed_mailbox SET `+reset); err != nil {
			t.Fatal(err)
		}
		for _, method := range []string{http.MethodGet, http.MethodPatch} {
			r := httptest.NewRequestWithContext(cached, method, "/mailboxes/"+addr+"/messages/one", strings.NewReader(`{"unread":false}`))
			r.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()
			router.ServeHTTP(w, r)
			if w.Code != 409 || !strings.Contains(w.Body.String(), "邮箱身份已变更") {
				t.Fatalf("%s %s: %d %s", reset, method, w.Code, w.Body)
			}
		}
		for _, tc := range []struct {
			handle     http.HandlerFunc
			path, body string
		}{
			{api.listBoxes, "/mailboxes", ""}, {api.listMessages, "/messages?mailbox=" + addr, ""}, {api.listMessages, "/messages", ""},
			{api.drafts, "/drafts?mailbox=" + addr, ""}, {api.drafts, "/drafts", `{"mailboxId":"box@a.test"}`},
			{api.sendMessage, "/send", `{"fromMailbox":"box@a.test","to":["to@a.test"],"subject":"stale"}`},
			{api.listSent, "/sent", ""}, {api.countSent, "/sent/count", ""},
		} {
			method := "GET"
			if tc.body != "" {
				method = "POST"
			}
			r := httptest.NewRequestWithContext(cached, method, tc.path, strings.NewReader(tc.body))
			r.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()
			tc.handle(w, r)
			if w.Code != 409 {
				t.Fatalf("%s %s: %d %s", reset, tc.path, w.Code, w.Body)
			}
		}
		_, err := api.Ops.SendMail(ctx, ops.SendMailInput{MailboxID: addr, MailboxUID: uid, FromAddress: addr, To: []string{"to@a.test"}, Subject: "stale", CredVersion: &rec.CredVersion})
		if !errors.Is(err, ops.ErrUnauthorizedSender) {
			t.Fatal("reservation accepted stale credentials", err)
		}
	}
}

func TestStaticAccountReplacement(t *testing.T) {
	pool := openAPITestDB(t)
	ctx := t.Context()
	store := auth.New(pool)
	sent := ops.New(pool)
	index := inbox.New(pool)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(store.Migrate(ctx))
	must(sent.Migrate(ctx))
	must(index.Migrate(ctx))
	var generation atomic.Int32
	var unrelated atomic.Int32
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if name, _, _ := r.BasicAuth(); name == "other@example.test" {
			unrelated.Add(1)
		}
		fmt.Fprintf(w, `{"apiUrl":"/api","downloadUrl":"/{accountId}/{blobId}","primaryAccounts":{"urn:ietf:params:jmap:mail":"acct%d"}}`, generation.Load())
	}))
	defer srv.Close()
	oldTransport := http.DefaultTransport
	http.DefaultTransport = srv.Client().Transport
	defer func() { http.DefaultTransport = oldTransport }()
	const address = "static@example.test"
	dir, err := domain.NewDirectory(ctx, pool, nil, "mx.example.test", "", "", nil, nil)
	must(err)
	api := API{Directory: dir, Ops: sent, Auth: store, JMAPURL: srv.URL, loginSlots: make(chan struct{}, 1), Config: receiveconfig.Config{Mailboxes: []receiveconfig.Mailbox{{Address: address}}}}
	c, err := stalwart.New(srv.URL, address, "password")
	must(err)
	api.AddStaticClient(address, c)
	other, err := stalwart.New(srv.URL, "other@example.test", "password")
	must(err)
	api.AddStaticClient("other@example.test", other)
	work, cancel := context.WithCancel(ctx)
	defer cancel()
	api.ManagedClients(work, "", "")(nil)
	api.Store = index
	unrelated.Store(0)
	req := httptest.NewRequest("GET", "/", nil)
	before, err := api.mailboxRecords(req)
	must(err)
	prior := before[address].MailboxUID
	if prior == "" || prior == "static:"+address {
		t.Fatal(prior)
	}
	bindings := map[string]string{address: prior}
	rec := auth.SessionRecord{AuthSource: auth.Mailbox, Role: auth.Member, Username: address, MailboxBindings: bindings, TokenHash: auth.TokenHash("prior"), ExpiresAt: time.Now().Add(time.Hour)}
	must(store.CreateSession(ctx, rec))
	_, err = store.LoadSession(ctx, "prior")
	must(err)
	_, err = pool.Exec(ctx, `INSERT INTO mcms_sent_message(id,mailbox_id,mailbox_uid,from_address,status) VALUES('prior',$1,$2,$1,'sent')`, address, prior)
	must(err)
	_, err = sent.GetSentMessage(ctx, bindings, "prior")
	must(err)
	q := inbox.Query{MailboxIDs: []string{address}, Owners: bindings}
	_, err = index.Search(ctx, q)
	must(err)
	generation.Add(1)
	cached, err := api.mailboxRecords(req)
	must(err)
	if cached[address].MailboxUID != prior {
		t.Fatal("ordinary directory read probed the upstream account")
	}
	post := func(handler http.HandlerFunc, body string, want int) {
		t.Helper()
		r := httptest.NewRequestWithContext(context.WithValue(ctx, sessionKey{}, sessionFromRecord(rec)), "POST", "/", strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		handler(w, r)
		if w.Code != want {
			t.Fatal(w.Code, w.Body.String())
		}
	}
	post(api.sendMessage, `{"fromMailbox":"static@example.test","to":["to@example.test"],"subject":"stale"}`, 409)
	after, err := api.mailboxRecords(req)
	must(err)
	if api.clientForUID(address, prior) != nil || api.clientForUID(address, after[address].MailboxUID) == nil {
		t.Fatal("registered client retained old incarnation")
	}
	_, err = store.LoadSession(ctx, "prior")
	if !errors.Is(err, pgx.ErrNoRows) {
		t.Fatal(err)
	}
	rec.TokenHash = auth.TokenHash("in-flight")
	if err := store.CreateSession(ctx, rec); err == nil {
		t.Fatal("issued stale static login")
	}
	if _, err = index.Search(ctx, q); !errors.Is(err, inbox.ErrMailboxChanged) {
		t.Fatal(err)
	}
	if _, err = sent.GetSentMessage(ctx, bindings, "prior"); !errors.Is(err, ops.ErrNotFound) {
		t.Fatal(err)
	}
	active := sessionFromRecord(auth.SessionRecord{Role: auth.Member, UserID: "member", AuthSource: auth.DBUser, MailboxBindings: bindings, ExpiresAt: time.Now().Add(time.Hour)})
	scope, ok := api.authorizedMailboxes(httptest.NewRecorder(), req.WithContext(context.WithValue(ctx, sessionKey{}, active)))
	if !ok || len(scope.ids) != 0 {
		t.Fatal("old grant survived replacement")
	}
	generation.Add(1)
	post(api.login, `{"username":"static@example.test","password":"password"}`, 401)
	if api.clientForUID(address, after[address].MailboxUID) != nil {
		t.Fatal("login retained old UID")
	}
	generation.Add(1)
	post(api.createUser, `{"username":"member","password":"member-password","mailboxGrants":["static@example.test"]}`, 409)
	var account string
	must(pool.QueryRow(ctx, `SELECT account_id FROM mcms_static_mailbox WHERE address=$1`, address).Scan(&account))
	if account != "acct3" || unrelated.Load() != 0 {
		t.Fatal(account, unrelated.Load())
	}
}

func TestBulkContinuesDuringStaticProbe(t *testing.T) {
	pool := openAPITestDB(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	const box = "static@example.test"
	api := API{Auth: auth.New(pool), BulkTimeout: 2 * time.Second, Config: receiveconfig.Config{Mailboxes: []receiveconfig.Mailbox{{Address: box}}}}
	index := inbox.New(pool)
	if err := index.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if err := api.Auth.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if err := ops.New(pool).Migrate(ctx); err != nil {
		t.Fatal(err)
	}

	firstUpdated := make(chan struct{})
	probing := make(chan struct{})
	release := make(chan struct{})
	var stallProbe, firstRefresh atomic.Bool
	firstRefresh.Store(true)
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "GET" {
			if stallProbe.CompareAndSwap(true, false) {
				close(probing)
				<-release
			}
			fmt.Fprint(w, `{"apiUrl":"/api","downloadUrl":"/{accountId}/{blobId}","primaryAccounts":{"urn:ietf:params:jmap:mail":"acct"}}`)
			return
		}
		var call struct{ MethodCalls [][3]json.RawMessage }
		if err := json.NewDecoder(r.Body).Decode(&call); err != nil {
			t.Error(err)
			return
		}
		if string(call.MethodCalls[0][0]) == `"Email/set"` {
			fmt.Fprint(w, `{"methodResponses":[["Email/set",{"accountId":"acct","updated":{"one":null,"two":null}},"mcms"]]}`)
			return
		}
		// The first mutation has succeeded. Hold its index refresh until discovery stalls.
		if firstRefresh.CompareAndSwap(true, false) {
			close(firstUpdated)
			select {
			case <-probing:
			case <-r.Context().Done():
			}
		}
		http.Error(w, "index offline", http.StatusServiceUnavailable)
	}))
	defer srv.Close()
	oldTransport := http.DefaultTransport
	http.DefaultTransport = srv.Client().Transport
	defer func() { http.DefaultTransport = oldTransport }()
	api.JMAPURL = srv.URL
	client, err := stalwart.New(srv.URL, box, "test")
	if err != nil {
		t.Fatal(err)
	}
	api.AddStaticClient(box, client)
	api.ManagedClients(ctx, "", "")(nil)
	// Install the index after initialization to exercise only request-driven refreshes.
	api.Store = index
	pinned := api.client(box)
	if pinned == nil {
		t.Fatal("static client missing after initial probe")
	}
	uid := pinned.MailboxUID()
	active := sessionFromRecord(auth.SessionRecord{Role: auth.SuperAdmin, AuthSource: auth.DBUser, UserID: "operator", ExpiresAt: time.Now().Add(time.Hour)})
	body := fmt.Sprintf(`{"action":"star","items":[{"mailboxId":%q,"mailboxUid":%q,"id":"one"},{"mailboxId":%q,"mailboxUid":%q,"id":"two"}]}`, box, uid, box, uid)
	r := httptest.NewRequest("POST", "/", strings.NewReader(body)).WithContext(context.WithValue(ctx, sessionKey{}, active))
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	done := make(chan struct{})
	start := time.Now()
	go func() { defer close(done); api.bulkMessages(w, r) }()
	defer func() { cancel(); <-done }()
	select {
	case <-firstUpdated:
	case <-done:
		t.Fatalf("first mutation failed: %s", w.Body)
	case <-time.After(api.BulkTimeout):
		t.Fatal("first mutation timed out")
	}
	stallProbe.Store(true)
	api.scheduler.SetMailboxes(map[string]string{box: uid})
	probeCtx, stopProbe := context.WithCancel(ctx)
	defer stopProbe()
	probeDone := make(chan error, 1)
	go func() { probeDone <- api.refreshStatic(probeCtx) }()
	defer close(release)
	select {
	case <-done:
		var result struct{ AppliedCount int }
		if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil || result.AppliedCount != 2 || time.Since(start) >= api.BulkTimeout {
			t.Fatalf("bulk during probe: %s", w.Body)
		}
	case <-time.After(api.BulkTimeout):
		t.Fatal("static probe blocked bulk client lookup")
	}
	wait, stop := context.WithTimeout(ctx, 50*time.Millisecond)
	defer stop()
	verified := make(chan error, 1)
	go func() { verified <- api.verifyStaticAccount(wait, box) }()
	select {
	case err := <-verified:
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("verification blocked behind probe")
	}
	stopProbe()
	if err := <-probeDone; !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if api.clientForUID(box, uid) != pinned || api.scheduler.Snapshot().Active != 1 {
		t.Fatal("canceled probe evicted healthy mailbox")
	}
	patch := httptest.NewRecorder()
	starred := true
	api.updateMessage(patch, httptest.NewRequest("PATCH", "/", nil), pinned, box, "one", messagePatch{Starred: &starred})
	var outcome struct {
		Code    string
		Applied bool
	}
	if patch.Code != 503 || json.Unmarshal(patch.Body.Bytes(), &outcome) != nil || outcome.Code != "index_refresh_pending" || !outcome.Applied {
		t.Fatal(patch.Code, patch.Body)
	}
}

func quarantineRequest(handler http.HandlerFunc, body string) *httptest.ResponseRecorder {
	method := "POST"
	if body == "" {
		method = "GET"
	}
	r := httptest.NewRequest(method, "/?limit=80", strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	active := sessionFromRecord(auth.SessionRecord{Role: auth.SuperAdmin, AuthSource: auth.DBUser, UserID: "operator"})
	r = r.WithContext(context.WithValue(r.Context(), adminSessionKey{}, active))
	w := httptest.NewRecorder()
	handler(w, r)
	return w
}

func TestRecreatedMailboxUIDFence(t *testing.T) {
	pool := openAPITestDB(t)
	ctx := t.Context()
	dir, err := domain.NewDirectory(ctx, pool, nil, "mx.example.test", "", "", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	api := API{Directory: dir, Store: inbox.New(pool), Ops: ops.New(pool)}
	if err := api.Store.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if err := api.Ops.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	const address = "box@example.test"
	if _, err := api.Ops.CreateRule(ctx, ops.RuleInput{Name: "read", MailboxFilter: address, Action: "mark_read"}); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO mcms_managed_domain(id,name,enabled,records) VALUES('d','example.test',true,'[]')`); err != nil {
		t.Fatal(err)
	}
	create := func(id string) string {
		t.Helper()
		var uid string
		if err := pool.QueryRow(ctx, `INSERT INTO mcms_managed_mailbox(address,domain_id,account_id) VALUES($1,'d',$2) RETURNING mailbox_uid`, address, id).Scan(&uid); err != nil {
			t.Fatal(err)
		}
		return uid
	}
	prior := create("old")
	if _, err := pool.Exec(ctx, `DELETE FROM mcms_managed_mailbox WHERE address=$1`, address); err != nil {
		t.Fatal(err)
	}
	uid := create("new")
	t.Run("compose", func(t *testing.T) {
		router := chi.NewRouter()
		api.Register(router)
		installTestSession(&api, "compose", session{user: receiveconfig.User{Name: "operator", Admin: true}, expires: time.Now().Add(time.Hour)})
		request := func(method, path, body string, want int) []byte {
			t.Helper()
			r := httptest.NewRequest(method, "/api/v1"+path, strings.NewReader(body))
			r.Header.Set("Content-Type", "application/json")
			r.AddCookie(&http.Cookie{Name: "mcms_session", Value: "compose"})
			w := httptest.NewRecorder()
			router.ServeHTTP(w, r)
			conflict := "mailbox_changed"
			if strings.Contains(body, `"draftId"`) {
				conflict = "draft_conflict"
			}
			if w.Code != want || (want == 409 && !strings.Contains(w.Body.String(), `"code":"`+conflict+`"`)) {
				t.Fatalf("%s %s: got %d %s, want %d", method, path, w.Code, w.Body.String(), want)
			}
			return w.Body.Bytes()
		}
		// A legacy create is still allowed. Its draft would be writable with just the address.
		var draft struct{ ID, MailboxUID string }
		body := request("POST", "/drafts", fmt.Sprintf(`{"mailboxId":%q}`, address), 200)
		if err := json.Unmarshal(body, &draft); err != nil || draft.ID == "" || draft.MailboxUID != uid {
			t.Fatalf("draft: %s, %v", body, err)
		}
		stale := fmt.Sprintf(`{"mailboxId":%q,"mailboxUid":%q,"subject":"stale","revision":1}`, address, prior)
		request("POST", "/drafts", stale, 409)
		request("PUT", "/drafts/"+draft.ID, stale, 409)
		for _, path := range []string{"/send", "/messages/send"} {
			request("POST", path, fmt.Sprintf(`{"fromMailbox":%q,"mailboxUid":%q,"to":["to@example.test"],"subject":"stale"}`, address, prior), 409)
		}
		request("PUT", "/drafts/"+draft.ID, fmt.Sprintf(`{"mailboxId":%q,"mailboxUid":%q,"revision":1}`, address, uid), 200)
		var drafts, receipts int
		if err := pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM mcms_draft), (SELECT count(*) FROM mcms_sent_message)`).Scan(&drafts, &receipts); err != nil || drafts != 1 || receipts != 0 {
			t.Fatalf("drafts=%d receipts=%d: %v", drafts, receipts, err)
		}
		send := func(rev int) {
			request("POST", "/send", fmt.Sprintf(`{"fromMailbox":%q,"draftId":%q,"draftRevision":%d,"to":["to@example.test"],"subject":"conflict"}`, address, draft.ID, rev), 409)
		}
		send(0)
		send(1)
		request("DELETE", "/drafts/"+draft.ID+"?revision=2", "", 200)
		send(2)
		ln, err := net.Listen("tcp4", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		defer ln.Close()
		var smtp atomic.Int32
		go func() {
			for {
				c, err := ln.Accept()
				if err != nil {
					return
				}
				smtp.Add(1)
				c.Close()
			}
		}()
		if _, err = pool.Exec(ctx, `INSERT INTO mcms_outbound_relay(id,name,host,port,security,is_default) VALUES ('local','test','127.0.0.1',$1,'plain',true)`, ln.Addr().(*net.TCPAddr).Port); err != nil {
			t.Fatal(err)
		}
		for _, mutation := range []string{`UPDATE mcms_draft SET revision=revision+1 WHERE id=$1`, `DELETE FROM mcms_draft WHERE id=$1`} {
			body := request("POST", "/drafts", fmt.Sprintf(`{"mailboxId":%q}`, address), 200)
			if err := json.Unmarshal(body, &draft); err != nil {
				t.Fatal(err)
			}
			wait, cancel := context.WithTimeout(ctx, 5*time.Second)
			defer cancel()
			tx, err := pool.Begin(wait)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(ctx)
			if _, err = tx.Exec(wait, mutation, draft.ID); err != nil {
				t.Fatal(err)
			}
			r := httptest.NewRequestWithContext(wait, "POST", "/api/v1/send", strings.NewReader(fmt.Sprintf(`{"fromMailbox":%q,"draftId":%q,"draftRevision":1,"to":["to@example.test"],"subject":"conflict"}`, address, draft.ID)))
			r.Header.Set("Content-Type", "application/json")
			r.AddCookie(&http.Cookie{Name: "mcms_session", Value: "compose"})
			w := httptest.NewRecorder()
			done := make(chan struct{})
			go func() { defer close(done); router.ServeHTTP(w, r) }()
			// Commit the competing writer only once reservation is waiting on its row.
			for {
				var blocked bool
				if err := tx.QueryRow(wait, `SELECT EXISTS(SELECT FROM pg_locks WHERE NOT granted AND pg_backend_pid()=ANY(pg_blocking_pids(pid)))`).Scan(&blocked); err != nil {
					t.Fatal(err)
				}
				if blocked {
					break
				}
				select {
				case <-done:
					t.Fatalf("reservation bypassed draft lock: %d %s", w.Code, w.Body)
				case <-time.After(5 * time.Millisecond):
				}
			}
			if err := tx.Commit(wait); err != nil {
				t.Fatal(err)
			}
			<-done
			if w.Code != 409 || !strings.Contains(w.Body.String(), `"code":"draft_conflict"`) || smtp.Load() != 0 {
				t.Fatal(w.Code, w.Body, smtp.Load())
			}
		}
		if err := pool.QueryRow(ctx, `SELECT count(*) FROM mcms_sent_message`).Scan(&receipts); err != nil || receipts != 0 {
			t.Fatal(receipts, err)
		}

	})
	if _, err := pool.Exec(ctx, `INSERT INTO mcms_inbox_sync(mailbox_id) VALUES('box@example.test');
	INSERT INTO mcms_inbox_message(mailbox_id,email_id,subject,sender,recipients,received_at,snippet,unread,starred,has_attachments,folder_roles,search_text,search_vector,scan_epoch)
	SELECT 'box@example.test',i::text,'','','',now(),'',false,false,false,ARRAY['junk'],'','',1 FROM generate_series(1,51) i`); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { t.Error("contacted replacement mailbox") }))
	defer srv.Close()
	old := http.DefaultTransport
	http.DefaultTransport = srv.Client().Transport
	defer func() { http.DefaultTransport = old }()
	c, err := stalwart.New(srv.URL, address, "pass")
	if err != nil {
		t.Fatal(err)
	}
	// A second instance may replace the owner before our client registry updates.
	c.PinAccount("old", prior)
	api.Clients = map[string]clientEntry{address: {client: c, uid: prior, accountID: "old"}}
	api.ApplyInboundRules(ctx, inbox.NewMessageEvent{Item: inbox.Item{MailboxID: address, MailboxUID: prior, ID: "1"}})
	c.PinAccount("new", uid)
	api.Clients = map[string]clientEntry{address: {client: c, uid: uid, accountID: "new"}}
	for _, stale := range []string{prior, ""} {
		api.ApplyInboundRules(ctx, inbox.NewMessageEvent{Item: inbox.Item{MailboxID: address, MailboxUID: stale, ID: "1"}})
		for _, handler := range []http.HandlerFunc{api.adminQuarantineRelease, api.adminQuarantineDelete} {
			w := quarantineRequest(handler, fmt.Sprintf(`{"items":[{"mailboxId":%q,"mailboxUid":%q,"emailId":"1"}]}`, address, stale))
			var result struct {
				Skipped, Failed, Released, Deleted int
				FailedItems                        []quarantineFailure
			}
			if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &result) != nil || result.Skipped != 1 || result.Failed+result.Released+result.Deleted != 0 || len(result.FailedItems) != 1 || result.FailedItems[0].EmailID != "1" || result.FailedItems[0].Reason == "" {
				t.Fatal(w.Code, w.Body.String())
			}
		}
		if err := api.Store.DeleteMessageForUID(ctx, address, stale, "1"); !errors.Is(err, inbox.ErrMailboxChanged) {
			t.Fatal(err)
		}
	}
	w := quarantineRequest(api.adminListQuarantine, "")
	var page struct {
		Items   []inbox.Item
		HasMore bool
	}
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &page) != nil || len(page.Items) != 50 || !page.HasMore {
		t.Fatal(w.Code, w.Body.String())
	}
	for _, item := range page.Items {
		if item.MailboxUID != uid {
			t.Fatal(item)
		}
	}
	if err := api.Store.DeleteMessageForUID(ctx, address, uid, "1"); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM mcms_inbox_message`).Scan(&count); err != nil || count != 50 {
		t.Fatal(count, err)
	}
}

func TestQuarantineSkipsOrdinaryMessages(t *testing.T) {
	var folderCalls, reads int
	var quarantined atomic.Bool
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "GET" {
			fmt.Fprint(w, `{"apiUrl":"/api","downloadUrl":"/{accountId}/{blobId}","primaryAccounts":{"urn:ietf:params:jmap:mail":"acct"}}`)
			return
		}
		var call struct{ MethodCalls [][3]json.RawMessage }
		if err := json.NewDecoder(r.Body).Decode(&call); err != nil {
			t.Error(err)
			return
		}
		var method string
		json.Unmarshal(call.MethodCalls[0][0], &method)
		switch method {
		case "Mailbox/get":
			folderCalls++
			fmt.Fprint(w, `{"methodResponses":[["Mailbox/get",{"accountId":"acct","list":[{"id":"J","role":"junk"}]},"mcms"]]}`)
		case "Email/get":
			reads++
			if quarantined.Load() {
				fmt.Fprint(w, `{"methodResponses":[["Email/get",{"accountId":"acct","state":"s1","list":[{"id":"junk","mailboxIds":{"J":true}}]},"mcms"]]}`)
				return
			}
			fmt.Fprint(w, `{"methodResponses":[["Email/get",{"accountId":"acct","state":"s1","list":[{"id":"normal","mailboxIds":{"I":true}}]},"mcms"]]}`)
		case "Email/set":
			if !quarantined.Load() {
				t.Error("mutated ordinary message")
			}
			fmt.Fprint(w, `{"methodResponses":[["Email/set",{"accountId":"acct","destroyed":["junk"]},"mcms"]]}`)
		default:
			t.Errorf("unexpected mutation %s", method)
		}
	}))
	defer srv.Close()
	old := http.DefaultTransport
	http.DefaultTransport = srv.Client().Transport
	defer func() { http.DefaultTransport = old }()
	client, err := stalwart.New(srv.URL, "box@example.test", "password")
	if err != nil {
		t.Fatal(err)
	}
	api := API{Clients: map[string]clientEntry{"box@example.test": {client: client, uid: "static:box@example.test"}}, Config: receiveconfig.Config{Mailboxes: []receiveconfig.Mailbox{{Address: "box@example.test"}}}}
	for _, handler := range []http.HandlerFunc{api.adminQuarantineDelete, api.adminQuarantineRelease} {
		w := quarantineRequest(handler, `{"items":[{"mailboxId":"box@example.test","mailboxUid":"static:box@example.test","emailId":"normal"},{"mailboxId":"box@example.test","mailboxUid":"static:box@example.test","emailId":"normal"}]}`)
		if w.Code != 200 || !strings.Contains(w.Body.String(), `"skipped":2`) {
			t.Fatal(w.Code, w.Body.String())
		}
	}
	if folderCalls != 2 || reads != 4 {
		t.Fatalf("folder/message lookups %d/%d", folderCalls, reads)
	}
	t.Run("index cleanup pending", func(t *testing.T) {
		api.Store = inbox.New(openAPITestDB(t)) // Unmigrated index simulates a local failure after Email/set.
		quarantined.Store(true)
		w := quarantineRequest(api.adminQuarantineDelete, `{"items":[{"mailboxId":"box@example.test","mailboxUid":"static:box@example.test","emailId":"junk"}]}`)
		if w.Code != 200 || !strings.Contains(w.Body.String(), `"indexPending":1`) || !strings.Contains(w.Body.String(), `"deleted":1`) {
			t.Fatal(w.Code, w.Body.String())
		}
	})
}
