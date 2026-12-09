package integration

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"syscall"
	"time"
)

var (
	// ErrBlockedWebhookTarget is returned when a webhook target resolves to a disallowed private/local address.
	ErrBlockedWebhookTarget = errors.New("Webhook 目标地址不允许指向本地、内网或云元数据地址（如需内网推送请显式启用「允许内网地址」）")
	blockedV4Prefixes       = []netip.Prefix{
		netip.MustParsePrefix("0.0.0.0/8"),       // "This" network (RFC 1122)
		netip.MustParsePrefix("100.64.0.0/10"),   // Shared Address Space / CGNAT (RFC 6598)
		netip.MustParsePrefix("192.0.0.0/24"),    // IETF Protocol Assignments (RFC 6890)
		netip.MustParsePrefix("192.0.2.0/24"),    // TEST-NET-1 (RFC 5737)
		netip.MustParsePrefix("192.88.99.0/24"),  // Deprecated 6to4 Relay Anycast (RFC 7526)
		netip.MustParsePrefix("198.18.0.0/15"),   // Benchmarking (RFC 2544)
		netip.MustParsePrefix("198.51.100.0/24"), // TEST-NET-2 (RFC 5737)
		netip.MustParsePrefix("203.0.113.0/24"),  // TEST-NET-3 (RFC 5737)
		netip.MustParsePrefix("240.0.0.0/4"),     // Reserved / Broadcast (RFC 1112)
	}
	blockedV6Prefixes = []netip.Prefix{
		netip.MustParsePrefix("::/96"),           // Deprecated IPv4-compatible IPv6
		netip.MustParsePrefix("::ffff:0:0:0/96"), // IPv4-translated (RFC 2765)
		netip.MustParsePrefix("64:ff9b::/96"),    // NAT64 Well-Known Prefix (RFC 6052)
		netip.MustParsePrefix("64:ff9b:1::/48"),  // NAT64 Local-Use Prefix (RFC 8215)
		netip.MustParsePrefix("100::/64"),        // Discard-Only (RFC 6666)
		netip.MustParsePrefix("2001::/32"),       // Teredo (RFC 4380)
		netip.MustParsePrefix("2001:2::/48"),     // Benchmarking (RFC 5180)
		netip.MustParsePrefix("2001:10::/28"),    // ORCHID (RFC 4843)
		netip.MustParsePrefix("2001:20::/28"),    // ORCHIDv2 (RFC 7343)
		netip.MustParsePrefix("2001:db8::/32"),   // Documentation (RFC 3849)
		netip.MustParsePrefix("2002::/16"),       // 6to4 (RFC 3056)
		netip.MustParsePrefix("fec0::/10"),       // Deprecated Site-Local (RFC 3879)
	}
)

func isBlockedWebhookAddr(addr netip.Addr) bool {
	if !addr.IsValid() || addr.Zone() != "" {
		return true
	}
	addr = addr.Unmap()
	if addr.IsLoopback() ||
		addr.IsPrivate() ||
		addr.IsLinkLocalUnicast() ||
		addr.IsLinkLocalMulticast() ||
		addr.IsInterfaceLocalMulticast() ||
		addr.IsMulticast() ||
		addr.IsUnspecified() ||
		!addr.IsGlobalUnicast() {
		return true
	}
	if addr.Is4() {
		for _, p := range blockedV4Prefixes {
			if p.Contains(addr) {
				return true
			}
		}
	} else if addr.Is6() {
		for _, p := range blockedV6Prefixes {
			if p.Contains(addr) {
				return true
			}
		}
	}
	return false
}

// isBlockedWebhookIP checks whether a net.IP is disallowed for public webhook delivery.
func isBlockedWebhookIP(ip net.IP) bool {
	if ip == nil {
		return true
	}
	addr, ok := netip.AddrFromSlice(ip)
	if !ok {
		return true
	}
	return isBlockedWebhookAddr(addr)
}

func validateTargetURL(raw string, allowPrivate bool) (string, error) {
	raw = strings.TrimSpace(raw)
	parsed, err := url.Parse(raw)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Hostname() == "" {
		return "", errors.New("目标地址必须是合法的 http:// 或 https:// URL")
	}
	if parsed.User != nil {
		return "", errors.New("Webhook 目标地址不能包含用户名或密码")
	}
	host := strings.ToLower(strings.TrimSuffix(parsed.Hostname(), "."))
	if !allowPrivate {
		if host == "localhost" || strings.HasSuffix(host, ".localhost") ||
			strings.HasSuffix(host, ".local") || strings.HasSuffix(host, ".internal") ||
			host == "metadata.google.internal" {
			return "", ErrBlockedWebhookTarget
		}
		if addr, err := netip.ParseAddr(host); err == nil {
			if isBlockedWebhookAddr(addr) {
				return "", ErrBlockedWebhookTarget
			}
		}
	}
	return parsed.String(), nil
}

func dialControlPublicOnly(_ context.Context, _ string, address string, _ syscall.RawConn) error {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return ErrBlockedWebhookTarget
	}
	addr, err := netip.ParseAddr(host)
	if err != nil || isBlockedWebhookAddr(addr) {
		return ErrBlockedWebhookTarget
	}
	return nil
}

func newWebhookHTTPClient(allowPrivate bool) *http.Client {
	dialer := &net.Dialer{
		Timeout:   8 * time.Second,
		KeepAlive: 30 * time.Second,
	}
	if !allowPrivate {
		dialer.ControlContext = dialControlPublicOnly
	}
	transport := &http.Transport{
		Proxy:                 nil, // Never proxy webhooks through ambient proxy env vars.
		DialContext:           dialer.DialContext,
		MaxIdleConns:          16,
		IdleConnTimeout:       30 * time.Second,
		TLSHandshakeTimeout:   8 * time.Second,
		ExpectContinueTimeout: 1 * time.Second,
	}
	return &http.Client{
		Timeout:   10 * time.Second,
		Transport: transport,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}
