package domain

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

type registryReply func(*http.Request) (*http.Response, error)

func (reply registryReply) RoundTrip(req *http.Request) (*http.Response, error) { return reply(req) }

func TestDomainInputs(t *testing.T) {
	for original, expected := range map[string]string{" MaIL.Example.com. ": "mail.example.com", "例子.中国": "xn--fsqu00a.xn--fiqs8s"} {
		name, err := Normalize(original)
		if err != nil || name != expected {
			t.Fatalf("normalize %q: %q, %v", original, name, err)
		}
	}
	for _, invalid := range []string{"www", "https://example.com", "name@domain.com", "127.0.0.1", "a..com", "_dkim.example.com", "x:25.test"} {
		if _, err := Normalize(invalid); err == nil {
			t.Fatalf("accepted %q", invalid)
		}
	}
}

func TestRegistrationReflectsRegistryAnswer(t *testing.T) {
	for _, example := range []struct {
		code            int
		payload, status string
	}{
		{200, `{"objectClassName":"domain","ldhName":"EXAMPLE.COM"}`, "registered"},
		{404, `{"errorCode":404}`, "available"}, {404, `<html>proxy not found</html>`, "unknown"},
		{429, `{"errorCode":429}`, "unknown"}, {200, `{"objectClassName":"domain","ldhName":"other.com"}`, "unknown"},
	} {
		registry := NewRegistry()
		registry.until = time.Now().Add(time.Hour)
		registry.client.Transport = registryReply(func(req *http.Request) (*http.Response, error) {
			if req.URL.String() != "https://rdap.verisign.com/com/v1/domain/example.com" {
				t.Fatalf("unexpected registry path %s", req.URL)
			}
			return &http.Response{StatusCode: example.code, Body: io.NopCloser(strings.NewReader(example.payload))}, nil
		})
		result, err := registry.Lookup(context.Background(), "example.com")
		if err != nil || result.Status != example.status || !strings.Contains(result.RegistrarURL, "keyword=example") {
			t.Fatalf("%d: %+v %v", example.code, result, err)
		}
		if _, err = registry.Lookup(context.Background(), "mail.example.com"); err == nil {
			t.Fatal("subdomain offered as registrable")
		}
	}
}
