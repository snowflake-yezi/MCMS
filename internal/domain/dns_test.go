package domain

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"golang.org/x/net/dns/dnsmessage"
)

func TestRecommendDNS(t *testing.T) {
	records := Recommend("EXAMPLE.org.", "MX.example.org.", "192.0.2.4,2001:db8::4,192.0.2.4", []Record{
		{Name: "ed._domainkey", Value: "v=DKIM1; k=ed25519; p=cHVibGlj"},
		{Name: "old._domainkey.other.test", Value: "ignored"},
	})
	want := []Record{
		{"MX", "example.org", "10 mx.example.org."}, {"TXT", "example.org", "v=spf1 mx ~all"},
		{"TXT", "ed._domainkey.example.org", "v=DKIM1; k=ed25519; p=cHVibGlj"},
		{"TXT", "_dmarc.example.org", "v=DMARC1; p=quarantine; rua=mailto:dmarc@example.org"},
		{"A", "mx.example.org", "192.0.2.4"}, {"AAAA", "mx.example.org", "2001:db8::4"},
	}
	if !reflect.DeepEqual(records, want) {
		t.Fatalf("unexpected recommendations: %#v", records)
	}
}

func TestDNSPolicies(t *testing.T) {
	spf := Record{"TXT", "example.org", "v=spf1 mx ~all"}
	dmarc := Record{"TXT", "_dmarc.example.org", "v=DMARC1; p=quarantine; rua=mailto:ops@example.org"}
	dkim := Record{"TXT", "mail._domainkey.example.org", "v=DKIM1; k=ed25519; p=cHVibGlj"}
	cases := []struct {
		name   string
		record Record
		values []string
		status string
	}{
		{"spf mixed TXT", spf, []string{"site-verification=unrelated", "v=spf1  mx  ~all"}, "ok"},
		{"multiple policies", spf, []string{"v=spf1 mx ~all", "v=spf1 -all"}, "mismatch"},
		{"spf missing", spf, []string{"v=spf10 mx ~all"}, "missing"},
		{"dmarc matching", dmarc, []string{"v=DMARC1; p=quarantine; rua=mailto:ops@example.org; pct=100"}, "ok"},
		{"dmarc invalid policy", dmarc, []string{"v=DMARC1; p=bad"}, "mismatch"},
		{"dmarc duplicate tag", dmarc, []string{"v=DMARC1; p=reject; p=none"}, "mismatch"},
		{"dmarc different report destination", dmarc, []string{"v=DMARC1; p=quarantine; rua=mailto:elsewhere@example.org"}, "mismatch"},
		{"dkim matching", dkim, []string{"v=DKIM1; p=cHVi bGlj; k=ed25519"}, "ok"},
		{"dkim revoked", dkim, []string{"v=DKIM1; k=ed25519; p="}, "mismatch"},
		{"dkim different key", dkim, []string{"v=DKIM1; k=ed25519; p=cHJpdmF0ZQ=="}, "mismatch"},
		{"dkim mismatched algorithm", dkim, []string{"v=DKIM1; p=cHVibGlj"}, "mismatch"},
		{"dkim multiple records", dkim, []string{dkim.Value, dkim.Value}, "mismatch"},
		{"mx insensitive to case", Record{"MX", "example.org", "10 MX.example.org."}, []string{"10 mx.example.org"}, "ok"},
		{"mx wrong priority", Record{"MX", "example.org", "10 mx.example.org"}, []string{"20 mx.example.org"}, "mismatch"},
		{"ipv6 equality", Record{"AAAA", "mx.example.org", "2001:db8::4"}, []string{"2001:0db8:0:0:0:0:0:4"}, "ok"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if status, detail := compareRecord(tc.record, tc.values); status != tc.status || detail == "" {
				t.Fatalf("got (%q, %q), wanted %q", status, detail, tc.status)
			}
		})
	}
}

func TestDNSWireTXT(t *testing.T) {
	alias := dnsmessage.MustNewName("sign._domainkey.example.org.")
	target := dnsmessage.MustNewName("public-key.example.net.")
	ignored := dnsmessage.MustNewName("other.example.net.")
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		packet := dnsmessage.Message{Header: dnsmessage.Header{Response: true}, Questions: []dnsmessage.Question{{Name: alias, Type: dnsmessage.TypeTXT, Class: dnsmessage.ClassINET}}, Answers: []dnsmessage.Resource{
			{Header: dnsmessage.ResourceHeader{Name: alias, Class: dnsmessage.ClassINET}, Body: &dnsmessage.CNAMEResource{CNAME: target}},
			{Header: dnsmessage.ResourceHeader{Name: ignored, Class: dnsmessage.ClassINET}, Body: &dnsmessage.TXTResource{TXT: []string{"unrelated"}}},
			{Header: dnsmessage.ResourceHeader{Name: target, Class: dnsmessage.ClassINET}, Body: &dnsmessage.TXTResource{TXT: []string{"v=DKIM1; k=ed25519; ", "p=cHVi", "bGlj"}}},
		}}
		data, err := packet.Pack()
		if err != nil {
			t.Error(err)
			return
		}
		_, _ = writer.Write(data)
	}))
	defer server.Close()
	got, err := ask(t.Context(), server.URL, "sign._domainkey.example.org", dnsmessage.TypeTXT)
	if err != nil || !reflect.DeepEqual(got, []string{"v=DKIM1; k=ed25519; p=cHVibGlj"}) {
		t.Fatalf("fragmented TXT through CNAME: %q %v", got, err)
	}
}

func TestDNSCheckDeadlineAndMissing(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	checks := checkDNS(ctx, []Record{{"MX", "example.org", "10 mx.example.org."}, {"TXT", "example.org", "v=spf1 mx ~all"}, {"A", "mx.example.org", "192.0.2.1"}}, func(checkCtx context.Context, _ string, kind dnsmessage.Type) ([]string, error) {
		if _, ok := checkCtx.Deadline(); !ok {
			t.Error("missing DNS deadline")
		}
		switch kind {
		case dnsmessage.TypeMX:
			return nil, noDomain
		case dnsmessage.TypeTXT:
			return nil, nil
		default:
			return nil, context.DeadlineExceeded
		}
	})
	if checks[0].Status != "missing" || !strings.Contains(checks[0].Detail, "NXDOMAIN") || checks[1].Status != "missing" || checks[0].Detail == checks[1].Detail || checks[2].Status != "error" || !strings.Contains(checks[2].Detail, "超时") {
		t.Fatalf("unexpected DNS diagnostics: %+v", checks)
	}
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		t.Fatal("health check exceeded caller budget")
	}
}
