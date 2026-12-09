package ops

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/smtp"
	"net/textproto"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
)

type loginAuth struct{ host, user, password string }

func (a loginAuth) Start(s *smtp.ServerInfo) (string, []byte, error) {
	if s.Name != a.host || !s.TLS && s.Name != "localhost" && !net.ParseIP(s.Name).IsLoopback() {
		return "", nil, errors.New("非加密连接不能用于 SMTP 认证")
	}
	return "LOGIN", nil, nil
}
func (a loginAuth) Next(challenge []byte, more bool) ([]byte, error) {
	if !more {
		return nil, nil
	}
	switch strings.ToLower(strings.TrimSpace(string(challenge))) {
	case "username:", "username":
		return []byte(a.user), nil
	case "password:", "password":
		return []byte(a.password), nil
	}
	return nil, errors.New("未知的 LOGIN 认证提示")
}

// Only DNS-directed deliveries are restricted. Configured relays may be on a LAN.
func publicMX(ctx context.Context, network, address string, _ syscall.RawConn) error {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return err
	}
	ip := net.ParseIP(host)
	if !ip.IsGlobalUnicast() || ip.IsPrivate() || ip.IsLinkLocalUnicast() {
		return errors.New("MX 地址不能指向内网")
	}
	return nil
}
func openSMTP(ctx context.Context, r OutboundRelay, direct bool) (*smtp.Client, func(), error) {
	dialer := net.Dialer{Timeout: 12 * time.Second}
	if direct {
		dialer.ControlContext = publicMX
	}
	conn, err := dialer.DialContext(ctx, "tcp", net.JoinHostPort(r.Host, strconv.Itoa(r.Port)))
	if err != nil {
		return nil, nil, err
	}
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	closeConn := func() { stop(); conn.Close() }
	deadline := time.Now().Add(30 * time.Second)
	if d, ok := ctx.Deadline(); ok && d.Before(deadline) {
		deadline = d
	}
	if err = conn.SetDeadline(deadline); err != nil {
		closeConn()
		return nil, nil, err
	}
	cfg := &tls.Config{ServerName: r.Host, MinVersion: tls.VersionTLS12}
	var wire net.Conn = conn
	if r.Security == "tls" {
		wire = tls.Client(conn, cfg)
	}
	client, err := smtp.NewClient(wire, r.Host)
	if err != nil {
		closeConn()
		return nil, nil, err
	}
	switch r.Security {
	case "starttls":
		if ok, _ := client.Extension("STARTTLS"); ok {
			err = client.StartTLS(cfg)
		} else if !direct {
			err = errors.New("中继不支持 STARTTLS")
		}
	case "tls", "plain":
	default:
		err = errors.New("中继安全协议无效")
	}
	if err != nil {
		closeConn()
		return nil, nil, err
	}
	return client, closeConn, nil
}
func smtpSession(ctx context.Context, r OutboundRelay, password string, direct bool) (*smtp.Client, func(), error) {
	client, closeConn, err := openSMTP(ctx, r, direct)
	if err != nil {
		return nil, nil, err
	}
	if direct || r.Username == "" {
		return client, closeConn, nil
	}
	_, ext := client.Extension("AUTH")
	methods := strings.Fields(strings.ToUpper(ext))
	login := slices.Contains(methods, "LOGIN")
	if slices.Contains(methods, "PLAIN") {
		err = client.Auth(smtp.PlainAuth("", r.Username, password, r.Host))
		if err == nil {
			return client, closeConn, nil
		}
		closeConn()
		if !login {
			return nil, nil, err
		}
		// net/smtp closes the connection on an unsuccessful AUTH exchange.
		client, closeConn, err = openSMTP(ctx, r, false)
		if err != nil {
			return nil, nil, err
		}
		_, ext = client.Extension("AUTH")
		login = slices.Contains(strings.Fields(strings.ToUpper(ext)), "LOGIN")
	}
	if !login {
		closeConn()
		return nil, nil, errors.New("中继不支持 PLAIN 或 LOGIN 认证")
	}
	if err = client.Auth(loginAuth{r.Host, r.Username, password}); err != nil {
		closeConn()
		return nil, nil, err
	}
	return client, closeConn, nil
}
func submitSMTP(client *smtp.Client, from string, to []string, raw []byte) error {
	if err := client.Mail(from); err != nil {
		return err
	}
	for _, addr := range to {
		if err := client.Rcpt(addr); err != nil {
			return err
		}
	}
	w, err := client.Data()
	if err != nil {
		return err
	}
	if _, err = w.Write(raw); err != nil {
		return err
	}
	if err = w.Close(); err != nil {
		var response *textproto.Error
		if !errors.As(err, &response) || response.Code < 400 || response.Code >= 600 {
			return fmt.Errorf("%w：%v", errUncertainDATA, err)
		}
		return err
	} // DATA has been accepted even if QUIT fails.
	_ = client.Quit()
	return nil
}
func deliverMX(ctx context.Context, domain, from string, recipients []string, raw []byte) error {
	records, err := net.DefaultResolver.LookupMX(ctx, domain+".")
	var dnsErr *net.DNSError
	if err != nil && !(errors.As(err, &dnsErr) && dnsErr.IsNotFound) {
		return err
	}
	if len(records) == 0 {
		records = []*net.MX{{Host: domain}}
	}
	for _, mx := range records {
		host := strings.TrimSuffix(mx.Host, ".")
		if host == "" {
			return errors.New("目标域不接收邮件")
		}
		client, closeConn, dialErr := smtpSession(ctx, OutboundRelay{Host: host, Port: 25, Security: "starttls"}, "", true)
		if dialErr != nil {
			err = dialErr
			continue
		}
		defer closeConn()
		return submitSMTP(client, from, recipients, raw)
	}
	return err
}

var errUncertainDATA = errors.New("未能确认 DATA 回执")

type DeliveryOutcome struct {
	Target     string     `json:"target"`
	Recipients []string   `json:"recipients"`
	Status     string     `json:"status"`
	Error      string     `json:"error"`
	SentAt     *time.Time `json:"sentAt"`
}
type DeliveryReport struct {
	Deliveries []DeliveryOutcome
	Status     string
}

func planDelivery(relay OutboundRelay, in SendMailInput) []DeliveryOutcome {
	var outcomes []DeliveryOutcome
	indices := map[string]int{}
	for _, addr := range slices.Concat(in.To, in.Cc, in.Bcc) {
		target := relay.Host
		if relay.Provider == "direct" && target == "direct-mx" {
			_, target, _ = strings.Cut(addr, "@")
		}
		idx, ok := indices[target]
		if !ok {
			idx = len(outcomes)
			indices[target] = idx
			outcomes = append(outcomes, DeliveryOutcome{Target: target, Status: "pending"})
		}
		outcomes[idx].Recipients = append(outcomes[idx].Recipients, addr)
	}
	return outcomes
}
func overallStatus(outcomes []DeliveryOutcome) string {
	sent, unknown := 0, false
	for _, o := range outcomes {
		if o.Status == "sent" {
			sent++
		}
		unknown = unknown || o.Status == "unknown"
	}
	switch {
	case sent == len(outcomes):
		return "sent"
	case sent > 0:
		return "partial"
	case unknown:
		return "unknown"
	default:
		return "failed"
	}
}
func DeliverSMTP(ctx context.Context, relay OutboundRelay, password string, in SendMailInput, raw []byte) (DeliveryReport, error) {
	ctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	if err := normalizeRecipients(&in); err != nil {
		return DeliveryReport{Status: "failed"}, err
	}
	outcomes := planDelivery(relay, in)
	from := in.FromAddress
	if relay.FromRewrite != "" {
		from = relay.FromRewrite
	}
	from, fromErr := NormalizeMailAddress(from)
	var failures []error
	for idx := range outcomes {
		o := &outcomes[idx]
		err := fromErr
		if err == nil {
			if relay.Provider == "direct" && relay.Host == "direct-mx" {
				err = deliverMX(ctx, o.Target, from, o.Recipients, raw)
			} else {
				var client *smtp.Client
				var closeConn func()
				client, closeConn, err = smtpSession(ctx, relay, password, false)
				if err == nil {
					err = submitSMTP(client, from, o.Recipients, raw)
					closeConn()
				}
			}
		}
		if err != nil {
			o.Status = "failed"
			if errors.Is(err, errUncertainDATA) {
				o.Status = "unknown"
			}
			o.Error = strings.ToValidUTF8(strings.ReplaceAll(err.Error(), "\x00", ""), "�")
			failures = append(failures, fmt.Errorf("%s：%s", o.Target, o.Error))
		} else {
			o.Status = "sent"
			now := time.Now().UTC()
			o.SentAt = &now
		}
	}
	return DeliveryReport{outcomes, overallStatus(outcomes)}, errors.Join(failures...)
}
