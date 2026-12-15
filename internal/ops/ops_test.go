package ops

import (
	"bytes"
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"mcms/internal/inbox"
	"mcms/internal/secretbox"
)

func TestRuleCacheMutationIsolation(t *testing.T) {
	attached, matched := true, time.Now()
	s := &Store{}
	s.rules.enabled = []MailRule{{Enabled: true, HasAttachments: &attached, LastMatchedAt: &matched}}
	s.rules.expires = time.Now().Add(time.Minute)
	var wg sync.WaitGroup
	for range 32 {
		wg.Go(func() {
			rules, err := s.MatchRules(t.Context(), RuleSample{HasAttachments: true})
			if err != nil || len(rules) != 1 || rules[0].LastMatchedAt.IsZero() {
				t.Error("cache modified", err)
				return
			}
			*rules[0].HasAttachments = false
			*rules[0].LastMatchedAt = time.Time{}
		})
	}
	wg.Wait()
	if !attached || matched.IsZero() {
		t.Fatal("cache pointers escaped")
	}
}

func TestRuleCache(t *testing.T) {
	s := outboundDB(t)
	ctx := t.Context()
	if err := s.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	match := func(want int) {
		t.Helper()
		rules, err := s.MatchRules(ctx, RuleSample{Mailbox: "user@example.org"})
		if err != nil || len(rules) != want {
			t.Fatal(rules, err)
		}
	}
	match(0)
	in := RuleInput{Name: "test", DomainFilter: "example.org", Action: "star"}
	rule, err := s.CreateRule(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	match(1)
	before := s.pool.Stat().AcquireCount()
	match(1)
	if before != s.pool.Stat().AcquireCount() {
		t.Fatal("cache hit accessed PostgreSQL")
	}
	in.DomainFilter = "other.org"
	if _, err := s.UpdateRule(ctx, rule.ID, in); err != nil {
		t.Fatal(err)
	}
	match(0)
	in.DomainFilter = "example.org"
	if _, err := s.UpdateRule(ctx, rule.ID, in); err != nil {
		t.Fatal(err)
	}
	match(1)
	if err := s.DeleteRule(ctx, rule.ID); err != nil {
		t.Fatal(err)
	}
	match(0)
}

func TestSentThreadAndRecipientWindow(t *testing.T) {
	s := outboundDB(t)
	ctx := t.Context()
	if err := s.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	const box, uid = "me@example.org", "owner1"
	scope := SentScope{Directory: &inbox.MailboxScope{AllManaged: true}}
	_, err := s.pool.Exec(ctx, `INSERT INTO mcms_managed_domain(id,name,enabled,records) VALUES ('d','example.org',true,'[]');
		INSERT INTO mcms_managed_mailbox(address,domain_id,account_id) VALUES ('me@example.org','d','acct');
		UPDATE mcms_managed_mailbox SET mailbox_uid='owner1';
		INSERT INTO mcms_sent_message(id,mailbox_id,mailbox_uid,from_address,to_addresses,cc_addresses,bcc_addresses,message_id,in_reply_to,sent_at,status,deleted_at)
		SELECT lpad(i::text,5,'0'),'me@example.org','owner1','me@example.org',
		ARRAY[CASE i WHEN 9500 THEN 'outside@example.org' WHEN 9501 THEN 'boundary@example.org'
			WHEN 10000 THEN 'Latest@example.org' ELSE 'latest@example.org' END],
		'{copy@example.org}','{secret@example.org}','<'||i||'@x>','<'||(i-1)||'@x>',now(),'sent',
		CASE WHEN i=10001 THEN now() END FROM generate_series(1,10001) i;
		ANALYZE mcms_sent_message`)
	if err != nil {
		t.Fatal(err)
	}
	for q, want := range map[string]string{"": "boundary@example.org,copy@example.org,Latest@example.org", "outside": "", "BOUND": "boundary@example.org", "secret": ""} {
		items, err := s.RecentRecipients(ctx, scope, box, uid, q)
		if err != nil || strings.Join(items, ",") != want {
			t.Fatalf("q=%q: %v, %v", q, items, err)
		}
	}
	for _, tc := range []struct {
		id, query string
		count     int
	}{{"<10@x>", "boundary", 2}, {"<missing@x>", "outside", 0}} {
		id, count := tc.id, tc.count
		items, more, err := s.RelatedSent(ctx, scope, box, uid, []string{id})
		if err != nil || len(items) != count || more {
			t.Fatal(id, items, more, err)
		}
		err = s.readReceipts(ctx, scope, box, uid, func(tx pgx.Tx, from string, args pgx.NamedArgs) error {
			args["ids"] = []string{id}
			args["pattern"] = sentPattern(tc.query)
			for _, sql := range []string{relatedSentSQL(from), recentRecipientsSQL(from)} {
				rows, err := tx.Query(ctx, `EXPLAIN (ANALYZE, BUFFERS) `+sql, args)
				if err != nil {
					return err
				}
				plan, err := pgx.CollectRows(rows, pgx.RowTo[string])
				if err != nil {
					return err
				}
				t.Logf("%s:\n%s", id, strings.Join(plan, "\n"))
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
}

func TestMailRuleMatches(t *testing.T) {
	hasAtt := true
	rule := MailRule{
		Enabled:        true,
		DomainFilter:   "example.com",
		FromPattern:    "billing@",
		SubjectPattern: "invoice",
		HasAttachments: &hasAtt,
		Action:         "star",
	}
	if !rule.Matches(RuleSample{
		Mailbox:        "finance@example.com",
		From:           "Cloud Billing <billing@vendor.io>",
		Subject:        "Monthly INVOICE #2026",
		HasAttachments: true,
	}) {
		t.Fatalf("expected sample to match rule")
	}
	if rule.Matches(RuleSample{
		Mailbox:        "finance@example.com",
		From:           "billing@vendor.io",
		Subject:        "Monthly INVOICE #2026",
		HasAttachments: false,
	}) {
		t.Fatalf("expected sample without attachment not to match")
	}
	if rule.Matches(RuleSample{
		Mailbox:        "finance@other.com",
		From:           "billing@vendor.io",
		Subject:        "Monthly INVOICE #2026",
		HasAttachments: true,
	}) {
		t.Fatalf("expected different domain not to match")
	}
	rule.Enabled = false
	if rule.Matches(RuleSample{
		Mailbox:        "finance@example.com",
		From:           "billing@vendor.io",
		Subject:        "Monthly INVOICE #2026",
		HasAttachments: true,
	}) {
		t.Fatalf("disabled rule should not match")
	}
}

func TestReverseIPv4(t *testing.T) {
	got, ok := reverseIPv4("192.0.2.42")
	if !ok || got != "42.2.0.192" {
		t.Fatalf("reverseIPv4 = %q, %v; want 42.2.0.192, true", got, ok)
	}
	if _, ok := reverseIPv4("2001:db8::1"); ok {
		t.Fatalf("expected ipv6 to return false")
	}
}

func TestValidateRelayInput(t *testing.T) {
	in := RelayInput{Name: "Resend Relay", Provider: "resend", Host: "smtp.resend.com", Port: 465}
	if err := validateRelayInput(&in); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if in.Security != "tls" {
		t.Fatalf("expected port 465 default security tls, got %q", in.Security)
	}
	bad := RelayInput{Name: "", Host: "smtp.example.com"}
	if err := validateRelayInput(&bad); err == nil {
		t.Fatalf("expected empty name to fail")
	}
}

func TestRelayPasswordEncryptionAndLegacyMigration(t *testing.T) {
	store := outboundDB(t)
	ctx := t.Context()
	if err := store.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	box, err := secretbox.New(bytes.Repeat([]byte{0x77}, 32))
	if err != nil {
		t.Fatal(err)
	}
	store.SetSecretBox(box)

	// Legacy plaintext row gets encrypted in-place by EncryptLegacySecrets.
	_, err = store.pool.Exec(ctx, `
		INSERT INTO mcms_outbound_relay (id, name, provider, host, port, security, username, password, enabled, is_default)
		VALUES ('rly_legacy', 'Legacy SMTP', 'smtp_custom', 'smtp.legacy.test', 587, 'starttls', 'user', 'legacy-secret-pw', true, false)`)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.EncryptLegacySecrets(ctx); err != nil {
		t.Fatal(err)
	}
	var storedLegacy string
	if err := store.pool.QueryRow(ctx, `SELECT password FROM mcms_outbound_relay WHERE id='rly_legacy'`).Scan(&storedLegacy); err != nil {
		t.Fatal(err)
	}
	if !secretbox.IsEncrypted(storedLegacy) || strings.Contains(storedLegacy, "legacy-secret") {
		t.Fatalf("expected encrypted legacy password, got %q", storedLegacy)
	}
	_, decLegacy, err := store.ResolveRelay(ctx, "example.org", "rly_legacy")
	if err != nil || decLegacy != "legacy-secret-pw" {
		t.Fatalf("expected decrypted legacy password, got %q (%v)", decLegacy, err)
	}

	// CreateRelay encrypts password on write and ResolveRelay returns plaintext.
	created, err := store.CreateRelay(ctx, RelayInput{
		Name:      "Encrypted SMTP",
		Provider:  "smtp_custom",
		Host:      "smtp.enc.test",
		Port:      587,
		Security:  "starttls",
		Username:  "mailer",
		Password:  "brand-new-secret",
		IsDefault: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !created.HasPassword {
		t.Fatal("expected HasPassword=true")
	}
	var storedCreated string
	if err := store.pool.QueryRow(ctx, `SELECT password FROM mcms_outbound_relay WHERE id=$1`, created.ID).Scan(&storedCreated); err != nil {
		t.Fatal(err)
	}
	if !secretbox.IsEncrypted(storedCreated) || strings.Contains(storedCreated, "brand-new") {
		t.Fatalf("expected encrypted created password, got %q", storedCreated)
	}
	_, decCreated, err := store.ResolveRelay(ctx, "example.org", created.ID)
	if err != nil || decCreated != "brand-new-secret" {
		t.Fatalf("expected decrypted created password, got %q (%v)", decCreated, err)
	}
}

func TestRelayRewriteAndDefault(t *testing.T) {
	s := outboundDB(t)
	ctx := t.Context()
	if err := s.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	from := "out@example.test"
	in := RelayInput{Name: "test", Host: "smtp.test", FromRewrite: &from, IsDefault: true}
	relay, err := s.CreateRelay(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	in.FromRewrite = nil
	if got, err := s.UpdateRelay(ctx, relay.ID, in); err != nil || got.FromRewrite != from {
		t.Fatal(got, err)
	}
	in.FromRewrite = new(string)
	in.Password = "updated"
	if got, err := s.UpdateRelay(ctx, relay.ID, in); err != nil || got.FromRewrite != "" {
		t.Fatal(got, err)
	}
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			if _, err := s.CreateRelay(ctx, in); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	var n int
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM mcms_outbound_relay WHERE is_default`).Scan(&n); err != nil || n != 1 {
		t.Fatal(n, err)
	}
}
func TestIPv6Diagnostics(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	report := RunDiagnostics(ctx, "127.0.0.1", "2001:db8::1", "web.test", "", "", 0, 0, 0, time.Now())
	if len(report.IPv4Addresses)+len(report.PTRRecords)+len(report.DNSBL) != 0 || len(report.TLSChecks) == 0 || report.TLSChecks[0].Target != "web.test:443" {
		t.Fatal(report)
	}
}
