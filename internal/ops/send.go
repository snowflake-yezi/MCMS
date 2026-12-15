package ops

import (
	"context"
	"errors"
	"fmt"
	"net/mail"
	"strings"
	"time"
	"unicode"

	"github.com/jackc/pgx/v5"
	"golang.org/x/net/idna"
)

type SendAttachmentInput struct {
	Name          string `json:"name"`
	Type          string `json:"type"`
	ContentBase64 string `json:"contentBase64"`
}
type SentAttachmentMeta struct {
	Name string `json:"name"`
	Type string `json:"type"`
	Size int64  `json:"size"`
}
type SendMailInput struct {
	DraftID       string                `json:"-"`
	DraftRevision int64                 `json:"-"`
	DraftOwner    string                `json:"-"`
	CredVersion   *int64                `json:"-"`
	SenderDomains []string              `json:"-"`
	RequestHash   string                `json:"-"`
	ClientKey     string                `json:"clientKey"`
	RetryOf       string                `json:"retryOf"`
	MailboxUID    string                `json:"-"`
	MailboxID     string                `json:"mailboxId"`
	FromAddress   string                `json:"fromAddress"`
	FromName      string                `json:"fromName"`
	To            []string              `json:"to"`
	Cc            []string              `json:"cc"`
	Bcc           []string              `json:"bcc"`
	Subject       string                `json:"subject"`
	Text          string                `json:"text"`
	HTML          string                `json:"html"`
	InReplyTo     string                `json:"inReplyTo"`
	References    string                `json:"references"`
	RelayID       string                `json:"relayId"`
	Actor         string                `json:"actor"`
	Attachments   []SendAttachmentInput `json:"attachments"`
}
type RetryRecipients struct {
	To  []string `json:"to"`
	Cc  []string `json:"cc"`
	Bcc []string `json:"bcc"`
}
type SentMessage struct {
	RetryableRecipients *RetryRecipients     `json:"retryableRecipients,omitempty"`
	RetryOf             string               `json:"retryOf,omitempty"`
	References          string               `json:"references"`
	Deliveries          []DeliveryOutcome    `json:"deliveries"`
	ID                  string               `json:"id"`
	MailboxID           string               `json:"mailboxId"`
	FromAddress         string               `json:"fromAddress"`
	FromName            string               `json:"fromName"`
	To                  []string             `json:"to"`
	Cc                  []string             `json:"cc"`
	Bcc                 []string             `json:"bcc"`
	Subject             string               `json:"subject"`
	Text                string               `json:"text"`
	HTML                string               `json:"html"`
	Snippet             string               `json:"snippet"`
	MessageID           string               `json:"messageId"`
	InReplyTo           string               `json:"inReplyTo"`
	RelayID             string               `json:"relayId"`
	RelayName           string               `json:"relayName"`
	Status              string               `json:"status"`
	ErrorMessage        string               `json:"errorMessage"`
	Attachments         []SentAttachmentMeta `json:"attachments"`
	SizeBytes           int64                `json:"sizeBytes"`
	Actor               string               `json:"actor"`
	SentAt              time.Time            `json:"sentAt"`
}
type SentMessageSummary struct {
	Deliveries      []DeliveryOutcome `json:"deliveries"`
	ID              string            `json:"id"`
	MailboxID       string            `json:"mailboxId"`
	FromAddress     string            `json:"fromAddress"`
	FromName        string            `json:"fromName"`
	To              []string          `json:"to"`
	Cc              []string          `json:"cc"`
	Subject         string            `json:"subject"`
	Snippet         string            `json:"snippet"`
	RelayID         string            `json:"relayId"`
	RelayName       string            `json:"relayName"`
	Status          string            `json:"status"`
	ErrorMessage    string            `json:"errorMessage"`
	HasAttachments  bool              `json:"hasAttachments"`
	AttachmentCount int               `json:"attachmentCount"`
	SizeBytes       int64             `json:"sizeBytes"`
	SentAt          time.Time         `json:"sentAt"`
}
type SentListResult struct {
	Items   []SentMessageSummary `json:"items"`
	HasMore bool                 `json:"hasMore"`
	Total   int64                `json:"total"`
}
type DomainRouteInfo struct {
	Available bool   `json:"available"`
	RelayID   string `json:"relayId"`
	RelayName string `json:"relayName"`
	Mode      string `json:"mode"`
	Reason    string `json:"reason"`
}
type SendCapabilities struct {
	Routes       map[string]DomainRouteInfo `json:"routes"`
	CanSend      bool                       `json:"canSend"`
	DomainRoutes map[string]string          `json:"domainRoutes"`
}

var ErrRetryConflict = errors.New("收件人的最新投递状态不可重试，请刷新已发送记录")
var ErrUnauthorizedSender = errors.New("邮箱身份已变更或别名已停用")
var ErrInvalidMail = errors.New("发信参数无效")
var ErrDailyLimitReached = errors.New("中继今日发信数量已达上限")
var ErrRelayUnavailable = errors.New("请在「发信中继」中配置并启用可用通道")

func invalidMail(detail string) error { return fmt.Errorf("%w：%s", ErrInvalidMail, detail) }

func NormalizeMailAddress(value string) (string, error) {
	a, err := NormalizeExternalMailAddress(value)
	return strings.ToLower(a), err
}
func NormalizeExternalMailAddress(value string) (string, error) {
	if strings.IndexFunc(value, unicode.IsControl) >= 0 {
		return "", invalidMail("邮箱地址含控制字符")
	}
	a, err := mail.ParseAddress(strings.TrimSpace(value))
	if err != nil {
		return "", invalidMail("邮箱地址格式无效")
	}
	// ParseAddress unquotes quoted local parts. Reject any resulting mailbox that
	// cannot be interpolated as a bare SMTP path and address-list element.
	if strings.ContainsAny(a.Address, " <>[],;:\\\"()") || strings.Count(a.Address, "@") != 1 || strings.IndexFunc(a.Address, unicode.IsControl) >= 0 {
		return "", invalidMail("不支持的邮箱地址格式")
	}
	local, domain, _ := strings.Cut(a.Address, "@")
	domain, err = idna.Lookup.ToASCII(domain)
	if err != nil || len(local)+1+len(domain) > 254 {
		return "", invalidMail("邮箱地址格式无效")
	}
	return local + "@" + strings.ToLower(domain), nil
}
func normalizeRecipients(in *SendMailInput) error {
	if len(in.To)+len(in.Cc)+len(in.Bcc) == 0 {
		return invalidMail("请至少填写一个收件人")
	}
	seen := map[string]bool{}
	for _, field := range []*[]string{&in.To, &in.Cc, &in.Bcc} {
		addresses := []string{}
		for _, v := range *field {
			a, err := NormalizeExternalMailAddress(v)
			if err != nil {
				return err
			}
			if !seen[a] {
				seen[a] = true
				addresses = append(addresses, a)
				if len(seen) > 50 {
					return invalidMail("收件人总数不能超过 50 个")
				}
			}
		}
		*field = addresses
	}
	return nil
}
func (in *SendMailInput) normalize() error {
	// Open API submissions namespace the 128-byte header under a server-generated key ID.
	maxKeyLength := 128
	if strings.HasPrefix(in.ClientKey, "open:") {
		maxKeyLength += len("open:key_0123456789abcdef:")
	}
	if len([]rune(in.ClientKey)) > maxKeyLength || strings.ContainsRune(in.ClientKey, 0) {
		return invalidMail("clientKey 无效")
	}
	if strings.TrimSpace(in.HTML) != "" && strings.TrimSpace(in.Text) == "" {
		in.Text = htmlPlainText(in.HTML)
	}
	for _, v := range []string{in.Subject, in.FromName, in.InReplyTo, in.References} {
		if strings.IndexFunc(v, unicode.IsControl) >= 0 {
			return invalidMail("邮件头含控制字符")
		}
	}
	if strings.TrimSpace(in.Subject) == "" && strings.TrimSpace(in.Text) == "" && strings.TrimSpace(in.HTML) == "" {
		return invalidMail("请填写主题或正文")
	}
	if strings.ContainsRune(in.Text, '\x00') || strings.ContainsRune(in.HTML, '\x00') {
		return invalidMail("正文含无效字符")
	}
	if in.FromAddress == "" {
		in.FromAddress = in.MailboxID
	}
	var err error
	in.FromAddress, err = NormalizeMailAddress(in.FromAddress)
	if err != nil {
		return err
	}
	return normalizeRecipients(in)
}

const directRelayName = "25 端口直连 (Direct MX)"
const enabledRelaySelect = `SELECT id,name,provider,host,port,security,username,password,from_rewrite,daily_limit,enabled,is_default,last_test_ok,last_test_message,last_test_at,created_at,updated_at FROM mcms_outbound_relay WHERE enabled`

func (s *Store) ResolveRelay(ctx context.Context, domainName, overrideRelayID string) (OutboundRelay, string, error) {
	return s.resolveRelay(ctx, s.pool, domainName, overrideRelayID)
}
func (s *Store) resolveRelay(ctx context.Context, db interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}, domainName, overrideRelayID string) (OutboundRelay, string, error) {
	mode, id := "", overrideRelayID
	if id == "" {
		err := db.QueryRow(ctx, `SELECT mode,coalesce(relay_id,'') FROM mcms_domain_relay_route WHERE domain_name=$1`, strings.ToLower(domainName)).Scan(&mode, &id)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return OutboundRelay{}, "", err
		}
	}
	var row pgx.Row
	switch {
	case mode == "direct":
		row = db.QueryRow(ctx, enabledRelaySelect+` AND provider='direct' ORDER BY is_default DESC, created_at,id LIMIT 1`)
	case mode == "relay" && id == "":
		return OutboundRelay{}, "", ErrRelayUnavailable
	case id != "":
		row = db.QueryRow(ctx, enabledRelaySelect+` AND id=$1`, id)
	default:
		row = db.QueryRow(ctx, enabledRelaySelect+` ORDER BY is_default DESC,created_at,id LIMIT 1`)
	}
	relay, pass, err := scanRelay(row.Scan)
	if errors.Is(err, pgx.ErrNoRows) {
		if mode == "direct" {
			return OutboundRelay{ID: "direct", Name: directRelayName, Provider: "direct", Host: "direct-mx", Port: 25, Security: "starttls", Enabled: true}, "", nil
		}
		return OutboundRelay{}, "", ErrRelayUnavailable
	}
	if err == nil {
		pass, _, err = s.box.Decrypt(pass)
	}
	return relay, pass, err
}
func (s *Store) SendCapabilities(ctx context.Context, domains []string) (SendCapabilities, error) {
	c := SendCapabilities{Routes: map[string]DomainRouteInfo{}, DomainRoutes: map[string]string{}}
	var defaultID, defaultName string
	var relayCount int
	err := s.pool.QueryRow(ctx, `SELECT count(*),coalesce((array_agg(name ORDER BY is_default DESC,created_at,id))[1],''),coalesce((array_agg(id ORDER BY is_default DESC,created_at,id))[1],'') FROM mcms_outbound_relay WHERE enabled`).Scan(&relayCount, &defaultName, &defaultID)
	if err != nil {
		return c, err
	}
	for _, domain := range domains {
		info := DomainRouteInfo{Available: relayCount > 0, RelayID: defaultID, RelayName: defaultName, Mode: "default"}
		if !info.Available {
			info.Reason = ErrRelayUnavailable.Error()
		}
		c.Routes[domain] = info
	}
	rows, err := s.pool.Query(ctx, `WITH direct AS (
   SELECT id,name FROM mcms_outbound_relay WHERE enabled AND provider='direct' ORDER BY is_default DESC,created_at,id LIMIT 1
 ) SELECT rt.domain_name,rt.mode,
   CASE WHEN rt.mode='direct' THEN coalesce(d.id,'direct') ELSE coalesce(rt.relay_id,'') END,
   CASE WHEN rt.mode='direct' THEN coalesce(d.name,$2) ELSE coalesce(rl.name,'') END,
   (rt.mode='direct' OR coalesce(rl.enabled,false))
 FROM mcms_domain_relay_route rt LEFT JOIN mcms_outbound_relay rl ON rl.id=rt.relay_id
 LEFT JOIN direct d ON rt.mode='direct' WHERE rt.domain_name=ANY($1::text[])`, domains, directRelayName)
	if err != nil {
		return c, err
	}
	defer rows.Close()
	for rows.Next() {
		var domain string
		var info DomainRouteInfo
		if err := rows.Scan(&domain, &info.Mode, &info.RelayID, &info.RelayName, &info.Available); err != nil {
			return c, err
		}
		if !info.Available {
			info.Reason = "该域名绑定的发信中继已停用或不存在"
		}
		c.Routes[domain] = info
	}
	for domain, info := range c.Routes {
		if info.Available {
			c.DomainRoutes[domain] = info.RelayName
		}
		c.CanSend = c.CanSend || info.Available
	}
	return c, rows.Err()
}
