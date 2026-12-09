package ops

import (
	"bytes"
	"strings"
	"testing"

	"mcms/internal/secretbox"
)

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
