// Package delivery defines the ordering shared by the two delivery log sources.
package delivery

import (
	"cmp"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"time"
)

type Cursor struct {
	Timestamp time.Time `json:"timestamp"`
	Direction string    `json:"direction"`
	Mailbox   string    `json:"mailbox"`
	ID        string    `json:"id"`
}

func (c Cursor) Encode() string {
	b, _ := json.Marshal(c)
	return base64.RawURLEncoding.EncodeToString(b)
}
func Parse(s string) (*Cursor, error) {
	if s == "" {
		return nil, nil
	}
	var c Cursor
	b, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil || json.Unmarshal(b, &c) != nil || c.Timestamp.IsZero() || !validCursorField(c.Mailbox) || !validCursorField(c.ID) || (c.Direction != "inbound" && c.Direction != "outbound") {
		return nil, errors.New("cursor 无效")
	}
	return &c, nil
}
func validCursorField(value string) bool {
	return len(value) > 0 && len(value) <= 512 && !strings.ContainsRune(value, 0)
}

func Compare(a, b Cursor) int {
	return cmp.Or(b.Timestamp.Compare(a.Timestamp), cmp.Compare(b.Direction, a.Direction), cmp.Compare(a.Mailbox, b.Mailbox), cmp.Compare(a.ID, b.ID))
}
