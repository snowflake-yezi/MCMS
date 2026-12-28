package domaincore

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"net"
	"slices"
	"strconv"
	"strings"
)

type domainWire struct {
	wireID
	Name, CatchAllAddress, DNSZoneFile string
	Enable                             bool
}

func (row domainWire) view() Domain {
	return Domain{ID: row.ID, Name: row.Name, CatchAll: row.CatchAllAddress, Enabled: row.Enable, DKIM: []DKIMKey{}, Records: []Record{}}
}

func (client *Client) List(ctx context.Context) ([]Domain, error) {
	ids, err := client.query(ctx, "Domain", nil)
	if err != nil {
		return nil, err
	}
	rows, err := getMany[domainWire](ctx, client, "Domain", ids, []string{"id", "name", "enable", "catchAllAddress"})
	if err != nil {
		return nil, err
	}
	result := make([]Domain, 0, len(rows))
	for _, row := range rows {
		result = append(result, row.view())
	}
	slices.SortFunc(result, func(left, right Domain) int { return strings.Compare(left.Name, right.Name) })
	return result, nil
}

func (client *Client) Get(ctx context.Context, id string) (Domain, error) {
	row, err := getOne[domainWire](ctx, client, "Domain", id, []string{"id", "name", "enable", "catchAllAddress", "dnsZoneFile"})
	if err != nil {
		return Domain{}, err
	}
	result := row.view()
	result.Records, err = parseZone(row.DNSZoneFile)
	if err != nil {
		return Domain{}, err
	}
	ids, err := client.query(ctx, "DkimSignature", map[string]string{"domainId": id})
	if err != nil {
		return Domain{}, err
	}
	type signature struct {
		wireID
		Selector, DomainID, PublicKey, Stage string
	}
	keys, err := getMany[signature](ctx, client, "DkimSignature", ids, []string{"id", "domainId", "selector", "publicKey", "stage"})
	if err != nil {
		return Domain{}, err
	}
	for _, key := range keys {
		if key.DomainID != id {
			return Domain{}, ErrIncompleteSnapshot
		}
		result.DKIM = append(result.DKIM, DKIMKey{ID: key.ID, Selector: key.Selector, PublicKey: key.PublicKey, Stage: key.Stage, Active: key.Stage == "active"})
	}
	slices.SortFunc(result.DKIM, func(left, right DKIMKey) int { return strings.Compare(left.Selector, right.Selector) })
	return result, nil
}

func (client *Client) Create(ctx context.Context, name string) (Domain, error) {
	name = strings.ToLower(strings.TrimSuffix(strings.TrimSpace(name), "."))
	if !validName(name) {
		return Domain{}, errors.New("invalid hosted domain")
	}
	id, err := client.create(ctx, "Domain", map[string]any{"name": name, "enable": true, "dkimManagement": map[string]string{"@type": "Manual"}, "dnsManagement": map[string]string{"@type": "Manual"}, "certificateManagement": map[string]string{"@type": "Manual"}})
	if err != nil {
		return Domain{}, err
	}
	return client.generate(ctx, id, "active")
}

func validName(name string) bool {
	if len(name) > 253 || !strings.Contains(name, ".") {
		return false
	}
	for _, label := range strings.Split(name, ".") {
		if len(label) == 0 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for _, ch := range label {
			if (ch < 'a' || ch > 'z') && (ch < '0' || ch > '9') && ch != '-' {
				return false
			}
		}
	}
	return true
}

func (client *Client) generate(ctx context.Context, id, stage string) (Domain, error) {
	private, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		return Domain{}, err
	}
	var nonce [8]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return Domain{}, err
	}
	selector := "mcms-" + hex.EncodeToString(nonce[:])
	raw := pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(private)})
	keyID, err := client.create(ctx, "DkimSignature", map[string]any{"@type": "Dkim1RsaSha256", "domainId": id, "selector": selector, "stage": stage, "privateKey": map[string]string{"@type": "Text", "secret": string(raw)}})
	if err != nil {
		return Domain{ID: id}, err
	}
	stored, err := client.Get(ctx, id)
	if err != nil {
		return Domain{ID: id}, err
	}
	for _, key := range stored.DKIM {
		if key.ID == keyID && key.Stage == stage && key.Selector == selector && equalPublic(key.PublicKey, &private.PublicKey) {
			for _, record := range stored.Records {
				if strings.EqualFold(record.Name, key.Selector+"._domainkey."+stored.Name) && record.Type == "TXT" && publishedKey(record.Value, key.PublicKey) {
					return stored, nil
				}
			}
		}
	}
	return stored, errors.New("Stalwart DKIM public key or DNS record did not match the generated key")
}

func equalPublic(encoded string, want *rsa.PublicKey) bool {
	raw, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		return false
	}
	if public, err := x509.ParsePKCS1PublicKey(raw); err == nil {
		return public.Equal(want)
	}
	public, err := x509.ParsePKIXPublicKey(raw)
	if err != nil {
		return false
	}
	typed, ok := public.(*rsa.PublicKey)
	return ok && typed.Equal(want)
}

func publishedKey(record, want string) bool {
	var key string
	for _, tag := range strings.Split(record, ";") {
		name, value, ok := strings.Cut(strings.TrimSpace(tag), "=")
		if !ok {
			continue
		}
		if strings.EqualFold(strings.TrimSpace(name), "p") {
			if key != "" {
				return false
			}
			key = strings.Join(strings.Fields(value), "")
		}
	}
	return want != "" && key == want
}

func (client *Client) RotateDKIM(ctx context.Context, id string) (Domain, error) {
	client.rotation.Lock()
	defer client.rotation.Unlock()
	domain, err := client.Get(ctx, id)
	if err != nil {
		return Domain{}, err
	}
	var pending DKIMKey
	var active []DKIMKey
	for _, key := range domain.DKIM {
		if key.Stage == "pending" && strings.HasPrefix(key.Selector, "mcms-") {
			pending = key
		}
		if key.Active {
			active = append(active, key)
		}
	}
	if pending.ID == "" {
		stage := "pending"
		if len(active) == 0 {
			stage = "active"
		}
		return client.generate(ctx, id, stage)
	}
	lookup := client.lookupTXT
	if lookup == nil {
		lookup = net.DefaultResolver.LookupTXT
	}
	txt, err := lookup(ctx, pending.Selector+"._domainkey."+domain.Name+".")
	if err != nil {
		return domain, ErrDKIMPending
	}
	if !slices.ContainsFunc(txt, func(value string) bool { return publishedKey(value, pending.PublicKey) }) {
		return domain, ErrDKIMPending
	}
	if err := client.update(ctx, "DkimSignature", pending.ID, map[string]any{"stage": "active"}); err != nil {
		return domain, err
	}
	for _, key := range active {
		if strings.HasPrefix(key.Selector, "mcms-") {
			if err := client.update(ctx, "DkimSignature", key.ID, map[string]any{"stage": "retiring", "nextTransitionAt": nil}); err != nil {
				return domain, err
			}
		}
	}
	return client.Get(ctx, id)
}

func (client *Client) SetEnabled(ctx context.Context, id string, enabled bool) error {
	return client.update(ctx, "Domain", id, map[string]any{"enable": enabled})
}

func (client *Client) SetCatchAll(ctx context.Context, id, address string) error {
	var destination any
	if address != "" {
		local, name, ok := strings.Cut(strings.ToLower(address), "@")
		if !ok || !validLocal(local) || !validName(name) {
			return errors.New("invalid catch-all destination")
		}
		destination = strings.ToLower(address)
	}
	return client.update(ctx, "Domain", id, map[string]any{"catchAllAddress": destination})
}

func (client *Client) CreateMailbox(ctx context.Context, domainID, local, password string) (string, error) {
	local = strings.ToLower(local)
	if domainID == "" || !validLocal(local) || password == "" {
		return "", errors.New("invalid mailbox details")
	}
	return client.create(ctx, "Account", mailboxCreateValues(domainID, local, password))
}

func mailboxCreateValues(domainID, local, password string) map[string]any {
	values := passwordUpdate(password)
	values["@type"] = "User"
	values["domainId"] = domainID
	values["name"] = local
	return values
}

func (client *Client) ResetMailboxPassword(ctx context.Context, accountID, password string) error {
	if accountID == "" || password == "" {
		return ErrInvalidRequest
	}
	return client.update(ctx, "Account", accountID, passwordUpdate(password))
}

func (client *Client) ResetMailboxPasswordIfInState(ctx context.Context, accountID, ifInState, password string) error {
	if accountID == "" || password == "" {
		return ErrInvalidRequest
	}
	return client.updateIfInState(ctx, "Account", accountID, ifInState, passwordUpdate(password))
}

func passwordUpdate(password string) map[string]any {
	return map[string]any{
		"credentials": map[string]any{
			"0": map[string]string{"@type": "Password", "secret": password},
		},
	}
}

func (client *Client) SetMailboxAliases(ctx context.Context, accountID string, aliases []AliasInfo) error {
	values, err := aliasUpdate(accountID, aliases)
	if err != nil {
		return err
	}
	return client.update(ctx, "Account", accountID, values)
}

func (client *Client) SetMailboxAliasesIfInState(ctx context.Context, accountID, ifInState string, aliases []AliasInfo) error {
	values, err := aliasUpdate(accountID, aliases)
	if err != nil {
		return err
	}
	return client.updateIfInState(ctx, "Account", accountID, ifInState, values)
}

func aliasUpdate(accountID string, aliases []AliasInfo) (map[string]any, error) {
	if accountID == "" {
		return nil, errors.New("invalid account id")
	}
	wire := make(map[string]any, len(aliases))
	for i, item := range aliases {
		local := strings.ToLower(strings.TrimSpace(item.Name))
		if item.DomainID == "" || !validLocal(local) {
			return nil, errors.New("invalid alias entry")
		}
		entry := map[string]any{
			"name":     local,
			"domainId": item.DomainID,
			"enable":   item.Enable,
		}
		if desc := strings.TrimSpace(item.Description); desc != "" {
			entry["description"] = desc
		}
		wire[strconv.Itoa(i)] = entry
	}
	return map[string]any{"aliases": wire}, nil
}

func (client *Client) UpdateMailboxSettings(ctx context.Context, accountID string, quotaBytes *int64, description *string) error {
	if accountID == "" {
		return errors.New("invalid account id")
	}
	patch := map[string]any{}
	if quotaBytes != nil {
		if *quotaBytes <= 0 {
			patch["quotas"] = map[string]any{}
		} else {
			patch["quotas"] = map[string]any{"maxDiskQuota": *quotaBytes}
		}
	}
	if description != nil {
		desc := strings.TrimSpace(*description)
		if desc == "" {
			patch["description"] = nil
		} else {
			patch["description"] = desc
		}
	}
	if len(patch) == 0 {
		return nil
	}
	return client.update(ctx, "Account", accountID, patch)
}

func (client *Client) DeleteMailbox(ctx context.Context, accountID string) error {
	if accountID == "" {
		return errors.New("invalid account id")
	}
	return client.destroy(ctx, "Account", accountID)
}

func validLocal(local string) bool {
	if len(local) == 0 || len(local) > 64 || local[0] == '.' || local[len(local)-1] == '.' || strings.Contains(local, "..") {
		return false
	}
	for _, char := range local {
		if (char < 'a' || char > 'z') && (char < '0' || char > '9') && !strings.ContainsRune(".!#$%&'*+-/=?^_`{|}~", char) {
			return false
		}
	}
	return true
}

func (client *Client) ListAccounts(ctx context.Context, domainID string) ([]AccountInfo, error) {
	values, _, err := client.ListAccountsWithState(ctx, domainID)
	return values, err
}

func (client *Client) ListAccountsWithState(ctx context.Context, domainID string) ([]AccountInfo, string, error) {
	ids, err := client.query(ctx, "Account", map[string]string{"domainId": domainID})
	if err != nil {
		return nil, "", err
	}
	type wireAlias struct {
		Name        string  `json:"name"`
		DomainID    string  `json:"domainId"`
		Enable      bool    `json:"enable"`
		Description *string `json:"description"`
	}
	type account struct {
		wireID
		Type          string               `json:"@type"`
		DomainID      string               `json:"domainId"`
		EmailAddress  string               `json:"emailAddress"`
		Description   *string              `json:"description"`
		UsedDiskQuota int64                `json:"usedDiskQuota"`
		Quotas        map[string]int64     `json:"quotas"`
		Aliases       map[string]wireAlias `json:"aliases"`
	}
	rows, state, err := getManyWithState[account](ctx, client, "Account", ids, []string{"id", "@type", "domainId", "emailAddress", "description", "usedDiskQuota", "quotas", "aliases"})
	if err != nil {
		return nil, "", err
	}
	values := make([]AccountInfo, 0, len(rows))
	seen := make(map[string]bool, len(rows))
	for _, row := range rows {
		if row.Type == "" {
			return nil, "", ErrIncompleteSnapshot
		}
		if row.Type != "User" {
			continue
		}
		address := strings.ToLower(strings.TrimSpace(row.EmailAddress))
		if row.DomainID != domainID || address == "" || seen[address] {
			return nil, "", ErrIncompleteSnapshot
		}
		seen[address] = true
		aliases := make([]AliasInfo, 0, len(row.Aliases))
		for _, item := range row.Aliases {
			desc := ""
			if item.Description != nil {
				desc = *item.Description
			}
			aliases = append(aliases, AliasInfo{
				Name:        strings.ToLower(item.Name),
				DomainID:    item.DomainID,
				Enable:      item.Enable,
				Description: desc,
			})
		}
		slices.SortFunc(aliases, func(a, b AliasInfo) int {
			if c := strings.Compare(a.DomainID, b.DomainID); c != 0 {
				return c
			}
			return strings.Compare(a.Name, b.Name)
		})
		acctDesc := ""
		if row.Description != nil {
			acctDesc = *row.Description
		}
		values = append(values, AccountInfo{
			ID:            row.ID,
			DomainID:      row.DomainID,
			EmailAddress:  address,
			Description:   acctDesc,
			UsedDiskQuota: row.UsedDiskQuota,
			QuotaBytes:    row.Quotas["maxDiskQuota"],
			Aliases:       aliases,
		})
	}
	slices.SortFunc(values, func(a, b AccountInfo) int { return strings.Compare(a.EmailAddress, b.EmailAddress) })
	return values, state, nil
}

func (client *Client) ListMailboxes(ctx context.Context, domainID string) ([]string, error) {
	accounts, err := client.ListAccounts(ctx, domainID)
	if err != nil {
		return nil, err
	}
	values := make([]string, 0, len(accounts))
	for _, row := range accounts {
		values = append(values, row.EmailAddress)
	}
	return values, nil
}

var ErrDomainInUse = errors.New("domain referenced by an account or alias")
var ErrDKIMMutation = errors.New("domain deletion incomplete after DKIM removal was attempted")

// Include every account type and aliases on accounts in other domains. The
// domainId query filter alone cannot find those cross-domain references.
func (client *Client) checkDomainUnused(ctx context.Context, id string) error {
	ids, err := client.query(ctx, "Account", nil)
	if err != nil {
		return err
	}
	type reference struct{ DomainID string }
	type principal struct {
		wireID
		DomainID string
		Aliases  map[string]reference
	}
	accounts, err := getMany[principal](ctx, client, "Account", ids, []string{"id", "domainId", "aliases"})
	if err != nil {
		return err
	}
	for _, a := range accounts {
		if a.DomainID == id {
			return ErrDomainInUse
		}
		for _, alias := range a.Aliases {
			if alias.DomainID == id {
				return ErrDomainInUse
			}
		}
	}
	return nil
}

func (client *Client) DeleteDomain(ctx context.Context, id string) error {
	return client.DeleteDomainGuarded(ctx, id, nil)
}

// DeleteDomainGuarded runs beforeDestroy after dependency checks and before
// the first destructive request, while still excluding DKIM rotation.
func (client *Client) DeleteDomainGuarded(ctx context.Context, id string, beforeDestroy func() error) error {
	client.rotation.Lock()
	defer client.rotation.Unlock()
	if err := client.checkDomainUnused(ctx, id); err != nil {
		return err
	}
	dkimIDs, err := client.query(ctx, "DkimSignature", map[string]string{"domainId": id})
	if err != nil {
		return err
	}
	if beforeDestroy != nil {
		if err := beforeDestroy(); err != nil {
			return err
		}
	}
	if len(dkimIDs) == 0 {
		return client.destroy(ctx, "Domain", id)
	}
	if err := client.destroyMany(ctx, "DkimSignature", dkimIDs); err != nil {
		return errors.Join(ErrDKIMMutation, err)
	}
	if err := client.destroy(ctx, "Domain", id); err != nil {
		return errors.Join(ErrDKIMMutation, err)
	}
	return nil
}

func (client *Client) GetAccountUsage(ctx context.Context, accountID string) (int64, int64, error) {
	type usage struct {
		wireID
		Used   int64            `json:"usedDiskQuota"`
		Quotas map[string]int64 `json:"quotas"`
	}
	row, err := getOne[usage](ctx, client, "Account", accountID, []string{"id", "usedDiskQuota", "quotas"})
	if err != nil {
		return 0, 0, err
	}
	return row.Used, row.Quotas["maxDiskQuota"], nil
}
