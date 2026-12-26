package domaincore

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"strings"
)

var ErrMailboxPolicy = errors.New("account has an unmanaged role or permission policy")
var ErrAccessUnconfirmed = errors.New("Stalwart mailbox permission change not confirmed")

type AccountAccess struct {
	ID, DomainID, EmailAddress string
	Inherited, Suspended       bool
	state                      string
}

type accessWire struct {
	wireID
	Type         string                     `json:"@type"`
	DomainID     string                     `json:"domainId"`
	EmailAddress string                     `json:"emailAddress"`
	Roles        map[string]json.RawMessage `json:"roles"`
	Permissions  map[string]json.RawMessage `json:"permissions"`
}

func suspendedPermissions() map[string]bool {
	return map[string]bool{"authenticate": true, "emailSend": true, "emailReceive": true}
}

func (row accessWire) access(state string) AccountAccess {
	a := AccountAccess{ID: row.ID, DomainID: row.DomainID, EmailAddress: strings.ToLower(row.EmailAddress), state: state}
	if row.Type != "User" || len(row.Roles) != 1 || string(row.Roles["@type"]) != `"User"` {
		return a
	}
	p := row.Permissions
	switch string(p["@type"]) {
	case `"Inherit"`:
		a.Inherited = len(p) == 1
	case `"Merge"`:
		var enabled, disabled map[string]bool
		if raw, ok := p["enabledPermissions"]; ok {
			if len(p) != 3 || json.Unmarshal(raw, &enabled) != nil || enabled == nil || len(enabled) > 0 {
				return a
			}
		} else if len(p) != 2 {
			return a
		}
		a.Suspended = json.Unmarshal(p["disabledPermissions"], &disabled) == nil && maps.Equal(disabled, suspendedPermissions())
	}
	return a
}

func (client *Client) AccountAccesses(ctx context.Context, ids []string) (map[string]AccountAccess, error) {
	rows, state, err := getManyWithState[accessWire](ctx, client, "Account", ids, []string{"id", "@type", "domainId", "emailAddress", "roles", "permissions"})
	if err != nil {
		return nil, err
	}
	result := make(map[string]AccountAccess, len(rows))
	for _, row := range rows {
		if row.ID == "" || row.EmailAddress == "" || row.DomainID == "" || row.Type == "" {
			return nil, ErrIncompleteSnapshot
		}
		result[row.ID] = row.access(state)
	}
	return result, nil
}

func (client *Client) SetAccountEnabled(ctx context.Context, expected AccountAccess, enabled bool) error {
	if expected.ID == "" || expected.DomainID == "" || expected.EmailAddress == "" {
		return ErrInvalidRequest
	}
	if !expected.Inherited && !expected.Suspended {
		return ErrMailboxPolicy
	}
	current, err := client.AccountAccesses(ctx, []string{expected.ID})
	if err != nil {
		return err
	}
	if current[expected.ID] != expected {
		return ErrConflict
	}
	if expected.Inherited == enabled {
		return nil
	}
	policy := map[string]any{"@type": "Inherit"}
	if !enabled {
		policy = map[string]any{"@type": "Merge", "enabledPermissions": map[string]bool{}, "disabledPermissions": suspendedPermissions()}
	}
	if err := client.sendUpdate(ctx, "Account", expected.ID, expected.state, map[string]any{"permissions": policy}); err != nil {
		if errors.Is(err, ErrConflict) || errors.Is(err, ErrInvalidRequest) || errors.Is(err, ErrNotFound) {
			return err
		}
		return errors.Join(ErrAccessUnconfirmed, err)
	}
	after, err := client.AccountAccesses(ctx, []string{expected.ID})
	if err != nil {
		return errors.Join(ErrAccessUnconfirmed, err)
	}
	got := after[expected.ID]
	if got.DomainID != expected.DomainID || got.EmailAddress != expected.EmailAddress || got.Inherited != enabled || got.Suspended == enabled {
		return ErrAccessUnconfirmed
	}
	return nil
}
