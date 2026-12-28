package stalwart

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestFolderChangesCombined(t *testing.T) {
	client, err := New("https://mail.invalid", "user", "test")
	if err != nil {
		t.Fatal(err)
	}
	const folders = `["Mailbox/get",{"accountId":"a","list":[{"id":"one","role":"inbox"}]},"folders"]`
	const changes = `["Email/changes",{"accountId":"a","oldState":"s1","newState":"s2","created":["m"],"updated":["u"],"destroyed":["d"]},"changes"]`
	var reply string
	var calls int
	client.http.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		var payload string
		if r.Method == "GET" {
			payload = `{"capabilities":{"urn:ietf:params:jmap:core":{"maxCallsInRequest":16}},"apiUrl":"/api","downloadUrl":"/{accountId}/{blobId}","primaryAccounts":{"urn:ietf:params:jmap:mail":"a"}}`
		} else {
			calls++
			var req struct{ MethodCalls [][3]json.RawMessage }
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil || len(req.MethodCalls) != 2 {
				t.Fatal(err)
			}
			for i, name := range []string{"Mailbox/get", "Email/changes"} {
				var args struct {
					AccountID, SinceState string
					MaxChanges            int
				}
				if string(req.MethodCalls[i][0]) != "\""+name+"\"" || json.Unmarshal(req.MethodCalls[i][1], &args) != nil || args.AccountID != "a" || i == 1 && (args.SinceState != "s1" || args.MaxChanges != 32) {
					t.Fatal("invalid call")
				}
			}
			payload = `{"methodResponses":[` + reply + `]}`
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(payload))}, nil
	})
	reply = folders + "," + changes
	list, d, err := client.FolderChanges(t.Context(), "s1", 32)
	if err != nil || len(list) != 1 || list[0].Role != "inbox" || d.State != "s2" || len(d.Created) != 1 || len(d.Changed) != 2 || len(d.Destroyed) != 1 || calls != 1 {
		t.Fatalf("unexpected combined response: %v %v %v", list, d, err)
	}
	for _, bad := range []string{
		folders, changes + "," + folders,
		folders + "," + strings.Replace(changes, `"a"`, `"b"`, 1),
		strings.Replace(folders, `"a"`, `"b"`, 1) + "," + changes,
		folders + "," + strings.Replace(changes, `"changes"`, `"other"`, 1),
		folders + "," + strings.Replace(changes, `"s1"`, `"stale"`, 1),
		`["Mailbox/get",{"accountId":"a"},"folders"],` + changes,
	} {
		reply = bad
		if _, _, err := client.FolderChanges(t.Context(), "s1", 32); err == nil {
			t.Fatal("invalid batch accepted")
		}
	}
	reply = folders + `,["error",{"type":"cannotCalculateChanges"},"changes"]`
	if _, _, err := client.FolderChanges(t.Context(), "s1", 32); !errors.Is(err, ErrResync) {
		t.Fatal(err)
	}
	n := calls
	client.session.Capabilities.Core.MaxCalls = 1
	client.expires = time.Now().Add(time.Minute)
	if _, _, err := client.FolderChanges(t.Context(), "s1", 32); !errors.Is(err, errors.ErrUnsupported) || calls != n {
		t.Fatal("sent unsupported request")
	}
}
