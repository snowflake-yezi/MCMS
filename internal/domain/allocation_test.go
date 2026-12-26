package domain

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"mcms/internal/domaincore"
)

func TestDomainAllocationPolicy(t *testing.T) {
	allowed := func(name string) bool { return name == "allowed.test" }
	for _, tc := range []struct {
		name                string
		enabled, allocation bool
		allow               func(string) bool
		want                error
	}{
		{"allowed.test", true, true, nil, nil},
		{"allowed.test", true, true, allowed, nil},
		{"allowed.test", true, false, nil, ErrAllocationDisabled},
		{"allowed.test", true, false, allowed, ErrAllocationDisabled},
		{"allowed.test", false, true, allowed, ErrDisabled},
		{"allowed.test", false, false, nil, ErrDisabled},
		{"other.test", true, true, allowed, ErrForbiddenDomain},
		{"other.test", true, false, allowed, ErrForbiddenDomain},
		{"other.test", false, false, allowed, ErrForbiddenDomain},
	} {
		item := Entry{Name: tc.name, Enabled: tc.enabled, AllocationEnabled: tc.allocation}
		if got := item.checkMailboxAllocation(tc.allow); !errors.Is(got, tc.want) {
			t.Errorf("%s enabled=%t allocation=%t: got %v, want %v", tc.name, tc.enabled, tc.allocation, got, tc.want)
		}
	}
}

func TestDomainAllocationJSON(t *testing.T) {
	for _, item := range []Entry{{Enabled: true}, {AllocationEnabled: true}} {
		raw, err := json.Marshal(item)
		if err != nil {
			t.Fatal(err)
		}
		var fields map[string]any
		if err := json.Unmarshal(raw, &fields); err != nil {
			t.Fatal(err)
		}
		if fields["allocationEnabled"] != item.AllocationEnabled || fields["enabled"] != item.Enabled {
			t.Fatalf("unexpected domain fields: %s", raw)
		}
	}
}

func TestDomainAllocationSurvivesReconcile(t *testing.T) {
	pool := ingressPool(t)
	ctx := t.Context()
	responses := map[string]string{
		`"x:Domain/query"`:        `{"ids":["d"],"total":1}`,
		`"x:Domain/get"`:          `{"list":[{"id":"d","name":"allowed.test","enable":true,"catchAllAddress":"box@allowed.test"}]}`,
		`"x:DkimSignature/query"`: `{"ids":[],"total":0}`,
		`"x:Account/query"`:       `{"ids":["a"],"total":1}`,
		`"x:Account/get"`:         `{"list":[{"id":"a","@type":"User","domainId":"d","emailAddress":"box@allowed.test"}]}`,
	}
	coreServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var in struct{ MethodCalls [][3]json.RawMessage }
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil || len(in.MethodCalls) != 1 {
			t.Errorf("unexpected core request: %v", err)
			return
		}
		method := string(in.MethodCalls[0][0])
		response, ok := responses[method]
		if !ok {
			t.Errorf("unexpected core method %s", method)
			return
		}
		if _, err := fmt.Fprintf(w, `{"methodResponses":[[%s,%s,"mcms"]]}`, method, response); err != nil {
			t.Error(err)
		}
	}))
	defer coreServer.Close()
	core, err := domaincore.New(coreServer.URL, "test", "test")
	if err != nil {
		t.Fatal(err)
	}
	var published map[string]MailboxRecord
	dir, err := NewDirectory(ctx, pool, core, "mx.test", "", "", nil, func(records map[string]MailboxRecord) { published = records })
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := dir.Close(ctx); err != nil {
			t.Error(err)
		}
	}()
	item, err := dir.save(ctx, domaincore.Domain{ID: "d", Name: "allowed.test", Enabled: true})
	if err != nil || !item.AllocationEnabled {
		t.Fatal(item, err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO mcms_managed_mailbox(address,domain_id,account_id) VALUES ('box@allowed.test','d','a')`); err != nil {
		t.Fatal(err)
	}
	records, err := dir.ListMailboxRecords(ctx)
	if err != nil {
		t.Fatal(err)
	}
	uid := records["box@allowed.test"].MailboxUID
	if _, err := dir.UpdateAllocationEnabled(ctx, "d", false, func(string) bool { return false }); !errors.Is(err, ErrForbiddenDomain) {
		t.Fatal(err)
	}
	if _, err := dir.UpdateAllocationEnabled(ctx, "d", false, nil); err != nil {
		t.Fatal(err)
	}
	if err := Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	if err := dir.Reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	item, err = dir.FindDomainByName(ctx, "allowed.test")
	if err != nil || item.AllocationEnabled || !item.Enabled || item.CatchAll != "box@allowed.test" || item.MailboxCount != 1 {
		t.Fatal(item, err)
	}
	if uid == "" || published["box@allowed.test"].MailboxUID != uid {
		t.Fatal("existing mailbox identity changed")
	}
	if _, err := dir.CreateMailbox(ctx, item.ID, "new", "test-password"); !errors.Is(err, ErrAllocationDisabled) {
		t.Fatal(err)
	}
}
