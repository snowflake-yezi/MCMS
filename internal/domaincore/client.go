package domaincore

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"
)

var ErrNotFound = errors.New("Stalwart object not found")
var ErrConflict = errors.New("Stalwart object already exists or was modified")
var ErrDKIMPending = errors.New("publish the pending DKIM TXT before activation")

type Client struct {
	endpoint, user, password string
	http                     *http.Client
	rotation                 sync.Mutex
	lookupTXT                func(context.Context, string) ([]string, error)
}

type Domain struct {
	ID, Name, CatchAll string
	Enabled            bool
	DKIM               []DKIMKey
	Records            []Record
}

type DKIMKey struct {
	ID, Selector, PublicKey, Stage string
	Active                         bool
}

type AliasInfo struct {
	Name        string `json:"name"`
	DomainID    string `json:"domainId"`
	Enable      bool   `json:"enable"`
	Description string `json:"description,omitempty"`
}

type AccountInfo struct {
	ID            string
	DomainID      string
	EmailAddress  string
	Description   string
	UsedDiskQuota int64
	QuotaBytes    int64
	Aliases       []AliasInfo
}

type Record struct{ Type, Name, Value string }

func New(jmapURL, username, password string) (*Client, error) {
	endpoint, err := url.Parse(jmapURL)
	if err != nil || endpoint.Hostname() == "" || endpoint.User != nil || endpoint.RawQuery != "" || endpoint.Fragment != "" || strings.Contains(username, ":") || username == "" || password == "" {
		return nil, errors.New("invalid Stalwart management configuration")
	}
	addr, _ := netip.ParseAddr(endpoint.Hostname())
	if endpoint.Scheme != "https" && !(endpoint.Scheme == "http" && (addr.IsLoopback() || endpoint.Hostname() == "localhost")) {
		return nil, errors.New("management credentials require HTTPS or loopback")
	}
	if endpoint.Path == "" || endpoint.Path == "/" || endpoint.Path == "/.well-known/jmap" || endpoint.Path == "/jmap/session" {
		endpoint.Path = "/jmap/"
	}
	return &Client{endpoint: endpoint.String(), user: username, password: password, http: &http.Client{Timeout: 20 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}, nil
}

func (client *Client) call(ctx context.Context, method string, params any, result any) error {
	payload, err := json.Marshal(map[string]any{"using": []string{"urn:ietf:params:jmap:core", "urn:stalwart:jmap"}, "methodCalls": [][3]any{{method, params, "mcms"}}})
	if err != nil {
		return err
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, client.endpoint, bytes.NewReader(payload))
	if err != nil {
		return err
	}
	request.SetBasicAuth(client.user, client.password)
	request.Header.Set("Content-Type", "application/json")
	response, err := client.http.Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("%s HTTP %d", method, response.StatusCode)
	}
	var out struct {
		Responses [][]json.RawMessage `json:"methodResponses"`
	}
	if err := json.NewDecoder(io.LimitReader(response.Body, 12<<20)).Decode(&out); err != nil {
		return fmt.Errorf("%s: invalid response", method)
	}
	if len(out.Responses) != 1 || len(out.Responses[0]) != 3 {
		return errors.New("incomplete JMAP response")
	}
	entry := out.Responses[0]
	var got, callID string
	if json.Unmarshal(entry[0], &got) != nil || json.Unmarshal(entry[2], &callID) != nil || callID != "mcms" {
		return errors.New("unexpected JMAP response")
	}
	if got == "error" {
		var fail failure
		_ = json.Unmarshal(entry[1], &fail)
		return fail.err(method)
	}
	if got != method {
		return errors.New("unexpected JMAP method")
	}
	if json.Unmarshal(entry[1], result) != nil {
		return fmt.Errorf("%s: invalid result", method)
	}
	return nil
}

type failure struct{ Type string }

func (problem failure) err(method string) error {
	switch problem.Type {
	case "notFound":
		return ErrNotFound
	case "alreadyExists", "primaryKeyViolation", "stateMismatch":
		return ErrConflict
	case "invalidProperties", "forbidden", "invalidArguments", "accountReadOnly", "unsupportedFilter", "invalidResultReference":
		return fmt.Errorf("%s: %s", method, problem.Type)
	default:
		return fmt.Errorf("%s rejected by Stalwart", method)
	}
}

func (client *Client) create(ctx context.Context, entity string, values map[string]any) (string, error) {
	method := "x:" + entity + "/set"
	var out struct {
		Created    map[string]struct{ ID string }
		NotCreated map[string]failure
	}
	if err := client.call(ctx, method, map[string]any{"create": map[string]any{"new": values}}, &out); err != nil {
		return "", err
	}
	if problem, ok := out.NotCreated["new"]; ok {
		return "", problem.err(method)
	}
	id := out.Created["new"].ID
	if id == "" {
		return "", errors.New("Stalwart did not confirm creation")
	}
	return id, nil
}

func (client *Client) update(ctx context.Context, entity, id string, values map[string]any) error {
	return client.updateIfInState(ctx, entity, id, "", values)
}

func (client *Client) updateIfInState(ctx context.Context, entity, id, ifInState string, values map[string]any) error {
	method := "x:" + entity + "/set"
	var out struct {
		Updated    map[string]json.RawMessage
		NotUpdated map[string]failure
	}
	args := map[string]any{"update": map[string]any{id: values}}
	if ifInState != "" {
		args["ifInState"] = ifInState
	}
	if err := client.call(ctx, method, args, &out); err != nil {
		return err
	}
	if problem, ok := out.NotUpdated[id]; ok {
		return problem.err(method)
	}
	if _, ok := out.Updated[id]; !ok {
		return errors.New("Stalwart did not confirm update")
	}
	return nil
}

func (client *Client) destroy(ctx context.Context, entity, id string) error {
	return client.destroyMany(ctx, entity, []string{id})
}

func (client *Client) destroyMany(ctx context.Context, entity string, ids []string) error {
	method := "x:" + entity + "/set"
	for page := range slices.Chunk(ids, 32) {
		var out struct {
			Destroyed    []string
			NotDestroyed map[string]failure
		}
		if err := client.call(ctx, method, map[string]any{"destroy": page}, &out); err != nil {
			return err
		}
		for _, id := range page {
			if problem, ok := out.NotDestroyed[id]; ok {
				return problem.err(method)
			}
			if !slices.Contains(out.Destroyed, id) {
				return errors.New("Stalwart did not confirm deletion")
			}
		}
	}
	return nil
}

func (client *Client) query(ctx context.Context, entity string, filter map[string]string) ([]string, error) {
	var ids []string
	for {
		args := map[string]any{"position": len(ids), "limit": 128}
		if len(filter) > 0 {
			args["filter"] = filter
		}
		var result struct {
			IDs      []string
			Position int
		}
		if err := client.call(ctx, "x:"+entity+"/query", args, &result); err != nil {
			return nil, err
		}
		if result.Position != len(ids) {
			return nil, errors.New("unstable Stalwart query position")
		}
		ids = append(ids, result.IDs...)
		if len(result.IDs) < 128 {
			return ids, nil
		}
	}
}

func getMany[T any](ctx context.Context, client *Client, entity string, ids, properties []string) ([]T, error) {
	rows, _, err := getManyWithState[T](ctx, client, entity, ids, properties)
	return rows, err
}

func getManyWithState[T any](ctx context.Context, client *Client, entity string, ids, properties []string) ([]T, string, error) {
	var result []T
	var state string
	for page := range slices.Chunk(ids, 32) {
		var out struct {
			List  []T
			State string
		}
		if err := client.call(ctx, "x:"+entity+"/get", map[string]any{"ids": page, "properties": properties}, &out); err != nil {
			return nil, "", err
		}
		if out.State != "" {
			if state != "" && state != out.State {
				return nil, "", ErrConflict
			}
			state = out.State
		}
		result = append(result, out.List...)
	}
	return result, state, nil
}
