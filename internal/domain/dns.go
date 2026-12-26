package domain

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/net/dns/dnsmessage"
)

type Record struct {
	Type  string `json:"type"`
	Name  string `json:"name"`
	Value string `json:"value"`
}

type Check struct {
	Record
	Status string   `json:"status"`
	Detail string   `json:"detail"`
	Actual []string `json:"actual"`
}

func fqdn(value string) string {
	return strings.ToLower(strings.TrimSuffix(strings.TrimSpace(value), "."))
}

func Recommend(name, mx, addresses string, dkim []Record) []Record {
	name, mx = fqdn(name), fqdn(mx)
	records := []Record{{Type: "MX", Name: name, Value: "10 " + mx + "."}, {Type: "TXT", Name: name, Value: "v=spf1 mx ~all"}}
	for _, key := range dkim {
		key.Name = fqdn(key.Name)
		if strings.HasSuffix(key.Name, "._domainkey") {
			key.Name += "." + name
		}
		if strings.HasSuffix(key.Name, "._domainkey."+name) && key.Value != "" {
			key.Type = "TXT"
			records = append(records, key)
		}
	}
	records = append(records, Record{Type: "TXT", Name: "_dmarc." + name, Value: "v=DMARC1; p=quarantine; rua=mailto:dmarc@" + name})
	for _, value := range strings.Fields(strings.ReplaceAll(addresses, ",", " ")) {
		addr, err := netip.ParseAddr(value)
		if err != nil || addr.Zone() != "" {
			continue
		}
		addr = addr.Unmap()
		kind := "AAAA"
		if addr.Is4() {
			kind = "A"
		}
		record := Record{Type: kind, Name: mx, Value: addr.String()}
		if !slices.Contains(records, record) {
			records = append(records, record)
		}
	}
	return records
}

var recordTypes = map[string]dnsmessage.Type{"A": dnsmessage.TypeA, "AAAA": dnsmessage.TypeAAAA, "MX": dnsmessage.TypeMX, "TXT": dnsmessage.TypeTXT}

var noDomain = errors.New("DNS name does not exist")

var dnsHTTP = &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

func ask(ctx context.Context, endpoint, name string, kind dnsmessage.Type) ([]string, error) {
	for range 8 {
		queryName, err := dnsmessage.NewName(name + ".")
		if err != nil {
			return nil, err
		}
		question := dnsmessage.Question{Name: queryName, Type: kind, Class: dnsmessage.ClassINET}
		packet := dnsmessage.Message{Header: dnsmessage.Header{RecursionDesired: true}, Questions: []dnsmessage.Question{question}}
		wire, err := packet.Pack()
		if err != nil {
			return nil, err
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(wire))
		if err != nil {
			return nil, err
		}
		req.Header.Set("Content-Type", "application/dns-message")
		req.Header.Set("Accept", "application/dns-message")
		res, err := dnsHTTP.Do(req)
		if err != nil {
			return nil, err
		}
		data, err := io.ReadAll(io.LimitReader(res.Body, 65536))
		res.Body.Close()
		if err != nil {
			return nil, err
		}
		if res.StatusCode != http.StatusOK || len(data) > 65535 {
			return nil, errors.New("public resolver returned an invalid response")
		}
		var response dnsmessage.Message
		if err := response.Unpack(data); err != nil {
			return nil, err
		}
		if !response.Response || response.Truncated || len(response.Questions) != 1 || response.Questions[0] != question {
			return nil, errors.New("incomplete DNS response")
		}
		if response.RCode == dnsmessage.RCodeNameError {
			return nil, noDomain
		}
		if response.RCode != dnsmessage.RCodeSuccess {
			return nil, fmt.Errorf("DNS response code %s", response.RCode)
		}
		values, canonical := answerValues(response.Answers, name, kind)
		if len(values) > 0 || canonical == name {
			return values, nil
		}
		name = canonical
	}
	return nil, errors.New("DNS alias chain too long")
}

func answerValues(answers []dnsmessage.Resource, name string, kind dnsmessage.Type) ([]string, string) {
	for range 8 {
		alias := name
		var values []string
		for _, answer := range answers {
			if fqdn(answer.Header.Name.String()) != name || answer.Header.Class != dnsmessage.ClassINET {
				continue
			}
			if data, ok := answer.Body.(*dnsmessage.CNAMEResource); ok {
				alias = fqdn(data.CNAME.String())
			}
			if answer.Header.Type != kind {
				continue
			}
			switch data := answer.Body.(type) {
			case *dnsmessage.AResource:
				values = append(values, netip.AddrFrom4(data.A).String())
			case *dnsmessage.AAAAResource:
				values = append(values, netip.AddrFrom16(data.AAAA).String())
			case *dnsmessage.MXResource:
				values = append(values, fmt.Sprintf("%d %s", data.Pref, data.MX))
			case *dnsmessage.TXTResource:
				values = append(values, strings.Join(data.TXT, ""))
			}
		}
		if len(values) > 0 || alias == name {
			return values, name
		}
		name = alias
	}
	return nil, name
}

func publicRecords(ctx context.Context, name string, kind dnsmessage.Type) ([]string, error) {
	var err error
	for _, endpoint := range []string{"https://dns.alidns.com/dns-query", "https://dns.google/dns-query", "https://cloudflare-dns.com/dns-query"} {
		attempt, cancel := context.WithTimeout(ctx, 2*time.Second)
		var values []string
		values, err = ask(attempt, endpoint, name, kind)
		cancel()
		if err == nil || errors.Is(err, noDomain) || ctx.Err() != nil {
			return values, err
		}
	}
	return nil, err
}

func CheckDNS(ctx context.Context, records []Record) []Check {
	return checkDNS(ctx, records, publicRecords)
}

func checkDNS(ctx context.Context, records []Record, lookup func(context.Context, string, dnsmessage.Type) ([]string, error)) []Check {
	ctx, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()
	checks := make([]Check, len(records))
	var group sync.WaitGroup
	for index, record := range records {
		group.Go(func() {
			check := Check{Record: record, Actual: []string{}}
			kind, ok := recordTypes[record.Type]
			if !ok {
				check.Status, check.Detail = "error", "不支持的 DNS 记录类型"
			} else {
				values, err := lookup(ctx, fqdn(record.Name), kind)
				check.Actual = append(check.Actual, values...)
				slices.Sort(check.Actual)
				switch {
				case errors.Is(err, noDomain):
					check.Status, check.Detail = "missing", "公网 DNS 返回 NXDOMAIN，记录名不存在"
				case errors.Is(err, context.DeadlineExceeded):
					check.Status, check.Detail = "error", "公共 DNS 解析超时，请稍后重试"
				case err != nil:
					check.Status, check.Detail = "error", "公共 DNS 解析失败，请稍后重试"
				case len(values) == 0:
					check.Status, check.Detail = "missing", "记录名存在，尚无对应类型的 DNS 记录"
				default:
					check.Status, check.Detail = compareRecord(record, values)
				}
			}
			checks[index] = check
		})
	}
	group.Wait()
	return checks
}

func tagValues(value string) (map[string]string, bool) {
	tags := make(map[string]string)
	for _, item := range strings.Split(value, ";") {
		if strings.TrimSpace(item) == "" {
			continue
		}
		name, content, ok := strings.Cut(item, "=")
		name = strings.ToLower(strings.TrimSpace(name))
		if _, exists := tags[name]; !ok || exists || name == "" {
			return nil, false
		}
		tags[name] = strings.TrimSpace(content)
	}
	return tags, true
}

func compareRecord(record Record, actual []string) (string, string) {
	matched := false
	switch record.Type {
	case "TXT":
		return compareTXT(record, actual)
	case "MX":
		wanted := strings.Fields(record.Value)
		for _, value := range actual {
			fields := strings.Fields(value)
			if len(fields) == 2 && len(wanted) == 2 && fields[0] == wanted[0] && fqdn(fields[1]) == fqdn(wanted[1]) {
				matched = true
			}
		}
	case "A", "AAAA":
		wanted, err := netip.ParseAddr(record.Value)
		for _, value := range actual {
			address, parseErr := netip.ParseAddr(value)
			if err == nil && parseErr == nil && address == wanted {
				matched = true
			}
		}
	}
	if matched {
		return "ok", "已查到推荐记录"
	}
	return "mismatch", "已发布的地址或 MX 优先级与推荐值不同"
}

func compareTXT(record Record, actual []string) (string, string) {
	name := fqdn(record.Name)
	var candidates []string
	for _, value := range actual {
		fields := strings.Fields(value)
		first, _, _ := strings.Cut(value, ";")
		switch {
		case strings.HasPrefix(name, "_dmarc."):
			if strings.EqualFold(strings.TrimSpace(first), "v=DMARC1") {
				candidates = append(candidates, value)
			}
		case strings.Contains(name, "._domainkey."):
			tags, valid := tagValues(value)
			_, hasKey := tags["p"]
			if strings.EqualFold(strings.TrimSpace(first), "v=DKIM1") || (valid && hasKey) {
				candidates = append(candidates, value)
			}
		default:
			if len(fields) > 0 && strings.EqualFold(fields[0], "v=spf1") {
				candidates = append(candidates, value)
			}
		}
	}
	if len(candidates) == 0 {
		return "missing", "该名称有 TXT 记录，但缺少所需的邮件策略或公钥"
	}
	if len(candidates) > 1 {
		return "mismatch", "同一名称存在多条同类策略记录，请合并为一条"
	}
	current := candidates[0]
	if strings.HasPrefix(name, "_dmarc.") {
		expected, _ := tagValues(record.Value)
		published, valid := tagValues(current)
		policy := strings.ToLower(published["p"])
		if !valid || !slices.Contains([]string{"none", "quarantine", "reject"}, policy) {
			return "mismatch", "DMARC 策略无效或缺少 p 标签"
		}
		if pct, exists := published["pct"]; exists {
			percentage, err := strconv.Atoi(pct)
			if err != nil || percentage < 0 || percentage > 100 {
				return "mismatch", "DMARC 的 pct 值应在 0 至 100 之间"
			}
		}
		if policy != strings.ToLower(expected["p"]) || published["rua"] != expected["rua"] {
			return "mismatch", "DMARC 策略或报告地址与推荐值不同"
		}
	} else if strings.Contains(name, "._domainkey.") {
		expected, validExpected := tagValues(record.Value)
		published, valid := tagValues(current)
		decode := func(tags map[string]string) ([]byte, error) {
			data := strings.TrimRight(strings.Join(strings.Fields(tags["p"]), ""), "=")
			return base64.RawStdEncoding.DecodeString(data)
		}
		wanted, expectedErr := decode(expected)
		key, err := decode(published)
		if !validExpected || !valid || err != nil || expectedErr != nil || len(wanted) == 0 || !bytes.Equal(key, wanted) {
			return "mismatch", "发布的 DKIM 公钥与 Stalwart 生成的密钥不匹配"
		}
		if normalizedKeyType(expected["k"]) != normalizedKeyType(published["k"]) || (published["v"] != "" && published["v"] != "DKIM1") {
			return "mismatch", "DKIM 版本或密钥类型不匹配"
		}
	} else if !strings.EqualFold(strings.Join(strings.Fields(current), " "), strings.Join(strings.Fields(record.Value), " ")) {
		return "mismatch", "SPF 发信授权与推荐值不同，请核对其他合法发信渠道"
	}
	return "ok", "已查到匹配的记录"
}

func normalizedKeyType(value string) string {
	if value == "" {
		return "rsa"
	}
	return strings.ToLower(value)
}
