package main

import (
	"context"
	"net"
	"strings"

	"github.com/go-chi/chi/v5"
	"mcms/internal/receiveconfig"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"testing"

	"mcms/internal/receive"
)

func TestHealthcheck(t *testing.T) {
	for _, status := range []int{200, 302, 503} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != "GET" || r.URL.Path != "/api/v1/status" {
				t.Errorf("unexpected probe %s %s", r.Method, r.URL.Path)
			}
			w.WriteHeader(status)
		}))
		for _, host := range []string{"", "0.0.0.0", "::", "127.0.0.1"} {
			_, port, err := net.SplitHostPort(srv.Listener.Addr().String())
			if err != nil {
				t.Fatal(err)
			}
			if err := healthcheck(net.JoinHostPort(host, port)); (err == nil) != (status == 200) {
				t.Errorf("host=%q status=%d: %v", host, status, err)
			}
		}
		srv.Close()
	}
}

func TestBatchIMAPDefaults(t *testing.T) {
	t.Setenv("MCMS_PUBLIC_IMAP_HOST", "")
	t.Setenv("MCMS_PUBLIC_IMAP_PORT", "")
	t.Setenv("MCMS_EXPORT_IMAP_HOST", "mail.inbox.internal")
	t.Setenv("MCMS_EXPORT_IMAP_PORT", "")
	var api receive.API
	if err := configureNetwork(&api); err != nil || api.PublicIMAPHost != "" || api.ExportIMAPHost != "mail.inbox.internal" || api.ExportIMAPPort != 993 {
		t.Fatalf("internal export settings leaked or invalid: %v", err)
	}
	t.Setenv("MCMS_EXPORT_IMAP_PORT", "65536")
	if configureNetwork(&receive.API{}) == nil {
		t.Fatal("invalid port accepted")
	}
	t.Setenv("MCMS_EXPORT_IMAP_PORT", "")
	t.Setenv("MCMS_EXPORT_IMAP_HOST", "=formula")
	if configureNetwork(&receive.API{}) == nil {
		t.Fatal("invalid host accepted")
	}
	t.Setenv("MCMS_EXPORT_IMAP_HOST", "")
	t.Setenv("MCMS_PUBLIC_IMAP_HOST", "imap.example.org")
	t.Setenv("MCMS_PUBLIC_IMAP_PORT", "1993")
	if err := configureNetwork(&api); err != nil || api.ExportIMAPHost != "imap.example.org" || api.ExportIMAPPort != 1993 {
		t.Fatalf("public defaults invalid: %v", err)
	}
}

func TestConfiguredCaddyPeer(t *testing.T) {
	t.Setenv("MCMS_TRUSTED_PROXIES", "caddy")
	api := &receive.API{Config: receiveconfig.Config{Users: []receiveconfig.User{{Name: "member"}}}, LookupIP: func(ctx context.Context, network, host string) ([]netip.Addr, error) {
		if host != "caddy" {
			t.Errorf("unexpected lookup %q", host)
		}
		return []netip.Addr{netip.MustParseAddr("172.18.0.5")}, nil
	}}
	if err := configureNetwork(api); err != nil {
		t.Fatal(err)
	}
	router := chi.NewRouter()
	api.Register(router)
	login := func(peer, user, forwarded string, want int) {
		t.Helper()
		r := httptest.NewRequest("POST", "/api/v1/login", strings.NewReader(`{"username":"`+user+`","password":"wrong"}`))
		r.RemoteAddr = peer + ":4444"
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("X-Real-IP", forwarded)
		w := httptest.NewRecorder()
		router.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("peer=%s forwarded=%s status=%d, want %d", peer, forwarded, w.Code, want)
		}
	}
	for range 30 {
		login("172.18.0.1", "absent", "192.0.2.10", 401)
	}
	login("172.18.0.1", "other", "192.0.2.11", 429)
	login("172.18.0.5", "other", "172.18.0.1", 429)
	login("172.18.0.5", "other", "192.0.2.11", 401)
}

func TestConfigureNetwork(t *testing.T) {
	t.Setenv("MCMS_TRUSTED_PROXIES", " , caddy, 10.0.0.0/8,::1, ")
	for _, key := range []string{"MCMS_PUBLIC_IMAP_PORT", "MCMS_PUBLIC_SMTP_SSL_PORT", "MCMS_PUBLIC_SMTP_STARTTLS_PORT"} {
		t.Setenv(key, "")
	}
	var api receive.API
	if err := configureNetwork(&api); err != nil {
		t.Fatal(err)
	}
	if len(api.TrustedProxyHosts) != 1 || api.TrustedProxyHosts[0] != "caddy" {
		t.Fatalf("unexpected trusted proxy hosts: %v", api.TrustedProxyHosts)
	}
	if len(api.TrustedProxies) != 2 || api.TrustedProxies[1] != netip.MustParsePrefix("::1/128") || api.PublicIMAPPort != 993 || api.PublicSMTPSSLPort != 465 || api.PublicSMTPStartTLSPort != 587 {
		t.Fatal("unexpected network configuration")
	}
	t.Setenv("MCMS_TRUSTED_PROXIES", "10.0.0.0/33")
	if err := configureNetwork(&api); err == nil {
		t.Fatal("accepted invalid CIDR")
	}
}
