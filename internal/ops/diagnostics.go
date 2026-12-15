package ops

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"net/smtp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
)

type DNSBLResult struct {
	Zone      string `json:"zone"`
	Label     string `json:"label"`
	IP        string `json:"ip"`
	Status    string `json:"status"` // "clean" | "listed" | "error"
	Detail    string `json:"detail"`
	LatencyMs int64  `json:"latencyMs"`
}

type TLSProbeResult struct {
	Service         string    `json:"service"`
	Target          string    `json:"target"`
	Status          string    `json:"status"` // "ok" | "warn" | "error"
	ChainTrusted    bool      `json:"chainTrusted"`
	HostnameMatches bool      `json:"hostnameMatches"`
	TLSVersion      string    `json:"tlsVersion"`
	Subject         string    `json:"subject"`
	Issuer          string    `json:"issuer"`
	SANs            []string  `json:"sans"`
	NotAfter        time.Time `json:"notAfter,omitempty"`
	DaysRemaining   int       `json:"daysRemaining"`
	LatencyMs       int64     `json:"latencyMs"`
	Detail          string    `json:"detail"`
}

type PortProbeResult struct {
	Name      string `json:"name"`
	Host      string `json:"host"`
	Port      int    `json:"port"`
	Scope     string `json:"scope"`  // "internal" | "external"
	Status    string `json:"status"` // "open" | "closed"
	LatencyMs int64  `json:"latencyMs"`
	Detail    string `json:"detail"`
}

type SystemTelemetry struct {
	UptimeSeconds   int64  `json:"uptimeSeconds"`
	GoVersion       string `json:"goVersion"`
	Goroutines      int    `json:"goroutines"`
	MemAllocBytes   uint64 `json:"memAllocBytes"`
	MemSysBytes     uint64 `json:"memSysBytes"`
	PostgresDBBytes int64  `json:"postgresDbBytes"`
	MailboxUsed     int64  `json:"mailboxUsedBytes"`
	MailboxQuota    int64  `json:"mailboxQuotaBytes"`
}

type DiagnosticsReport struct {
	CheckedAt     time.Time         `json:"checkedAt"`
	MXHost        string            `json:"mxHost"`
	IPv4Addresses []string          `json:"ipv4Addresses"`
	PTRRecords    []string          `json:"ptrRecords"`
	DNSBL         []DNSBLResult     `json:"dnsbl"`
	TLSChecks     []TLSProbeResult  `json:"tlsChecks"`
	PortChecks    []PortProbeResult `json:"portChecks"`
	Telemetry     SystemTelemetry   `json:"telemetry"`
}

var defaultRBLZones = []struct {
	Zone  string
	Label string
}{
	{"zen.spamhaus.org", "Spamhaus ZEN"},
	{"bl.spamcop.net", "SpamCop"},
	{"b.barracudacentral.org", "Barracuda BRBL"},
	{"dnsbl.sorbs.net", "SORBS DNSBL"},
	{"cbl.abuseat.org", "Abuseat CBL"},
	{"psbl.surriel.com", "Surriel PSBL"},
}

func reverseIPv4(ip string) (string, bool) {
	parsed := net.ParseIP(strings.TrimSpace(ip))
	if parsed == nil {
		return "", false
	}
	v4 := parsed.To4()
	if v4 == nil {
		return "", false
	}
	return fmt.Sprintf("%d.%d.%d.%d", v4[3], v4[2], v4[1], v4[0]), true
}

func RunDiagnostics(ctx context.Context, mxHost, mxAddresses, webHost, stalwartHost, pgHost string, pgSizeBytes, totalUsedBytes, totalQuotaBytes int64, startedAt time.Time) DiagnosticsReport {
	report := DiagnosticsReport{
		CheckedAt:     time.Now().UTC(),
		MXHost:        mxHost,
		IPv4Addresses: []string{},
		PTRRecords:    []string{},
		DNSBL:         []DNSBLResult{},
		TLSChecks:     []TLSProbeResult{},
		PortChecks:    []PortProbeResult{},
	}

	var mem runtime.MemStats
	runtime.ReadMemStats(&mem)
	report.Telemetry = SystemTelemetry{
		UptimeSeconds:   int64(time.Since(startedAt).Seconds()),
		GoVersion:       runtime.Version(),
		Goroutines:      runtime.NumGoroutine(),
		MemAllocBytes:   mem.Alloc,
		MemSysBytes:     mem.Sys,
		PostgresDBBytes: pgSizeBytes,
		MailboxUsed:     totalUsedBytes,
		MailboxQuota:    totalQuotaBytes,
	}

	resolver := &net.Resolver{}
	configuredIP := false
	seenIP := map[string]bool{}
	for _, token := range strings.FieldsFunc(mxAddresses, func(r rune) bool { return r == ',' || unicode.IsSpace(r) || r == ';' }) {
		if parsed := net.ParseIP(strings.TrimSpace(token)); parsed != nil {
			configuredIP = true
			if v4 := parsed.To4(); v4 != nil {
				s := v4.String()
				if !seenIP[s] {
					seenIP[s] = true
					report.IPv4Addresses = append(report.IPv4Addresses, s)
				}
			}
		}
	}
	if !configuredIP && mxHost != "" {
		lookupCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
		addrs, err := resolver.LookupIP(lookupCtx, "ip4", mxHost)
		cancel()
		if err == nil {
			for _, ip := range addrs {
				s := ip.String()
				if !seenIP[s] {
					seenIP[s] = true
					report.IPv4Addresses = append(report.IPv4Addresses, s)
				}
			}
		}
	}
	if len(report.IPv4Addresses) > 0 {
		ptrCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
		names, err := resolver.LookupAddr(ptrCtx, report.IPv4Addresses[0])
		cancel()
		if err == nil {
			for _, n := range names {
				report.PTRRecords = append(report.PTRRecords, strings.TrimSuffix(n, "."))
			}
		}
	}

	var wg sync.WaitGroup

	// 1. Parallel DNSBL scan for primary IPv4
	if len(report.IPv4Addresses) > 0 {
		primaryIP := report.IPv4Addresses[0]
		if rev, ok := reverseIPv4(primaryIP); ok {
			report.DNSBL = make([]DNSBLResult, len(defaultRBLZones))
			for idx, z := range defaultRBLZones {
				wg.Add(1)
				go func(i int, zone, label string) {
					defer wg.Done()
					start := time.Now()
					qCtx, cancel := context.WithTimeout(ctx, 3500*time.Millisecond)
					defer cancel()
					res := DNSBLResult{Zone: zone, Label: label, IP: primaryIP}
					answers, err := resolver.LookupHost(qCtx, rev+"."+zone)
					res.LatencyMs = time.Since(start).Milliseconds()
					if err != nil {
						var dnsErr *net.DNSError
						if ok := errorAsDNS(err, &dnsErr); ok && dnsErr.IsNotFound {
							res.Status = "clean"
							res.Detail = "未命中黑名单"
						} else {
							res.Status = "error"
							res.Detail = "查询超时或不可达"
						}
					} else if len(answers) > 0 {
						// Spamhaus returns 127.255.255.254/255 when queried via public resolvers
						if strings.HasPrefix(answers[0], "127.255.255.") {
							res.Status = "error"
							res.Detail = "公共 DNS 查询受限 (" + answers[0] + ")"
						} else {
							res.Status = "listed"
							res.Detail = "命中黑名单记录: " + strings.Join(answers, ", ")
						}
					} else {
						res.Status = "clean"
						res.Detail = "未命中黑名单"
					}
					report.DNSBL[i] = res
				}(idx, z.Zone, z.Label)
			}
		}
	}

	// 2. Parallel TLS certificate probes
	type tlsTarget struct {
		service  string
		host     string
		port     int
		sni      string
		starttls bool
	}
	tlsTargets := []tlsTarget{}
	if webHost == "" {
		webHost = mxHost
	}
	if webHost != "" {
		tlsTargets = append(tlsTargets, tlsTarget{service: "HTTPS / Webmail (443)", host: webHost, port: 443, sni: webHost})
	}
	if mxHost != "" {
		tlsTargets = append(tlsTargets,
			tlsTarget{service: "SMTPS 加密发信 (465)", host: mxHost, port: 465, sni: mxHost},
			tlsTarget{service: "IMAPS 加密收信 (993)", host: mxHost, port: 993, sni: mxHost},
			tlsTarget{service: "SMTP STARTTLS (587)", host: mxHost, port: 587, sni: mxHost, starttls: true},
		)
	}
	report.TLSChecks = make([]TLSProbeResult, len(tlsTargets))
	for idx, target := range tlsTargets {
		wg.Add(1)
		go func(i int, t tlsTarget) {
			defer wg.Done()
			report.TLSChecks[i] = probeTLS(ctx, t.service, t.host, t.port, t.sni, t.starttls, nil)
		}(idx, target)
	}

	// 3. Service Port Matrix
	type portTarget struct {
		name  string
		host  string
		port  int
		scope string
	}
	portTargets := []portTarget{}
	if webHost != "" {
		portTargets = append(portTargets, portTarget{"Webmail HTTPS (443)", webHost, 443, "external"})
	}
	if stalwartHost != "" {
		portTargets = append(portTargets,
			portTarget{"Stalwart SMTP 入站", stalwartHost, 25, "internal"},
			portTarget{"Stalwart SMTPS", stalwartHost, 465, "internal"},
			portTarget{"Stalwart Submission", stalwartHost, 587, "internal"},
			portTarget{"Stalwart IMAPS", stalwartHost, 993, "internal"},
			portTarget{"Stalwart JMAP API", stalwartHost, 8080, "internal"},
		)
	}
	if pgHost != "" {
		portTargets = append(portTargets,
			portTarget{"PostgreSQL 17 索引库", pgHost, 5432, "internal"},
		)
	}
	if mxHost != "" {
		portTargets = append(portTargets,
			portTarget{"MX SMTP (25)", mxHost, 25, "external"},
			portTarget{"MX IMAPS (993)", mxHost, 993, "external"},
		)
	}
	report.PortChecks = make([]PortProbeResult, len(portTargets))
	for idx, target := range portTargets {
		wg.Add(1)
		go func(i int, t portTarget) {
			defer wg.Done()
			start := time.Now()
			d := net.Dialer{Timeout: 3 * time.Second}
			conn, err := d.DialContext(ctx, "tcp", net.JoinHostPort(t.host, strconv.Itoa(t.port)))
			ms := time.Since(start).Milliseconds()
			res := PortProbeResult{Name: t.name, Host: t.host, Port: t.port, Scope: t.scope, LatencyMs: ms}
			if err != nil {
				res.Status = "closed"
				res.Detail = "不可达或超时"
			} else {
				_ = conn.Close()
				res.Status = "open"
				res.Detail = fmt.Sprintf("TCP 握手成功 (%dms)", ms)
			}
			report.PortChecks[i] = res
		}(idx, target)
	}

	wg.Wait()
	return report
}

func errorAsDNS(err error, target **net.DNSError) bool {
	if err == nil {
		return false
	}
	if d, ok := err.(*net.DNSError); ok {
		*target = d
		return true
	}
	return false
}

func probeTLS(ctx context.Context, service, host string, port int, sni string, useStartTLS bool, roots *x509.CertPool) TLSProbeResult {
	start := time.Now()
	addr := net.JoinHostPort(host, strconv.Itoa(port))
	res := TLSProbeResult{
		Service: service,
		Target:  addr,
		SANs:    []string{},
	}
	dialer := &net.Dialer{Timeout: 3500 * time.Millisecond}
	cfg := &tls.Config{ServerName: sni, RootCAs: roots}
	// A failed handshake still exposes the peer's certificates for diagnosis.
	failed := func(err error, detail string) TLSProbeResult {
		res.LatencyMs = time.Since(start).Milliseconds()
		res.Status, res.Detail = "error", detail
		var invalid *tls.CertificateVerificationError
		if errors.As(err, &invalid) && len(invalid.UnverifiedCertificates) > 0 {
			certs := invalid.UnverifiedCertificates
			res.describeCertificate(certs[0], sni)
			intermediates := x509.NewCertPool()
			for _, cert := range certs[1:] {
				intermediates.AddCert(cert)
			}
			// Check trust independently: a name mismatch can mask a bad chain.
			_, chainErr := certs[0].Verify(x509.VerifyOptions{Roots: roots, Intermediates: intermediates})
			res.ChainTrusted = chainErr == nil
			switch {
			case !time.Now().Before(res.NotAfter):
				res.Detail = "证书已过期"
			case !res.HostnameMatches:
				res.Detail = "证书与目标主机名不匹配"
			default:
				res.Detail = "证书链不受信任或无效"
			}
		}
		return res
	}

	var state tls.ConnectionState
	if useStartTLS {
		raw, err := dialer.DialContext(ctx, "tcp", addr)
		if err != nil {
			res.Status = "error"
			res.LatencyMs = time.Since(start).Milliseconds()
			res.Detail = "连接超时或端口未开放"
			return res
		}
		defer raw.Close()
		_ = raw.SetDeadline(time.Now().Add(4 * time.Second))
		c, err := smtp.NewClient(raw, host)
		if err != nil {
			res.Status = "error"
			res.LatencyMs = time.Since(start).Milliseconds()
			res.Detail = "SMTP 握手失败"
			return res
		}
		defer c.Close()
		if err := c.StartTLS(cfg); err != nil {
			return failed(err, "STARTTLS 升级失败")
		}
		var ok bool
		state, ok = c.TLSConnectionState()
		if !ok {
			res.Status = "error"
			res.LatencyMs = time.Since(start).Milliseconds()
			res.Detail = "未获取到 TLS 状态"
			return res
		}
	} else {
		d := tls.Dialer{NetDialer: dialer, Config: cfg}
		conn, err := d.DialContext(ctx, "tcp", addr)
		if err != nil {
			return failed(err, "TLS 连接失败或端口未开放")
		}
		defer conn.Close()
		state = conn.(*tls.Conn).ConnectionState()
	}

	res.LatencyMs = time.Since(start).Milliseconds()
	res.TLSVersion = tlsVersionName(state.Version)
	if len(state.PeerCertificates) == 0 {
		res.Status = "error"
		res.Detail = "对端未返回证书"
		return res
	}
	res.describeCertificate(state.PeerCertificates[0], sni)
	res.ChainTrusted = len(state.VerifiedChains) > 0
	remaining := time.Until(res.NotAfter)
	switch {
	case !res.ChainTrusted || !res.HostnameMatches || remaining <= 0:
		res.Status, res.Detail = "error", "证书验证失败"
	case remaining <= 14*24*time.Hour:
		res.Status = "warn"
		res.Detail = fmt.Sprintf("证书即将到期（剩余 %d 天）", res.DaysRemaining)
	default:
		res.Status = "ok"
		res.Detail = fmt.Sprintf("%s 有效，剩余 %d 天", res.TLSVersion, res.DaysRemaining)
	}
	return res
}

func (res *TLSProbeResult) describeCertificate(leaf *x509.Certificate, host string) {
	res.HostnameMatches = leaf.VerifyHostname(host) == nil
	res.Subject = leaf.Subject.CommonName
	res.Issuer = leaf.Issuer.CommonName
	if res.Issuer == "" && len(leaf.Issuer.Organization) > 0 {
		res.Issuer = leaf.Issuer.Organization[0]
	}
	res.SANs = append([]string{}, leaf.DNSNames...)
	for _, ip := range leaf.IPAddresses {
		res.SANs = append(res.SANs, ip.String())
	}
	res.NotAfter = leaf.NotAfter.UTC()
	res.DaysRemaining = int(time.Until(leaf.NotAfter) / (24 * time.Hour))
}
