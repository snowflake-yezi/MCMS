package receive

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"
	"mcms/internal/domain"
	"mcms/internal/ops"
)

func (api *API) sendCapabilities(w http.ResponseWriter, r *http.Request) {
	scope, ok := api.authorizedMailboxes(w, r)
	if !ok || !api.requireOps(w) {
		return
	}
	result, err := api.Ops.SendCapabilities(r.Context(), senderDomains(scope.ids, scope.records))
	if err != nil {
		fail(w, 500, "读取发信能力失败")
		return
	}
	answer(w, 200, result)
}

type boundedAttachments []ops.SendAttachmentInput

func (items *boundedAttachments) UnmarshalJSON(raw []byte) error {
	if bytes.Equal(raw, []byte("null")) {
		*items = nil
		return nil
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	start, err := dec.Token()
	if err != nil || start != json.Delim('[') {
		return errors.New("附件列表无效")
	}
	var result boundedAttachments
	total := 0
	for dec.More() {
		if len(result) >= 5 {
			return errors.New("最多可添加 5 个附件")
		}
		var item ops.SendAttachmentInput
		if err := dec.Decode(&item); err != nil {
			return err
		}
		total += len(item.ContentBase64)
		if total > 14<<20 {
			return errors.New("附件过大")
		}
		result = append(result, item)
	}
	if _, err := dec.Token(); err != nil {
		return err
	}
	*items = result
	return nil
}

type sendForm struct {
	ClientKey   string             `json:"clientKey"`
	RetryOf     string             `json:"retryOf"`
	FromMailbox string             `json:"fromMailbox"`
	FromAddress string             `json:"fromAddress"`
	FromName    string             `json:"fromName"`
	To          []string           `json:"to"`
	Cc          []string           `json:"cc"`
	Bcc         []string           `json:"bcc"`
	Subject     string             `json:"subject"`
	Text        string             `json:"text"`
	HTML        string             `json:"html"`
	InReplyTo   string             `json:"inReplyTo"`
	References  string             `json:"references"`
	RelayID     string             `json:"relayId"`
	Attachments boundedAttachments `json:"attachments"`
}

func senderDomains(ids []string, records map[string]domain.MailboxRecord) []string {
	seen := map[string]bool{}
	var domains []string
	add := func(addr string) {
		_, d, ok := strings.Cut(strings.ToLower(addr), "@")
		if ok && !seen[d] {
			domains = append(domains, d)
			seen[d] = true
		}
	}
	for _, id := range ids {
		add(id)
		for _, a := range records[id].Aliases {
			if a.Enabled {
				add(a.Address)
			}
		}
	}
	return domains
}

type sendLimiter struct {
	mu    sync.Mutex
	total int
	users map[string]int
}

func (l *sendLimiter) acquire(user string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.total >= 4 || l.users[user] >= 2 {
		return false
	}
	if l.users == nil {
		l.users = map[string]int{}
	}
	l.users[user]++
	l.total++
	return true
}
func (l *sendLimiter) release(user string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.users[user]--
	if l.users[user] == 0 {
		delete(l.users, user)
	}
	l.total--
}
func mailActorType(admin bool) string {
	if admin {
		return "admin"
	}
	return "user"
}
func (api *API) sendMessage(w http.ResponseWriter, r *http.Request) {
	scope, ok := api.authorizedMailboxes(w, r)
	if !ok {
		return
	}
	user, ids := scope.user, scope.ids
	status, id := "error", ""
	defer func() {
		api.audit(r, user.Name, mailActorType(user.Admin), "mail.send", "sent_message", id, "发送邮件", status, nil)
	}()
	if !api.sends.acquire(user.Name) {
		fail(w, 429, "当前发信请求过多，请稍后再试")
		return
	}
	defer api.sends.release(user.Name)
	controller := http.NewResponseController(w)
	_ = controller.SetReadDeadline(time.Now().Add(30 * time.Second))
	var f sendForm
	decoded := readLimitedJSON(w, r, &f, 16<<20)
	_ = controller.SetReadDeadline(time.Time{})
	if !decoded {
		return
	}
	if f.FromMailbox == "" && len(ids) == 1 {
		f.FromMailbox = ids[0]
	}
	if !has(ids, f.FromMailbox) {
		fail(w, 403, "不可使用该邮箱发信")
		return
	}
	if f.RelayID != "" && !user.Admin {
		fail(w, 403, "仅管理员可指定发信中继")
		return
	}
	from := f.FromMailbox
	if f.FromAddress != "" {
		var err error
		from, err = ops.NormalizeMailAddress(f.FromAddress)
		if err != nil {
			fail(w, 400, err.Error())
			return
		}
	}
	if from != f.FromMailbox && !slices.ContainsFunc(scope.records[f.FromMailbox].Aliases, func(a domain.MailboxAlias) bool { return a.Enabled && strings.EqualFold(a.Address, from) }) {
		fail(w, 403, "不可使用该发件地址")
		return
	}
	if !api.requireOps(w) {
		return
	}
	uid := scope.owners[f.FromMailbox]
	m, err := api.Ops.SendMail(r.Context(), ops.SendMailInput{ClientKey: f.ClientKey, RetryOf: f.RetryOf, MailboxUID: uid, MailboxID: f.FromMailbox, FromAddress: from, FromName: f.FromName, To: f.To, Cc: f.Cc, Bcc: f.Bcc, Subject: f.Subject, Text: f.Text, HTML: f.HTML, InReplyTo: f.InReplyTo, References: f.References, RelayID: f.RelayID, Actor: user.Name, Attachments: f.Attachments})
	id = m.ID
	status = sendResponse(w, m, err)
}

func sendResponse(w http.ResponseWriter, m ops.SentMessage, err error) string {
	switch {
	case errors.Is(err, ops.ErrUnauthorizedSender):
		fail(w, 403, err.Error())
	case errors.Is(err, ops.ErrRetryConflict), errors.Is(err, ops.ErrDuplicateClientKey):
		fail(w, 409, err.Error())
	case err == nil && m.Status != "sent":
		detail := m.ErrorMessage
		if detail == "" {
			detail = "投递未完成，请查看已发送记录"
		}
		answer(w, 502, map[string]any{"error": detail, "message": m})
	case err == nil:
		answer(w, 200, map[string]any{"message": m})
		return "ok"
	case errors.Is(err, ops.ErrDailyLimitReached):
		fail(w, 429, err.Error())
	case m.Status == "pending":
		answer(w, 500, map[string]any{"error": err.Error(), "message": m})
	case m.ID != "":
		answer(w, 502, map[string]any{"error": err.Error(), "message": m})
	case errors.Is(err, ops.ErrInvalidMail), errors.Is(err, ops.ErrRelayUnavailable):
		fail(w, 400, err.Error())
	default:
		fail(w, 500, "发信记录处理失败，请核实投递结果后再重试")
	}
	return "error"
}
func (api *API) listSent(w http.ResponseWriter, r *http.Request) {
	scope, ok := api.authorizedMailboxes(w, r)
	if !ok {
		return
	}
	q := r.URL.Query()
	mailbox := q.Get("mailbox")
	if mailbox != "" && !has(scope.ids, mailbox) {
		fail(w, 404, "找不到邮箱")
		return
	}
	limit, offset := 30, 0
	var err error
	if v := q.Get("limit"); v != "" {
		limit, err = strconv.Atoi(v)
		if err != nil || limit < 1 || limit > 100 {
			fail(w, 400, "limit 无效")
			return
		}
	}
	if v := q.Get("offset"); v != "" {
		offset, err = strconv.Atoi(v)
		if err != nil || offset < 0 {
			fail(w, 400, "offset 无效")
			return
		}
	}
	if !api.requireOps(w) {
		return
	}
	result, err := api.Ops.ListSentMessages(r.Context(), scope.owners, mailbox, q.Get("q"), limit, offset)
	if err != nil {
		fail(w, 500, "读取发信记录失败")
		return
	}
	answer(w, 200, result)
}
func sentError(w http.ResponseWriter, err error) {
	if errors.Is(err, ops.ErrDeletePending) {
		fail(w, 409, err.Error())
	} else if errors.Is(err, ops.ErrNotFound) {
		fail(w, 404, "找不到发信记录")
	} else {
		fail(w, 500, "发信记录处理失败")
	}
}
func (api *API) getSent(w http.ResponseWriter, r *http.Request) {
	scope, ok := api.authorizedMailboxes(w, r)
	if !ok || !api.requireOps(w) {
		return
	}
	m, err := api.Ops.GetSentMessage(r.Context(), scope.owners, chi.URLParam(r, "id"))
	if err != nil {
		sentError(w, err)
		return
	}
	answer(w, 200, map[string]any{"message": m})
}
func (api *API) deleteSent(w http.ResponseWriter, r *http.Request) {
	scope, ok := api.authorizedMailboxes(w, r)
	if !ok || !api.requireOps(w) {
		return
	}
	user := scope.user
	id := chi.URLParam(r, "id")
	err := api.Ops.DeleteSentMessage(r.Context(), scope.owners, id)
	status := "ok"
	if err != nil {
		status = "error"
	}
	api.audit(r, user.Name, mailActorType(user.Admin), "mail.sent.delete", "sent_message", id, "删除发信记录", status, nil)
	if err != nil {
		sentError(w, err)
		return
	}
	answer(w, 200, map[string]bool{"ok": true})
}
