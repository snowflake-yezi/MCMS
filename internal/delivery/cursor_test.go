package delivery

import (
	"encoding/base64"
	"strings"
	"testing"
	"time"
)

func TestCursorRoundTrip(t *testing.T) {
	for _, direction := range []string{"inbound", "outbound"} {
		want := Cursor{time.Now().UTC(), direction, "邮箱", strings.Repeat("a", 512)}
		got, err := Parse(want.Encode())
		if err != nil || got == nil || *got != want {
			t.Fatalf("got %v, %v; want %v", got, err, want)
		}
	}
	if got, err := Parse(""); got != nil || err != nil {
		t.Fatal(got, err)
	}
}

func TestCursorRejectsInvalidFields(t *testing.T) {
	valid := Cursor{time.Now().UTC(), "inbound", "box", "id"}
	for name, mutate := range map[string]func(*Cursor){
		"direction":      func(c *Cursor) { c.Direction = "sideways" },
		"zero timestamp": func(c *Cursor) { c.Timestamp = time.Time{} },
		"NUL mailbox":    func(c *Cursor) { c.Mailbox += "\x00" },
		"NUL id":         func(c *Cursor) { c.ID += "\x00" },
		"long mailbox":   func(c *Cursor) { c.Mailbox = strings.Repeat("a", 513) },
		"long id":        func(c *Cursor) { c.ID = strings.Repeat("a", 513) },
	} {
		t.Run(name, func(t *testing.T) {
			c := valid
			mutate(&c)
			if _, err := Parse(c.Encode()); err == nil {
				t.Fatal("accepted invalid cursor")
			}
		})
	}
	for _, raw := range []string{"!!!", base64.RawURLEncoding.EncodeToString([]byte("[")), base64.RawURLEncoding.EncodeToString([]byte(`{"direction":"inbound","mailbox":"box","id":"id"}`))} {
		if _, err := Parse(raw); err == nil {
			t.Fatal("accepted", raw)
		}
	}
}
