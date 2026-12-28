package stalwart

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/mail"
	"net/url"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const coreCapability = "urn:ietf:params:jmap:core"
const mailCapability = "urn:ietf:params:jmap:mail"
const vacationCapability = "urn:ietf:params:jmap:vacationresponse"
const responseBudget = 32 << 20
const indexBodyBudget = 128 << 10

var ErrResync = errors.New("JMAP change history unavailable")
var errResponseTooLarge = errors.New("JMAP response exceeds the local size limit")

type Folder struct {
	ID, Name, Role, ParentID string
	Total                    int `json:"totalEmails"`
	Unread                   int `json:"unreadEmails"`
}
type Delta struct {
	State                       string
	More                        bool
	Created, Changed, Destroyed []string
}
type Address struct{ Name, Email string }
type Attachment struct {
	BlobID, Name, Type string
	Size               int64
}
type InlinePart struct {
	BlobID, CID, Type string
	Size              int64
}

type Message struct {
	InlineParts                              []InlinePart `json:"-"`
	State                                    string       `json:"-"`
	ReplyTo                                  []Address
	MessageID, InReplyTo, References         []string
	DeliveredTo                              []string
	ID, BlobID, Subject, Preview, Text, HTML string
	From, To, Cc                             []Address
	ReceivedAt                               time.Time
	FolderIDs                                []string
	Seen, Flagged, BodyTruncated             bool
	Attachments                              []Attachment
}
type Update struct {
	IfInState     string
	Seen, Flagged *bool
	FolderID      string
}
type discovery struct {
	Capabilities struct {
		Core struct {
			MaxCalls int `json:"maxCallsInRequest"`
		} `json:"urn:ietf:params:jmap:core"`
	} `json:"capabilities"`
	APIURL      string            `json:"apiUrl"`
	DownloadURL string            `json:"downloadUrl"`
	Primary     map[string]string `json:"primaryAccounts"`
}
type Client struct {
	mailboxUID     string
	accountID      string
	endpoint       *url.URL
	user, password string
	http           *http.Client
	discoveryGate  chan struct{}
	session        *discovery
	expires        time.Time
}

func New(raw, user, password string) (*Client, error) {
	address, err := url.Parse(raw)
	if err != nil || address.Hostname() == "" || address.Scheme != "https" || address.User != nil || address.RawQuery != "" || address.Fragment != "" || user == "" || strings.Contains(user, ":") || password == "" {
		return nil, errors.New("JMAP requires an HTTPS discovery URL and mailbox credentials")
	}
	if address.Path == "" || address.Path == "/" {
		address.Path = "/.well-known/jmap"
	}
	client := &Client{endpoint: address, user: user, password: password, discoveryGate: make(chan struct{}, 1)}
	client.http = &http.Client{Timeout: 60 * time.Second, CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if len(via) > 4 || !client.sameOrigin(req.URL) {
			return errors.New("unexpected JMAP redirect")
		}
		req.SetBasicAuth(user, password)
		return nil
	}}
	return client, nil
}

// Fresh starts discovery without inheriting a prior account incarnation.
func (client *Client) Fresh() *Client {
	return &Client{endpoint: client.endpoint, user: client.user, password: client.password, http: client.http, discoveryGate: make(chan struct{}, 1)}
}

// PinAccount binds a newly constructed client before publication.
func (client *Client) PinAccount(id, uid string) { client.accountID = id; client.mailboxUID = uid }
func (client *Client) MailboxUID() string        { return client.mailboxUID }
func (client *Client) sameOrigin(address *url.URL) bool {
	return address.Scheme == client.endpoint.Scheme && strings.EqualFold(address.Host, client.endpoint.Host) && address.User == nil
}
func (client *Client) request(ctx context.Context, method, endpoint string, data []byte) (*http.Response, error) {
	address, err := client.endpoint.Parse(endpoint)
	if err != nil || !client.sameOrigin(address) {
		return nil, errors.New("unexpected JMAP endpoint")
	}
	request, err := http.NewRequestWithContext(ctx, method, address.String(), bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	request.SetBasicAuth(client.user, client.password)
	if data != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	response, err := client.http.Do(request)
	if err != nil {
		return nil, err
	}
	if response.StatusCode != 200 {
		response.Body.Close()
		return nil, fmt.Errorf("JMAP returned HTTP %d", response.StatusCode)
	}
	return response, nil
}
func (client *Client) discover(ctx context.Context) (discovery, error) {
	select {
	case <-ctx.Done():
		return discovery{}, ctx.Err()
	case client.discoveryGate <- struct{}{}:
		defer func() { <-client.discoveryGate }()
	}
	if client.session != nil && time.Now().Before(client.expires) {
		return *client.session, nil
	}
	var session discovery
	response, err := client.request(ctx, "GET", client.endpoint.String(), nil)
	if err != nil {
		return session, err
	}
	defer response.Body.Close()
	err = json.NewDecoder(io.LimitReader(response.Body, 1<<20)).Decode(&session)
	if err != nil {
		return session, err
	}
	if session.APIURL == "" || session.Primary[mailCapability] == "" || !strings.Contains(session.DownloadURL, "{accountId}") || !strings.Contains(session.DownloadURL, "{blobId}") {
		return session, errors.New("incomplete JMAP session")
	}
	if client.accountID != "" && client.accountID != session.Primary[mailCapability] {
		return discovery{}, errors.New("JMAP account changed")
	}
	client.session = &session
	client.expires = time.Now().Add(3 * time.Minute)
	return session, nil
}
func (client *Client) AccountID(ctx context.Context) (string, error) {
	session, err := client.discover(ctx)
	if err != nil {
		return "", err
	}
	return session.Primary[mailCapability], nil
}

func (client *Client) call(ctx context.Context, method string, args map[string]any, target any) error {
	return client.callUsing(ctx, []string{coreCapability, mailCapability}, method, args, target)
}

func (client *Client) callUsing(ctx context.Context, using []string, method string, args map[string]any, target any) error {
	session, err := client.discover(ctx)
	if err != nil {
		return err
	}
	args["accountId"] = session.Primary[mailCapability]
	calls, err := client.methodCalls(ctx, session.APIURL, using, [][3]any{{method, args, "mcms"}})
	if err != nil {
		return err
	}
	return decodeMethod(calls[0], method, "mcms", session.Primary[mailCapability], target)
}

func (client *Client) methodCalls(ctx context.Context, endpoint string, using []string, methods [][3]any) ([][]json.RawMessage, error) {
	data, err := json.Marshal(map[string]any{"using": using, "methodCalls": methods})
	if err != nil {
		return nil, err
	}
	response, err := client.request(ctx, "POST", endpoint, data)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	var envelope struct {
		Responses [][]json.RawMessage `json:"methodResponses"`
	}
	if err := decodeResponse(response, responseBudget, &envelope); err != nil {
		return nil, err
	}
	if len(envelope.Responses) != len(methods) {
		return nil, errors.New("unexpected JMAP response count")
	}
	return envelope.Responses, nil
}

func decodeMethod(call []json.RawMessage, method, expectedID, accountID string, target any) error {
	if len(call) != 3 {
		return errors.New("unexpected JMAP response")
	}
	var name, invocation string
	if json.Unmarshal(call[0], &name) != nil || json.Unmarshal(call[2], &invocation) != nil || invocation != expectedID {
		return errors.New("unexpected JMAP invocation")
	}
	if name == "error" {
		var problem struct{ Type string }
		_ = json.Unmarshal(call[1], &problem)
		if problem.Type == "cannotCalculateChanges" || problem.Type == "tooManyChanges" {
			return ErrResync
		}
		return fmt.Errorf("%s: %s", method, problem.Type)
	}
	var scope struct{ AccountID string }
	if name != method || json.Unmarshal(call[1], &scope) != nil || scope.AccountID != accountID {
		return errors.New("unexpected JMAP response scope")
	}
	return json.Unmarshal(call[1], target)
}

func decodeResponse(response *http.Response, maximum int64, target any) error {
	if response.ContentLength > maximum {
		return errResponseTooLarge
	}
	payload, err := io.ReadAll(io.LimitReader(response.Body, maximum+1))
	if err != nil {
		return err
	}
	if int64(len(payload)) > maximum {
		return errResponseTooLarge
	}
	return json.Unmarshal(payload, target)
}
func (client *Client) Folders(ctx context.Context) ([]Folder, error) {
	var result struct{ List []Folder }
	err := client.call(ctx, "Mailbox/get", map[string]any{"properties": []string{"id", "name", "role", "parentId", "totalEmails", "unreadEmails"}}, &result)
	return result.List, err
}
func (client *Client) State(ctx context.Context) (string, error) {
	var result struct{ State string }
	err := client.call(ctx, "Email/get", map[string]any{"ids": []string{}, "properties": []string{"id"}}, &result)
	return result.State, err
}

type ListResult struct {
	IDs             []string
	QueryState      string
	Position, Total *int
	Unstable        bool `json:"-"`
}

func (client *Client) ListIDs(ctx context.Context, position, limit int) (ListResult, error) {
	var result ListResult
	err := client.call(ctx, "Email/query", map[string]any{"position": position, "limit": limit, "calculateTotal": true, "sort": []any{map[string]any{"property": "receivedAt", "isAscending": true}}}, &result)
	// Some servers omit total despite calculateTotal. A negative position
	// asks for the last row, whose absolute position gives a finite bound.
	if err == nil && position == 0 && result.Total == nil && len(result.IDs) > 0 {
		var tail ListResult
		err = client.call(ctx, "Email/query", map[string]any{"position": -1, "limit": 1, "sort": []any{map[string]any{"property": "receivedAt", "isAscending": true}}}, &tail)
		if err == nil {
			if tail.Position == nil || *tail.Position < 0 {
				return result, errors.New("missing JMAP tail position")
			}
			total := max(len(result.IDs), *tail.Position+len(tail.IDs))
			result.Total = &total
			result.Unstable = tail.QueryState != result.QueryState
		}
	}
	return result, err
}

// MissingIDs rejects partial or mismatched replies before any index pruning.
func (client *Client) MissingIDs(ctx context.Context, ids []string) ([]string, error) {
	var result struct {
		List     []struct{ ID string }
		NotFound []string
	}
	if err := client.call(ctx, "Email/get", map[string]any{"ids": ids, "properties": []string{"id"}}, &result); err != nil {
		return nil, err
	}
	pending := make(map[string]bool, len(ids))
	for _, id := range ids {
		pending[id] = true
	}
	for _, item := range result.List {
		delete(pending, item.ID)
	}
	for _, id := range result.NotFound {
		delete(pending, id)
	}
	if len(pending) != 0 || len(result.List)+len(result.NotFound) != len(ids) {
		return nil, errors.New("inconsistent JMAP existence response")
	}
	return result.NotFound, nil
}

type changesResult struct {
	OldState, NewState          string
	HasMoreChanges              bool
	Created, Updated, Destroyed []string
}

func (r changesResult) delta() Delta {
	changed := make([]string, 0, len(r.Created)+len(r.Updated))
	changed = append(changed, r.Created...)
	changed = append(changed, r.Updated...)
	return Delta{State: r.NewState, More: r.HasMoreChanges, Created: r.Created, Changed: changed, Destroyed: r.Destroyed}
}

func (client *Client) Changes(ctx context.Context, since string, limit int) (Delta, error) {
	var result changesResult
	err := client.call(ctx, "Email/changes", map[string]any{"sinceState": since, "maxChanges": limit}, &result)
	return result.delta(), err
}

// FolderChanges checks the folder roles and the email cursor for the same
// account in one round trip. A server without multi-call support keeps the
// original single-call path. Do not retry malformed or cross-account replies.
func (client *Client) FolderChanges(ctx context.Context, since string, limit int) ([]Folder, Delta, error) {
	session, err := client.discover(ctx)
	if err != nil {
		return nil, Delta{}, err
	}
	if session.Capabilities.Core.MaxCalls < 2 {
		return nil, Delta{}, errors.ErrUnsupported
	}
	id := session.Primary[mailCapability]
	calls, err := client.methodCalls(ctx, session.APIURL, []string{coreCapability, mailCapability}, [][3]any{
		{"Mailbox/get", map[string]any{"accountId": id, "properties": []string{"id", "role"}}, "folders"},
		{"Email/changes", map[string]any{"accountId": id, "sinceState": since, "maxChanges": limit}, "changes"},
	})
	if err != nil {
		return nil, Delta{}, err
	}
	var folders struct{ List []Folder }
	if err := decodeMethod(calls[0], "Mailbox/get", "folders", id, &folders); err != nil {
		return nil, Delta{}, err
	}
	if folders.List == nil {
		return nil, Delta{}, errors.New("missing JMAP folder list")
	}
	var result changesResult
	if err := decodeMethod(calls[1], "Email/changes", "changes", id, &result); err != nil {
		return folders.List, Delta{}, err
	}
	if result.OldState != since || result.NewState == "" {
		return nil, Delta{}, errors.New("unexpected JMAP change checkpoint")
	}
	return folders.List, result.delta(), nil
}

type part struct {
	CID, Disposition string
	SubParts         []part
	PartID           string `json:"partId"`
	BlobID           string `json:"blobId"`
	Name, Type       string
	Size             int64
}
type email struct {
	BodyStructure                    part
	ReplyTo                          []Address
	MessageID, InReplyTo, References []string
	DeliveredTo                      string `json:"header:Delivered-To:asText"`
	OriginalTo                       string `json:"header:X-Original-To:asText"`
	ID, BlobID, Subject, Preview     string
	ReceivedAt                       time.Time
	From, To, Cc                     []Address
	MailboxIDs, Keywords             map[string]bool
	Attachments, TextBody, HTMLBody  []part
	BodyValues                       map[string]struct {
		Value       string
		IsTruncated bool
	}
}

func (item email) inlineParts() []InlinePart {
	var result []InlinePart
	seen := map[string]bool{}
	var collect func(part)
	collect = func(p part) {
		cid := strings.ToLower(strings.Trim(strings.TrimSpace(p.CID), "<>"))
		if cid != "" && p.BlobID != "" && !seen[cid] {
			result = append(result, InlinePart{p.BlobID, cid, p.Type, p.Size})
			seen[cid] = true
		}
		for _, child := range p.SubParts {
			collect(child)
		}
	}
	for _, p := range item.Attachments {
		collect(p)
	}
	collect(item.BodyStructure)
	return result
}

// NormalizeMessageID returns the bracketed header value, or empty for malformed input.
func NormalizeMessageID(id string) string {
	if strings.HasPrefix(id, "<") && strings.HasSuffix(id, ">") {
		id = id[1 : len(id)-1]
	}
	if id == "" || len(id) > 254 || !utf8.ValidString(id) || strings.ContainsAny(id, "<>") || strings.IndexFunc(id, func(r rune) bool { return unicode.IsControl(r) || unicode.IsSpace(r) }) >= 0 {
		return ""
	}
	return "<" + id + ">"
}

func threadIDs(ids []string) []string {
	out := []string{}
	for _, v := range ids {
		if id := NormalizeMessageID(v); id != "" {
			out = append(out, id)
		}
	}
	return out
}
func (client *Client) fetch(ctx context.Context, ids []string, partBudget, bodyBudget int, properties []string) ([]Message, []string, error) {
	var data struct {
		State    string
		List     []email
		NotFound []string
	}
	if properties == nil {
		properties = []string{"id", "messageId", "blobId", "subject", "preview", "from", "to", "cc", "receivedAt", "mailboxIds", "keywords", "attachments"}
	}
	args := map[string]any{
		"ids":            ids,
		"bodyProperties": []string{"partId", "blobId", "name", "type", "size", "cid", "disposition", "subParts"},
	}
	if partBudget > 0 {
		if bodyBudget > indexBodyBudget {
			properties = append(properties, "bodyStructure")
		}
		properties = append(properties, "textBody", "htmlBody", "bodyValues")
		args["fetchTextBodyValues"] = true
		args["fetchHTMLBodyValues"] = true
		args["maxBodyValueBytes"] = partBudget
	}
	if bodyBudget > indexBodyBudget {
		properties = append(properties, "replyTo", "inReplyTo", "references", "header:Delivered-To:asText", "header:X-Original-To:asText")
	}
	args["properties"] = properties
	err := client.call(ctx, "Email/get", args, &data)
	if err != nil {
		return nil, nil, err
	}
	messages := make([]Message, 0, len(data.List))
	for _, item := range data.List {
		msg := Message{State: data.State, ID: item.ID, BlobID: item.BlobID, Subject: item.Subject, Preview: item.Preview, ReceivedAt: item.ReceivedAt, From: item.From, To: item.To, Cc: item.Cc, Seen: item.Keywords["$seen"], Flagged: item.Keywords["$flagged"]}
		msg.ReplyTo = item.ReplyTo
		msg.MessageID = threadIDs(item.MessageID)
		msg.InReplyTo = threadIDs(item.InReplyTo)
		msg.References = threadIDs(item.References)
		for _, header := range []string{item.DeliveredTo, item.OriginalTo} {
			if addr, err := mail.ParseAddress(header); err == nil {
				msg.DeliveredTo = append(msg.DeliveredTo, addr.Address)
			}
		}
		for id, in := range item.MailboxIDs {
			if in {
				msg.FolderIDs = append(msg.FolderIDs, id)
			}
		}
		slices.Sort(msg.FolderIDs)
		for _, file := range item.Attachments {
			msg.Attachments = append(msg.Attachments, Attachment{file.BlobID, file.Name, file.Type, file.Size})
		}
		parts := item.TextBody
		if len(parts) == 0 {
			parts = item.HTMLBody
		}
		msg.Text, msg.BodyTruncated = item.body(parts, bodyBudget, false)
		msg.BodyTruncated = msg.BodyTruncated || partBudget == 0
		if bodyBudget > indexBodyBudget {
			msg.InlineParts = item.inlineParts()
		}
		if bodyBudget > indexBodyBudget && len(item.HTMLBody) != 0 {
			var clipped bool
			msg.HTML, clipped = item.body(item.HTMLBody, bodyBudget, true)
			msg.BodyTruncated = msg.BodyTruncated || clipped
		}
		messages = append(messages, msg)
	}
	return messages, data.NotFound, nil
}
func (client *Client) Get(ctx context.Context, ids []string) ([]Message, []string, error) {
	return client.batches(ctx, ids, 2<<20)
}
func (client *Client) GetForIndex(ctx context.Context, ids []string) ([]Message, []string, error) {
	return client.batches(ctx, ids, indexBodyBudget)
}

func (client *Client) batches(ctx context.Context, ids []string, bodyBudget int) ([]Message, []string, error) {
	var messages []Message
	var missing []string
	for batch := range slices.Chunk(ids, 32) {
		found, absent, err := client.fitBatch(ctx, batch, bodyBudget)
		if err != nil {
			return nil, nil, err
		}
		messages = append(messages, found...)
		missing = append(missing, absent...)
	}
	return messages, missing, nil
}

func (client *Client) fitBatch(ctx context.Context, ids []string, bodyBudget int) ([]Message, []string, error) {
	messages, missing, err := client.fetch(ctx, ids, bodyBudget, bodyBudget, nil)
	if !errors.Is(err, errResponseTooLarge) {
		return messages, missing, err
	}
	if len(ids) > 1 {
		middle := len(ids) / 2
		left, leftMissing, err := client.fitBatch(ctx, ids[:middle], bodyBudget)
		if err != nil {
			return nil, nil, err
		}
		right, rightMissing, err := client.fitBatch(ctx, ids[middle:], bodyBudget)
		if err != nil {
			return nil, nil, err
		}
		return append(left, right...), append(leftMissing, rightMissing...), nil
	}
	for _, partBudget := range []int{8 << 10, 512, 0} {
		messages, missing, err = client.fetch(ctx, ids, partBudget, bodyBudget, nil)
		if !errors.Is(err, errResponseTooLarge) {
			return messages, missing, err
		}
	}
	compact := []string{"id", "messageId", "blobId", "receivedAt", "mailboxIds", "keywords", "preview"}
	messages, missing, err = client.fetch(ctx, ids, 0, bodyBudget, append(slices.Clone(compact), "attachments"))
	if !errors.Is(err, errResponseTooLarge) {
		return messages, missing, err
	}
	return client.fetch(ctx, ids, 0, bodyBudget, compact)
}
func (client *Client) Download(ctx context.Context, blob string) (io.ReadCloser, error) {
	session, err := client.discover(ctx)
	if err != nil {
		return nil, err
	}
	address := strings.NewReplacer("{accountId}", url.PathEscape(session.Primary[mailCapability]), "{blobId}", url.PathEscape(blob), "{name}", "download", "{type}", "application%2Foctet-stream").Replace(session.DownloadURL)
	response, err := client.request(ctx, "GET", address, nil)
	if err != nil {
		return nil, err
	}
	return response.Body, nil
}
func (client *Client) Update(ctx context.Context, id string, update Update) error {
	patch := map[string]any{}
	if update.Seen != nil {
		var flag any
		if *update.Seen {
			flag = true
		}
		patch["keywords/$seen"] = flag
	}
	if update.Flagged != nil {
		var flag any
		if *update.Flagged {
			flag = true
		}
		patch["keywords/$flagged"] = flag
	}
	if update.FolderID != "" {
		patch["mailboxIds"] = map[string]bool{update.FolderID: true}
	}
	var result struct{ Updated map[string]json.RawMessage }
	args := map[string]any{"update": map[string]any{id: patch}}
	if update.IfInState != "" {
		args["ifInState"] = update.IfInState
	}
	err := client.call(ctx, "Email/set", args, &result)
	if err != nil {
		return err
	}
	if _, ok := result.Updated[id]; !ok {
		return errors.New("JMAP did not update message")
	}
	return nil
}
func (client *Client) EnsureFolder(ctx context.Context, role string) (string, error) {
	folders, err := client.Folders(ctx)
	if err != nil {
		return "", err
	}
	for _, folder := range folders {
		if folder.Role == role {
			return folder.ID, nil
		}
	}
	if role != "archive" && role != "junk" && role != "trash" {
		return "", errors.New("folder unavailable")
	}
	var result struct {
		Created map[string]struct{ ID string }
	}
	err = client.call(ctx, "Mailbox/set", map[string]any{"create": map[string]any{"destination": map[string]any{"name": strings.ToUpper(role[:1]) + role[1:], "role": role}}}, &result)
	if err != nil {
		return "", err
	}
	if id := result.Created["destination"].ID; id != "" {
		return id, nil
	}
	return "", errors.New("folder creation failed")
}

func (client *Client) Destroy(ctx context.Context, id, state string) error {
	var result struct {
		Destroyed    []string
		NotDestroyed map[string]json.RawMessage
	}
	err := client.call(ctx, "Email/set", map[string]any{"destroy": []string{id}, "ifInState": state}, &result)
	if err != nil {
		return err
	}
	if !slices.Contains(result.Destroyed, id) {
		return errors.New("JMAP did not destroy message")
	}
	return nil
}

type VacationResponse struct {
	IsEnabled bool    `json:"isEnabled"`
	FromDate  *string `json:"fromDate"`
	ToDate    *string `json:"toDate"`
	Subject   *string `json:"subject"`
	TextBody  *string `json:"textBody"`
}

func (client *Client) GetVacation(ctx context.Context) (VacationResponse, error) {
	var result struct {
		List []VacationResponse `json:"list"`
	}
	err := client.callUsing(ctx, []string{coreCapability, mailCapability, vacationCapability}, "VacationResponse/get", map[string]any{"ids": []string{"singleton"}}, &result)
	if err != nil {
		return VacationResponse{}, err
	}
	if len(result.List) == 0 {
		return VacationResponse{}, nil
	}
	return result.List[0], nil
}

func (client *Client) SetVacation(ctx context.Context, v VacationResponse) error {
	patch := map[string]any{
		"isEnabled": v.IsEnabled,
		"fromDate":  v.FromDate,
		"toDate":    v.ToDate,
		"subject":   v.Subject,
		"textBody":  v.TextBody,
	}
	var result struct {
		Updated    map[string]json.RawMessage
		NotUpdated map[string]json.RawMessage
	}
	err := client.callUsing(ctx, []string{coreCapability, mailCapability, vacationCapability}, "VacationResponse/set", map[string]any{
		"update": map[string]any{"singleton": patch},
	}, &result)
	if err != nil {
		return err
	}
	if _, ok := result.Updated["singleton"]; !ok {
		return errors.New("JMAP did not update vacation response")
	}
	return nil
}
