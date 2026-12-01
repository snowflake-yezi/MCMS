package ops

import "testing"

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
