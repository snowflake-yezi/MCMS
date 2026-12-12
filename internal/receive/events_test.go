package receive

import (
	"bufio"
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"mcms/internal/auth"
	"mcms/internal/domain"
	"mcms/internal/inbox"
	"mcms/internal/receiveconfig"
)

func TestMailEventStream(t *testing.T) {
	const box = "mail@allowed.test"
	shutdown, stop := context.WithCancel(t.Context())
	defer stop()
	api := API{ShutdownCtx: shutdown, Clients: map[string]clientEntry{box: {uid: "replacement"}}, refreshStatic: func(context.Context) error { t.Error("unexpected static probe"); return nil }, Config: receiveconfig.Config{Mailboxes: []receiveconfig.Mailbox{{Address: box}, {Address: "other@denied.test"}}}}
	router := chi.NewRouter()
	api.Register(router)
	server := httptest.NewServer(router)
	defer server.Close()
	pool := openAPITestDB(t)
	api.Auth = auth.New(pool)
	api.Store = inbox.New(pool)
	if err := api.Store.Migrate(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := domain.Migrate(t.Context(), pool); err != nil {
		t.Fatal(err)
	}
	if err := api.Auth.Migrate(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(t.Context(), `INSERT INTO mcms_managed_domain(id,name,enabled,records) VALUES ('d','allowed.test',true,'[]');
	INSERT INTO mcms_managed_mailbox(address,domain_id,account_id) VALUES ('mail@allowed.test','d','acct');
	UPDATE mcms_managed_mailbox SET mailbox_uid='replacement' WHERE address='mail@allowed.test';
	INSERT INTO mcms_user(id, username, role, password_hash) VALUES ('operator','operator','domain_admin','fixture'); INSERT INTO mcms_user_domain_grant VALUES ('operator','allowed.test')`); err != nil {
		t.Fatal(err)
	}
	if err := api.Auth.CreateSession(t.Context(), auth.SessionRecord{AuthSource: auth.DBUser, UserID: "operator", TokenVersion: 1, TokenHash: auth.TokenHash("token"), ExpiresAt: time.Now().Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 6*time.Second)
	defer cancel()
	connect := func(cookie string, status int) *http.Response {
		t.Helper()
		req, _ := http.NewRequestWithContext(ctx, "GET", server.URL+"/api/v1/events", nil)
		req.AddCookie(&http.Cookie{Name: "mcms_session", Value: cookie})
		resp, err := server.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		if resp.StatusCode != status {
			resp.Body.Close()
			t.Fatalf("status %d, want %d", resp.StatusCode, status)
		}
		return resp
	}
	connect("expired", 401).Body.Close()
	first := connect("token", 200)
	defer first.Body.Close()
	if first.Header.Get("X-Accel-Buffering") != "no" || !strings.HasPrefix(first.Header.Get("Content-Type"), "text/event-stream") {
		t.Fatal(first.Header)
	}
	reader := bufio.NewReader(first.Body)
	frame := func() string {
		t.Helper()
		var b strings.Builder
		for {
			line, err := reader.ReadString('\n')
			if err != nil {
				t.Fatal(err)
			}
			b.WriteString(line)
			if line == "\n" {
				return b.String()
			}
		}
	}
	if got := frame(); got != ": connected\n\n" {
		t.Fatal(got)
	}
	for range 3 {
		resp := connect("token", 200)
		defer resp.Body.Close()
	}
	connect("token", 429).Body.Close()
	api.PublishMailboxChange("other@denied.test", "other", nil)
	api.PublishMailboxChange(box, "old", nil)
	api.PublishMailboxChange(box, "replacement", []inbox.NewMessageEvent{{Item: inbox.Item{Subject: "private", FolderRoles: []string{"junk"}}, BodyText: "secret"}})
	if got := frame(); got != "event: mail\ndata: {\"mailboxId\":\"mail@allowed.test\",\"createdCount\":1,\"folders\":[\"junk\"]}\n\n" {
		t.Fatal(got)
	}
	// Another process replaces the owner while this registry is still stale.
	if _, err := pool.Exec(ctx, `UPDATE mcms_managed_mailbox SET mailbox_uid='new' WHERE address=$1`, box); err != nil {
		t.Fatal(err)
	}
	api.PublishMailboxChange(box, "replacement", nil)
	if rest, err := io.ReadAll(reader); err != nil || len(rest) != 0 {
		t.Fatalf("stale incarnation: %q, %v", rest, err)
	}
	if _, err := pool.Exec(ctx, `UPDATE mcms_managed_mailbox SET mailbox_uid='replacement' WHERE address=$1`, box); err != nil {
		t.Fatal(err)
	}
	revoked := connect("token", 200)
	defer revoked.Body.Close()
	reader = bufio.NewReader(revoked.Body)
	if got := frame(); got != ": connected\n\n" {
		t.Fatal(got)
	}
	if _, err := pool.Exec(t.Context(), `DELETE FROM mcms_user_domain_grant WHERE user_id='operator'`); err != nil {
		t.Fatal(err)
	}
	api.PublishMailboxChange(box, "replacement", nil)
	if rest, err := io.ReadAll(reader); err != nil || len(rest) != 0 {
		t.Fatalf("revoked stream: %q, %v", rest, err)
	}
	// Shutdown releases idle streams and their slots with no client disconnect.
	cancelled := connect("token", 200)
	defer cancelled.Body.Close()
	stop()
	if rest, err := io.ReadAll(cancelled.Body); err != nil || string(rest) != ": connected\n\n" {
		t.Fatalf("shutdown stream: %q, %v", rest, err)
	}
	for deadline := time.Now().Add(2 * time.Second); ; {
		api.events.mu.Lock()
		count := len(api.events.subscribers)
		api.events.mu.Unlock()
		if count == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("%d streams still registered", count)
		}
		time.Sleep(time.Millisecond)
	}
}
func TestEventHubGlobalLimitAndSlowReaders(t *testing.T) {
	api := API{Clients: map[string]clientEntry{"a": {uid: "uid"}}}
	for i := range 256 {
		if api.events.subscribe(eventScope{principal: fmt.Sprint(i), allManaged: true}) == nil {
			t.Fatal(i)
		}
	}
	if api.events.subscribe(eventScope{principal: "extra"}) != nil {
		t.Fatal("global cap exceeded")
	}
	for range 40 {
		api.PublishMailboxChange("a", "uid", nil)
	}
	if api.events.dropped != 8*256 {
		t.Fatal(api.events.dropped)
	}
}

func TestEventPublicationIndependentOfSessionAndDirectory(t *testing.T) {
	api := API{Clients: map[string]clientEntry{}, sessions: map[[32]byte]session{sha256.Sum256([]byte("token")): sessionFromRecord(auth.SessionRecord{AuthSource: auth.DBUser, UserID: "admin", Role: auth.SuperAdmin, ExpiresAt: time.Now().Add(time.Hour)})}}
	for i := range 10000 {
		api.Clients[fmt.Sprint(i)] = clientEntry{uid: "uid"}
	}
	r := httptest.NewRequest("GET", "/", nil)
	r.AddCookie(&http.Cookie{Name: "mcms_session", Value: "token"})
	scope, ok := api.liveEventScope(t.Context(), r)
	if !ok || !scope.allManaged || scope.explicit != nil || scope.domains != nil {
		t.Fatal("expected compact super-admin scope")
	}
	sub := api.events.subscribe(scope)
	api.mutex.Lock() // block session validation while the consumer is stalled
	for range cap(sub.events) {
		api.PublishMailboxChange("0", "uid", nil)
	}
	start := time.Now()
	api.PublishMailboxChange("0", "uid", nil)
	elapsed := time.Since(start)
	api.mutex.Unlock()
	if elapsed >= 10*time.Millisecond || !sub.overflow.Load() {
		t.Fatal(elapsed)
	}
	api.Clients["0"] = clientEntry{uid: "new"}
	if api.validEvent(t.Context(), r, scope, <-sub.events) {
		t.Fatal("delivered stale mailbox event")
	}
}

type eventWriter struct {
	*httptest.ResponseRecorder
	frames chan string
	resume chan struct{}
	ctx    context.Context
}

func (w *eventWriter) Write(data []byte) (int, error) {
	select {
	case w.frames <- string(data):
	case <-w.ctx.Done():
		return 0, w.ctx.Err()
	}
	select {
	case <-w.resume:
		return len(data), nil
	case <-w.ctx.Done():
		return 0, w.ctx.Err()
	}
}

func TestEventStreamResync(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	api := API{Clients: map[string]clientEntry{"a": {uid: "uid"}}, sessions: map[[32]byte]session{}}
	api.sessions[sha256.Sum256([]byte("token"))] = sessionFromRecord(auth.SessionRecord{AuthSource: auth.DBUser, UserID: "user", Role: auth.Member, MailboxBindings: map[string]string{"a": "uid"}, ExpiresAt: time.Now().Add(time.Hour)})
	r := httptest.NewRequestWithContext(ctx, "GET", "/", nil)
	r.AddCookie(&http.Cookie{Name: "mcms_session", Value: "token"})
	w := &eventWriter{httptest.NewRecorder(), make(chan string), make(chan struct{}), ctx}
	done := make(chan struct{})
	go func() { defer close(done); api.streamEvents(w, r) }()
	defer func() { cancel(); <-done }()
	select {
	case <-w.frames:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	for range 33 {
		api.PublishMailboxChange("a", "uid", nil)
	}
	close(w.resume)
	select {
	case frame := <-w.frames:
		if frame != "event: resync\ndata: {}\n\n" {
			t.Fatal(frame)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
}
