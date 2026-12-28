package domaincore

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
)

func TestCreateMailboxesMixed(t *testing.T) {
	inputs := []MailboxCreate{
		{"Alice", " password-0 "}, {"Bob", "password-1"},
		{"C+tag", "password-2"}, {"Dave", "password-3"},
	}
	original := slices.Clone(inputs)
	var calls atomic.Int32
	c := snapshotClient(t, func(method string, raw json.RawMessage) any {
		calls.Add(1)
		want := make(map[string]any)
		for i, in := range original {
			want[fmt.Sprintf("m%d", i)] = map[string]any{
				"@type": "User", "domainId": "dom-1", "name": strings.ToLower(in.Local),
				"credentials": map[string]any{"0": map[string]any{"@type": "Password", "secret": in.Password}},
			}
		}
		var args map[string]any
		if method != "x:Account/set" || json.Unmarshal(raw, &args) != nil || !reflect.DeepEqual(args, map[string]any{"create": want}) {
			t.Error("unexpected account creation payload")
		}
		return json.RawMessage(`{
			"created":{"m2":{"id":"c"},"m0":{"id":"a"}},
			"notCreated":{"m3":{"type":"invalidProperties","description":"password-3"},
				"m1":{"type":"primaryKeyViolation","objectId":"existing"}}
		}`)
	})
	got, err := c.CreateMailboxes(t.Context(), "dom-1", inputs)
	if err != nil || calls.Load() != 1 || !slices.Equal(inputs, original) {
		t.Fatalf("expected one successful request with unchanged inputs, calls=%d", calls.Load())
	}
	checkMailboxResults(t, got, []MailboxCreateResult{
		{AccountID: "a"}, {Err: ErrConflict}, {AccountID: "c"}, {Err: ErrInvalidRequest},
	})
	if strings.Contains(got[3].Err.Error(), original[3].Password) {
		t.Fatal("error exposed the server's description")
	}
}

func checkMailboxResults(t *testing.T, got, want []MailboxCreateResult) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("got %d results, want %d", len(got), len(want))
	}
	for i, result := range got {
		if result.AccountID != want[i].AccountID || !errors.Is(result.Err, want[i].Err) {
			t.Fatalf("unexpected result for input %d", i)
		}
	}
}

func TestCreateMailboxesInvalid(t *testing.T) {
	c := snapshotClient(t, func(string, json.RawMessage) any {
		t.Error("invalid batch reached the server")
		return nil
	})
	first := MailboxCreate{"alice", "test"}
	tooMany := make([]MailboxCreate, 51)
	for i := range tooMany {
		tooMany[i] = MailboxCreate{fmt.Sprintf("user%d", i), "test"}
	}
	for _, tc := range []struct {
		name, domain string
		inputs       []MailboxCreate
	}{
		{"empty", "d", nil},
		{"too many", "d", tooMany},
		{"empty domain", "", []MailboxCreate{first}},
		{"invalid domain", " d ", []MailboxCreate{first}},
		{"invalid local", "d", []MailboxCreate{first, {"b..c", "test"}}},
		{"missing password", "d", []MailboxCreate{first, {"b", ""}}},
		{"invalid UTF-8 password", "d", []MailboxCreate{first, {"b", "\xff"}}},
		{"duplicate", "d", []MailboxCreate{first, {"ALICE", "different"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := c.CreateMailboxes(t.Context(), tc.domain, tc.inputs)
			if !errors.Is(err, ErrInvalidRequest) || len(got) != 0 {
				t.Fatal("expected local validation failure")
			}
		})
	}
}

func TestCreateMailboxesLimits(t *testing.T) {
	for _, n := range []int{1, 50} {
		t.Run(fmt.Sprint(n), func(t *testing.T) {
			inputs := make([]MailboxCreate, n)
			want := make([]MailboxCreateResult, n)
			for i := range inputs {
				inputs[i] = MailboxCreate{fmt.Sprintf("user%d", i), "test"}
				want[i].AccountID = inputs[i].Local
			}
			var calls atomic.Int32
			c := snapshotClient(t, func(method string, raw json.RawMessage) any {
				calls.Add(1)
				var args struct {
					Create map[string]struct{ Name string }
				}
				if method != "x:Account/set" || json.Unmarshal(raw, &args) != nil || len(args.Create) != n {
					t.Error("expected a single complete create map")
				}
				created := make(map[string]wireID)
				for key, row := range args.Create {
					created[key] = wireID{ID: row.Name}
				}
				return map[string]any{"created": created, "notCreated": nil}
			})
			got, err := c.CreateMailboxes(t.Context(), "d", inputs)
			if err != nil || calls.Load() != 1 {
				t.Fatalf("calls=%d, error=%v", calls.Load(), err)
			}
			checkMailboxResults(t, got, want)
		})
	}
}

func TestCreateMailboxesUnconfirmed(t *testing.T) {
	inputs := []MailboxCreate{{"alice", "test"}, {"bob", "test"}, {"carol", "test"}}
	for _, tc := range []struct {
		name, created, rejected string
		want0, want1            string
	}{
		{"missing", ``, ``, "a", ""},
		{"both", `,"m1":{"id":"b"}`, `,"m1":{"type":"alreadyExists"}`, "a", ""},
		{"unexpected key", `,"m01":{"id":"b"}`, ``, "a", ""},
		{"extra success", `,"m1":{"id":"b"},"other":{"id":"extra"}`, ``, "a", "b"},
		{"extra rejection", `,"m1":{"id":"b"}`, `,"other":{"type":"forbidden"}`, "a", "b"},
		{"duplicate id", `,"m1":{"id":"a"}`, ``, "", ""},
		{"unexpected key shares id", `,"m1":{"id":"b"},"other":{"id":"a"}`, ``, "", "b"},
		{"repeated key", `,"m1":{"id":"b"},"m1":{"id":"c"}`, ``, "a", ""},
		{"repeated key shares id", `,"m1":{"id":"a"},"m1":{"id":"b"}`, ``, "", ""},
		{"repeated id field", `,"m1":{"id":"b","id":"c"}`, ``, "a", ""},
		{"repeated id field shares id", `,"m1":{"id":"b","id":"a"}`, ``, "", ""},
		{"blank id", `,"m1":{"id":" "}`, ``, "a", ""},
		{"wrong id type", `,"m1":{"id":1}`, ``, "a", ""},
		{"missing id", `,"m1":{}`, ``, "a", ""},
		{"null failure", ``, `,"m1":null`, "a", ""},
		{"missing failure type", ``, `,"m1":{"description":"test"}`, "a", ""},
		{"wrong failure type", ``, `,"m1":{"type":true}`, "a", ""},
		{"unknown failure", ``, `,"m1":{"type":"unknown"}`, "a", ""},
		{"repeated rejection", ``, `,"m1":{"type":"forbidden"},"m1":{"type":"alreadyExists"}`, "a", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			c := snapshotClient(t, func(string, json.RawMessage) any {
				calls.Add(1)
				return json.RawMessage(`{"created":{"m0":{"id":"a"}` + tc.created +
					`},"notCreated":{"m2":{"type":"alreadyExists"}` + tc.rejected + `}}`)
			})
			got, err := c.CreateMailboxes(t.Context(), "d", inputs)
			if !errors.Is(err, ErrIncompleteSnapshot) || calls.Load() != 1 {
				t.Fatalf("calls=%d, error=%v", calls.Load(), err)
			}
			checkMailboxResults(t, got, []MailboxCreateResult{
				{AccountID: tc.want0}, {AccountID: tc.want1}, {Err: ErrConflict},
			})
		})
	}
}

func TestCreateMailboxesRejected(t *testing.T) {
	c := snapshotClient(t, func(string, json.RawMessage) any {
		return json.RawMessage(`{"notCreated":{"m0":{"type":"overQuota"},"m1":{"type":"validationFailed"}}}`)
	})
	got, err := c.CreateMailboxes(t.Context(), "d", []MailboxCreate{{"alice", "test"}, {"bob", "test"}})
	if err != nil || len(got) != 2 {
		t.Fatal("expected two confirmed rejections")
	}
	for i, result := range got {
		if result.AccountID != "" || result.Err == nil {
			t.Fatalf("missing rejection at input %d", i)
		}
	}
}

func TestCreateMailboxesMalformedResultMap(t *testing.T) {
	c := snapshotClient(t, func(string, json.RawMessage) any {
		return json.RawMessage(`{"created":{"m0":{"id":"a"}},"notCreated":[]}`)
	})
	got, err := c.CreateMailboxes(t.Context(), "d", []MailboxCreate{{"alice", "test"}})
	if !errors.Is(err, ErrIncompleteSnapshot) {
		t.Fatal("malformed notCreated was ignored")
	}
	checkMailboxResults(t, got, []MailboxCreateResult{{AccountID: "a"}})
}

func TestCreateMailboxesCallFailure(t *testing.T) {
	for _, tc := range []struct{ name, reply string }{
		{"connection lost", ""},
		{"truncated", `{"methodResponses":[["x:Account/set",{"created":{"m0":{"id":"a"}}}`},
		{"wrong call id", `{"methodResponses":[["x:Account/set",{"created":{"m0":{"id":"a"}}},"other"]]}`},
		{"method failure", `{"methodResponses":[["error",{"type":"serverFail","description":"password-0"},"mcms"]]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				if tc.reply == "" {
					panic(http.ErrAbortHandler)
				}
				if _, err := w.Write([]byte(tc.reply)); err != nil {
					t.Error(err)
				}
			}))
			defer s.Close()
			c, err := New(s.URL, "test", "test")
			if err != nil {
				t.Fatal(err)
			}
			got, err := c.CreateMailboxes(t.Context(), "d", []MailboxCreate{{"alice", "password-0"}})
			if calls.Load() != 1 || err == nil || strings.Contains(err.Error(), "password-0") {
				t.Fatal("expected one attempt and a sanitized error")
			}
			checkMailboxResults(t, got, []MailboxCreateResult{{}})
		})
	}
}

func TestCreateMailboxSingleCompatibility(t *testing.T) {
	c := snapshotClient(t, func(method string, raw json.RawMessage) any {
		var args struct {
			Create map[string]struct{ Name string }
		}
		if method != "x:Account/set" || json.Unmarshal(raw, &args) != nil || len(args.Create) != 1 || args.Create["new"].Name != "alice" {
			t.Error("single creation changed its request")
		}
		return json.RawMessage(`{"created":{"new":{"id":"a"}}}`)
	})
	if id, err := c.CreateMailbox(t.Context(), "d", "Alice", "test"); err != nil || id != "a" {
		t.Fatal("single creation did not return its original result")
	}
}
