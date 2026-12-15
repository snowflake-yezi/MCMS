package domain

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"mcms/internal/domaincore"
)

func TestIngressDetection(t *testing.T) {
	for _, value := range strings.Fields(`10.1.2.3 127.0.0.1 ::1 :: 0.0.0.0 239.2.3.4 ff02::1 fe80::1 169.254.1.1 fc00::1 100.127.255.255 192.0.2.1 198.19.1.1 240.0.0.1 2001:db8::1 2606:4700::1%eth0 ::ffff:8.8.8.8%eth0 ::ffff:192.168.1.2`) {
		if publicIP(netip.MustParseAddr(value)) {
			t.Errorf("accepted %s", value)
		}
	}
	responses := []string{"malformed", "10.0.0.2", "127.1.2.3", "2606:4700::1%eth0", "8.8.4.4" + strings.Repeat(" ", 130) + "junk", "::ffff:8.8.8.8\n"}
	mux := http.NewServeMux()
	server := httptest.NewServer(mux)
	defer server.Close()
	var urls []string
	for i, body := range responses {
		path := fmt.Sprintf("/echo%d", i)
		mux.HandleFunc(path, func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, body) })
		urls = append(urls, server.URL+path)
	}
	mux.HandleFunc("/redirect", func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, "/echo5", 302) })
	unavailable := server.URL + "/unavailable"
	noIPv6 := func() ([]net.Addr, error) { return nil, nil }
	mux.HandleFunc("/unexpected-v6", func(http.ResponseWriter, *http.Request) { t.Error("IPv6 probe on IPv4-only host") })
	probe := detectIPs(t.Context(), urls, server.URL+"/unexpected-v6", noIPv6)
	if !slices.Equal(probe.Addresses, []netip.Addr{netip.MustParseAddr("8.8.8.8")}) {
		t.Fatal(probe)
	}

	local := func() ([]net.Addr, error) {
		var addrs []net.Addr
		for _, ip := range []string{"10.0.0.1", "1.1.1.1", "1.1.1.1"} {
			addrs = append(addrs, &net.IPNet{IP: net.ParseIP(ip).To4(), Mask: net.CIDRMask(24, 32)})
		}
		return addrs, nil
	}
	probe = detectIPs(t.Context(), []string{server.URL + "/redirect"}, unavailable, local)
	if !slices.Equal(probe.Addresses, []netip.Addr{netip.MustParseAddr("1.1.1.1")}) {
		t.Fatal(probe)
	}
	probe = detectIPs(t.Context(), nil, unavailable, noIPv6)
	if _, err := probe.merged("8.8.8.8"); !errors.Is(err, ErrDetection) {
		t.Fatal(err)
	}
	mux.HandleFunc("/timeout", func(w http.ResponseWriter, r *http.Request) { <-r.Context().Done() })
	dual := func() ([]net.Addr, error) {
		_, prefix, _ := net.ParseCIDR("2606:4700::1/64")
		return []net.Addr{prefix}, nil
	}
	probe = detectIPs(t.Context(), urls, server.URL+"/timeout", dual)
	got, err := probe.merged("9.9.9.9,2606:4700::2")
	if err != nil || got != "8.8.8.8,2606:4700::2" {
		t.Fatal(got, err)
	}
}

func ingressPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	dsn := os.Getenv("MCMS_TEST_POSTGRES")
	if dsn == "" {
		t.Skip("requires MCMS_TEST_POSTGRES")
	}
	ctx := t.Context()
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	conn, err := pgx.ConnectConfig(ctx, cfg.ConnConfig.Copy())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close(context.Background()) })
	schema := "ingress_test_" + strings.ToLower(rand.Text()[:10])
	if _, err := conn.Exec(ctx, "CREATE SCHEMA "+schema); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Exec(context.Background(), "DROP SCHEMA "+schema+" CASCADE") })
	cfg.MaxConns = 1
	cfg.ConnConfig.RuntimeParams["search_path"] = schema
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	return pool
}

func TestIngressPropagation(t *testing.T) {
	ctx := t.Context()
	pool := ingressPool(t)
	newDirectory := func() *Directory {
		d, err := NewDirectory(ctx, pool, nil, "mx.env.test", "1.1.1.1", "", nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		return d
	}
	writer, reader := newDirectory(), newDirectory()
	const name = "domain.test"
	key := Record{"TXT", "s._domainkey.domain.test", "v=DKIM1; p=abc"}
	_, err := reader.save(ctx, domaincore.Domain{ID: "domain", Name: name, Enabled: true, Records: []domaincore.Record{{Type: key.Type, Name: key.Name, Value: key.Value}}})
	if err != nil {
		t.Fatal(err)
	}
	markChecked := func() {
		_, err := pool.Exec(ctx, `UPDATE mcms_managed_domain SET health='ok', checks='[{"status":"ok"}]', checked_at=now()`)
		if err != nil {
			t.Fatal(err)
		}
	}
	assertDNS := func(host, addresses string) {
		t.Helper()
		want := Recommend(name, host, addresses, []Record{key})
		view, err := reader.DNS(ctx, "domain", false)
		if err != nil || !slices.Equal(view.Records, want) || len(view.Checks) != 0 || view.CheckedAt != nil || reader.MXHost() != host {
			t.Fatal(view, err)
		}
		var records []Record
		err = pool.QueryRow(ctx, `SELECT records FROM mcms_managed_domain WHERE health='unchecked' AND checks='[]' AND checked_at IS NULL`).Scan(&records)
		if err != nil || !slices.Equal(records, want) {
			t.Fatal(records, err)
		}
	}
	markChecked()
	settings, err := writer.UpdateIngressSettings(ctx, UpdateIngressInput{MXHost: "MX.OTHER.TEST.", IPMode: "manual", ManualAddresses: "::ffff:8.8.8.8,2606:4700::1 8.8.8.8"})
	if err != nil || settings.IPSource != "manual" {
		t.Fatal(settings, err)
	}
	assertDNS("mx.other.test", "8.8.8.8,2606:4700::1")
	markChecked()
	settings, err = writer.UpdateIngressSettings(ctx, UpdateIngressInput{IPMode: "auto"})
	if err != nil || settings.IPSource != "env" {
		t.Fatal(settings, err)
	}
	assertDNS("mx.env.test", "1.1.1.1")
	writer.IPDetector = func(context.Context) IPProbe { return IPProbe{Addresses: []netip.Addr{netip.MustParseAddr("9.9.9.9")}} }
	markChecked()
	settings, err = writer.RefreshDetectedIPs(ctx)
	if err != nil || settings.DetectedAt == nil || settings.IPSource != "detected" {
		t.Fatal(settings, err)
	}
	assertDNS("mx.env.test", "9.9.9.9")
	// Legacy snapshots must not expose checks for obsolete addresses on a read.
	markChecked()
	_, err = pool.Exec(ctx, `UPDATE mcms_ingress_settings SET mx_host='new.entry.test'`)
	if err != nil {
		t.Fatal(err)
	}
	view, err := reader.DNS(ctx, "domain", false)
	if err != nil || view.CheckedAt != nil || len(view.Checks) != 0 || !slices.Equal(view.Records, Recommend(name, "new.entry.test", "9.9.9.9", []Record{key})) {
		t.Fatal(view, err)
	}
}

func TestRestartRepairsEnvMXAndCachesLatestRead(t *testing.T) {
	ctx := t.Context()
	pool := ingressPool(t)
	start := func(host string) *Directory {
		t.Helper()
		d, err := NewDirectory(ctx, pool, nil, host, "", "", nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		return d
	}
	old := start("mx.old.test")
	if _, err := old.save(ctx, domaincore.Domain{ID: "d", Name: "domain.test"}); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE mcms_managed_domain SET health='ok',checked_at=now()`); err != nil {
		t.Fatal(err)
	}
	reader := start("mx.new.test")
	entries, settings, err := reader.OverviewSnapshot(ctx)
	if err != nil || len(entries) != 1 || entries[0].Health != "unchecked" || entries[0].CheckedAt != nil || settings.EnvMXHost != "mx.new.test" || settings.EffectiveMXHost != settings.EnvMXHost {
		t.Fatal(entries, settings, err)
	}
	var records []Record
	if err := pool.QueryRow(ctx, `SELECT records FROM mcms_managed_domain WHERE id='d'`).Scan(&records); err != nil || !slices.Equal(records, Recommend("domain.test", "mx.new.test", "", nil)) {
		t.Fatal(records, err)
	}
	if _, err := old.UpdateIngressSettings(ctx, UpdateIngressInput{MXHost: "mx.saved.test", IPMode: "auto"}); err != nil {
		t.Fatal(err)
	}
	if _, err := reader.IngressSettings(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := NewDirectory(ctx, pool, nil, "mx.new.test", "8.8.8.8", "", nil, nil); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, `SELECT records FROM mcms_managed_domain WHERE id='d'`).Scan(&records); err != nil || !slices.Equal(records, Recommend("domain.test", "mx.saved.test", "8.8.8.8", nil)) {
		t.Fatal("stale environment address", records, err)
	}
	pool.Close() // Force the fallback path after a successful cross-instance read.
	if host := reader.MXHost(); host != "mx.saved.test" {
		t.Fatal(host)
	}
}

func TestReconcileRejectsDuplicateIdentities(t *testing.T) {
	for _, duplicate := range []string{"domain", "account", "address"} {
		t.Run(duplicate, func(t *testing.T) {
			pool := ingressPool(t)
			ctx := t.Context()
			// The two domains have separate queries, each valid in isolation.
			var currentDomain string
			var mu sync.Mutex
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var req struct{ MethodCalls [][3]json.RawMessage }
				if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
					t.Error(err)
					return
				}
				call := req.MethodCalls[0]
				var args struct {
					IDs    []string
					Filter struct{ DomainID string }
				}
				if err := json.Unmarshal(call[1], &args); err != nil {
					t.Error(err)
					return
				}
				mu.Lock()
				defer mu.Unlock()
				var out any
				switch string(call[0]) {
				case `"x:Domain/query"`:
					out = map[string]any{"ids": []string{"a", "b"}, "total": 2}
				case `"x:Domain/get"`:
					var domains []map[string]string
					for _, id := range args.IDs {
						name := id + ".test"
						if duplicate == "domain" {
							name = "a.test"
						}
						domains = append(domains, map[string]string{"id": id, "name": name})
					}
					out = map[string]any{"list": domains}
				case `"x:DkimSignature/query"`:
					out = map[string]any{"ids": []string{}, "total": 0}
				case `"x:Account/query"`:
					currentDomain = args.Filter.DomainID
					id := "acct-" + currentDomain
					if duplicate == "account" {
						id = "shared"
					}
					out = map[string]any{"ids": []string{id}, "total": 1}
				case `"x:Account/get"`:
					address := "box@" + currentDomain + ".test"
					if duplicate == "address" {
						address = "box@a.test"
					}
					out = map[string]any{"list": []map[string]string{{"id": args.IDs[0], "@type": "User", "domainId": currentDomain, "emailAddress": address}}}
				default:
					t.Errorf("unexpected call %s", call[0])
					return
				}
				json.NewEncoder(w).Encode(map[string]any{"methodResponses": [][]any{{call[0], out, "mcms"}}})
			}))
			defer srv.Close()
			core, err := domaincore.New(srv.URL, "test", "test")
			if err != nil {
				t.Fatal(err)
			}
			dir, err := NewDirectory(ctx, pool, core, "mx.test", "", "", nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			if err := dir.Reconcile(ctx); !errors.Is(err, domaincore.ErrIncompleteSnapshot) {
				t.Fatal(err)
			}
		})
	}
}

func TestReconcilePreservesConcurrentDomainWrites(t *testing.T) {
	pool := ingressPool(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	// Pause after the upstream domain and DKIM snapshot, before the commit transaction.
	paused, resume := make(chan struct{}), make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var in struct{ MethodCalls [][3]json.RawMessage }
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
			t.Error(err)
			return
		}
		var method string
		json.Unmarshal(in.MethodCalls[0][0], &method)
		result := map[string]any{"ids": []string{}, "total": 0}
		switch method {
		case "x:Domain/query":
			result["ids"] = []string{"existing"}
			result["total"] = 1
		case "x:Domain/get":
			result = map[string]any{"list": []any{map[string]string{"id": "existing", "name": "existing.test"}}}
		case "x:Account/query":
			close(paused)
			select {
			case <-resume:
			case <-ctx.Done():
			}
		}
		json.NewEncoder(w).Encode(map[string]any{"methodResponses": [][]any{{method, result, "mcms"}}})
	}))
	defer server.Close()
	core, err := domaincore.New(server.URL, "test", "test")
	if err != nil {
		t.Fatal(err)
	}
	reconciler, err := NewDirectory(ctx, pool, core, "mx.test", "", "", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	writer, err := NewDirectory(ctx, pool, core, "mx.test", "", "", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	existing := domaincore.Domain{ID: "existing", Name: "existing.test"}
	if _, err := writer.save(ctx, existing); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- reconciler.Reconcile(ctx) }()
	select {
	case <-paused:
	case err := <-done:
		t.Fatalf("reconcile returned early: %v", err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	// Exercise the same DB commit path used by Create and Rotate on the other instance.
	existing.Records = []domaincore.Record{{Type: "TXT", Name: "new._domainkey.existing.test", Value: "new-key"}}
	for _, item := range []domaincore.Domain{existing, {ID: "created", Name: "created.test"}} {
		if _, err := writer.save(ctx, item); err != nil {
			t.Fatal(err)
		}
	}
	close(resume)
	if err := <-done; !errors.Is(err, ErrChanged) {
		t.Fatal(err)
	}
	entries, _, err := writer.OverviewSnapshot(ctx)
	if err != nil || len(entries) != 2 || entries[1].DKIMCount != 1 {
		t.Fatal(entries, err)
	}
	dns, err := writer.DNS(ctx, "existing", false)
	if err != nil || !slices.Contains(dns.Records, Record{Type: "TXT", Name: "new._domainkey.existing.test", Value: "new-key"}) {
		t.Fatal(dns, err)
	}
}
