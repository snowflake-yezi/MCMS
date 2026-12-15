package stalwart

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (send roundTripFunc) RoundTrip(request *http.Request) (*http.Response, error) {
	return send(request)
}

type emailGet struct {
	BodyProperties      []string
	IDs                 []string
	Properties          []string
	MaxBodyValueBytes   int
	FetchTextBodyValues bool
	FetchHTMLBodyValues bool
}

func fixtureClient(t *testing.T, respond func(emailGet) (*http.Response, error)) *Client {
	t.Helper()
	client, err := New("https://mail.example.invalid", "user", "test")
	if err != nil {
		t.Fatal(err)
	}
	client.session = &discovery{APIURL: "/jmap", Primary: map[string]string{mailCapability: "mailbox"}}
	client.expires = time.Now().Add(time.Hour)
	client.http.Transport = roundTripFunc(func(request *http.Request) (*http.Response, error) {
		var envelope struct{ MethodCalls [][]json.RawMessage }
		if err := json.NewDecoder(request.Body).Decode(&envelope); err != nil {
			t.Fatal(err)
		}
		if len(envelope.MethodCalls) != 1 || len(envelope.MethodCalls[0]) != 3 || string(envelope.MethodCalls[0][0]) != `"Email/get"` {
			t.Fatal("unexpected JMAP method")
		}
		var args emailGet
		if err := json.Unmarshal(envelope.MethodCalls[0][1], &args); err != nil {
			t.Fatal(err)
		}
		return respond(args)
	})
	return client
}

func oversized() *http.Response {
	return &http.Response{StatusCode: 200, ContentLength: responseBudget + 1, Body: http.NoBody}
}

func emailPage(t *testing.T, entries []map[string]any, missing []string) *http.Response {
	t.Helper()
	args := map[string]any{"accountId": "mailbox", "list": entries, "notFound": missing}
	payload, err := json.Marshal(map[string]any{"methodResponses": []any{[]any{"Email/get", args, "mcms"}}})
	if err != nil {
		t.Fatal(err)
	}
	return &http.Response{StatusCode: 200, Body: io.NopCloser(bytes.NewReader(payload)), ContentLength: int64(len(payload))}
}

func TestEmailGetNormalIndexPage(t *testing.T) {
	var ids []string
	for index := range 32 {
		ids = append(ids, fmt.Sprint(index))
	}
	calls := 0
	client := fixtureClient(t, func(args emailGet) (*http.Response, error) {
		calls++
		if !slices.Contains(args.Properties, "messageId") {
			t.Fatal("index fetch omitted messageId")
		}
		if !slices.Equal(ids, args.IDs) || !args.FetchTextBodyValues || !args.FetchHTMLBodyValues || args.MaxBodyValueBytes != indexBodyBudget {
			t.Fatal("normal index page should request both body representations at the full budget")
		}
		return emailPage(t, nil, ids), nil
	})
	_, missing, err := client.GetForIndex(context.Background(), ids)
	if err != nil || calls != 1 || !slices.Equal(missing, ids) {
		t.Fatalf("calls=%d missing=%d error=%v", calls, len(missing), err)
	}
}

func TestEmailGetOversizedBatch(t *testing.T) {
	var calls int
	client := fixtureClient(t, func(args emailGet) (*http.Response, error) {
		calls++
		if len(args.IDs) > 1 || (args.IDs[0] == "large" && args.MaxBodyValueBytes > 0) {
			return oversized(), nil
		}
		if args.IDs[0] == "gone" {
			return emailPage(t, nil, args.IDs), nil
		}
		if args.IDs[0] == "large" {
			if args.FetchTextBodyValues || args.FetchHTMLBodyValues || slices.Contains(args.Properties, "bodyValues") || !slices.Contains(args.Properties, "blobId") || !slices.Contains(args.Properties, "attachments") {
				t.Fatal("fallback must request downloadable blobs without MIME body values")
			}
		}
		entry := map[string]any{"id": args.IDs[0], "blobId": "original", "subject": "subject", "preview": "snippet", "attachments": []part{{BlobID: "attachment"}}}
		return emailPage(t, []map[string]any{entry}, nil), nil
	})
	messages, missing, err := client.GetForIndex(context.Background(), []string{"large", "gone", "later"})
	if err != nil || calls != 8 || !slices.Equal(missing, []string{"gone"}) || len(messages) != 2 {
		t.Fatalf("calls=%d messages=%d missing=%d error=%v", calls, len(messages), len(missing), err)
	}
	large := messages[0]
	if large.ID != "large" || large.BlobID != "original" || large.Preview != "snippet" || !large.BodyTruncated || len(large.Attachments) != 1 || large.Attachments[0].BlobID != "attachment" || messages[1].ID != "later" || messages[1].BodyTruncated {
		t.Fatal("metadata, truncation flag, or subsequent message missing")
	}
}

func TestEmailGetReducedDetailRetainsHTML(t *testing.T) {
	calls := 0
	client := fixtureClient(t, func(args emailGet) (*http.Response, error) {
		calls++
		if args.MaxBodyValueBytes > 8<<10 {
			return oversized(), nil
		}
		item := map[string]any{"id": "id", "htmlBody": []part{{PartID: "p", Type: "text/html"}}, "bodyValues": map[string]any{"p": map[string]any{"value": "<b>测试</b>", "isTruncated": true}}}
		return emailPage(t, []map[string]any{item}, nil), nil
	})
	messages, _, err := client.Get(context.Background(), []string{"id"})
	if err != nil || calls != 2 || len(messages) != 1 || messages[0].Text != "测试" || messages[0].HTML != "<b>测试</b>" || !messages[0].BodyTruncated {
		t.Fatalf("reduced detail missing, calls=%d error=%v", calls, err)
	}
}

func TestEmailGetOversizedMetadataKeepsOriginal(t *testing.T) {
	client := fixtureClient(t, func(args emailGet) (*http.Response, error) {
		if slices.Contains(args.Properties, "attachments") {
			return oversized(), nil
		}
		if !slices.Contains(args.Properties, "blobId") || !slices.Contains(args.Properties, "mailboxIds") || args.FetchTextBodyValues || args.FetchHTMLBodyValues {
			t.Fatal("minimal metadata must retain the original and folder ownership")
		}
		return emailPage(t, []map[string]any{{"id": "id", "blobId": "original", "mailboxIds": map[string]bool{"inbox": true}}}, nil), nil
	})
	messages, _, err := client.Get(context.Background(), []string{"id"})
	if err != nil || len(messages) != 1 || messages[0].BlobID != "original" || !messages[0].BodyTruncated || !slices.Contains(messages[0].FolderIDs, "inbox") {
		t.Fatalf("minimal metadata unavailable: %v", err)
	}
}

func TestResponseBudgetAndErrors(t *testing.T) {
	for _, sample := range []struct {
		name    string
		body    string
		tooBig  bool
		wantErr bool
	}{
		{"at limit", `{"x":12}`, false, false},
		{"chunked over limit", `{"x":123}`, true, true},
		{"truncated below limit", `{"x":`, false, true},
	} {
		t.Run(sample.name, func(t *testing.T) {
			response := &http.Response{ContentLength: -1, Body: io.NopCloser(strings.NewReader(sample.body))}
			var value map[string]int
			err := decodeResponse(response, 8, &value)
			if errors.Is(err, errResponseTooLarge) != sample.tooBig || (err != nil) != sample.wantErr {
				t.Fatalf("unexpected budget result: %v", err)
			}
		})
	}
	for _, status := range []int{0, 401, 403, 503, 200} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			calls := 0
			client := fixtureClient(t, func(args emailGet) (*http.Response, error) {
				calls++
				if calls == 1 {
					return oversized(), nil
				}
				if status == 0 {
					return nil, io.ErrUnexpectedEOF
				}
				return &http.Response{StatusCode: status, Body: http.NoBody}, nil
			})
			_, _, err := client.GetForIndex(context.Background(), []string{"item"})
			if err == nil || errors.Is(err, errResponseTooLarge) || calls != 2 {
				t.Fatalf("unexpected retry status=%d calls=%d error=%v", status, calls, err)
			}
		})
	}
}

func TestReplyHeaders(t *testing.T) {
	client := fixtureClient(t, func(args emailGet) (*http.Response, error) {
		for _, key := range []string{"replyTo", "messageId", "inReplyTo", "references", "header:Delivered-To:asText", "header:X-Original-To:asText"} {
			if !slices.Contains(args.Properties, key) {
				t.Fatal(key)
			}
		}
		return emailPage(t, []map[string]any{{"id": "id", "replyTo": []map[string]string{{"email": "reply@example.org"}}, "messageId": []string{"id@example.org"}, "references": []string{"<parent@example.org>", "bad\r\nheader"}, "header:X-Original-To:asText": "Alias <alias@example.org>"}}, nil), nil
	})
	ms, _, err := client.Get(t.Context(), []string{"id"})
	if err != nil || len(ms) != 1 {
		t.Fatal(err)
	}
	m := ms[0]
	if m.MessageID[0] != "<id@example.org>" || !slices.Equal(m.References, []string{"<parent@example.org>"}) || m.ReplyTo[0].Email != "reply@example.org" || m.DeliveredTo[0] != "alias@example.org" {
		t.Fatal(m)
	}
}

func TestDetailInlineParts(t *testing.T) {
	client := fixtureClient(t, func(args emailGet) (*http.Response, error) {
		if !slices.Contains(args.Properties, "bodyStructure") {
			t.Fatal(args.Properties)
		}
		for _, name := range []string{"cid", "disposition", "subParts"} {
			if !slices.Contains(args.BodyProperties, name) {
				t.Fatal(args.BodyProperties)
			}
		}
		logo := part{BlobID: "blob", CID: "<LOGO>", Disposition: "inline", Type: "image/png", Size: 12}
		other := part{BlobID: "banner", CID: "<banner@host>", Type: "image/jpeg"}
		return emailPage(t, []map[string]any{{"id": "m", "attachments": []part{logo}, "bodyStructure": part{SubParts: []part{{SubParts: []part{logo, other}}}}}}, nil), nil
	})
	messages, _, err := client.Get(t.Context(), []string{"m"})
	if err != nil {
		t.Fatal(err)
	}
	msg := messages[0]
	if !slices.Equal(msg.InlineParts, []InlinePart{{"blob", "logo", "image/png", 12}, {"banner", "banner@host", "image/jpeg", 0}}) || len(msg.Attachments) != 1 {
		t.Fatal(msg)
	}
}

func TestThreadIDsRejectMalformedHeaders(t *testing.T) {
	if ids := threadIDs([]string{"ok@host", "<also@ok>", "x\u00a0y", "x\u0085y", "x\x00y", "leading@space ", "<broken", "broken>", "<<nested>>"}); !slices.Equal(ids, []string{"<ok@host>", "<also@ok>"}) {
		t.Fatal(ids)
	}
}

func TestIDOnlyVerification(t *testing.T) {
	ids := []string{"kept", "gone"}
	for _, missing := range [][]string{{"gone"}, nil, {"other"}, {"gone", "kept"}} {
		client := fixtureClient(t, func(args emailGet) (*http.Response, error) {
			if !slices.Equal(args.Properties, []string{"id"}) || !slices.Equal(args.IDs, ids) {
				t.Fatal(args)
			}
			return emailPage(t, []map[string]any{{"id": "kept"}}, missing), nil
		})
		got, err := client.MissingIDs(t.Context(), ids)
		if slices.Equal(missing, []string{"gone"}) {
			if err != nil || !slices.Equal(got, missing) {
				t.Fatal(got, err)
			}
		} else if err == nil || len(got) > 0 {
			t.Fatalf("accepted inconsistent notFound %v", missing)
		}
	}
}

func TestListIDsBoundWithoutTotal(t *testing.T) {
	client := fixtureClient(t, nil)
	calls := 0
	client.http.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		var envelope struct{ MethodCalls [][3]json.RawMessage }
		if err := json.NewDecoder(r.Body).Decode(&envelope); err != nil {
			t.Fatal(err)
		}
		call := envelope.MethodCalls[0]
		var args struct {
			Position, Limit int
			CalculateTotal  bool
		}
		if string(call[0]) != `"Email/query"` || json.Unmarshal(call[1], &args) != nil {
			t.Fatal(call)
		}
		calls++
		position := 0
		if calls == 1 {
			if !args.CalculateTotal || args.Position != 0 {
				t.Fatal(args)
			}
		} else {
			if args.Position != -1 || args.Limit != 1 {
				t.Fatal(args)
			}
			position = 49
		}
		body := fmt.Sprintf(`{"methodResponses":[["Email/query",{"accountId":"mailbox","ids":["id%d"],"position":%d,"queryState":"q%d"},"mcms"]]}`, calls, position, calls)
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
	})
	result, err := client.ListIDs(t.Context(), 0, 32)
	if err != nil || result.Total == nil || *result.Total != 50 || !result.Unstable || !slices.Equal(result.IDs, []string{"id1"}) {
		t.Fatal(result, err)
	}
}
