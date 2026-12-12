package ops

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"mcms/internal/domain"
	"mcms/internal/domaincore"
	"mcms/internal/inbox"
)

func TestReconcileAcrossConnections(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	s := outboundDB(t)
	if err := s.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if err := inbox.New(s.pool).Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	second, err := pgxpool.NewWithConfig(ctx, s.pool.Config())
	if err != nil {
		t.Fatal(err)
	}
	defer second.Close()
	// Both pools have exactly one connection. Hold the upstream snapshot
	// until the other directory has committed or is ready to race it.
	queries := make(chan chan bool)
	mutations := make(chan chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var in struct{ MethodCalls [][3]json.RawMessage }
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
			t.Error(err)
			return
		}
		call := in.MethodCalls[0]
		var result string
		switch string(call[0]) {
		case `"x:Domain/query"`:
			result = `{"ids":["d"],"total":1}`
		case `"x:Domain/get"`:
			result = `{"list":[{"id":"d","name":"example.org","enable":true}]}`
		case `"x:DkimSignature/query"`:
			result = `{"ids":[],"total":0}`
		case `"x:Account/query"`:
			reply := make(chan bool, 1)
			select {
			case queries <- reply:
			case <-ctx.Done():
				return
			}
			select {
			case exists := <-reply:
				result = `{"ids":[],"total":0}`
				if exists {
					result = `{"ids":["acct"],"total":1}`
				}
			case <-ctx.Done():
				return
			}
		case `"x:Account/get"`:
			result = `{"list":[{"@type":"User","id":"acct","domainId":"d","emailAddress":"box@example.org"}]}`
		case `"x:Account/set"`:
			var op struct{ Destroy []string }
			if err := json.Unmarshal(call[1], &op); err != nil {
				t.Error(err)
				return
			}
			result = `{"created":{"new":{"id":"acct"}}}`
			if len(op.Destroy) > 0 {
				result = `{"destroyed":["acct"]}`
			}
			resume := make(chan struct{})
			select {
			case mutations <- resume:
			case <-ctx.Done():
				return
			}
			select {
			case <-resume:
			case <-ctx.Done():
				return
			}
		default:
			t.Errorf("unexpected call %s", call[0])
			return
		}
		fmt.Fprintf(w, `{"methodResponses":[[%s,%s,"mcms"]]}`, call[0], result)
	}))
	defer srv.Close()
	defer cancel()
	core, err := domaincore.New(srv.URL, "manager", "test")
	if err != nil {
		t.Fatal(err)
	}
	newDir := func(pool *pgxpool.Pool) *domain.Directory {
		d, err := domain.NewDirectory(ctx, pool, core, "mx.example.org", "", "", nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		return d
	}
	reader, writer := newDir(s.pool), newDir(second)
	if _, err := s.pool.Exec(ctx, `INSERT INTO mcms_managed_domain(id,name,enabled,records) VALUES('d','example.org',true,'[]')`); err != nil {
		t.Fatal(err)
	}
	for i := range 9 {
		exists := i%2 == 1
		reconciled, mutated := make(chan error, 1), make(chan error, 1)
		go func() { reconciled <- reader.Reconcile(ctx) }()
		var snapshot chan bool
		select {
		case snapshot = <-queries:
		case err := <-reconciled:
			t.Fatal(err)
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
		go func() {
			if exists {
				mutated <- writer.DeleteMailbox(ctx, "box@example.org")
				return
			}
			_, err := writer.CreateMailbox(ctx, "d", "box", "test-password")
			mutated <- err
		}()
		select {
		case resume := <-mutations:
			close(resume)
		case err := <-mutated:
			t.Fatal(err)
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
		if i == 0 {
			if err := <-mutated; err != nil {
				t.Fatal(err)
			}
			if _, err := second.Exec(ctx, `INSERT INTO mcms_inbox_sync(mailbox_id) VALUES('box@example.org')`); err != nil {
				t.Fatal(err)
			}
		}
		snapshot <- exists
		err := <-reconciled
		if !errors.Is(err, domain.ErrChanged) && (i == 0 || err != nil) {
			t.Fatalf("round %d: reconcile: %v", i, err)
		}
		if i == 0 {
			var indexKept bool
			if err := s.pool.QueryRow(ctx, `SELECT EXISTS(SELECT FROM mcms_inbox_sync WHERE mailbox_id='box@example.org')`).Scan(&indexKept); err != nil || !indexKept {
				t.Fatal("stale snapshot cleared index", err)
			}
		} else if err := <-mutated; err != nil {
			t.Fatalf("round %d: mutation: %v", i, err)
		}
		records, err := reader.ListMailboxRecords(ctx)
		if _, found := records["box@example.org"]; err != nil || found == exists {
			t.Fatalf("round %d: %v %v", i, records, err)
		}
	}
}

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
 INSERT INTO mcms_draft(id,owner_key,mailbox_id,mailbox_uid) SELECT account_id,'owner',address,mailbox_uid FROM mcms_managed_mailbox;
 INSERT INTO mcms_sent_message(id,mailbox_id,mailbox_uid,from_address,status,text_body) SELECT account_id,address,mailbox_uid,address,'sent','secret' FROM mcms_managed_mailbox`)
	if err != nil {
		t.Fatal(err)
	}
	var complete atomic.Bool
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
			result = `{"ids":["d"],"total":1}`
		case "x:Domain/get":
			result = `{"list":[{"id":"d","name":"example.org","enable":true}]}`
		case "x:DkimSignature/query":
			result = `{"ids":[],"total":0}`
		case "x:Account/query":
			result = `{"ids":["new","keep","transition"],"total":3}`
			if !complete.Load() {
				result = `{"ids":["new","keep","transition","gone"],"total":4}`
			}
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
	snapshot := func() string {
		t.Helper()
		var data string
		err := s.pool.QueryRow(ctx, `SELECT jsonb_build_array(
			(SELECT jsonb_agg(m ORDER BY address) FROM mcms_managed_mailbox m),
			(SELECT jsonb_agg(d ORDER BY id) FROM mcms_draft d),
			(SELECT jsonb_agg(s ORDER BY id) FROM mcms_sent_message s),
			(SELECT jsonb_agg(i ORDER BY mailbox_id) FROM mcms_inbox_message i))::text`).Scan(&data)
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	original := snapshot()
	if err := dir.Reconcile(ctx); !errors.Is(err, domaincore.ErrIncompleteSnapshot) || snapshot() != original {
		t.Fatalf("incomplete account response must leave directory and history intact: %v", err)
	}
	complete.Store(true)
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
		`SELECT count(*)=1 AND min(id)='keep' FROM mcms_draft`,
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
