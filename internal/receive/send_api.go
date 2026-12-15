package receive

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"
	"mcms/internal/auth"
	"mcms/internal/domain"
	"mcms/internal/inbox"
	"mcms/internal/integration"
	"mcms/internal/ops"
)

func (api *API) sendCapabilities(w http.ResponseWriter, r *http.Request) {
	active, ok := api.mailboxSession(w, r)
	if !ok {
		return
	}
	s := api.sessionMailboxScope(active, false)
	var domains []string
	if api.persisted(s) {
		var err error
		domains, err = api.Store.SenderDomains(r.Context(), s)
		if err != nil {
			mailboxReadError(w, err)
			return
		}
	} else {
		scope, ok := api.authorizedMailboxes(w, r)
		if !ok {
			return
		}
		domains = senderDomains(scope.ids, scope.records)
	}
	if active.role() == auth.DomainAdmin {
		domains = slices.DeleteFunc(domains, func(d string) bool { return !active.allowDomain(d) })
	}
	if !api.requireOps(w) {
		return
	}
	result, err := api.Ops.SendCapabilities(r.Context(), domains)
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

type boundedAddresses []string

func (items *boundedAddresses) UnmarshalJSON(raw []byte) error {
	if bytes.Equal(raw, []byte("null")) {
		*items = nil
		return nil
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	start, err := dec.Token()
	if err != nil || start != json.Delim('[') {
		return errors.New("收件人列表无效")
	}
	var addresses boundedAddresses
	for dec.More() {
		if len(addresses) >= 50 {
			return errors.New("收件人总数不能超过 50 个")
		}
		token, err := dec.Token()
		if err != nil {
			return err
		}
		addr, ok := token.(string)
		if !ok || len(addr) > 320 {
			return errors.New("收件人地址无效")
		}
		addresses = append(addresses, addr)
	}
	if _, err := dec.Token(); err != nil {
		return err
	}
	*items = addresses
	return nil
}

type sendPayload struct {
	sendForm
	DraftID       string `json:"draftId"`
	DraftRevision int64  `json:"draftRevision"`
}

type sendForm struct {
	ClientKey   string             `json:"clientKey"`
	RetryOf     string             `json:"retryOf"`
	FromMailbox string             `json:"fromMailbox"`
	MailboxUID  *string            `json:"mailboxUid"`
	FromAddress string             `json:"fromAddress"`
	FromName    string             `json:"fromName"`
	To          boundedAddresses   `json:"to"`
	Cc          boundedAddresses   `json:"cc"`
	Bcc         boundedAddresses   `json:"bcc"`
	Subject     string             `json:"subject"`
	Text        string             `json:"text"`
	HTML        string             `json:"html"`
	InReplyTo   string             `json:"inReplyTo"`
	References  string             `json:"references"`
	RelayID     string             `json:"relayId"`
	Attachments boundedAttachments `json:"attachments"`
}

func checkSenderUID(w http.ResponseWriter, expected *string, live string) bool {
	if expected != nil && *expected != live {
		answer(w, http.StatusConflict, map[string]string{"code": "mailbox_changed", "error": "发件邮箱身份已变更，请重新选择发件邮箱。"})
		return false
	}
	return true
}

func (scope mailboxScope) allowsSender(address string) bool {
	return scope.senderScope == nil || slices.Contains(scope.senderScope, addressDomain(address))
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

// Session and Open API sends share admission, sender validation, and receipt ownership.
func (api *API) sendScope(w http.ResponseWriter, r *http.Request, box string) (mailboxScope, bool) {
	key, open := r.Context().Value(openKeyCtxKey{}).(integration.APIKey)
	var target []string
	if box != "" {
		target = []string{box}
	}
	var s inbox.MailboxScope
	var active session
	if open {
		s = api.openMailboxScope(key, target...)
	} else {
		var ok bool
		active, ok = api.mailboxSession(w, r)
		if !ok {
			return mailboxScope{}, false
		}
		s = api.sessionMailboxScope(active, false, target...)
	}
	var scope mailboxScope
	if api.persisted(s) {
		scope.directory = &s
		if box != "" {
			var ok bool
			scope, ok = api.resolveOne(w, r, s, box)
			if !ok {
				return scope, false
			}
		}
		scope.user = active.user
	} else if open {
		var err error
		scope.ids, scope.owners, scope.records, _, err = api.resolveOpenScope(r.Context(), key, "", box)
		if err != nil {
			mailboxReadError(w, err)
			return scope, false
		}
	} else {
		return api.authorizedMailboxes(w, r)
	}
	if !open {
		scope.senderScope = active.senderDomains()
	} else if s.RestrictAliasDomains {
		scope.senderScope = s.Domains
	}
	return scope, true
}

func (scope mailboxScope) receipts() ops.SentScope {
	return ops.SentScope{Directory: scope.directory, Owners: scope.owners, SenderDomains: scope.senderScope}
}

func (api *API) sendMessage(w http.ResponseWriter, r *http.Request) {
	key, open := r.Context().Value(openKeyCtxKey{}).(integration.APIKey)
	var audit *mutationAudit
	if open {
		audit = api.mutationAudit(w, r, "open.message.send", "sent_message")
		w = audit.writer
		defer audit.finish()
	}
	var active session
	if !open {
		var ok bool
		active, ok = api.mailboxSession(w, r)
		if !ok {
			return
		}
	}
	user := active.user
	if !open && (api.Store == nil || api.Directory == nil) {
		if _, ok := api.authorizedMailboxes(w, r); !ok {
			return
		}
	}
	actor, slot := user.Name, user.Name
	status, id := "error", ""
	if open {
		actor = openActor(key)
		slot = "open:" + key.ID
	} else {
		defer func() {
			api.audit(r, user.Name, mailActorType(user.Admin), "mail.send", "sent_message", id, "发送邮件", status, nil)
		}()
	}
	if !api.sends.acquire(slot) {
		fail(w, 429, "当前发信请求过多，请稍后再试")
		return
	}
	defer api.sends.release(slot)
	controller := http.NewResponseController(w)
	_ = controller.SetReadDeadline(time.Now().Add(30 * time.Second))
	var f sendPayload
	var hash string
	var decoded bool
	if open {
		hash, decoded = readOpenJSON(w, r, &f.sendForm, 16<<20)
	} else {
		decoded = readLimitedJSON(w, r, &f, 16<<20)
	}
	_ = controller.SetReadDeadline(time.Time{})
	if !decoded {
		return
	}
	if len(f.To)+len(f.Cc)+len(f.Bcc) > 50 {
		fail(w, 400, "收件人总数不能超过 50 个")
		return
	}
	if open && f.FromMailbox == "" {
		fail(w, 400, "请提供 fromMailbox")
		return
	}
	if f.FromMailbox == "" {
		s := api.sessionMailboxScope(active, false)
		if api.persisted(s) {
			page, err := api.Store.ListMailboxesPage(r.Context(), s, inbox.MailboxListQuery{Limit: 1})
			if err != nil {
				mailboxReadError(w, err)
				return
			}
			if page.Total != 1 {
				fail(w, 403, "不可使用该邮箱发信")
				return
			}
			f.FromMailbox = page.Mailboxes[0].Address
		}
	}
	scope, ok := api.sendScope(w, r, f.FromMailbox)
	if !ok {
		return
	}
	ids := scope.ids
	if f.FromMailbox == "" && len(ids) == 1 {
		f.FromMailbox = ids[0]
	}
	if !has(ids, f.FromMailbox) {
		fail(w, 403, "不可使用该邮箱发信")
		return
	}
	uid := scope.owners[f.FromMailbox]
	if !checkSenderUID(w, f.MailboxUID, uid) {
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
	if !scope.allowsSender(from) || open && !key.AllowsAddress(from) {
		fail(w, 403, "不可使用该发件地址")
		return
	}
	if from != f.FromMailbox && !slices.ContainsFunc(scope.records[f.FromMailbox].Aliases, func(a domain.MailboxAlias) bool { return a.Enabled && strings.EqualFold(a.Address, from) }) {
		fail(w, 403, "不可使用该发件地址")
		return
	}
	if !api.requireOps(w) {
		return
	}
	if err := api.verifyStaticAccount(r.Context(), f.FromMailbox); err != nil {
		if errors.Is(err, domain.ErrChanged) {
			fail(w, 409, "邮箱身份已变更")
		} else {
			fail(w, 503, "无法验证邮箱身份")
		}
		return
	}
	var claim openClaim
	if open {
		if f.ClientKey != "" {
			fail(w, 400, "请使用 Idempotency-Key 请求头")
			return
		}
		// Bind a replay to this mailbox incarnation, even if the address is reused.
		if hash != "" {
			fingerprint := sha256.Sum256([]byte(hash + ":" + uid))
			hash = hex.EncodeToString(fingerprint[:])
		}
		claim, ok = api.reserveOpenWithReplay(w, r, hash, func(res integration.IdempotencyReservation) { api.replaySend(w, r, scope, key, res, audit) })
		if !ok {
			return
		}
		if claim.idemKey != "" {
			f.ClientKey = "open:" + key.ID + ":" + claim.idemKey
		}
	} else if strings.HasPrefix(f.ClientKey, "open:") {
		fail(w, 400, "clientKey 无效")
		return
	}
	input := ops.SendMailInput{SenderDomains: scope.senderScope, RequestHash: hash, ClientKey: f.ClientKey, RetryOf: f.RetryOf, MailboxUID: uid, MailboxID: f.FromMailbox, FromAddress: from, FromName: f.FromName, To: f.To, Cc: f.Cc, Bcc: f.Bcc, Subject: f.Subject, Text: f.Text, HTML: f.HTML, InReplyTo: f.InReplyTo, References: f.References, RelayID: f.RelayID, Actor: actor, Attachments: f.Attachments}
	if !open {
		if active.identity.AuthSource == auth.Mailbox {
			input.CredVersion = &active.identity.CredVersion
		}
		if err := input.BindRequestHash(); err != nil {
			status = sendResponse(w, ops.SentMessage{}, err)
			return
		}
	}
	if !open && f.DraftID != "" {
		input.DraftID, input.DraftRevision = f.DraftID, f.DraftRevision
		input.DraftOwner = api.principal(active)
	}
	m, err := api.Ops.SendMail(r.Context(), input)
	id = m.ID
	if !open {
		status = sendResponse(w, m, err)
		return
	}
	code, body := sendResult(m, err)
	audit.id = m.ID
	if m.Status == "pending" && err != nil && !errors.Is(err, integration.ErrIdempotencyInProgress) {
		audit.partial = true
		answer(w, code, body)
		return
	}
	if m.Status == "pending" || errors.Is(err, integration.ErrIdempotencyInProgress) {
		w.Header().Set("Retry-After", "2")
		fail(w, 409, integration.ErrIdempotencyInProgress.Error())
		return
	}
	if m.ID == "" {
		claim.respond(w, r, code, body, true)
		return
	}
	if !slices.Contains([]string{"sent", "failed", "partial", "unknown"}, m.Status) {
		fail(w, 500, "无法确认发信状态")
		return
	}
	audit.partial = m.Status == "partial"
	if claim.finalize(w, r, code, sendReference{m.ID, m.Status}, false) {
		answer(w, code, body)
	} else {
		audit.partial = true
	}
}

type sendReference struct {
	ID     string `json:"sentId"`
	Status string `json:"status"`
}

func (api *API) replaySend(w http.ResponseWriter, r *http.Request, scope mailboxScope, key integration.APIKey, res integration.IdempotencyReservation, audit *mutationAudit) {
	var ref sendReference
	if err := json.Unmarshal(res.Body, &ref); err != nil || ref.ID == "" {
		fail(w, 409, "无法验证发信记录")
		return
	}
	audit.id = ref.ID
	m, err := api.Ops.GetSentMessage(r.Context(), scope.owners, ref.ID, scope.senderScope...)
	if errors.Is(err, ops.ErrNotFound) {
		answer(w, 409, map[string]string{"error": "该发信请求已提交过，原发信记录已删除", "sentId": ref.ID})
		return
	}
	if err != nil {
		sentError(w, err)
		return
	}
	audit.partial = m.Status == "partial"
	sendResponse(w, m, nil)
}

func sendResponse(w http.ResponseWriter, m ops.SentMessage, err error) string {
	code, body := sendResult(m, err)
	answer(w, code, body)
	if code == 200 {
		return "ok"
	}
	return "error"
}
func sendResult(m ops.SentMessage, err error) (int, any) {
	switch {
	case errors.Is(err, ops.ErrDraftConflict):
		return 409, map[string]string{"code": "draft_conflict", "error": "草稿已在其他窗口更新或删除，请先刷新确认后再发送"}
	case errors.Is(err, ops.ErrUnauthorizedSender):
		return 403, map[string]string{"error": err.Error()}
	case errors.Is(err, ops.ErrRetryConflict), errors.Is(err, ops.ErrDuplicateClientKey), errors.Is(err, ops.ErrIdempotencyMismatch):
		return 409, map[string]string{"error": err.Error()}
	case err == nil && m.Status != "sent":
		detail := m.ErrorMessage
		if detail == "" {
			detail = "投递未完成，请查看已发送记录"
		}
		return 502, map[string]any{"error": detail, "message": m}
	case err == nil:
		return 200, map[string]any{"message": m}
	case errors.Is(err, ops.ErrDailyLimitReached):
		return 429, map[string]string{"error": err.Error()}
	case m.Status == "pending":
		return 500, map[string]any{"error": err.Error(), "message": m}
	case m.ID != "":
		return 502, map[string]any{"error": err.Error(), "message": m}
	case errors.Is(err, ops.ErrInvalidMail), errors.Is(err, ops.ErrRelayUnavailable):
		return 400, map[string]string{"error": err.Error()}
	default:
		return 500, map[string]string{"error": "发信记录处理失败，请核实投递结果后再重试"}
	}
}
func (api *API) listSent(w http.ResponseWriter, r *http.Request) {
	scope, ok := api.sendScope(w, r, r.URL.Query().Get("mailbox"))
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
	result, err := api.Ops.ListScopedSent(r.Context(), scope.receipts(), mailbox, q.Get("q"), limit, offset)
	if err != nil {
		sentError(w, err)
		return
	}
	answer(w, 200, result)
}
func sentError(w http.ResponseWriter, err error) {
	if errors.Is(err, inbox.ErrMailboxChanged) {
		mailboxReadError(w, err)
	} else if errors.Is(err, ops.ErrDeletePending) {
		fail(w, 409, err.Error())
	} else if errors.Is(err, ops.ErrNotFound) {
		fail(w, 404, "找不到发信记录")
	} else {
		fail(w, 500, "发信记录处理失败")
	}
}
func (api *API) getSent(w http.ResponseWriter, r *http.Request) {
	scope, ok := api.sendScope(w, r, "")
	if !ok || !api.requireOps(w) {
		return
	}
	m, err := api.Ops.GetScopedSent(r.Context(), scope.receipts(), chi.URLParam(r, "id"))
	if err != nil {
		sentError(w, err)
		return
	}
	answer(w, 200, map[string]any{"message": m})
}
func (api *API) deleteSent(w http.ResponseWriter, r *http.Request) {
	scope, ok := api.sendScope(w, r, "")
	if !ok || !api.requireOps(w) {
		return
	}
	user := scope.user
	id := chi.URLParam(r, "id")
	err := api.Ops.DeleteScopedSent(r.Context(), scope.receipts(), id)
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

func (api *API) countSent(w http.ResponseWriter, r *http.Request) {
	scope, ok := api.sendScope(w, r, r.URL.Query().Get("mailbox"))
	if !ok || !api.requireOps(w) {
		return
	}
	mailbox := r.URL.Query().Get("mailbox")
	if mailbox != "" && !has(scope.ids, mailbox) {
		fail(w, 404, "找不到邮箱")
		return
	}
	count, err := api.Ops.CountScopedSent(r.Context(), scope.receipts(), mailbox)
	if err != nil {
		sentError(w, err)
		return
	}
	answer(w, 200, map[string]int64{"total": count})
}
