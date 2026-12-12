package receive

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"mcms/internal/auth"
	"mcms/internal/domain"
	"mcms/internal/inbox"
	"mcms/internal/ops"
	"mcms/internal/receiveconfig"
)

func TestRelatedMessagesAndRecentRecipients(t *testing.T) {
	pool := openAPITestDB(t)
	ctx := t.Context()
	dir, err := domain.NewDirectory(ctx, pool, nil, "", "", "", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	api := &API{Store: inbox.New(pool), Ops: ops.New(pool), Directory: dir}
	if err := api.Store.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if err := api.Ops.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	exec := func(sql string) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO mcms_managed_domain(id,name,enabled,records) VALUES ('a','allowed.test',true,'[]'),('b','other.test',true,'[]');
	INSERT INTO mcms_managed_mailbox(address,domain_id,account_id,cred_version) VALUES ('me@allowed.test','a','acct',5),('you@other.test','b','other',1);
	UPDATE mcms_managed_mailbox SET mailbox_uid=CASE domain_id WHEN 'a' THEN 'uid1' ELSE 'uid2' END;
	INSERT INTO mcms_inbox_sync(mailbox_id) SELECT address FROM mcms_managed_mailbox;
	INSERT INTO mcms_inbox_message(mailbox_id,email_id,message_id,subject,sender,recipients,received_at,snippet,unread,starred,has_attachments,folder_roles,search_text,search_vector,scan_epoch)
	SELECT mailbox_id,id,mid,'Hello','sender',mailbox_id,'2026-01-01'::date+day,'excerpt',true,false,false,'{inbox}','','',0 FROM mcms_inbox_sync CROSS JOIN
	(VALUES ('parent','<parent@x>',2),('anchor','<anchor@x>',3),('ref','<root@x>',0),('unrelated','<no@x>',1)) v(id,mid,day);
	INSERT INTO mcms_sent_message(id,mailbox_id,mailbox_uid,from_address,to_addresses,cc_addresses,bcc_addresses,message_id,in_reply_to,sent_at,status,deleted_at)
	SELECT id,box,uid,sender,ARRAY[id||'@x.test'],'{copy@x.test}','{secret@x.test}','<'||id||'@x>','<anchor@x>','2026-01-05','sent',CASE WHEN id='deleted' THEN now() END FROM (VALUES
	('reply','me@allowed.test','uid1','me@allowed.test'),('alias','me@allowed.test','uid1','alias@other.test'),
	('deleted','me@allowed.test','uid1','me@allowed.test'),('old','me@allowed.test','uid0','me@allowed.test'),('foreign','you@other.test','uid2','me@allowed.test')) v(id,box,uid,sender);
	INSERT INTO mcms_sent_message(id,mailbox_id,mailbox_uid,from_address,to_addresses,message_id,sent_at,status)
	VALUES ('sent-parent','me@allowed.test','uid1','me@allowed.test','{first@x.test,copy@x.test}','<sent@x>','2026-01-02','sent');`)
	client := readerClient(t, func(w http.ResponseWriter, r *http.Request) {
		var call struct{ MethodCalls [][3]json.RawMessage }
		if err := json.NewDecoder(r.Body).Decode(&call); err != nil {
			t.Error(err)
			return
		}
		var args struct{ IDs []string }
		if err := json.Unmarshal(call.MethodCalls[0][1], &args); err != nil {
			t.Error(err)
			return
		}
		id := args.IDs[0]
		mid := map[string]string{"anchor": `["anchor@x"]`, "bad": `["<broken id>"]`, "missing": `[]`}[id]
		fmt.Fprintf(w, `{"methodResponses":[["Email/get",{"accountId":"acct","list":[{"id":%q,"subject":"Hello","messageId":%s,"inReplyTo":["parent@x"],"references":["root@x","sent@x","parent@x"]}]},"mcms"]]}`, id, mid)
	})
	api.Clients = map[string]clientEntry{readerBox: {uid: "uid1", client: client}}
	get := readerRequests(t, api)
	const path = readerPath + "/related?mailboxUid=uid1"
	const recipients = "/api/v1/send/recipients?mailbox=" + readerBox
	for _, p := range []string{path, recipients} {
		get(strings.Replace(p, readerBox, "you@other.test", 1), 404)
	}
	get(readerPath+"/related?mailboxUid=uid0", 409)
	var page struct{ Mailboxes []mailboxSummary }
	if err := json.Unmarshal(get("/api/v1/mailboxes?address="+readerBox, 200).Body.Bytes(), &page); err != nil || len(page.Mailboxes) != 1 || page.Mailboxes[0].MailboxUID != "uid1" {
		t.Fatal(page, err)
	}
	get(recipients+"&mailboxUid=uid1", 200)
	get(recipients+"&mailboxUid=uid0", 409)
	get(recipients+"&mailboxUid=", 409)
	read := func(id string) relatedResult {
		t.Helper()
		var result relatedResult
		if err := json.Unmarshal(get(strings.Replace(path, "anchor", id, 1), 200).Body.Bytes(), &result); err != nil {
			t.Fatal(err)
		}
		return result
	}
	res := read("anchor")
	if res.AnchorMessageID != "<anchor@x>" || res.HasMore || len(res.Items) != 4 {
		t.Fatal(res)
	}
	for i, want := range []string{"ref", "sent-parent", "parent", "reply"} {
		m := res.Items[i]
		if m.ID != want || m.MailboxUID != "uid1" || m.MailboxID != readerBox {
			t.Fatal(m)
		}
		if i%2 == 0 {
			if m.Direction != "inbound" || m.Unread == nil || !*m.Unread || !slices.Contains(m.FolderRoles, "inbox") {
				t.Fatal(m)
			}
		} else if m.Direction != "outbound" || m.Status != "sent" || strings.Contains(m.To, "secret") {
			t.Fatal(m)
		}
	}
	for _, id := range []string{"bad", "missing"} {
		if r := read(id); r.Items == nil || len(r.Items) != 0 || r.AnchorMessageID != "" {
			t.Fatal(r)
		}
	}
	for q, want := range map[string][]string{"": {"copy@x.test", "reply@x.test", "first@x.test"}, "REPL": {"reply@x.test"}, "%25": {}} {
		var res struct{ Items []string }
		if err := json.Unmarshal(get(recipients+"&q="+q, 200).Body.Bytes(), &res); err != nil || !slices.Equal(res.Items, want) {
			t.Fatal(q, res, err)
		}
	}
	exec(`INSERT INTO mcms_sent_message(id,mailbox_id,mailbox_uid,from_address,message_id,in_reply_to,sent_at,status)
	SELECT 'more'||i,'me@allowed.test','uid1','me@allowed.test','<more@x>','<anchor@x>',now(),'sent' FROM generate_series(1,25) i`)
	if r := read("anchor"); !r.HasMore || len(r.Items) != 22 {
		t.Fatal(r)
	}
	exec(`UPDATE mcms_sent_message SET to_addresses=ARRAY['Name'||id||'@x.test'], sent_at='2026-03-01'::date + substr(id,5)::int WHERE id LIKE 'more%'`)
	var latest struct{ Items []string }
	if err := json.Unmarshal(get(recipients, 200).Body.Bytes(), &latest); err != nil || len(latest.Items) != 10 || latest.Items[0] != "Namemore25@x.test" || latest.Items[9] != "Namemore16@x.test" {
		t.Fatal(latest, err)
	}
	exec(`INSERT INTO mcms_inbox_message(mailbox_id,email_id,message_id,subject,sender,recipients,received_at,snippet,unread,starred,has_attachments,folder_roles,search_text,search_vector,scan_epoch)
	SELECT 'me@allowed.test','more'||i,'<root@x>','','','',now(),'',false,false,false,'{}','','',0 FROM generate_series(1,25) i`)
	if r := read("anchor"); !r.HasMore || len(r.Items) != 30 {
		t.Fatal(r)
	}

	// Exercise the snapshot check even for a request whose session was already loaded.
	active := session{user: receiveconfig.User{Name: readerBox, Mailboxes: []string{readerBox}}, identity: auth.SessionRecord{Username: readerBox, AuthSource: auth.Mailbox, CredVersion: 5}, MailboxUIDs: map[string]string{readerBox: "uid1"}, expires: time.Now().Add(time.Hour)}
	router := chi.NewRouter()
	router.Get("/api/v1/mailboxes/{mailbox}/messages/{id}/related", api.relatedMessages)
	router.Get("/api/v1/mailboxes/{mailbox}/messages/{id}/attachments/{part}/preview", api.attachmentPreview)
	router.Get("/api/v1/send/recipients", api.recentRecipients)
	// Only Ops uses this pool. Its first acquire is after mailbox resolution
	// (and for /related, after the incoming thread has already been read).
	for _, p := range []string{path, recipients} {
		t.Run("reset before receipt retrieval "+p, func(t *testing.T) {
			cfg := pool.Config()
			changed := false
			cfg.PrepareConn = func(ctx context.Context, conn *pgx.Conn) (bool, error) {
				tag, err := conn.Exec(ctx, `UPDATE mcms_managed_mailbox SET cred_reset_pending=true WHERE address='me@allowed.test'`)
				changed = tag.RowsAffected() == 1
				return true, err
			}
			receipts, err := pgxpool.NewWithConfig(ctx, cfg)
			if err != nil {
				t.Fatal(err)
			}
			defer receipts.Close()
			api.Ops = ops.New(receipts)
			defer func() {
				api.Ops = ops.New(pool)
				exec(`UPDATE mcms_managed_mailbox SET cred_reset_pending=false WHERE address='me@allowed.test'`)
			}()
			r := httptest.NewRequestWithContext(context.WithValue(ctx, sessionKey{}, active), "GET", p, nil)
			w := httptest.NewRecorder()
			router.ServeHTTP(w, r)
			if !changed || w.Code != 409 || strings.Contains(w.Body.String(), `"items"`) {
				t.Fatalf("changed=%v: %d %s", changed, w.Code, w.Body.String())
			}
		})
	}
	for _, change := range []string{"cred_version=6", "cred_version=5,cred_reset_pending=true"} {
		exec(`UPDATE mcms_managed_mailbox SET ` + change + ` WHERE address='me@allowed.test'`)
		for _, p := range []string{path, recipients, readerPath + "/attachments/png/preview"} {
			r := httptest.NewRequestWithContext(context.WithValue(ctx, sessionKey{}, active), "GET", p, nil)
			w := httptest.NewRecorder()
			router.ServeHTTP(w, r)
			if w.Code != 409 {
				t.Fatal(p, w.Code, w.Body.String())
			}
		}
	}
}
