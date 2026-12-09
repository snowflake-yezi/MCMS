package receive

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"mcms/internal/auth"
	"mcms/internal/inbox"
	"mcms/internal/ops"
	"mcms/internal/receiveconfig"
	"mcms/internal/stalwart"
)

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
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"apiUrl":"/api","downloadUrl":"/{accountId}/{blobId}","primaryAccounts":{"urn:ietf:params:jmap:mail":"acct%d"}}`, generation.Load())
	}))
	defer srv.Close()
	oldTransport := http.DefaultTransport
	http.DefaultTransport = srv.Client().Transport
	defer func() { http.DefaultTransport = oldTransport }()
	const address = "static@example.test"
	api := API{Auth: store, JMAPURL: srv.URL, Config: receiveconfig.Config{Mailboxes: []receiveconfig.Mailbox{{Address: address}}}}
	c, err := stalwart.New(srv.URL, address, "password")
	must(err)
	api.AddStaticClient(address, c)
	work, cancel := context.WithCancel(ctx)
	defer cancel()
	api.ManagedClients(work, "", "")(nil)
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
	active := sessionFromRecord(auth.SessionRecord{Role: auth.Member, AuthSource: auth.DBUser, MailboxBindings: bindings, ExpiresAt: time.Now().Add(time.Hour)})
	scope, ok := api.authorizedMailboxes(httptest.NewRecorder(), req.WithContext(context.WithValue(ctx, sessionKey{}, active)))
	if !ok || len(scope.ids) != 0 {
		t.Fatal("old grant survived replacement")
	}
}

func TestQuarantineSkipsOrdinaryMessages(t *testing.T) {
	var folderCalls, reads int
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
			fmt.Fprint(w, `{"methodResponses":[["Email/get",{"accountId":"acct","state":"s1","list":[{"id":"normal","mailboxIds":{"I":true}}]},"mcms"]]}`)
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
	api := API{}
	api.AddStaticClient("box@example.test", client)
	for _, handler := range []http.HandlerFunc{api.adminQuarantineDelete, api.adminQuarantineRelease} {
		req := httptest.NewRequest("POST", "/", strings.NewReader(`{"items":[{"mailboxId":"box@example.test","id":"normal"},{"mailboxId":"box@example.test","id":"normal"}]}`))
		req.Header.Set("Content-Type", "application/json")
		req = req.WithContext(context.WithValue(req.Context(), adminSessionKey{}, session{user: receiveconfig.User{Admin: true}}))
		w := httptest.NewRecorder()
		handler(w, req)
		if w.Code != 200 || !strings.Contains(w.Body.String(), `:0`) {
			t.Fatal(w.Code, w.Body.String())
		}
	}
	if folderCalls != 2 || reads != 4 {
		t.Fatalf("folder/message lookups %d/%d", folderCalls, reads)
	}
}
