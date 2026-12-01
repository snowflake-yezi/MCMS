package integration

import (
	"testing"

	"mcms/internal/inbox"
)

func TestAPIKeyPermissionsAndDomainScope(t *testing.T) {
	key := APIKey{
		Scopes:         []string{"mailboxes:write", "messages:read"},
		AllowedDomains: []string{"example.org"},
	}
	if !key.HasScope("mailboxes:write") || key.HasScope("domains:write") {
		t.Fatal("unexpected scope evaluation")
	}
	if !key.AllowsDomain("EXAMPLE.ORG") || key.AllowsDomain("example.net") {
		t.Fatal("unexpected domain allowlist evaluation")
	}
	if !key.AllowsAddress("alice@example.org") || key.AllowsAddress("alice@example.net") {
		t.Fatal("unexpected address allowlist evaluation")
	}
	globalKey := APIKey{Scopes: []string{"messages:read"}}
	if !globalKey.AllowsAddress("anyone@anywhere.example") {
		t.Fatal("empty allowedDomains should permit all domains")
	}
}

func TestWebhookSignatureAndMatching(t *testing.T) {
	sig1 := SignPayload("whsec_test", "1700000000", []byte(`{"hello":"world"}`))
	sig2 := SignPayload("whsec_test", "1700000000", []byte(`{"hello":"world"}`))
	sigOther := SignPayload("whsec_other", "1700000000", []byte(`{"hello":"world"}`))
	if sig1 != sig2 || sig1 == sigOther || len(sig1) != 7+64 {
		t.Fatalf("unexpected signature: %s", sig1)
	}

	sub := WebhookSubscription{
		Enabled:       true,
		Events:        []string{"message.received"},
		FilterDomains: []string{"example.org"},
		FilterSubject: "验证码",
	}
	match := inbox.Item{Address: "alice@example.org", From: "no-reply@sender.example", Subject: "你的登录验证码是 8821"}
	missDomain := inbox.Item{Address: "alice@example.net", From: "no-reply@sender.example", Subject: "你的登录验证码是 8821"}
	missSubj := inbox.Item{Address: "alice@example.org", From: "no-reply@sender.example", Subject: "Weekly Digest"}
	if !sub.Matches("message.received", match) {
		t.Fatal("expected subscription match")
	}
	if sub.Matches("message.received", missDomain) {
		t.Fatal("domain filter should reject")
	}
	if sub.Matches("message.received", missSubj) {
		t.Fatal("subject filter should reject")
	}
	if sub.Matches("mcms.test", match) {
		t.Fatal("event filter should reject")
	}
}
