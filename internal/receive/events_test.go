package receive

import (
	"bufio"
	"context"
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
	if err := domain.Migrate(t.Context(), pool); err != nil {
		t.Fatal(err)
	}
	if err := api.Auth.Migrate(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(t.Context(), `INSERT INTO mcms_user(id, username, role, password_hash) VALUES ('operator','operator','domain_admin','fixture'); INSERT INTO mcms_user_domain_grant VALUES ('operator','allowed.test')`); err != nil {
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
		if api.events.subscribe(mailboxScope{draftOwner: fmt.Sprint(i), owners: map[string]string{"a": "uid"}}, func() bool { return true }) == nil {
			t.Fatal(i)
		}
	}
	if api.events.subscribe(mailboxScope{draftOwner: "extra"}, func() bool { return true }) != nil {
		t.Fatal("global cap exceeded")
	}
	for range 40 {
		api.PublishMailboxChange("a", "uid", nil)
	}
}
