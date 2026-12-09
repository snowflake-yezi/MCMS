package domain

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

type IPProbe struct {
	Addresses    []netip.Addr
	V4Err, V6Err error // nil with no address means this family is absent locally.
}
type IPDetector func(context.Context) IPProbe

var ErrDetection = errors.New("未探测到服务器公网 IP，请检查网络或手动指定地址")
var ErrIPMode = errors.New("请选择自动探测或手动指定 IP")
var ErrAddress = errors.New("手动模式下请至少填写一个有效的单播 IPv4 或 IPv6 地址")

// IsGlobalUnicast also accepts documentation, shared and special-purpose ranges.
var reservedNetworks = func() []netip.Prefix {
	var prefixes []netip.Prefix
	for _, cidr := range strings.Fields(`0.0.0.0/8 100.64.0.0/10 192.0.0.0/24 192.0.2.0/24 192.88.99.0/24 198.18.0.0/15 198.51.100.0/24 203.0.113.0/24 240.0.0.0/4 2001::/23 2001:db8::/32 2002::/16 3fff::/20`) {
		prefixes = append(prefixes, netip.MustParsePrefix(cidr))
	}
	return prefixes
}()

func publicIP(ip netip.Addr) bool {
	// Unmap drops the zone on IPv4-mapped IPv6, so reject zones first.
	if ip.Zone() != "" {
		return false
	}
	ip = ip.Unmap()
	if !ip.IsGlobalUnicast() || ip.IsPrivate() {
		return false
	}
	// Currently allocated IPv6 global unicast space is within 2000::/3.
	if ip.Is6() && ip.As16()[0]>>5 != 1 {
		return false
	}
	for _, reserved := range reservedNetworks {
		if reserved.Contains(ip) {
			return false
		}
	}
	return true
}

var echoClient = &http.Client{
	Timeout: 4 * time.Second,
	// Probe the server's own route even if an HTTP proxy is configured.
	Transport:     &http.Transport{DisableKeepAlives: true},
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

func echoIP(ctx context.Context, url string) netip.Addr {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return netip.Addr{}
	}
	resp, err := echoClient.Do(req)
	if err != nil {
		return netip.Addr{}
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return netip.Addr{}
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 128))
	if err != nil || len(body) == 128 {
		return netip.Addr{}
	}
	ip, _ := netip.ParseAddr(strings.TrimSpace(string(body)))
	if !publicIP(ip) {
		return netip.Addr{}
	}
	return ip.Unmap()
}

func DetectPublicIPs(ctx context.Context) IPProbe {
	return detectIPs(ctx, []string{"https://api4.ipify.org", "https://ipv4.icanhazip.com", "https://ifconfig.me/ip"}, "https://ipv6.icanhazip.com", net.InterfaceAddrs)
}
func detectIPs(ctx context.Context, v4 []string, v6 string, local func() ([]net.Addr, error)) IPProbe {
	result := IPProbe{V4Err: ErrDetection}
	addrs, err := local()
	result.V6Err = err
	var candidates []netip.Addr
	hasIPv6 := false
	for _, addr := range addrs {
		prefix, err := netip.ParsePrefix(addr.String())
		if err != nil {
			continue
		}
		ip := prefix.Addr().Unmap()
		hasIPv6 = hasIPv6 || ip.Is6() && ip.IsGlobalUnicast()
		if publicIP(ip) {
			candidates = append(candidates, ip)
		}
	}
	for _, url := range v4 {
		probe, cancel := context.WithTimeout(ctx, 2*time.Second)
		ip := echoIP(probe, url)
		cancel()
		if ip.Is4() {
			result.Addresses = append(result.Addresses, ip)
			result.V4Err = nil
			break
		}
	}
	if hasIPv6 {
		probe, cancel := context.WithTimeout(ctx, time.Second)
		ip := echoIP(probe, v6)
		cancel()
		if ip.Is6() {
			result.Addresses = append(result.Addresses, ip)
		} else {
			result.V6Err = ErrDetection
		}
	}
	// Interface addresses are a last resort when no echo service succeeded.
	if len(result.Addresses) == 0 {
		result.Addresses = candidates
		for _, ip := range candidates {
			if ip.Is4() {
				result.V4Err = nil
			} else {
				result.V6Err = nil
			}
		}
	}
	slices.SortFunc(result.Addresses, netip.Addr.Compare)
	result.Addresses = slices.Compact(result.Addresses)
	return result
}

// Merge only failed families, using the latest cached addresses under the settings row lock.
func (p IPProbe) merged(cached string) (string, error) {
	var ips []netip.Addr
	for _, ip := range p.Addresses {
		if publicIP(ip) {
			ips = append(ips, ip.Unmap())
		}
	}
	if len(ips) == 0 {
		return "", ErrDetection
	}
	for _, token := range strings.Split(cached, ",") {
		ip, err := netip.ParseAddr(token)
		if err == nil && publicIP(ip) && (ip.Unmap().Is4() && p.V4Err != nil || ip.Unmap().Is6() && p.V6Err != nil) {
			ips = append(ips, ip.Unmap())
		}
	}
	return formatIPs(ips), nil
}

type IngressSettings struct {
	MXHost             string     `json:"mxHost"`
	EnvMXHost          string     `json:"envMxHost"`
	EffectiveMXHost    string     `json:"effectiveMxHost"`
	IPMode             string     `json:"ipMode"`
	ManualAddresses    string     `json:"manualAddresses"`
	EnvAddresses       string     `json:"envAddresses"`
	DetectedAddresses  string     `json:"detectedAddresses"`
	DetectedAt         *time.Time `json:"detectedAt"`
	EffectiveAddresses string     `json:"effectiveAddresses"`
	IPSource           string     `json:"ipSource"`
	UpdatedAt          time.Time  `json:"updatedAt"`
}
type UpdateIngressInput struct {
	ExpectedUpdatedAt *time.Time `json:"expectedUpdatedAt,omitempty"`
	MXHost            string     `json:"mxHost"`
	IPMode            string     `json:"ipMode"`
	ManualAddresses   string     `json:"manualAddresses"`
}

type rowQuerier interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}

func (d *Directory) loadIngress(ctx context.Context, q rowQuerier, lock string) (IngressSettings, error) {
	s := IngressSettings{EnvMXHost: d.mx, EnvAddresses: d.addresses}
	err := q.QueryRow(ctx, `SELECT mx_host,ip_mode,manual_addresses,detected_addresses,detected_at,updated_at FROM mcms_ingress_settings WHERE id=1 `+lock).Scan(&s.MXHost, &s.IPMode, &s.ManualAddresses, &s.DetectedAddresses, &s.DetectedAt, &s.UpdatedAt)
	s.EffectiveMXHost = s.MXHost
	if s.EffectiveMXHost == "" {
		s.EffectiveMXHost = s.EnvMXHost
	}
	switch {
	case s.IPMode == "manual":
		s.EffectiveAddresses, s.IPSource = s.ManualAddresses, "manual"
	case s.DetectedAddresses != "":
		s.EffectiveAddresses, s.IPSource = s.DetectedAddresses, "detected"
	default:
		s.EffectiveAddresses, s.IPSource = s.EnvAddresses, "env"
	}
	if s.EffectiveAddresses == "" {
		s.IPSource = "none"
	}
	return s, err
}
func (d *Directory) cacheIngress(s IngressSettings) {
	d.cacheMu.Lock()
	defer d.cacheMu.Unlock()
	if !s.UpdatedAt.Before(d.effective.UpdatedAt) {
		d.effective = s
	}
}
func (d *Directory) readIngress(ctx context.Context, q rowQuerier, lock string) (IngressSettings, error) {
	s, err := d.loadIngress(ctx, q, lock)
	if err == nil {
		d.cacheIngress(s)
	}
	return s, err
}
func (d *Directory) IngressSettings(ctx context.Context) (IngressSettings, error) {
	return d.readIngress(ctx, d.pool, "")
}
func formatIPs(ips []netip.Addr) string {
	slices.SortFunc(ips, netip.Addr.Compare)
	var parts []string
	for _, ip := range slices.Compact(ips) {
		parts = append(parts, ip.String())
	}
	return strings.Join(parts, ",")
}
func (d *Directory) UpdateIngressSettings(ctx context.Context, input UpdateIngressInput) (IngressSettings, error) {
	if input.MXHost != "" {
		var err error
		input.MXHost, err = Normalize(input.MXHost)
		if err != nil {
			return IngressSettings{}, err
		}
	}
	if input.IPMode != "auto" && input.IPMode != "manual" {
		return IngressSettings{}, ErrIPMode
	}
	var ips []netip.Addr
	for _, token := range strings.Fields(strings.ReplaceAll(input.ManualAddresses, ",", " ")) {
		ip, err := netip.ParseAddr(token)
		if err != nil || ip.Zone() != "" || !ip.Unmap().IsGlobalUnicast() {
			return IngressSettings{}, ErrAddress
		}
		ips = append(ips, ip.Unmap())
	}
	if input.IPMode == "manual" && len(ips) == 0 {
		return IngressSettings{}, ErrAddress
	}
	return d.changeIngress(ctx, func(tx pgx.Tx, old IngressSettings) error {
		if input.ExpectedUpdatedAt != nil && !old.UpdatedAt.Equal(*input.ExpectedUpdatedAt) {
			return ErrChanged
		}
		_, err := tx.Exec(ctx, `UPDATE mcms_ingress_settings SET mx_host=$1,ip_mode=$2,manual_addresses=$3,updated_at=GREATEST(clock_timestamp(),updated_at+interval '1 microsecond') WHERE id=1`, input.MXHost, input.IPMode, formatIPs(ips))
		return err
	})
}
func (d *Directory) RefreshDetectedIPs(ctx context.Context) (IngressSettings, error) {
	probe := d.IPDetector(ctx)
	if len(probe.Addresses) == 0 {
		return IngressSettings{}, ErrDetection
	}
	return d.changeIngress(ctx, func(tx pgx.Tx, old IngressSettings) error {
		addresses, err := probe.merged(old.DetectedAddresses)
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `UPDATE mcms_ingress_settings SET detected_addresses=$1,detected_at=clock_timestamp(),updated_at=GREATEST(clock_timestamp(),updated_at+interval '1 microsecond') WHERE id=1`, addresses)
		return err
	})
}
func (d *Directory) changeIngress(ctx context.Context, update func(pgx.Tx, IngressSettings) error) (IngressSettings, error) {
	d.write.Lock()
	defer d.write.Unlock()
	var current IngressSettings
	err := pgx.BeginFunc(ctx, d.pool, func(tx pgx.Tx) error {
		old, err := d.readIngress(ctx, tx, "FOR UPDATE")
		if err != nil {
			return err
		}
		current = old
		if update != nil {
			if err = update(tx, old); err != nil {
				return err
			}
			current, err = d.loadIngress(ctx, tx, "") // publish only after commit
			if err != nil {
				return err
			}
			if old.EffectiveMXHost == current.EffectiveMXHost && old.EffectiveAddresses == current.EffectiveAddresses {
				return nil
			}
		} else if old.MXHost != "" {
			return nil
		}
		type snapshot struct {
			ID, Name string
			Records  []Record
		}
		rows, err := tx.Query(ctx, `SELECT id,name,records FROM mcms_managed_domain FOR UPDATE`)
		if err != nil {
			return err
		}
		domains, err := pgx.CollectRows(rows, pgx.RowToStructByPos[snapshot])
		if err != nil {
			return err
		}
		for _, item := range domains {
			records := current.recommend(item.Name, item.Records)
			if update == nil && slices.Equal(records, item.Records) {
				continue
			}
			if _, err = tx.Exec(ctx, `UPDATE mcms_managed_domain SET records=$2,checks='[]',health='unchecked',checked_at=NULL WHERE id=$1`, item.ID, records); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return IngressSettings{}, err
	}
	d.cacheIngress(current)
	return current, nil
}
func (s IngressSettings) recommend(name string, stored []Record) []Record {
	var keys []Record
	for _, r := range stored {
		if strings.EqualFold(r.Type, "TXT") && strings.Contains(fqdn(r.Name), "._domainkey") {
			keys = append(keys, r)
		}
	}
	return Recommend(name, s.EffectiveMXHost, s.EffectiveAddresses, keys)
}
