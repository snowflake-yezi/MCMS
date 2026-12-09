package integration

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestIsBlockedWebhookIP(t *testing.T) {
	blocked := []string{
		"127.0.0.1",
		"127.255.255.254",
		"10.0.0.1",
		"172.16.0.1",
		"192.168.1.10",
		"169.254.169.254",
		"100.64.0.1",
		"0.0.0.0",
		"224.0.0.1",
		"255.255.255.255",
		"::1",
		"fc00::1",
		"fd12:3456::1",
		"fe80::1",
		"::ffff:127.0.0.1",
		"::ffff:169.254.169.254",
		"::ffff:10.0.0.5",
		"64:ff9b::169.254.169.254",
		"64:ff9b::10.0.0.1",
		"64:ff9b:1::127.0.0.1",
		"::ffff:0:127.0.0.1",
		"::127.0.0.1",
		"2002:7f00:0001::1",
		"2001:0000:4136:e378:8000:63bf:3fff:fdd2",
		"fec0::1",
		"100::1",
		"192.0.0.1",
		"192.88.99.1",
	}
	for _, raw := range blocked {
		ip := net.ParseIP(raw)
		if !isBlockedWebhookIP(ip) {
			t.Errorf("expected %s to be blocked", raw)
		}
	}

	allowed := []string{
		"1.1.1.1",
		"8.8.8.8",
		"93.184.216.34",
		"2606:4700:4700::1111",
	}
	for _, raw := range allowed {
		ip := net.ParseIP(raw)
		if isBlockedWebhookIP(ip) {
			t.Errorf("expected %s to be allowed", raw)
		}
	}
}

func TestValidateTargetURL(t *testing.T) {
	if _, err := validateTargetURL("http://127.0.0.1:8080/hook", false); !errors.Is(err, ErrBlockedWebhookTarget) {
		t.Fatalf("expected loopback blocked, got %v", err)
	}
	if _, err := validateTargetURL("http://169.254.169.254/latest/meta-data/", false); !errors.Is(err, ErrBlockedWebhookTarget) {
		t.Fatalf("expected metadata blocked, got %v", err)
	}
	if _, err := validateTargetURL("https://localhost/hook", false); !errors.Is(err, ErrBlockedWebhookTarget) {
		t.Fatalf("expected localhost blocked, got %v", err)
	}
	if _, err := validateTargetURL("https://user:pass@example.com/hook", false); err == nil {
		t.Fatal("expected userinfo rejected")
	}
	if _, err := validateTargetURL("https://hooks.example.com/mcms", false); err != nil {
		t.Fatalf("expected public URL allowed, got %v", err)
	}
	if _, err := validateTargetURL("http://127.0.0.1:8080/hook", true); err != nil {
		t.Fatalf("expected explicit allowPrivate allowed, got %v", err)
	}
}

func TestWebhookHTTPClientBlocksLoopbackAtDialTime(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(200)
	}))
	defer srv.Close()

	// Public-only client MUST fail at dial time when targeting loopback (simulating DNS rebinding to 127.0.0.1).
	pubClient := newWebhookHTTPClient(false)
	req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, srv.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := pubClient.Do(req)
	if err == nil {
		resp.Body.Close()
		t.Fatal("expected dial-time SSRF block for loopback server")
	}
	if !errors.Is(err, ErrBlockedWebhookTarget) {
		t.Fatalf("expected ErrBlockedWebhookTarget, got %v", err)
	}

	// Opt-in private client succeeds against the same loopback server.
	privClient := newWebhookHTTPClient(true)
	req2, err := http.NewRequestWithContext(context.Background(), http.MethodPost, srv.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	resp2, err := privClient.Do(req2)
	if err != nil {
		t.Fatalf("expected private opt-in client to succeed, got %v", err)
	}
	resp2.Body.Close()
	if resp2.StatusCode != 200 {
		t.Fatalf("expected 200, got %d", resp2.StatusCode)
	}
}
