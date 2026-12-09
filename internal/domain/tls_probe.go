package domain

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"math"
	"net"
	"net/smtp"
	"slices"
	"strings"
	"time"
)

type MXTLSReport struct {
	MXHost             string     `json:"mxHost"`
	WebHost            string     `json:"webHost,omitempty"`
	EffectiveAddresses string     `json:"effectiveAddresses"`
	Status             string     `json:"status"`
	ValidForMX         bool       `json:"validForMx"`
	HostnameMatches    bool       `json:"hostnameMatches"`
	ChainTrusted       bool       `json:"chainTrusted"`
	StartTLSSupported  bool       `json:"starttlsSupported"`
	Subject            string     `json:"subject,omitempty"`
	Issuer             string     `json:"issuer,omitempty"`
	DNSNames           []string   `json:"dnsNames"`
	NotBefore          *time.Time `json:"notBefore,omitempty"`
	NotAfter           *time.Time `json:"notAfter,omitempty"`
	DaysRemaining      *int       `json:"daysRemaining,omitempty"`
	ProbeSource        string     `json:"probeSource"`
	Error              string     `json:"error,omitempty"`
	CheckedAt          time.Time  `json:"checkedAt"`
}

// ProbeMXTLS dials only the deployment's SMTP address. The candidate MX name is
// used for TLS SNI and certificate verification, never for routing.
func ProbeMXTLS(ctx context.Context, probeAddr, targetMXHost string, roots *x509.CertPool, now time.Time) MXTLSReport {
	host, err := Normalize(targetMXHost)
	r := MXTLSReport{MXHost: host, Status: "error", DNSNames: []string{}, ProbeSource: "none", CheckedAt: now}
	if err != nil {
		r.Error = "MX 主机名格式无效"
		return r
	}
	if probeAddr == "" {
		r.Error = "未配置 Stalwart SMTP 探测地址"
		return r
	}
	r.ProbeSource = "smtp_starttls"
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	conn, err := (&net.Dialer{}).DialContext(ctx, "tcp", probeAddr)
	if err != nil {
		r.Error = "无法连接 Stalwart SMTP 服务"
		return r
	}
	defer conn.Close()
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()
	deadline, _ := ctx.Deadline()
	if err = conn.SetDeadline(deadline); err != nil {
		r.Error = "无法设置 SMTP 探测超时"
		return r
	}
	c, err := smtp.NewClient(conn, host)
	if err != nil || c.Hello("mcms.local") != nil {
		r.Error = "SMTP 服务握手失败"
		return r
	}
	if ok, _ := c.Extension("STARTTLS"); !ok {
		r.Status = "no_starttls"
		r.Error = "邮局 25 端口未启用 STARTTLS"
		_ = c.Quit()
		return r
	}
	r.StartTLSSupported = true
	// Inspect even invalid certificates. Verify the peer locally below before marking it valid.
	if err = c.StartTLS(&tls.Config{ServerName: host, MinVersion: tls.VersionTLS12, InsecureSkipVerify: true}); err != nil {
		r.Error = "STARTTLS 握手失败"
		return r
	}
	defer c.Quit()
	state, ok := c.TLSConnectionState()
	if !ok || len(state.PeerCertificates) == 0 {
		r.Error = "未收到 SMTP 服务证书"
		return r
	}
	leaf := state.PeerCertificates[0]
	r.Subject = leaf.Subject.CommonName
	if r.Subject == "" {
		r.Subject = leaf.Subject.String()
	}
	r.Issuer = leaf.Issuer.CommonName
	if r.Issuer == "" && len(leaf.Issuer.Organization) > 0 {
		r.Issuer = leaf.Issuer.Organization[0]
	}
	if r.Issuer == "" {
		r.Issuer = leaf.Issuer.String()
	}
	for _, san := range leaf.DNSNames {
		r.DNSNames = append(r.DNSNames, strings.ToLower(san))
	}
	slices.Sort(r.DNSNames)
	r.DNSNames = slices.Compact(r.DNSNames)
	r.NotBefore = &leaf.NotBefore
	r.NotAfter = &leaf.NotAfter
	days := int(math.Floor(leaf.NotAfter.Sub(now).Hours() / 24))
	r.DaysRemaining = &days
	r.HostnameMatches = leaf.VerifyHostname(host) == nil
	opts := x509.VerifyOptions{Roots: roots, Intermediates: x509.NewCertPool(), CurrentTime: now, KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	for _, cert := range state.PeerCertificates[1:] {
		opts.Intermediates.AddCert(cert)
	}
	_, err = leaf.Verify(opts)
	r.ChainTrusted = err == nil
	opts.DNSName = host
	_, err = leaf.Verify(opts)
	r.ValidForMX = err == nil
	switch {
	case now.After(leaf.NotAfter):
		r.Status = "expired"
		r.Error = "证书已过期"
	case now.Before(leaf.NotBefore):
		r.Status = "expired"
		r.Error = "证书尚未生效"
	case !r.ChainTrusted:
		r.Status = "untrusted"
		r.Error = "证书链不受公信根证书信任（可能为自签名或缺少中间证书链）"
	case !r.HostnameMatches:
		r.Status = "mismatch"
		r.Error = fmt.Sprintf("当前 25 端口证书未包含 MX 主机名 %s", host)
	case days <= 14:
		r.Status = "expiring"
	default:
		r.Status = "ok"
	}
	return r
}
