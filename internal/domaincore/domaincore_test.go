package domaincore

import (
	"context"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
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
		case "x:DkimSignature/query":
			resp = map[string]any{"ids": []string{"dkim-1", "dkim-2"}, "position": 0}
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
			if len(calls) < 3 || calls[1] != "x:DkimSignature/set" {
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
	want := []string{"x:DkimSignature/query", "x:DkimSignature/set", "x:Domain/set"}
	if !slices.Equal(calls, want) {
		t.Fatalf("expected JMAP call sequence %v, got %v", want, calls)
	}
}
