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
var ErrInvalidRequest = errors.New("Stalwart rejected request")
var ErrIncompleteSnapshot = errors.New("Stalwart returned an incomplete or inconsistent snapshot")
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
		return fmt.Errorf("%w: %s: %s", ErrInvalidRequest, method, problem.Type)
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
	return client.sendUpdate(ctx, entity, id, "", values)
}

func (client *Client) updateIfInState(ctx context.Context, entity, id, ifInState string, values map[string]any) error {
	if ifInState == "" {
		return ErrIncompleteSnapshot
	}
	return client.sendUpdate(ctx, entity, id, ifInState, values)
}

func (client *Client) sendUpdate(ctx context.Context, entity, id, ifInState string, values map[string]any) error {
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
	var state string
	var total *int
	seen := map[string]bool{}
	for {
		args := map[string]any{"position": len(ids), "limit": 128, "calculateTotal": true}
		if len(filter) > 0 {
			args["filter"] = filter
		}
		var result struct {
			IDs        []string
			Position   int
			QueryState string
			Total      *int
			Limit      *int
		}
		if err := client.call(ctx, "x:"+entity+"/query", args, &result); err != nil {
			return nil, err
		}
		if result.IDs == nil || result.Position != len(ids) || len(ids) > 0 && state != result.QueryState {
			return nil, ErrIncompleteSnapshot
		}
		state = result.QueryState
		if result.Total != nil {
			if *result.Total < 0 || total != nil && *total != *result.Total {
				return nil, ErrIncompleteSnapshot
			}
			total = result.Total
		}
		for _, id := range result.IDs {
			if strings.TrimSpace(id) == "" || seen[id] {
				return nil, ErrIncompleteSnapshot
			}
			seen[id] = true
		}
		ids = append(ids, result.IDs...)
		// The server may silently cap pages below the requested limit.
		switch {
		case total != nil:
			if len(ids) == *total {
				return ids, nil
			}
			if len(ids) > *total || len(result.IDs) == 0 {
				return nil, ErrIncompleteSnapshot
			}
		case len(result.IDs) == 0 || result.Limit != nil && len(result.IDs) < *result.Limit:
			return ids, nil
		}
	}
}

type wireID struct {
	ID string `json:"id"`
}

func (w wireID) objectID() string { return w.ID }

type identified interface{ objectID() string }

type getResponse[T any] struct {
	List     []T
	NotFound []string
	State    string
}

// Only an explicit point lookup may interpret a missing ID as a deletion.
func getOne[T identified](ctx context.Context, client *Client, entity, id string, properties []string) (T, error) {
	var zero T
	var out getResponse[T]
	if err := client.call(ctx, "x:"+entity+"/get", map[string]any{"ids": []string{id}, "properties": properties}, &out); err != nil {
		return zero, err
	}
	if len(out.List) == 0 && (len(out.NotFound) == 0 || slices.Equal(out.NotFound, []string{id})) {
		return zero, ErrNotFound
	}
	if len(out.NotFound) != 0 || len(out.List) != 1 || out.List[0].objectID() != id {
		return zero, ErrIncompleteSnapshot
	}
	return out.List[0], nil
}

func getMany[T identified](ctx context.Context, client *Client, entity string, ids, properties []string) ([]T, error) {
	rows, _, err := getManyWithState[T](ctx, client, entity, ids, properties)
	return rows, err
}

func getManyWithState[T identified](ctx context.Context, client *Client, entity string, ids, properties []string) ([]T, string, error) {
	var result []T
	var state string
	for page := range slices.Chunk(ids, 32) {
		var out getResponse[T]
		if err := client.call(ctx, "x:"+entity+"/get", map[string]any{"ids": page, "properties": properties}, &out); err != nil {
			return nil, "", err
		}
		if len(result) > 0 && state != out.State {
			return nil, "", errors.Join(ErrIncompleteSnapshot, ErrConflict)
		}
		state = out.State
		if len(out.NotFound) != 0 || len(out.List) != len(page) {
			return nil, "", ErrIncompleteSnapshot
		}
		pending := make(map[string]bool, len(page))
		for _, id := range page {
			pending[id] = true
		}
		for _, row := range out.List {
			if !pending[row.objectID()] {
				return nil, "", ErrIncompleteSnapshot
			}
			delete(pending, row.objectID())
		}
		result = append(result, out.List...)
	}
	return result, state, nil
}
