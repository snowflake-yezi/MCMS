package domaincore

import (
	"bytes"
	"context"
	"encoding/json"
	"strconv"
	"strings"
	"unicode/utf8"
)

// MailboxCreate describes a mailbox in the requested domain.
type MailboxCreate struct {
	Local, Password string
}

// MailboxCreateResult holds a confirmed creation or rejection. Its zero value
// means the outcome is unknown, including when the request failed in transit.
type MailboxCreateResult struct {
	AccountID string
	Err       error
}

const mailboxSetMethod = "x:Account/set"

// CreateMailboxes submits 1..50 distinct local parts in one request. Invalid
// input rejects the whole batch before sending. Once sent, results retain input
// order even on error. An error may follow partial writes; do not replay them.
func (client *Client) CreateMailboxes(ctx context.Context, domainID string, inputs []MailboxCreate) ([]MailboxCreateResult, error) {
	if len(inputs) == 0 || len(inputs) > 50 || !validJMAPID(domainID) {
		return nil, ErrInvalidRequest
	}
	create := make(map[string]any, len(inputs))
	seen := make(map[string]bool, len(inputs))
	for i, input := range inputs {
		local := strings.ToLower(input.Local)
		if !validLocal(local) || seen[local] || input.Password == "" || !utf8.ValidString(input.Password) {
			return nil, ErrInvalidRequest
		}
		seen[local] = true
		create[mailboxCreateKey(i)] = mailboxCreateValues(domainID, local, input.Password)
	}

	results := make([]MailboxCreateResult, len(inputs))
	var reply json.RawMessage
	if err := client.call(ctx, mailboxSetMethod, map[string]any{"create": create}, &reply); err != nil {
		return results, err
	}
	err := readMailboxCreates(reply, results)
	return results, err
}

func mailboxCreateKey(i int) string { return "m" + strconv.Itoa(i) }

func validJMAPID(id string) bool {
	if len(id) == 0 || len(id) > 255 {
		return false
	}
	for _, c := range id {
		if (c < 'a' || c > 'z') && (c < 'A' || c > 'Z') && (c < '0' || c > '9') && c != '-' && c != '_' {
			return false
		}
	}
	return true
}

func readMailboxCreates(reply json.RawMessage, results []MailboxCreateResult) error {
	fields, valid := mailboxCreateFields(reply)
	created, createdOK := mailboxCreateFields(fields["created"]...)
	rejected, rejectedOK := mailboxCreateFields(fields["notCreated"]...)
	var err error
	if !valid || !createdOK || !rejectedOK || len(created)+len(rejected) != len(results) {
		err = ErrIncompleteSnapshot
	}

	// Count all claims, even unexpected keys, before confirming either owner
	// of a repeated ID. Map iteration order must never decide who owns it.
	ids := make(map[string]string, len(results))
	counts := make(map[string]int, len(results))
	for key, rows := range created {
		props, ok := mailboxCreateFields(rows...)
		for _, raw := range props["id"] {
			var id string
			if json.Unmarshal(raw, &id) != nil || !validJMAPID(id) {
				continue
			}
			counts[id]++
			if ok {
				ids[key] = id
			}
		}
	}
	for i := range results {
		key := mailboxCreateKey(i)
		_, success := created[key]
		rows, failed := rejected[key]
		switch {
		case success && !failed && counts[ids[key]] == 1:
			results[i].AccountID = ids[key]
		case failed && !success:
			results[i].Err = mailboxCreateRejection(rows)
		}
		if results[i].AccountID == "" && results[i].Err == nil {
			err = ErrIncompleteSnapshot
		}
	}
	return err
}

// Only a recognized per-object rejection is definitive. Never include
// descriptions or validation details, which may echo submitted credentials.
func mailboxCreateRejection(rows []json.RawMessage) error {
	props, ok := mailboxCreateFields(rows...)
	var problem failure
	if !ok || len(props["type"]) != 1 || json.Unmarshal(props["type"][0], &problem.Type) != nil {
		return nil
	}
	switch problem.Type {
	case "alreadyExists", "primaryKeyViolation", "stateMismatch", "notFound",
		"invalidProperties", "forbidden", "invalidArguments", "accountReadOnly", "unsupportedFilter", "invalidResultReference",
		"invalidPatch", "invalidForeignKey", "validationFailed", "overQuota", "tooLarge", "rateLimit":
		return problem.err(mailboxSetMethod)
	default:
		return nil
	}
}

// Keep every occurrence of a field, including duplicate keys that ordinary
// map decoding overwrites. A duplicate invalidates its own confirmation but
// its IDs can still conflict with other entries. Empty maps may be omitted.
func mailboxCreateFields(objects ...json.RawMessage) (map[string][]json.RawMessage, bool) {
	fields := make(map[string][]json.RawMessage)
	valid := len(objects) <= 1
	for _, raw := range objects {
		if bytes.Equal(raw, []byte("null")) {
			continue
		}
		dec := json.NewDecoder(bytes.NewReader(raw))
		if token, err := dec.Token(); err != nil || token != json.Delim('{') {
			valid = false
			continue
		}
		for dec.More() {
			token, err := dec.Token()
			key, ok := token.(string)
			var value json.RawMessage
			if err != nil || !ok || dec.Decode(&value) != nil {
				return nil, false
			}
			if len(fields[key]) != 0 {
				valid = false
			}
			fields[key] = append(fields[key], value)
		}
	}
	return fields, valid
}
