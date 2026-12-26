package main

import (
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	"mcms/internal/receive"
)

var proxyHostLabel = regexp.MustCompile(`(?i)^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

func validProxyHost(host string) bool {
	host = strings.TrimSuffix(host, ".")
	if len(host) > 253 || strings.Trim(host, "0123456789.") == "" {
		return false
	}
	for label := range strings.SplitSeq(host, ".") {
		if !proxyHostLabel.MatchString(label) {
			return false
		}
	}
	return true
}

func configureNetwork(api *receive.API) error {
	for _, entry := range strings.Split(os.Getenv("MCMS_TRUSTED_PROXIES"), ",") {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			continue
		}
		p, err := netip.ParsePrefix(entry)
		if err != nil {
			ip, err := netip.ParseAddr(entry)
			if err != nil && validProxyHost(entry) {
				api.TrustedProxyHosts = append(api.TrustedProxyHosts, entry)
				continue
			}
			if err != nil || ip.Zone() != "" {
				return fmt.Errorf("invalid MCMS_TRUSTED_PROXIES entry %q", entry)
			}
			ip = ip.Unmap()
			p = netip.PrefixFrom(ip, ip.BitLen())
		}
		api.TrustedProxies = append(api.TrustedProxies, p)
	}
	api.PublicIMAPHost = strings.TrimSpace(os.Getenv("MCMS_PUBLIC_IMAP_HOST"))
	api.ExportIMAPHost = strings.TrimSpace(os.Getenv("MCMS_EXPORT_IMAP_HOST"))
	if api.ExportIMAPHost == "" && os.Getenv("MCMS_EXPORT_IMAP_PORT") != "" {
		return fmt.Errorf("MCMS_EXPORT_IMAP_PORT requires MCMS_EXPORT_IMAP_HOST")
	}
	api.PublicSMTPHost = strings.TrimSpace(os.Getenv("MCMS_PUBLIC_SMTP_HOST"))
	api.PublicJMAPURL = strings.TrimSpace(os.Getenv("MCMS_PUBLIC_JMAP_URL"))
	for _, port := range []struct {
		key      string
		target   *int
		fallback int
	}{
		{"MCMS_PUBLIC_IMAP_PORT", &api.PublicIMAPPort, 993},
		{"MCMS_EXPORT_IMAP_PORT", &api.ExportIMAPPort, 993},
		{"MCMS_PUBLIC_SMTP_SSL_PORT", &api.PublicSMTPSSLPort, 465},
		{"MCMS_PUBLIC_SMTP_STARTTLS_PORT", &api.PublicSMTPStartTLSPort, 587},
	} {
		*port.target = port.fallback
		if raw := os.Getenv(port.key); raw != "" {
			n, err := strconv.Atoi(raw)
			if err != nil || n < 1 || n > 65535 {
				return fmt.Errorf("invalid %s port", port.key)
			}
			*port.target = n
		}
	}
	if api.ExportIMAPHost == "" {
		api.ExportIMAPHost, api.ExportIMAPPort = api.PublicIMAPHost, api.PublicIMAPPort
	}
	if host := api.ExportIMAPHost; host != "" && (!validProxyHost(host) || strings.HasSuffix(host, ".")) {
		if ip, err := netip.ParseAddr(host); err != nil || !ip.Is4() {
			return fmt.Errorf("invalid IMAP host for mailbox export")
		}
	}
	return nil
}

func healthcheck(address string) error {
	if address == "" {
		address = "127.0.0.1:8080"
	}
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return err
	}
	if host == "" || net.ParseIP(host).IsUnspecified() {
		host = "127.0.0.1"
	}
	client := http.Client{Timeout: 4 * time.Second, Transport: &http.Transport{}, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	defer client.CloseIdleConnections()
	resp, err := client.Get("http://" + net.JoinHostPort(host, port) + "/api/v1/status")
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("status probe returned HTTP %d", resp.StatusCode)
	}
	return nil
}
