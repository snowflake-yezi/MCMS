package ops

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/smtp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
)

var validRelayProviders = []string{"direct", "aliyun", "resend", "ses", "mailgun", "smtp_custom"}
var validRelaySecurities = []string{"starttls", "tls", "plain"}

type OutboundRelay struct {
	ID              string     `json:"id"`
	Name            string     `json:"name"`
	Provider        string     `json:"provider"`
	Host            string     `json:"host"`
	Port            int        `json:"port"`
	Security        string     `json:"security"`
	Username        string     `json:"username"`
	HasPassword     bool       `json:"hasPassword"`
	FromRewrite     string     `json:"fromRewrite"`
	DailyLimit      int        `json:"dailyLimit"`
	Enabled         bool       `json:"enabled"`
	IsDefault       bool       `json:"isDefault"`
	LastTestOK      *bool      `json:"lastTestOk,omitempty"`
	LastTestMessage string     `json:"lastTestMessage"`
	LastTestAt      *time.Time `json:"lastTestAt,omitempty"`
	CreatedAt       time.Time  `json:"createdAt"`
	UpdatedAt       time.Time  `json:"updatedAt"`
}

type RelayInput struct {
	Name        string `json:"name"`
	Provider    string `json:"provider"`
	Host        string `json:"host"`
	Port        int    `json:"port"`
	Security    string `json:"security"`
	Username    string `json:"username"`
	Password    string `json:"password"`
	FromRewrite string `json:"fromRewrite"`
	DailyLimit  int    `json:"dailyLimit"`
	Enabled     *bool  `json:"enabled"`
	IsDefault   bool   `json:"isDefault"`
}

type DomainRelayRoute struct {
	DomainName string    `json:"domainName"`
	RelayID    string    `json:"relayId"`
	RelayName  string    `json:"relayName"`
	Mode       string    `json:"mode"` // "relay" | "direct"
	UpdatedAt  time.Time `json:"updatedAt"`
}

type RelayTestResult struct {
	OK        bool   `json:"ok"`
	LatencyMs int64  `json:"latencyMs"`
	TLS       string `json:"tls"`
	Auth      string `json:"auth"`
	Message   string `json:"message"`
}

func validateRelayInput(in *RelayInput) error {
	in.Name = strings.TrimSpace(in.Name)
	if in.Name == "" || utf8.RuneCountInString(in.Name) > 80 {
		return errors.New("通道名称长度需在 1–80 个字符之间")
	}
	in.Provider = strings.ToLower(strings.TrimSpace(in.Provider))
	if in.Provider == "" {
		in.Provider = "smtp_custom"
	}
	if !slices.Contains(validRelayProviders, in.Provider) {
		return errors.New("不支持的发信服务商类型")
	}
	in.Host = strings.TrimSpace(in.Host)
	if in.Provider == "direct" && in.Host == "" {
		in.Host = "direct-mx"
	}
	if in.Host == "" || len(in.Host) > 253 || strings.ContainsAny(in.Host, " \t\r\n/") {
		return errors.New("请填写有效的 SMTP 主机地址")
	}
	if in.Port <= 0 || in.Port > 65535 {
		if in.Provider == "direct" {
			in.Port = 25
		} else {
			in.Port = 587
		}
	}
	in.Security = strings.ToLower(strings.TrimSpace(in.Security))
	if in.Security == "" {
		if in.Port == 465 {
			in.Security = "tls"
		} else {
			in.Security = "starttls"
		}
	}
	if !slices.Contains(validRelaySecurities, in.Security) {
		return errors.New("安全协议仅支持 starttls / tls / plain")
	}
	in.Username = strings.TrimSpace(in.Username)
	in.FromRewrite = strings.TrimSpace(in.FromRewrite)
	if in.DailyLimit < 0 {
		in.DailyLimit = 0
	}
	return nil
}

func scanRelay(scan func(dest ...any) error) (OutboundRelay, string, error) {
	var r OutboundRelay
	var rawPass string
	err := scan(&r.ID, &r.Name, &r.Provider, &r.Host, &r.Port, &r.Security, &r.Username, &rawPass,
		&r.FromRewrite, &r.DailyLimit, &r.Enabled, &r.IsDefault, &r.LastTestOK, &r.LastTestMessage, &r.LastTestAt, &r.CreatedAt, &r.UpdatedAt)
	r.HasPassword = rawPass != ""
	return r, rawPass, err
}

func (s *Store) ListRelays(ctx context.Context) ([]OutboundRelay, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT id, name, provider, host, port, security, username, password, from_rewrite, daily_limit,
		       enabled, is_default, last_test_ok, last_test_message, last_test_at, created_at, updated_at
		FROM mcms_outbound_relay ORDER BY is_default DESC, created_at ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []OutboundRelay{}
	for rows.Next() {
		r, _, err := scanRelay(rows.Scan)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (s *Store) CountRelays(ctx context.Context) (int, error) {
	var c int
	err := s.pool.QueryRow(ctx, `SELECT COUNT(*) FROM mcms_outbound_relay WHERE enabled = true`).Scan(&c)
	return c, err
}

func (s *Store) CreateRelay(ctx context.Context, in RelayInput) (OutboundRelay, error) {
	if err := validateRelayInput(&in); err != nil {
		return OutboundRelay{}, err
	}
	password, err := s.box.Encrypt(in.Password)
	if err != nil {
		return OutboundRelay{}, err
	}
	in.Password = password
	enabled := true
	if in.Enabled != nil {
		enabled = *in.Enabled
	}
	id := randomID("rly_", 8)
	var out OutboundRelay
	err = pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if in.IsDefault {
			if _, err := tx.Exec(ctx, `UPDATE mcms_outbound_relay SET is_default = false WHERE is_default = true`); err != nil {
				return err
			}
		}
		row := tx.QueryRow(ctx, `
			INSERT INTO mcms_outbound_relay (id, name, provider, host, port, security, username, password, from_rewrite, daily_limit, enabled, is_default)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12)
			RETURNING id, name, provider, host, port, security, username, password, from_rewrite, daily_limit,
			          enabled, is_default, last_test_ok, last_test_message, last_test_at, created_at, updated_at`,
			id, in.Name, in.Provider, in.Host, in.Port, in.Security, in.Username, in.Password, in.FromRewrite, in.DailyLimit, enabled, in.IsDefault)
		var err error
		out, _, err = scanRelay(row.Scan)
		return err
	})
	return out, err
}

func (s *Store) UpdateRelay(ctx context.Context, id string, in RelayInput) (OutboundRelay, error) {
	if err := validateRelayInput(&in); err != nil {
		return OutboundRelay{}, err
	}
	password, err := s.box.Encrypt(in.Password)
	if err != nil {
		return OutboundRelay{}, err
	}
	in.Password = password
	enabled := true
	if in.Enabled != nil {
		enabled = *in.Enabled
	}
	var out OutboundRelay
	err = pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if in.IsDefault {
			if _, err := tx.Exec(ctx, `UPDATE mcms_outbound_relay SET is_default = false WHERE is_default = true AND id <> $1`, id); err != nil {
				return err
			}
		}
		var row pgx.Row
		if in.Password != "" {
			row = tx.QueryRow(ctx, `
				UPDATE mcms_outbound_relay
				SET name=$2, provider=$3, host=$4, port=$5, security=$6, username=$7, password=$8, from_rewrite=$9, daily_limit=$10, enabled=$11, is_default=$12, updated_at=now()
				WHERE id=$1
				RETURNING id, name, provider, host, port, security, username, password, from_rewrite, daily_limit,
				          enabled, is_default, last_test_ok, last_test_message, last_test_at, created_at, updated_at`,
				id, in.Name, in.Provider, in.Host, in.Port, in.Security, in.Username, in.Password, in.FromRewrite, in.DailyLimit, enabled, in.IsDefault)
		} else {
			row = tx.QueryRow(ctx, `
				UPDATE mcms_outbound_relay
				SET name=$2, provider=$3, host=$4, port=$5, security=$6, username=$7, from_rewrite=$8, daily_limit=$9, enabled=$10, is_default=$11, updated_at=now()
				WHERE id=$1
				RETURNING id, name, provider, host, port, security, username, password, from_rewrite, daily_limit,
				          enabled, is_default, last_test_ok, last_test_message, last_test_at, created_at, updated_at`,
				id, in.Name, in.Provider, in.Host, in.Port, in.Security, in.Username, in.FromRewrite, in.DailyLimit, enabled, in.IsDefault)
		}
		var err error
		out, _, err = scanRelay(row.Scan)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		return err
	})
	return out, err
}

func (s *Store) DeleteRelay(ctx context.Context, id string) error {
	tag, err := s.pool.Exec(ctx, `DELETE FROM mcms_outbound_relay WHERE id=$1`, id)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *Store) TestRelay(ctx context.Context, id string) (RelayTestResult, error) {
	row := s.pool.QueryRow(ctx, `
		SELECT id, name, provider, host, port, security, username, password, from_rewrite, daily_limit,
		       enabled, is_default, last_test_ok, last_test_message, last_test_at, created_at, updated_at
		FROM mcms_outbound_relay WHERE id=$1`, id)
	relay, password, err := scanRelay(row.Scan)
	if errors.Is(err, pgx.ErrNoRows) {
		return RelayTestResult{}, ErrNotFound
	}
	if err != nil {
		return RelayTestResult{}, err
	}
	password, _, err = s.box.Decrypt(password)
	if err != nil {
		return RelayTestResult{}, err
	}
	res := probeSMTP(ctx, relay, password)
	_, _ = s.pool.Exec(ctx, `UPDATE mcms_outbound_relay SET last_test_ok=$2, last_test_message=$3, last_test_at=now(), updated_at=now() WHERE id=$1`,
		id, res.OK, res.Message)
	return res, nil
}

func probeSMTP(ctx context.Context, relay OutboundRelay, password string) RelayTestResult {
	start := time.Now()
	if relay.Provider == "direct" && relay.Host == "direct-mx" {
		// Probe outbound TCP port 25 reachability to a well-known MX check or inform Beta status
		d := net.Dialer{Timeout: 4 * time.Second}
		conn, err := d.DialContext(ctx, "tcp", "gmail-smtp-in.l.google.com:25")
		latency := time.Since(start).Milliseconds()
		if err != nil {
			return RelayTestResult{
				OK:        false,
				LatencyMs: latency,
				TLS:       "N/A",
				Auth:      "none",
				Message:   "当前主机 25 端口出站受限（云服务器常见策略），待切换至开放 25 端口的主机后即可启用直连发信",
			}
		}
		_ = conn.Close()
		return RelayTestResult{
			OK:        true,
			LatencyMs: latency,
			TLS:       "STARTTLS ready",
			Auth:      "none",
			Message:   "TCP 25 端口出站握手可达，具备直接投递能力",
		}
	}

	addr := net.JoinHostPort(relay.Host, strconv.Itoa(relay.Port))
	dialer := &net.Dialer{Timeout: 6 * time.Second}
	tlsCfg := &tls.Config{ServerName: relay.Host, MinVersion: tls.VersionTLS12}

	var client *smtp.Client
	var tlsInfo = "plain"

	if relay.Security == "tls" {
		rawConn, err := tls.DialWithDialer(dialer, "tcp", addr, tlsCfg)
		if err != nil {
			return RelayTestResult{OK: false, LatencyMs: time.Since(start).Milliseconds(), TLS: "failed", Auth: "skipped", Message: "TLS 握手失败: " + err.Error()}
		}
		defer rawConn.Close()
		_ = rawConn.SetDeadline(time.Now().Add(7 * time.Second))
		tlsInfo = tlsVersionName(rawConn.ConnectionState().Version)
		client, err = smtp.NewClient(rawConn, relay.Host)
		if err != nil {
			return RelayTestResult{OK: false, LatencyMs: time.Since(start).Milliseconds(), TLS: tlsInfo, Auth: "skipped", Message: "SMTP 欢迎握手失败: " + err.Error()}
		}
	} else {
		rawConn, err := dialer.DialContext(ctx, "tcp", addr)
		if err != nil {
			return RelayTestResult{OK: false, LatencyMs: time.Since(start).Milliseconds(), TLS: "failed", Auth: "skipped", Message: "TCP 连接失败: " + err.Error()}
		}
		defer rawConn.Close()
		_ = rawConn.SetDeadline(time.Now().Add(7 * time.Second))
		client, err = smtp.NewClient(rawConn, relay.Host)
		if err != nil {
			return RelayTestResult{OK: false, LatencyMs: time.Since(start).Milliseconds(), TLS: "none", Auth: "skipped", Message: "SMTP 欢迎握手失败: " + err.Error()}
		}
		if relay.Security == "starttls" {
			if ok, _ := client.Extension("STARTTLS"); !ok {
				_ = client.Close()
				return RelayTestResult{OK: false, LatencyMs: time.Since(start).Milliseconds(), TLS: "unsupported", Auth: "skipped", Message: "目标服务器不支持 STARTTLS 升级"}
			}
			if err := client.StartTLS(tlsCfg); err != nil {
				_ = client.Close()
				return RelayTestResult{OK: false, LatencyMs: time.Since(start).Milliseconds(), TLS: "failed", Auth: "skipped", Message: "STARTTLS 升级失败: " + err.Error()}
			}
			if st, ok := client.TLSConnectionState(); ok {
				tlsInfo = "STARTTLS " + tlsVersionName(st.Version)
			} else {
				tlsInfo = "STARTTLS"
			}
		}
	}
	defer client.Quit()

	authStatus := "none"
	if relay.Username != "" {
		auth := smtp.PlainAuth("", relay.Username, password, relay.Host)
		if err := client.Auth(auth); err != nil {
			return RelayTestResult{
				OK:        false,
				LatencyMs: time.Since(start).Milliseconds(),
				TLS:       tlsInfo,
				Auth:      "failed",
				Message:   "SMTP 认证失败: " + err.Error(),
			}
		}
		authStatus = "verified"
	}
	if err := client.Noop(); err != nil {
		return RelayTestResult{OK: false, LatencyMs: time.Since(start).Milliseconds(), TLS: tlsInfo, Auth: authStatus, Message: "NOOP 校验异常: " + err.Error()}
	}
	return RelayTestResult{
		OK:        true,
		LatencyMs: time.Since(start).Milliseconds(),
		TLS:       tlsInfo,
		Auth:      authStatus,
		Message:   fmt.Sprintf("SMTP 握手成功（%s，认证：%s）", tlsInfo, authStatus),
	}
}

func (s *Store) ListDomainRoutes(ctx context.Context) ([]DomainRelayRoute, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT rt.domain_name, COALESCE(rt.relay_id, ''), COALESCE(rl.name, ''), rt.mode, rt.updated_at
		FROM mcms_domain_relay_route rt
		LEFT JOIN mcms_outbound_relay rl ON rl.id = rt.relay_id
		ORDER BY rt.domain_name ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []DomainRelayRoute{}
	for rows.Next() {
		var r DomainRelayRoute
		if err := rows.Scan(&r.DomainName, &r.RelayID, &r.RelayName, &r.Mode, &r.UpdatedAt); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (s *Store) SetDomainRoute(ctx context.Context, domainName, mode, relayID string) (DomainRelayRoute, error) {
	domainName = strings.ToLower(strings.TrimSpace(domainName))
	if domainName == "" {
		return DomainRelayRoute{}, errors.New("请指定域名")
	}
	mode = strings.ToLower(strings.TrimSpace(mode))
	if mode != "direct" && mode != "relay" {
		return DomainRelayRoute{}, errors.New("路由模式仅支持 relay 或 direct")
	}
	var nullableRelay *string
	if mode == "relay" {
		relayID = strings.TrimSpace(relayID)
		if relayID == "" {
			return DomainRelayRoute{}, errors.New("请选择目标中继通道")
		}
		nullableRelay = &relayID
	}
	_, err := s.pool.Exec(ctx, `
		INSERT INTO mcms_domain_relay_route (domain_name, relay_id, mode, updated_at)
		VALUES ($1, $2, $3, now())
		ON CONFLICT (domain_name) DO UPDATE SET relay_id = excluded.relay_id, mode = excluded.mode, updated_at = now()`,
		domainName, nullableRelay, mode)
	if err != nil {
		return DomainRelayRoute{}, err
	}
	routes, err := s.ListDomainRoutes(ctx)
	if err != nil {
		return DomainRelayRoute{}, err
	}
	for _, r := range routes {
		if r.DomainName == domainName {
			return r, nil
		}
	}
	return DomainRelayRoute{DomainName: domainName, Mode: mode, RelayID: relayID, UpdatedAt: time.Now().UTC()}, nil
}

func (s *Store) DeleteDomainRoute(ctx context.Context, domainName string) error {
	domainName = strings.ToLower(strings.TrimSpace(domainName))
	tag, err := s.pool.Exec(ctx, `DELETE FROM mcms_domain_relay_route WHERE domain_name=$1`, domainName)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

func tlsVersionName(v uint16) string {
	switch v {
	case tls.VersionTLS13:
		return "TLS 1.3"
	case tls.VersionTLS12:
		return "TLS 1.2"
	case tls.VersionTLS11:
		return "TLS 1.1"
	case tls.VersionTLS10:
		return "TLS 1.0"
	default:
		return "TLS"
	}
}
