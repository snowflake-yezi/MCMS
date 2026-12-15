package domain

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"mcms/internal/domaincore"
)

func TestMailboxStorage(t *testing.T) {
	ctx := t.Context()
	d := &Directory{pool: ingressPool(t)}
	if err := Migrate(ctx, d.pool); err != nil {
		t.Fatal(err)
	}
	if n, used, quota, err := d.MailboxStorage(ctx); err != nil || n != 0 || used != 0 || quota != 0 {
		t.Fatal(n, used, quota, err)
	}
	if _, err := d.pool.Exec(ctx, `INSERT INTO mcms_managed_domain(id,name,enabled,records) VALUES ('d','example.org',true,'[]');
 INSERT INTO mcms_managed_mailbox(address,domain_id,account_id,used_bytes,quota_bytes) VALUES ('a','d','one',10,100),('b','d','two',20,200),('c','d','',40,400)`); err != nil {
		t.Fatal(err)
	}
	if n, used, quota, err := d.MailboxStorage(ctx); err != nil || n != 2 || used != 30 || quota != 300 {
		t.Fatal(n, used, quota, err)
	}
}

func TestRefreshMailboxUsage(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	pool := ingressPool(t)
	if err := Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO mcms_managed_domain(id,name,enabled,records) VALUES ('d','example.org',true,'[]');
 INSERT INTO mcms_managed_mailbox(address,domain_id,account_id) VALUES ('a','d','one'),('b','d','two'),('c','d','three')`); err != nil {
		t.Fatal(err)
	}
	entered := make(chan string, 4)
	release := make(chan struct{})
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request struct{ MethodCalls [][3]json.RawMessage }
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil || len(request.MethodCalls) != 1 {
			t.Errorf("account request: %v", err)
			return
		}
		call := request.MethodCalls[0]
		var args struct{ IDs, Properties []string }
		if err := json.Unmarshal(call[1], &args); err != nil || len(args.IDs) != 1 || !slices.Equal(args.Properties, []string{"id", "usedDiskQuota", "quotas"}) || string(call[0]) != `"x:Account/get"` {
			t.Errorf("unexpected call %s", call)
			return
		}
		entered <- args.IDs[0]
		select {
		case <-release:
		case <-r.Context().Done():
			return
		}
		fmt.Fprintf(w, `{"methodResponses":[["x:Account/get",{"list":[{"id":%q,"usedDiskQuota":42,"quotas":{"maxDiskQuota":100}}]},"mcms"]]}`, args.IDs[0])
	}))
	defer upstream.Close()
	defer close(release)
	core, err := domaincore.New(upstream.URL, "sync", "password")
	if err != nil {
		t.Fatal(err)
	}
	d := &Directory{pool: pool, core: core, usageCooldown: time.Hour}
	d.write.Lock()
	defer d.write.Unlock()
	done := make(chan error, 2)
	for _, address := range []string{"a", "b"} {
		go func() { done <- d.RefreshMailboxUsage(ctx, address) }()
	}
	for range 2 {
		select {
		case <-entered:
		case <-ctx.Done():
			t.Fatal("usage refresh did not reach upstream")
		}
	}
	// A throttled call returns without waiting for either of the two in-flight calls.
	for _, address := range []string{"a", "c"} {
		if err := d.RefreshMailboxUsage(ctx, address); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := pool.Exec(ctx, `UPDATE mcms_managed_mailbox SET mailbox_uid='replacement' WHERE address='a'; UPDATE mcms_managed_mailbox SET quota_bytes=200 WHERE address='b'`); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		release <- struct{}{}
	}
	for range 2 {
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}
	if err := d.RefreshMailboxUsage(ctx, "b"); err != nil {
		t.Fatal(err)
	}
	records, err := d.ListMailboxRecords(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if records["a"].UsedBytes != 0 || records["a"].QuotaBytes != 0 || records["b"].UsedBytes != 42 || records["b"].QuotaBytes != 200 || len(entered) != 0 {
		t.Fatal(records)
	}
	d.usageCooldown = time.Millisecond
	// The first admitted request is in flight while a burst marks this address dirty.
	d.QueueMailboxUsage(ctx, "c")
	if account := <-entered; account != "three" {
		t.Fatal(account)
	}
	for range 100 {
		d.QueueMailboxUsage(ctx, "c")
	}
	release <- struct{}{}
	select {
	case account := <-entered:
		if account != "three" {
			t.Fatal(account)
		}
	case <-ctx.Done():
		t.Fatal("dirty usage refresh lost")
	}
	d.QueueMailboxUsage(ctx, "c")
	if snap := d.UsageSnapshot(); snap.Active != 1 || snap.Queued != 1 {
		t.Fatal(snap)
	}
	cancel()
	if err := d.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	pool.Close()
	d.QueueMailboxUsage(t.Context(), "extra")
	if snap := d.UsageSnapshot(); snap.Active != 0 || snap.Queued != 0 {
		t.Fatal(snap)
	}
}

func TestMailboxPublicationRetry(t *testing.T) {
	ctx := t.Context()
	pool := ingressPool(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"methodResponses":[["x:Account/set",{"created":{"new":{"id":"acct"}}},"mcms"]]}`)
	}))
	defer srv.Close()
	core, err := domaincore.New(srv.URL, "sync", "password")
	if err != nil {
		t.Fatal(err)
	}
	published := make(chan MailboxRecord, 1)
	dir, err := NewDirectory(ctx, pool, core, "mx.test", "", "", nil, func(m map[string]MailboxRecord) {
		if rec, ok := m["new@example.org"]; ok {
			published <- rec
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = pool.Exec(ctx, `CREATE TABLE mcms_inbox_sync(mailbox_id text PRIMARY KEY);
CREATE TABLE mcms_inbox_message(mailbox_id text);
INSERT INTO mcms_managed_domain(id,name,enabled,records) VALUES('d','example.org',true,'[]')`); err != nil {
		t.Fatal(err)
	}
	request, cancel := context.WithCancel(ctx)
	defer cancel()
	rec, err := dir.CreateMailboxWithOptions(request, "d", "new", "test-password", CreateMailboxOptions{}, nil, nil, func(save context.Context, tx pgx.Tx, _ string, _ []MailboxAlias) error {
		cancel()
		// Make only the post-commit directory read fail.
		_, err := tx.Exec(save, `ALTER TABLE mcms_managed_mailbox RENAME COLUMN description TO offline`)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = pool.Exec(ctx, `ALTER TABLE mcms_managed_mailbox RENAME COLUMN offline TO description`); err != nil {
		t.Fatal(err)
	}
	select {
	case got := <-published:
		if got.MailboxUID != rec.MailboxUID || got.AccountID != "acct" {
			t.Fatal(got)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("committed mailbox never published")
	}
}

func TestDeleteDomainPartialMutationInvalidatesKeys(t *testing.T) {
	ctx := t.Context()
	pool := ingressPool(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var q struct{ MethodCalls [][3]json.RawMessage }
		if err := json.NewDecoder(r.Body).Decode(&q); err != nil {
			t.Error(err)
			return
		}
		method := q.MethodCalls[0][0]
		var data string
		switch string(method) {
		case `"x:Account/query"`:
			data = `{"ids":[],"total":0}`
		case `"x:DkimSignature/query"`:
			data = `{"ids":["sig"],"total":1}`
		case `"x:DkimSignature/set"`:
			data = `{"destroyed":["sig"]}`
		case `"x:Domain/set"`:
			data = `{"notDestroyed":{"d":{"type":"objectIsLinked"}}}`
		case `"x:Domain/get"`:
			http.Error(w, "offline", 503)
			return
		default:
			t.Errorf("unexpected %s", method)
			return
		}
		fmt.Fprintf(w, `{"methodResponses":[[%s,%s,"mcms"]]}`, method, data)
	}))
	defer srv.Close()
	core, err := domaincore.New(srv.URL, "sync", "password")
	if err != nil {
		t.Fatal(err)
	}
	dir, err := NewDirectory(ctx, pool, core, "mx.test", "", "", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = dir.save(ctx, domaincore.Domain{ID: "d", Name: "example.org", Records: []domaincore.Record{{Type: "TXT", Name: "old._domainkey.example.org", Value: "gone"}}}); err != nil {
		t.Fatal(err)
	}
	if err = dir.DeleteDomain(ctx, "d"); !errors.Is(err, ErrPartialMutation) || !errors.Is(err, domaincore.ErrDKIMMutation) {
		t.Fatal(err)
	}
	entry, err := dir.Entry(ctx, "d")
	if err != nil || entry.DKIMCount != 0 {
		t.Fatal(entry, err)
	}
	dns, err := dir.DNS(ctx, "d", false)
	if err != nil || slices.ContainsFunc(dns.Records, func(r Record) bool { return r.Value == "gone" }) {
		t.Fatal(dns, err)
	}
}

func TestMailboxEditsAdvanceGeneration(t *testing.T) {
	ctx := t.Context()
	pool := ingressPool(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"methodResponses":[["x:Account/set",{"updated":{"a":null}},"mcms"]]}`)
	}))
	defer srv.Close()
	core, err := domaincore.New(srv.URL, "sync", "password")
	if err != nil {
		t.Fatal(err)
	}
	dir, err := NewDirectory(ctx, pool, core, "mx.test", "", "", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = pool.Exec(ctx, `INSERT INTO mcms_managed_domain(id,name,enabled,records) VALUES ('d','example.org',true,'[]');
 INSERT INTO mcms_managed_mailbox(address,domain_id,account_id) VALUES ('me@example.org','d','a')`); err != nil {
		t.Fatal(err)
	}
	generation := func() int64 {
		var n int64
		if err := pool.QueryRow(ctx, `SELECT directory_generation FROM mcms_ingress_settings WHERE id=1`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	before := generation()
	desc := "changed"
	if _, err = dir.UpdateMailboxSettings(ctx, "me@example.org", nil, &desc); err != nil || generation() != before+1 {
		t.Fatal("settings", err)
	}
	if _, err = dir.UpdateMailboxAliases(ctx, "me@example.org", []AliasInput{{LocalPart: "sales"}}); err != nil || generation() != before+2 {
		t.Fatal("aliases", err)
	}
}

func TestAmbiguousCreatePublishesCommittedMailbox(t *testing.T) {
	ctx := t.Context()
	pool := ingressPool(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"methodResponses":[["x:Account/set",{"created":{"new":{"id":"acct"}}},"mcms"]]}`)
	}))
	defer srv.Close()
	core, err := domaincore.New(srv.URL, "sync", "password")
	if err != nil {
		t.Fatal(err)
	}
	published := make(chan MailboxRecord, 1)
	dir, err := NewDirectory(ctx, pool, core, "mx.test", "", "", nil, func(records map[string]MailboxRecord) {
		if rec, ok := records["new@example.org"]; ok {
			published <- rec
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	defer dir.Close(ctx)
	// Shadow only this schema's status probe, so the commit cannot be confirmed synchronously.
	if _, err = pool.Exec(ctx, `CREATE TABLE mcms_inbox_sync(mailbox_id text PRIMARY KEY);
 CREATE TABLE mcms_inbox_message(mailbox_id text);
 INSERT INTO mcms_managed_domain(id,name,enabled,records) VALUES ('d','example.org',true,'[]');
 CREATE FUNCTION pg_xact_status(xid8) RETURNS text LANGUAGE sql AS $$ SELECT 'in progress'::text $$;
 SELECT set_config('search_path',current_schema()||',pg_catalog',false)`); err != nil {
		t.Fatal(err)
	}
	request, cancel := context.WithCancel(ctx)
	defer cancel()
	_, err = dir.CreateMailboxWithOptions(request, "d", "new", "test-password", CreateMailboxOptions{}, nil, nil, func(save context.Context, tx pgx.Tx, _ string, _ []MailboxAlias) error {
		// The server commits but the enclosing commit call sees a closed transaction.
		return tx.Commit(save)
	})
	cancel()
	if !errors.Is(err, ErrPartialMutation) || !errors.Is(err, pgx.ErrTxClosed) {
		t.Fatal(err)
	}
	select {
	case got := <-published:
		if got.AccountID != "acct" || got.MailboxUID == "" {
			t.Fatal(got)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("lost commit acknowledgement stranded a committed mailbox")
	}
}

func TestDeleteDomainSerializesWritesAndRecoversCleanup(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
	defer cancel()
	pool := ingressPool(t)
	checked, release := make(chan struct{}), make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var q struct{ MethodCalls [][3]json.RawMessage }
		if err := json.NewDecoder(r.Body).Decode(&q); err != nil {
			t.Error(err)
			return
		}
		method := q.MethodCalls[0][0]
		var data string
		switch string(method) {
		case `"x:Account/query"`:
			data = `{"ids":[],"total":0}`
		case `"x:DkimSignature/query"`:
			close(checked)
			select {
			case <-release:
			case <-ctx.Done():
				return
			}
			data = `{"ids":["sig"],"total":1}`
		case `"x:DkimSignature/set"`:
			data = `{"destroyed":["sig"]}`
		case `"x:Domain/set"`:
			data = `{"destroyed":["d"]}`
		case `"x:Domain/get"`:
			data = `{"list":[],"notFound":["d"]}`
		default:
			t.Errorf("unexpected concurrent mutation: %s", method)
			return
		}
		fmt.Fprintf(w, `{"methodResponses":[[%s,%s,"mcms"]]}`, method, data)
	}))
	defer srv.Close()
	defer cancel()
	newInstance := func() *Directory {
		core, err := domaincore.New(srv.URL, "sync", "password")
		if err != nil {
			t.Fatal(err)
		}
		d, err := NewDirectory(ctx, pool, core, "mx.test", "", "", nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = d.Close(context.Background()) })
		return d
	}
	deleter, creator, editor := newInstance(), newInstance(), newInstance()
	if _, err := deleter.save(ctx, domaincore.Domain{ID: "d", Name: "lock-target.example.org", Enabled: true, Records: []domaincore.Record{{Type: "TXT", Name: "old._domainkey.lock-target.example.org", Value: "stale"}}}); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO mcms_managed_domain(id,name,enabled,records) VALUES ('other','other.example.org',true,'[]');
 INSERT INTO mcms_managed_mailbox(address,domain_id,account_id) VALUES ('user@other.example.org','other','a');
 CREATE FUNCTION fail_delete() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'temporary outage'; END $$;
 CREATE TRIGGER fail_delete BEFORE DELETE ON mcms_managed_domain FOR EACH ROW EXECUTE FUNCTION fail_delete()`); err != nil {
		t.Fatal(err)
	}
	deleted := make(chan error, 1)
	go func() { deleted <- deleter.DeleteDomain(ctx, "d") }()
	select {
	case <-checked:
	case err := <-deleted:
		t.Fatal(err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	writes := make(chan error, 2)
	go func() { _, err := creator.CreateMailbox(ctx, "d", "new", "test-password"); writes <- err }()
	go func() {
		_, err := editor.UpdateMailboxAliases(ctx, "user@other.example.org", []AliasInput{{LocalPart: "alias", DomainID: "d"}})
		writes <- err
	}()
	// Both instances must wait at the same advisory lock before the first destroy.
	for {
		var waiters int
		if err := pool.QueryRow(ctx, `SELECT count(*) FROM pg_locks WHERE locktype='advisory' AND NOT granted AND objid::bigint=(hashtextextended('lock-target.example.org',3) & 4294967295)`).Scan(&waiters); err != nil {
			t.Fatal(err)
		}
		if waiters == 2 {
			break
		}
		select {
		case err := <-writes:
			t.Fatalf("mutation passed deletion: %v", err)
		case <-time.After(10 * time.Millisecond):
		}
	}
	close(release)
	if err := <-deleted; !errors.Is(err, ErrPartialMutation) {
		t.Fatal(err)
	}
	for range 2 {
		if err := <-writes; !errors.Is(err, ErrChanged) {
			t.Fatal(err)
		}
	}
	if err := deleter.Close(ctx); err != nil {
		t.Fatal(err)
	}
	var invalidated bool
	if err := pool.QueryRow(ctx, `SELECT delete_pending AND dkim_count=0 AND records='[]' AND checked_at IS NULL FROM mcms_managed_domain WHERE id='d'`).Scan(&invalidated); err != nil || !invalidated {
		t.Fatal(invalidated, err)
	}
	if _, err := pool.Exec(ctx, `DROP TRIGGER fail_delete ON mcms_managed_domain`); err != nil {
		t.Fatal(err)
	}
	restarted := newInstance()
	for {
		_, err := restarted.Entry(ctx, "d")
		if errors.Is(err, domaincore.ErrNotFound) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		time.Sleep(25 * time.Millisecond)
	}
}
