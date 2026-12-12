package domain

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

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
