package ops

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"mcms/internal/domain"
	"mcms/internal/domaincore"
	"mcms/internal/inbox"
)

func TestDirectoryReplacementCleanup(t *testing.T) {
	s := outboundDB(t)
	ctx := t.Context()
	if err := s.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	index := inbox.New(s.pool)
	if err := index.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	_, err := s.pool.Exec(ctx, `INSERT INTO mcms_managed_domain(id,name,enabled,records) VALUES('d','example.org',true,'[]');
 INSERT INTO mcms_managed_mailbox(address,domain_id,account_id) VALUES('owner@example.org','d','old'),('removed@example.org','d','gone'),('kept@example.org','d','keep');
 INSERT INTO mcms_static_mailbox(address,account_id,mailbox_uid) VALUES('transition@example.org','predecessor','static-before');
 INSERT INTO mcms_inbox_sync(mailbox_id) SELECT address FROM mcms_managed_mailbox UNION SELECT address FROM mcms_static_mailbox;
 INSERT INTO mcms_inbox_message(mailbox_id,email_id,subject,sender,recipients,received_at,snippet,unread,starred,has_attachments,folder_roles,search_text,search_vector,scan_epoch) SELECT mailbox_id,'1','','','',now(),'',false,false,false,'{}','','',1 FROM mcms_inbox_sync;
 INSERT INTO mcms_sent_message(id,mailbox_id,mailbox_uid,from_address,status,text_body) SELECT account_id,address,mailbox_uid,address,'sent','secret' FROM mcms_managed_mailbox`)
	if err != nil {
		t.Fatal(err)
	}
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var in struct{ MethodCalls [][3]json.RawMessage }
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil || len(in.MethodCalls) != 1 {
			t.Error("invalid management call")
			return
		}
		var method string
		if err := json.Unmarshal(in.MethodCalls[0][0], &method); err != nil {
			t.Error(err)
			return
		}
		var result string
		switch method {
		case "x:Domain/query":
			result = `{"ids":["d"]}`
		case "x:Domain/get":
			result = `{"list":[{"id":"d","name":"example.org","enable":true}]}`
		case "x:DkimSignature/query":
			result = `{"ids":[]}`
		case "x:Account/query":
			result = `{"ids":["new","keep","transition"]}`
		case "x:Account/get":
			result = `{"list":[{"@type":"User","id":"new","domainId":"d","emailAddress":"owner@example.org"},{"@type":"User","id":"keep","domainId":"d","emailAddress":"kept@example.org"},{"@type":"User","id":"transition","domainId":"d","emailAddress":"transition@example.org"}]}`
		case "x:Account/set":
			// Simulate another directory instance replacing the account after authorization.
			if _, err := s.pool.Exec(ctx, `UPDATE mcms_managed_mailbox SET account_id='newer' WHERE account_id='new'`); err != nil {
				t.Error(err)
				return
			}
			result = `{"updated":{"new":null}}`
		default:
			t.Errorf("unexpected method %s", method)
			return
		}
		fmt.Fprintf(w, `{"methodResponses":[[%q,%s,"mcms"]]}`, method, result)
	}))
	defer mock.Close()
	core, err := domaincore.New(mock.URL, "sync", "fixture")
	if err != nil {
		t.Fatal(err)
	}
	var notified map[string]domain.MailboxRecord
	dir, err := domain.NewDirectory(ctx, s.pool, core, "mx.example.org", "", "sync", nil, func(records map[string]domain.MailboxRecord) { notified = records })
	if err != nil {
		t.Fatal(err)
	}
	const owner = "owner@example.org"
	before := notified[owner].MailboxUID
	if err := dir.Reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	res, err := index.Search(ctx, inbox.Query{ScopeAll: true, Folder: "all"})
	if err != nil || len(res.Items) != 1 || res.Items[0].MailboxID != "kept@example.org" {
		t.Fatal(res, err)
	}
	if len(notified) != 3 || notified["transition@example.org"].AccountID != "transition" || notified[owner].MailboxUID == before || notified[owner].AccountID != "new" {
		t.Fatal(notified)
	}
	for _, query := range []string{
		`SELECT count(*)=1 AND min(mailbox_id)='kept@example.org' FROM mcms_inbox_sync`,
		`SELECT count(*)=1 AND min(mailbox_id)='kept@example.org' FROM mcms_mailbox_stats`,
		`SELECT account_id='predecessor' FROM mcms_static_mailbox WHERE address='transition@example.org'`,
		`SELECT count(*)=1 AND min(mailbox_id)='kept@example.org' FROM mcms_inbox_message`,
		`SELECT count(*)=2 FROM mcms_sent_message WHERE id IN ('old','gone') AND deleted_at IS NOT NULL AND text_body='' AND mailbox_uid=''`,
		`SELECT deleted_at IS NULL AND text_body='secret' FROM mcms_sent_message WHERE id='keep'`,
	} {
		var ok bool
		if err := s.pool.QueryRow(ctx, query).Scan(&ok); err != nil || !ok {
			t.Fatal(query, err)
		}
	}
	_, err = dir.UpdateMailboxAliases(ctx, owner, []domain.AliasInput{{LocalPart: "predecessor"}})
	if !errors.Is(err, domain.ErrChanged) {
		t.Fatal(err)
	}
	records, err := dir.ListMailboxRecords(ctx)
	if err != nil || len(records[owner].Aliases) != 0 {
		t.Fatal(records, err)
	}
}
