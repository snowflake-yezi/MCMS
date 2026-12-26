package stalwart

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestInboxPageQueriesLiveInbox(test *testing.T) {
	client, err := New("https://mx.example.test", "user", "test")
	if err != nil {
		test.Fatal(err)
	}
	client.session = &discovery{APIURL: "/jmap", Primary: map[string]string{mailCapability: "mailbox"}}
	client.expires = time.Now().Add(time.Minute)
	client.http.Transport = roundTripFunc(func(request *http.Request) (*http.Response, error) {
		var payload struct{ MethodCalls [][]json.RawMessage }
		if err := json.NewDecoder(request.Body).Decode(&payload); err != nil {
			test.Fatal(err)
		}
		call := payload.MethodCalls[0]
		var result string
		switch string(call[0]) {
		case `"Mailbox/get"`:
			result = `"list":[{"id":"trash","role":"trash"},{"id":"in","role":"inbox"}]`
		case `"Email/query"`:
			for _, expected := range []string{`"inMailbox":"in"`, `"text":"receipt"`, `"position":4`, `"limit":2`, `"isAscending":false`} {
				if !strings.Contains(string(call[1]), expected) {
					test.Errorf("missing %s", expected)
				}
			}
			result = `"total":6,"position":4,"ids":["recent","earlier"]`
		case `"Email/get"`:
			if strings.Contains(string(call[1]), "bodyValues") {
				test.Error("list fetched full bodies")
			}
			result = `"list":[{"id":"earlier"},{"id":"recent"}]`
		default:
			test.Fatal("unexpected JMAP call")
		}
		raw := `{"methodResponses":[[` + string(call[0]) + `,{"accountId":"mailbox",` + result + `},"mcms"]]}`
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(raw))}, nil
	})
	messages, total, err := client.InboxPage(test.Context(), 4, 2, "receipt")
	if err != nil || total != 6 || len(messages) != 2 || messages[0].ID != "recent" || messages[1].ID != "earlier" {
		test.Fatalf("invalid inbox page: total %d, error %v", total, err)
	}
}
