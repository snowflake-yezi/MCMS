package domaincore

import (
	"context"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/smtp"
	"os"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestIncompleteSnapshot(t *testing.T) {
	for _, tc := range []struct{ name, query, get string }{
		{"missing ids", `{}`, ``},
		{"negative total", `{"ids":[],"total":-1}`, ``},
		{"overflow total", `{"ids":["a"],"total":0}`, ``},
		{"duplicate query", `{"ids":["a","a"],"total":2}`, ``},
		{"omitted", `{"ids":["a","b"],"total":2}`, `{"list":[{"id":"a"}]}`},
		{"notFound", `{"ids":["a"],"total":1}`, `{"list":[],"notFound":["a"]}`},
		{"unexpected", `{"ids":["a"],"total":1}`, `{"list":[{"id":"b"}]}`},
		{"duplicate get", `{"ids":["a","b"],"total":2}`, `{"list":[{"id":"a"},{"id":"a"}]}`},
		{"empty address", `{"ids":["a"],"total":1}`, `{"list":[{"id":"a","@type":"User","domainId":"d"}]}`},
		{"duplicate address", `{"ids":["a","b"],"total":2}`, `{"list":[{"id":"a","@type":"User","domainId":"d","emailAddress":"A@test.org"},{"id":"b","@type":"User","domainId":"d","emailAddress":"a@test.org"}]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := snapshotClient(t, func(method string, _ json.RawMessage) any {
				if strings.HasSuffix(method, "/query") {
					return json.RawMessage(tc.query)
				}
				return json.RawMessage(tc.get)
			})
			if _, err := c.ListAccounts(t.Context(), "d"); !errors.Is(err, ErrIncompleteSnapshot) {
				t.Fatal(err)
			}
			if tc.name == "notFound" {
				if _, err := c.Get(t.Context(), "a"); err != ErrNotFound {
					t.Fatal(err)
				}
			}
		})
	}
}

func TestCappedAccountPages(t *testing.T) {
	for _, mode := range []string{"no metadata", "total", "limit", "premature empty"} {
		t.Run(mode, func(t *testing.T) {
			ids := []string{"a", "b", "c", "d", "e"}
			c := snapshotClient(t, func(method string, args json.RawMessage) any {
				var req struct {
					Position, Limit int
					CalculateTotal  bool
					IDs             []string
				}
				if err := json.Unmarshal(args, &req); err != nil {
					t.Error(err)
				}
				if method == "x:Account/get" {
					var rows []map[string]string
					for _, id := range req.IDs {
						rows = append(rows, map[string]string{"id": id, "@type": "User", "domainId": "d", "emailAddress": id + "@example.org"})
					}
					return map[string]any{"list": rows}
				}
				if req.Limit != 128 || !req.CalculateTotal || req.Position == len(ids) && mode != "no metadata" {
					t.Errorf("unexpected query: %s", args)
				}
				page := ids[req.Position:min(len(ids), req.Position+2)]
				out := map[string]any{"ids": page, "position": req.Position}
				switch mode {
				case "limit":
					out["limit"] = 2
				case "total", "premature empty":
					out["total"] = len(ids)
					if mode == "premature empty" && req.Position == 2 {
						out["ids"] = []string{}
					}
				}
				return out
			})
			accounts, err := c.ListAccounts(t.Context(), "d")
			if mode == "premature empty" {
				if !errors.Is(err, ErrIncompleteSnapshot) {
					t.Fatal(err)
				}
				return
			}
			if err != nil || len(accounts) != len(ids) {
				t.Fatal(accounts, err)
			}
			for i, acct := range accounts {
				if acct.ID != ids[i] {
					t.Fatal(accounts)
				}
			}
		})
	}
}

func TestConditionalWritesRequireState(t *testing.T) {
	c := snapshotClient(t, func(method string, args json.RawMessage) any {
		t.Errorf("unexpected %s without state", method)
		return nil
	})
	for _, err := range []error{
		c.ResetMailboxPasswordIfInState(t.Context(), "a", "", "new-password"),
		c.SetMailboxAliasesIfInState(t.Context(), "a", "", nil),
	} {
		if !errors.Is(err, ErrIncompleteSnapshot) {
			t.Fatal(err)
		}
	}
}

func TestSnapshotPagination(t *testing.T) {
	for _, mode := range []string{"queryState", "duplicate", "state", "stable"} {
		t.Run(mode, func(t *testing.T) {
			c := snapshotClient(t, func(method string, args json.RawMessage) any {
				var req struct {
					Position int
					IDs      []string
				}
				if err := json.Unmarshal(args, &req); err != nil {
					t.Error(err)
				}
				if method == "x:Domain/query" {
					ids := []string{}
					state := "q1"
					if req.Position == 0 {
						for i := range 128 {
							ids = append(ids, fmt.Sprint(i))
						}
					} else if mode == "queryState" {
						state = "q2"
					} else if mode == "duplicate" {
						ids = append(ids, "0")
					}
					return map[string]any{"ids": ids, "position": req.Position, "queryState": state}
				}
				state := "s1"
				if mode == "state" && req.IDs[0] != "0" {
					state = "s2"
				}
				var rows []wireID
				for _, id := range req.IDs {
					rows = append(rows, wireID{ID: id})
				}
				return map[string]any{"list": rows, "state": state}
			})
			rows, err := c.List(t.Context())
			if mode == "stable" {
				if err != nil || len(rows) != 128 {
					t.Fatal(len(rows), err)
				}
			} else if !errors.Is(err, ErrIncompleteSnapshot) {
				t.Fatal(err)
			}
		})
	}
}

func snapshotClient(t *testing.T, reply func(string, json.RawMessage) any) *Client {
	t.Helper()
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct{ MethodCalls [][3]json.RawMessage }
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
			return
		}
		var method string
		call := req.MethodCalls[0]
		if err := json.Unmarshal(call[0], &method); err != nil {
			t.Error(err)
			return
		}
		if err := json.NewEncoder(w).Encode(map[string]any{"methodResponses": [][3]any{{method, reply(method, call[1]), "mcms"}}}); err != nil {
			t.Error(err)
		}
	}))
	t.Cleanup(s.Close)
	c, err := New(s.URL, "test", "test")
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestStalwartTXTFragments(t *testing.T) {
	zone := "example.test. IN MX 10 mx.example.test.\nkey._domainkey.example.test. IN TXT (\n  \"v=DKIM1; p=first\"\n  \"second\"\n)\n"
	records, err := parseZone(zone)
	if err != nil || len(records) != 2 || records[1].Value != "v=DKIM1; p=firstsecond" || records[1].Name != "key._domainkey.example.test" {
		t.Fatal("fragmented TXT was not preserved")
	}
	if publishedKey(records[1].Value, "first") || !publishedKey(records[1].Value, "firstsecond") {
		t.Error("incorrect public key comparison")
	}
}

func TestIsolatedStalwartDomain(t *testing.T) {
	password := os.Getenv("MCMS_DOMAIN_LAB_PASSWORD")
	if password == "" {
		t.Skip("requires a disposable Stalwart bound to local loopback")
	}
	client, err := New("http://127.0.0.1:19381/jmap/", os.Getenv("MCMS_DOMAIN_LAB_USERNAME"), password)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	name := "qa-" + time.Now().UTC().Format("150405000") + ".example.test"
	domain, err := client.Create(ctx, name)
	if err != nil {
		t.Fatal("create domain", err)
	}
	if len(domain.DKIM) != 1 || !domain.DKIM[0].Active {
		t.Fatal("missing active signer after creation")
	}
	old := domain.DKIM[0]
	raw, err := base64.StdEncoding.DecodeString(old.PublicKey)
	if err != nil {
		t.Fatal("invalid public encoding")
	}
	var public *rsa.PublicKey
	if decoded, err := x509.ParsePKCS1PublicKey(raw); err == nil {
		public = decoded
	} else if decoded, err := x509.ParsePKIXPublicKey(raw); err == nil {
		public, _ = decoded.(*rsa.PublicKey)
	}
	if public == nil || public.N.BitLen() != 2048 {
		t.Fatal("missing 2048-bit RSA public key")
	}
	if _, err := client.Create(ctx, strings.ToUpper(name)); !errors.Is(err, ErrConflict) {
		t.Errorf("duplicate domain should conflict: %v", err)
	}
	if _, err := client.CreateMailbox(ctx, domain.ID, "Alice", "integration-local-only-test-password"); err != nil {
		t.Fatal("create mailbox", err)
	}
	if _, err := client.CreateMailbox(ctx, domain.ID, "ALICE", "integration-local-only-test-password"); !errors.Is(err, ErrConflict) {
		t.Errorf("duplicate mailbox should conflict: %v", err)
	}
	address := "alice@" + name
	accounts, err := client.ListMailboxes(ctx, domain.ID)
	if err != nil || !slices.Contains(accounts, address) {
		t.Fatal("mailbox missing from registry", err)
	}
	if err := client.SetCatchAll(ctx, domain.ID, address); err != nil {
		t.Fatal("set catch-all", err)
	}
	if err := client.SetEnabled(ctx, domain.ID, false); err != nil {
		t.Fatal(err)
	}
	read, err := client.Get(ctx, domain.ID)
	if err != nil || read.Enabled || read.CatchAll != address {
		t.Fatal("domain properties did not round trip", err)
	}
	if err := rcptForLab(address); err == nil {
		t.Log("SMTP accepted the local recipient with Domain.enable=false")
	} else {
		t.Log("SMTP response with Domain.enable=false", err)
	}
	if err := client.SetEnabled(ctx, domain.ID, true); err != nil {
		t.Fatal(err)
	}
	if err := rcptForLab(address); err != nil {
		t.Fatal("SMTP did not accept enabled account", err)
	}
	if err := rcptForLab("unconfigured@" + name); err != nil {
		t.Fatal("SMTP did not accept catch-all local recipient", err)
	}
	rotated, err := client.RotateDKIM(ctx, domain.ID)
	if err != nil {
		t.Fatal("prepare DKIM rotation", err)
	}
	if len(rotated.DKIM) != 2 {
		t.Fatal("expected two selectors")
	}
	var pending DKIMKey
	for _, key := range rotated.DKIM {
		if key.Stage == "pending" {
			pending = key
		}
	}
	client.lookupTXT = func(context.Context, string) ([]string, error) { return nil, errors.New("test DNS absent") }
	if _, err := client.RotateDKIM(ctx, domain.ID); !errors.Is(err, ErrDKIMPending) {
		t.Fatal("activation without publication must wait", err)
	}
	client.lookupTXT = func(_ context.Context, name string) ([]string, error) {
		if name != pending.Selector+"._domainkey."+domain.Name+"." {
			return nil, errors.New("wrong owner")
		}
		return []string{"v=DKIM1; p=" + pending.PublicKey}, nil
	}
	rotated, err = client.RotateDKIM(ctx, domain.ID)
	if err != nil {
		t.Fatal("activate DKIM rotation", err)
	}
	if !slices.ContainsFunc(rotated.DKIM, func(key DKIMKey) bool { return key.ID == pending.ID && key.Active }) || !slices.ContainsFunc(rotated.DKIM, func(key DKIMKey) bool {
		return key.ID == old.ID && key.Stage == "retiring" && key.PublicKey == old.PublicKey
	}) {
		t.Fatal("new signer or historical verification key missing")
	}
}

func rcptForLab(address string) error {
	conn, err := net.DialTimeout("tcp", "127.0.0.1:19325", 3*time.Second)
	if err != nil {
		return err
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
	session, err := smtp.NewClient(conn, "localhost")
	if err != nil {
		return err
	}
	defer session.Close()
	if err := session.Hello("mx.example.test"); err != nil {
		return err
	}
	if err := session.Mail(""); err != nil {
		return err
	}
	return session.Rcpt(address)
}

func TestDeleteDomainDestroysLinkedDKIM(t *testing.T) {
	var calls []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			MethodCalls [][]json.RawMessage `json:"methodCalls"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Fatal(err)
		}
		var method, tag string
		_ = json.Unmarshal(req.MethodCalls[0][0], &method)
		_ = json.Unmarshal(req.MethodCalls[0][2], &tag)
		calls = append(calls, method)

		var resp any
		switch method {
		case "x:Account/query":
			resp = map[string]any{"ids": []string{}, "total": 0}
		case "x:DkimSignature/query":
			resp = map[string]any{"ids": []string{"dkim-1", "dkim-2"}, "position": 0, "total": 2}
		case "x:DkimSignature/set":
			var args struct {
				Destroy []string `json:"destroy"`
			}
			_ = json.Unmarshal(req.MethodCalls[0][1], &args)
			resp = map[string]any{"destroyed": args.Destroy}
		case "x:Domain/set":
			var args struct {
				Destroy []string `json:"destroy"`
			}
			_ = json.Unmarshal(req.MethodCalls[0][1], &args)
			if len(calls) < 4 || calls[2] != "x:DkimSignature/set" {
				resp = map[string]any{"notDestroyed": map[string]any{args.Destroy[0]: map[string]string{"type": "objectIsLinked"}}}
			} else {
				resp = map[string]any{"destroyed": args.Destroy}
			}
		default:
			t.Fatalf("unexpected method %s", method)
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"methodResponses": [][]any{{method, resp, tag}},
		})
	}))
	defer server.Close()

	client, err := New(server.URL, "svc@example.test", "secret")
	if err != nil {
		t.Fatal(err)
	}
	if err := client.DeleteDomain(context.Background(), "dom-1"); err != nil {
		t.Fatalf("DeleteDomain failed: %v", err)
	}
	want := []string{"x:Account/query", "x:DkimSignature/query", "x:DkimSignature/set", "x:Domain/set"}
	if !slices.Equal(calls, want) {
		t.Fatalf("expected JMAP call sequence %v, got %v", want, calls)
	}
}

func TestDeleteDomainDependencies(t *testing.T) {
	for _, account := range []string{`{"id":"a","@type":"Group","domainId":"d"}`, `{"id":"a","@type":"List","domainId":"d"}`, `{"id":"a","@type":"User","domainId":"other","aliases":{"0":{"domainId":"d"}}}`} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var q struct{ MethodCalls [][3]json.RawMessage }
			if err := json.NewDecoder(r.Body).Decode(&q); err != nil {
				t.Error(err)
				return
			}
			switch string(q.MethodCalls[0][0]) {
			case `"x:Account/query"`:
				fmt.Fprint(w, `{"methodResponses":[["x:Account/query",{"ids":["a"],"total":1},"mcms"]]}`)
			case `"x:Account/get"`:
				fmt.Fprintf(w, `{"methodResponses":[["x:Account/get",{"list":[%s]},"mcms"]]}`, account)
			default:
				t.Errorf("attempted mutation with dependency %s", account)
			}
		}))
		defer srv.Close()
		c, err := New(srv.URL, "sync", "password")
		if err != nil {
			t.Fatal(err)
		}
		if err = c.DeleteDomain(t.Context(), "d"); !errors.Is(err, ErrDomainInUse) {
			t.Fatal(account, err)
		}
	}
}
