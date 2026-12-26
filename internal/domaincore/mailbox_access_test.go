package domaincore

import (
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
)

func TestMailboxAccessRoundTrip(t *testing.T) {
	for _, state := range []string{"", "s1"} {
		t.Run("state="+state, func(t *testing.T) {
			inherited := map[string]any{"@type": "Inherit"}
			paused := map[string]any{"@type": "Merge", "enabledPermissions": map[string]any{}, "disabledPermissions": map[string]any{"authenticate": true, "emailSend": true, "emailReceive": true}}
			policy := inherited
			writes := 0
			c := snapshotClient(t, func(method string, raw json.RawMessage) any {
				switch method {
				case "x:Account/get":
					if string(raw) != `{"ids":["a"],"properties":["id","@type","domainId","emailAddress","roles","permissions"]}` {
						t.Errorf("unexpected lookup %s", raw)
					}
					return map[string]any{"state": state, "list": []any{map[string]any{"id": "a", "domainId": "d", "@type": "User", "emailAddress": "A@Example.org", "roles": map[string]any{"@type": "User"}, "permissions": policy}}}
				case "x:Account/set":
					writes++
					policy = paused
					if writes == 2 {
						policy = inherited
					}
					var args map[string]any
					want := map[string]any{"update": map[string]any{"a": map[string]any{"permissions": policy}}}
					if state != "" {
						want["ifInState"] = state
					}
					if err := json.Unmarshal(raw, &args); err != nil || !reflect.DeepEqual(want, args) {
						t.Errorf("only permissions may change: %s", raw)
					}
					return map[string]any{"updated": map[string]any{"a": nil}}
				default:
					t.Errorf("unexpected method %s", method)
					return nil
				}
			})
			for _, enabled := range []bool{false, false, true, true} {
				accounts, err := c.AccountAccesses(t.Context(), []string{"a"})
				if err != nil {
					t.Fatal(err)
				}
				if err := c.SetAccountEnabled(t.Context(), accounts["a"], enabled); err != nil {
					t.Fatal(err)
				}
			}
			if writes != 2 {
				t.Fatalf("writes=%d", writes)
			}
		})
	}
}

func TestMailboxAccessPolicyDrift(t *testing.T) {
	for _, tc := range []struct{ name, role, permissions string }{
		{"admin", "Admin", `{"@type":"Inherit"}`},
		{"custom role", "Custom", `{"@type":"Inherit"}`},
		{"unknown", "User", `null`},
		{"unexpected field", "User", `{"@type":"Inherit","extra":true}`},
		{"replace", "User", `{"@type":"Replace","enabledPermissions":{}}`},
		{"additional grant", "User", `{"@type":"Merge","enabledPermissions":{"impersonate":true},"disabledPermissions":{"authenticate":true,"emailSend":true,"emailReceive":true}}`},
		{"partial", "User", `{"@type":"Merge","disabledPermissions":{"authenticate":true}}`},
		{"extra denial", "User", `{"@type":"Merge","disabledPermissions":{"authenticate":true,"emailSend":true,"emailReceive":true,"jmap":true}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := snapshotClient(t, func(method string, _ json.RawMessage) any {
				if method != "x:Account/get" {
					t.Errorf("unexpected %s", method)
				}
				return json.RawMessage(`{"list":[{"id":"a","@type":"User","domainId":"d","emailAddress":"a@example.org","roles":{"@type":"` + tc.role + `"},"permissions":` + tc.permissions + `}]}`)
			})
			accounts, err := c.AccountAccesses(t.Context(), []string{"a"})
			if err != nil {
				t.Fatal(err)
			}
			for _, enabled := range []bool{true, false} {
				if err := c.SetAccountEnabled(t.Context(), accounts["a"], enabled); !errors.Is(err, ErrMailboxPolicy) {
					t.Fatal(err)
				}
			}
		})
	}
}

func TestMailboxAccessUnconfirmed(t *testing.T) {
	for _, tc := range []struct {
		name string
		want error
	}{
		{"replaced", ErrConflict}, {"rejected", ErrInvalidRequest}, {"no confirmation", ErrAccessUnconfirmed},
		{"ignored", ErrAccessUnconfirmed}, {"incomplete", ErrAccessUnconfirmed}, {"identity changed", ErrAccessUnconfirmed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reads := 0
			c := snapshotClient(t, func(method string, _ json.RawMessage) any {
				if method == "x:Account/set" {
					switch tc.name {
					case "replaced":
						t.Error("updated a different account")
					case "no confirmation":
						return json.RawMessage(`{}`)
					case "rejected":
						return json.RawMessage(`{"notUpdated":{"a":{"type":"invalidProperties"}}}`)
					}
					return json.RawMessage(`{"updated":{"a":null}}`)
				}
				reads++
				row := `{"list":[{"id":"a","@type":"User","domainId":"d","emailAddress":"a@example.org","roles":{"@type":"User"},"permissions":{"@type":"Inherit"}}]}`
				if reads >= 2 && tc.name == "replaced" || reads == 3 && tc.name == "identity changed" {
					row = strings.Replace(row, "a@example.org", "other@example.org", 1)
				}
				if reads == 3 && tc.name == "incomplete" {
					row = `{"list":[]}`
				}
				return json.RawMessage(row)
			})
			accounts, err := c.AccountAccesses(t.Context(), []string{"a"})
			if err != nil {
				t.Fatal(err)
			}
			if err := c.SetAccountEnabled(t.Context(), accounts["a"], false); !errors.Is(err, tc.want) {
				t.Fatalf("got %v, want %v", err, tc.want)
			}
		})
	}
}
