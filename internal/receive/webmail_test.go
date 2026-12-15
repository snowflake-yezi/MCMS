package receive

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"github.com/go-chi/chi/v5"
	"mcms/internal/auth"
	"mcms/internal/delivery"
	"mcms/internal/domain"
	"mcms/internal/inbox"
	"mcms/internal/ops"
	"mcms/internal/receiveconfig"
	"mcms/internal/stalwart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestWebmailScopeAndFilters(t *testing.T) {
	pool := openAPITestDB(t)
	ctx := t.Context()
	const box = "me@allowed.test"
	const other = "me@other.test"
	api := API{Config: receiveconfig.Config{Mailboxes: []receiveconfig.Mailbox{{Address: box}, {Address: other}}}, Store: inbox.New(pool), Ops: ops.New(pool)}
	if err := api.Ops.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if err := api.Store.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	directory, err := domain.NewDirectory(ctx, pool, nil, "", "", "", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	api.Directory = directory
	router := chi.NewRouter()
	api.Register(router)
	api.sessions[sha256.Sum256([]byte("token"))] = session{identity: auth.SessionRecord{Role: auth.DomainAdmin, AuthSource: auth.DBUser, UserID: "operator", DomainGrants: []string{"allowed.test"}}, user: receiveconfig.User{Name: "operator"}, expires: time.Now().Add(time.Hour)}
	req := func(method, path, body string, code int, sessionKeys ...string) []byte {
		t.Helper()
		r := httptest.NewRequest(method, "/api/v1/"+path, strings.NewReader(body))
		r.AddCookie(&http.Cookie{Name: "mcms_session", Value: "token"})
		r.Header.Set("Content-Type", "application/json")
		for _, key := range sessionKeys {
			r.Header.Add("X-MCMS-Session-Key", key)
		}
		w := httptest.NewRecorder()
		router.ServeHTTP(w, r)
		if w.Code != code {
			t.Fatalf("%s %s: %d %s", method, path, w.Code, w.Body.String())
		}
		return w.Body.Bytes()
	}
	for _, m := range []struct{ id, box, uid, from string }{{"out", box, "static:" + box, box}, {"stale", box, "old", box}, {"private", box, "static:" + box, "alias@other.test"}, {"foreign", other, "static:" + other, "alias@allowed.test"}} {
		if _, err := pool.Exec(ctx, `INSERT INTO mcms_sent_message(id,mailbox_id,mailbox_uid,from_address,status,sent_at) VALUES($1,$2,$3,$4,'sent','2026-01-04T12:00:00Z')`, m.id, m.box, m.uid, m.from); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := pool.Exec(ctx, `INSERT INTO mcms_inbox_sync(mailbox_id) VALUES($1),($2)`, box, other); err != nil {
		t.Fatal(err)
	}
	for _, addr := range []string{box, other} {
		if _, err := pool.Exec(ctx, `INSERT INTO mcms_inbox_message(mailbox_id,email_id,subject,sender,recipients,received_at,snippet,unread,starred,has_attachments,folder_roles,search_text,search_vector,scan_epoch) VALUES($1,'in','hello','A%_B', $1,'2026-01-03T22:00:00Z','test',true,false,false,'{inbox}','hello','',0)`, addr); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		params string
		want   int
	}{{"sender=%25_&after=2026-01-03&before=2026-01-03", 1}, {"sender=%25X", 0}, {"domain=other.test", 0}, {"after=2026-01-04", 0}, {"before=2026-01-03T21:00:00Z", 0}, {"after=2026-01-03T22:00:00.000Z&before=2026-01-03T22:00:00.001Z", 1}, {"after=2026-01-03T22:00:00.001Z", 0}, {"before=2026-01-03T22:00:00.000Z", 0}} {
		var res inbox.Result
		if err := json.Unmarshal(req("GET", "messages?"+tc.params, "", 200), &res); err != nil || len(res.Items) != tc.want {
			t.Fatal(tc, res, err)
		}
	}
	req("GET", "messages?before=2026-02-30", "", 400)
	for _, tc := range []struct {
		direction string
		ids       []string
	}{{"all", []string{"out", "in"}}, {"inbound", []string{"in"}}, {"outbound", []string{"out"}}} {
		var res struct{ Entries []ops.DeliveryEntry }
		if err := json.Unmarshal(req("GET", "admin/logs/deliveries?direction="+tc.direction, "", 200), &res); err != nil || len(res.Entries) != len(tc.ids) {
			t.Fatal(tc, res, err)
		}
		for i, id := range tc.ids {
			if res.Entries[i].ID != id {
				t.Fatal(tc, res)
			}
		}
	}
	for _, path := range []string{"admin/quarantine?q=", "admin/logs/deliveries?direction=inbound&q="} {
		req("GET", path+strings.Repeat("x", 257), "", 400)
	}
	t.Run("keyset across tied timestamps and literal sent search", func(t *testing.T) {
		if _, err := pool.Exec(ctx, `UPDATE mcms_sent_message SET sent_at='2026-01-03T22:00:00Z'; INSERT INTO mcms_sent_message(id,mailbox_id,mailbox_uid,from_address,subject,sent_at) SELECT 'A',mailbox_id,mailbox_uid,from_address,'!_%',sent_at FROM mcms_sent_message WHERE id='out'`); err != nil {
			t.Fatal(err)
		}
		defer pool.Exec(ctx, `DELETE FROM mcms_sent_message WHERE id='A'`)
		cursor := ""
		for i, want := range []string{"outbound/A", "outbound/out", "inbound/in"} {
			var page struct {
				Entries    []ops.DeliveryEntry
				HasMore    bool
				NextCursor string
			}
			if err := json.Unmarshal(req("GET", "admin/logs/deliveries?limit=1&cursor="+cursor, "", 200), &page); err != nil || len(page.Entries) != 1 || page.Entries[0].Direction+"/"+page.Entries[0].ID != want || page.HasMore != (i < 2) || (page.NextCursor != "") != page.HasMore {
				t.Fatal(page, err)
			}
			cursor = page.NextCursor
		}
		req("GET", "admin/logs/deliveries?cursor=bad", "", 400)
		for _, pair := range [][2]string{{"box\x00", "id"}, {"box", "id\x00"}, {"box", strings.Repeat("a", 513)}} {
			cursor := delivery.Cursor{Timestamp: time.Now(), Direction: "inbound", Mailbox: pair[0], ID: pair[1]}
			req("GET", "admin/logs/deliveries?cursor="+cursor.Encode(), "", 400)
		}
		for _, q := range []string{"%", "_", "!"} {
			for _, path := range []string{"sent?q=", "admin/logs/deliveries?direction=outbound&q="} {
				res := string(req("GET", path+url.QueryEscape(q), "", 200))
				if !strings.Contains(res, `"id":"A"`) || strings.Contains(res, `"id":"out"`) {
					t.Fatal(path, q, res)
				}
			}
		}
	})
	t.Run("draft HTTP owner binding", func(t *testing.T) {
		var d ops.Draft
		if err := json.Unmarshal(req("POST", "drafts", `{"mailboxId":"me@allowed.test","subject":"draft","text":"body","clientKey":"send-key","createKey":"create-key"}`, 200), &d); err != nil {
			t.Fatal(err)
		}
		var owner string
		if err := pool.QueryRow(ctx, `SELECT owner_key FROM mcms_draft WHERE id=$1`, d.ID).Scan(&owner); err != nil || owner != "user:operator" {
			t.Fatal(owner, err)
		}
		req("PUT", "drafts/"+d.ID, `{"mailboxId":"me@allowed.test","subject":"updated","revision":1}`, 200)
		var replay ops.Draft
		if err := json.Unmarshal(req("POST", "drafts", `{"mailboxId":"me@allowed.test","createKey":"create-key"}`, 200), &replay); err != nil || replay.ID != d.ID || replay.Revision != 2 {
			t.Fatal(replay, err)
		}
		if got := string(req("GET", "drafts/count", "", 200)); !strings.Contains(got, `"count":1`) {
			t.Fatal(got)
		}
		if got := string(req("GET", "drafts", "", 200)); strings.Contains(got, `"text":`) || strings.Contains(got, `"html":`) || !strings.Contains(got, `"snippet":`) {
			t.Fatal(got)
		}
		req("PUT", "drafts/"+d.ID, `{"mailboxId":"me@allowed.test"}`, 400)
		req("PUT", "drafts/"+d.ID, `{"mailboxId":"me@allowed.test","revision":1}`, 409)
		req("DELETE", "drafts/"+d.ID+"?revision=1", "", 409)
		if got := string(req("GET", "drafts/"+d.ID, "", 200)); !strings.Contains(got, `"subject":"updated"`) || !strings.Contains(got, `"revision":2`) {
			t.Fatal(got)
		}
		req("POST", "drafts", `{"mailboxId":"me@allowed.test","fromAddress":"outside@other.test"}`, 403)
		req("POST", "drafts", `{"mailboxId":"me@allowed.test","text":"`+strings.Repeat("x", 512<<10)+`"}`, 200)
		if res := req("POST", "drafts", `{"mailboxId":"me@allowed.test","text":"`+strings.Repeat("x", 16<<20)+`"}`, 413); !strings.Contains(string(res), `"code":"payload_too_large"`) {
			t.Fatal(string(res))
		}
		for _, stale := range []string{"previous-session", ""} {
			got := req("DELETE", "drafts/"+d.ID, "", 409, stale)
			if !strings.Contains(string(got), `"code":"session_changed"`) {
				t.Fatal(string(got))
			}
		}
		req("GET", "drafts/"+d.ID, "", 200)
		req("DELETE", "drafts?createKey=create-key", "", 409, api.sessions[sha256.Sum256([]byte("token"))].publicKey())
		if err := json.Unmarshal(req("GET", "drafts/"+d.ID, "", 200), &replay); err != nil || replay.Revision != 2 || replay.Subject != "updated" {
			t.Fatal(replay, err)
		}
		// A failed cancellation must also leave create replays available.
		req("POST", "drafts", `{"mailboxId":"me@allowed.test","createKey":"create-key"}`, 200)
		const fresh = `{"mailboxId":"me@allowed.test","createKey":"fresh"}`
		if err := json.Unmarshal(req("POST", "drafts", fresh, 200), &d); err != nil || d.Revision != 1 {
			t.Fatal(d, err)
		}
		req("DELETE", "drafts?createKey=fresh", "", 200)
		req("DELETE", "drafts?createKey=fresh", "", 200)
		req("GET", "drafts/"+d.ID, "", 404)
		req("POST", "drafts", fresh, 409)
	})
	t.Run("config replacement cannot access predecessor draft", func(t *testing.T) {
		key := sha256.Sum256([]byte("token"))
		prev := api.sessions[key]
		defer func() { api.sessions[key] = prev }()
		u := receiveconfig.User{Name: "shared", Hash: receiveconfig.HashPassword("original"), Mailboxes: []string{box}}
		bind := func() {
			api.Config.Users = []receiveconfig.User{u}
			api.sessions[key] = sessionFromRecord(auth.SessionRecord{Username: u.Name, AuthSource: auth.ConfigUser, TokenVersion: configVersion(u), MailboxBindings: map[string]string{box: "static:" + box}, ExpiresAt: time.Now().Add(time.Hour)})
		}
		bind()
		identity := string(req("GET", "session", "", 200))
		var d ops.Draft
		if err := json.Unmarshal(req("POST", "drafts", `{"mailboxId":"me@allowed.test","text":"private"}`, 200), &d); err != nil {
			t.Fatal(err)
		}
		u.Hash = receiveconfig.HashPassword("replacement")
		api.Config.Users = []receiveconfig.User{u}
		req("GET", "drafts", "", 401)
		bind()
		if string(req("GET", "session", "", 200)) == identity {
			t.Fatal("principal key reused")
		}
		if got := string(req("GET", "drafts", "", 200)); strings.Contains(got, d.ID) {
			t.Fatal(got)
		}
		req("GET", "drafts/"+d.ID, "", 404)
		req("PUT", "drafts/"+d.ID, `{"mailboxId":"me@allowed.test","revision":1}`, 404)
		req("DELETE", "drafts/"+d.ID, "", 404)
	})
	var count struct{ Total int }
	if err := json.Unmarshal(req("GET", "sent/count", "", 200), &count); err != nil || count.Total != 1 {
		t.Fatal(count, err)
	}
	req("POST", "messages/bulk", `{"items":[{"id":"in","mailboxId":"me@other.test"}],"action":"star"}`, 404)
	api.Clients = map[string]clientEntry{box: {uid: "old"}}
	req("POST", "messages/bulk", `{"items":[{"id":"in","mailboxId":"me@allowed.test"}],"action":"star"}`, 409)
	t.Run("bulk preflight and partial outcomes", func(t *testing.T) {
		var mutations []string
		var delayRefresh atomic.Bool
		var jmapCalls atomic.Int32
		srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			jmapCalls.Add(1)
			if r.Method == "GET" {
				fmt.Fprint(w, `{"apiUrl":"/api","downloadUrl":"/{accountId}/{blobId}","primaryAccounts":{"urn:ietf:params:jmap:mail":"acct"}}`)
				return
			}
			var call struct{ MethodCalls [][3]json.RawMessage }
			if err := json.NewDecoder(r.Body).Decode(&call); err != nil {
				t.Error(err)
				return
			}
			if string(call.MethodCalls[0][0]) == `"Email/get"` {
				fmt.Fprint(w, `{"methodResponses":[["Email/get",{"accountId":"acct","list":[{"id":"in"}]},"mcms"]]}`)
				return
			}
			if string(call.MethodCalls[0][0]) != `"Email/set"` {
				if delayRefresh.Load() {
					select {
					case <-r.Context().Done():
					case <-time.After(3 * time.Second):
					}
					return
				}
				http.Error(w, "index offline", 503)
				return
			}
			var args struct{ Update map[string]any }
			json.Unmarshal(call.MethodCalls[0][1], &args)
			for id := range args.Update {
				mutations = append(mutations, id)
			}
			fmt.Fprint(w, `{"methodResponses":[["Email/set",{"accountId":"acct","updated":{"in":null}},"mcms"]]}`)
		}))
		defer srv.Close()
		old := http.DefaultTransport
		http.DefaultTransport = srv.Client().Transport
		defer func() { http.DefaultTransport = old }()
		client, err := stalwart.New(srv.URL, box, "test")
		if err != nil {
			t.Fatal(err)
		}
		api.Clients[box] = clientEntry{uid: "static:" + box, client: client}
		path := "mailboxes/" + box + "/messages/in"
		req("PATCH", path, `{"mailboxUid":"previous","starred":true}`, 409)
		for _, suffix := range []string{"", "/raw", "/attachments/part"} {
			req("GET", path+suffix+"?mailboxUid=previous", "", 409)
		}
		if jmapCalls.Load() != 0 {
			t.Fatal("stale message request reached JMAP")
		}
		var detail inbox.Item
		if err := json.Unmarshal(req("GET", path, "", 200), &detail); err != nil || detail.MailboxUID != "static:"+box {
			t.Fatal(detail, err)
		}
		var list inbox.Result
		if err := json.Unmarshal(req("GET", "messages", "", 200), &list); err != nil || len(list.Items) != 1 || list.Items[0].MailboxUID != "static:"+box {
			t.Fatal(list, err)
		}
		batch := func(uid string) string {
			return fmt.Sprintf(`{"action":"star","items":[{"mailboxId":%q,"mailboxUid":%q,"id":"in"},{"mailboxId":%q,"mailboxUid":%q,"id":"missing"}]}`, box, list.Items[0].MailboxUID, box, uid)
		}
		req("POST", "messages/bulk", batch("previous-incarnation"), 409)
		if len(mutations) != 0 {
			t.Fatal(mutations)
		}
		var result struct {
			OK                                             bool
			Results                                        []bulkResult
			AppliedCount, RefreshPendingCount, FailedCount int
		}
		if err := json.Unmarshal(req("POST", "messages/bulk", batch(list.Items[0].MailboxUID), 200), &result); err != nil || result.OK || result.AppliedCount != 1 || result.RefreshPendingCount != 1 || result.FailedCount != 1 || !slices.Equal(mutations, []string{"in", "missing"}) || len(result.Results) != 2 || result.Results[0].Status != "applied_refresh_pending" || result.Results[1].Status != "failed" {
			t.Fatal(result, mutations, err)
		}
		delayRefresh.Store(true)
		api.BulkTimeout = 250 * time.Millisecond
		start := time.Now()
		if err := json.Unmarshal(req("POST", "messages/bulk", batch(list.Items[0].MailboxUID), 200), &result); err != nil || len(result.Results) != 2 || result.Results[0].Status != "applied_refresh_pending" || result.Results[1].Status != "unattempted" || time.Since(start) > 2*time.Second || !slices.Equal(mutations, []string{"in", "missing", "in"}) {
			t.Fatal(result, mutations, err)
		}
	})
	req("POST", "admin/relays/r/test-send", `{}`, 403)
}
