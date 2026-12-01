package domain

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"golang.org/x/net/idna"
	"golang.org/x/net/publicsuffix"
)

var ErrName = errors.New("请输入完整域名，例如 example.com")
var ErrRegistrable = errors.New("请输入可注册的主域名，例如 example.com 或 example.co.uk")

func Normalize(value string) (string, error) {
	name, err := idna.Lookup.ToASCII(strings.TrimSpace(value))
	name = strings.TrimSuffix(strings.ToLower(name), ".")
	labels := strings.Split(name, ".")
	if err != nil || len(name) > 253 || len(labels) < 2 || net.ParseIP(name) != nil {
		return "", ErrName
	}
	for _, label := range labels {
		if label == "" || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' || strings.Trim(label, "abcdefghijklmnopqrstuvwxyz0123456789-") != "" {
			return "", ErrName
		}
	}
	if strings.Trim(labels[len(labels)-1], "0123456789") == "" {
		return "", ErrName
	}
	return name, nil
}

type Registration struct {
	Name         string `json:"name"`
	Status       string `json:"status"`
	RegistrarURL string `json:"registrarUrl"`
	RegistryURL  string `json:"registryUrl,omitempty"`
}

type Registry struct {
	client  *http.Client
	mu      sync.Mutex
	until   time.Time
	servers map[string]string
}

func NewRegistry() *Registry {
	return &Registry{client: &http.Client{Timeout: 5 * time.Second, CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if req.URL.Scheme != "https" || req.URL.User != nil || len(via) >= 4 {
			return http.ErrUseLastResponse
		}
		return nil
	}}, servers: map[string]string{"com": "https://rdap.verisign.com/com/v1/", "net": "https://rdap.verisign.com/net/v1/", "org": "https://rdap.publicinterestregistry.org/rdap/", "fun": "https://rdap.radix.host/rdap/"}}
}

func (registry *Registry) get(ctx context.Context, address string, target any) (int, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return 0, err
	}
	req.Header.Set("Accept", "application/rdap+json, application/json")
	response, err := registry.client.Do(req)
	if err != nil {
		return 0, err
	}
	defer response.Body.Close()
	if response.StatusCode != 200 && response.StatusCode != 404 {
		return response.StatusCode, nil
	}
	return response.StatusCode, json.NewDecoder(io.LimitReader(response.Body, 1<<20)).Decode(target)
}

func (registry *Registry) server(ctx context.Context, suffix string) string {
	registry.mu.Lock()
	defer registry.mu.Unlock()
	if time.Now().After(registry.until) {
		var data struct{ Services [][][]string }
		code, err := registry.get(ctx, "https://data.iana.org/rdap/dns.json", &data)
		registry.until = time.Now().Add(5 * time.Minute)
		if code == 200 && err == nil && len(data.Services) != 0 {
			for _, service := range data.Services {
				if len(service) != 2 {
					continue
				}
				for _, address := range service[1] {
					base, err := url.Parse(address)
					if err != nil || base.Scheme != "https" || base.Hostname() == "" || base.User != nil {
						continue
					}
					for _, tld := range service[0] {
						registry.servers[tld] = strings.TrimSuffix(base.String(), "/") + "/"
					}
					break
				}
			}
			registry.until = time.Now().Add(24 * time.Hour)
		}
	}
	return registry.servers[suffix]
}

func (registry *Registry) Lookup(ctx context.Context, input string) (Registration, error) {
	name, err := Normalize(input)
	if err != nil {
		return Registration{}, err
	}
	base, err := publicsuffix.EffectiveTLDPlusOne(name)
	suffix, icann := publicsuffix.PublicSuffix(name)
	if err != nil || base != name || !icann {
		return Registration{}, ErrRegistrable
	}
	params := url.Values{"keyword": {strings.TrimSuffix(name, "."+suffix)}, "suffix": {"." + suffix}}
	result := Registration{Name: name, Status: "unknown", RegistrarURL: "https://wanwang.aliyun.com/domain/searchresult?" + params.Encode()}
	labels := strings.Split(suffix, ".")
	server := registry.server(ctx, labels[len(labels)-1])
	if server == "" {
		return result, nil
	}
	result.RegistryURL = server + "domain/" + name
	var record struct {
		ObjectClassName string
		LDHName         string
		UnicodeName     string
		ErrorCode       int
	}
	code, err := registry.get(ctx, result.RegistryURL, &record)
	if err != nil {
		return result, nil
	}
	if code == 200 && strings.EqualFold(record.ObjectClassName, "domain") {
		registered := record.LDHName
		if registered == "" {
			registered, _ = Normalize(record.UnicodeName)
		}
		if strings.EqualFold(registered, name) {
			result.Status = "registered"
		}
	} else if code == 404 && record.ErrorCode == 404 {
		result.Status = "available"
	}
	return result, nil
}
