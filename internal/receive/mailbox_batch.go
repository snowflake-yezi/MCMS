package receive

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"mcms/internal/auth"
	"mcms/internal/domain"
	"mcms/internal/domaincore"
	"mcms/internal/integration"
)

var batchUUID = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[1-8][0-9a-fA-F]{3}-[89abAB][0-9a-fA-F]{3}-[0-9a-fA-F]{12}$`)
var batchPrefix = regexp.MustCompile(`^[a-z0-9]{0,16}$`)

// Bound the work and the receipt size per request. Larger submissions
// advance only after a confirmed page.
const (
	maxMailboxBatch  = 5000
	mailboxBatchPage = 50
)

func mailboxBatchOffset(raw string, total int) (int, bool) {
	if total < 1 || total > maxMailboxBatch {
		return 0, false
	}
	if raw == "" {
		return 0, true
	}
	values, err := url.ParseQuery(raw)
	if err != nil || len(values) != 1 || len(values["offset"]) != 1 {
		return 0, false
	}
	s := values.Get("offset")
	n, err := strconv.Atoi(s)
	return n, err == nil && s == strconv.Itoa(n) && n >= 0 && n < total && n%mailboxBatchPage == 0
}

func mailboxPageKey(root string, offset int) string {
	if offset == 0 {
		return root
	}
	return root + ":" + strconv.Itoa(offset)
}

// The admin route admits one writer at a time. Publish immutable counters only
// while that writer owns the slot. Only the POST receipt can deliver credentials.
type mailboxBatchProgress struct {
	sessionKey, key, domain string
	offset                  int
	Processed               int `json:"processed"`
	Created                 int `json:"created"`
	Failed                  int `json:"failed"`
}

func (api *API) mailboxBatchProgress(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	active := adminSession(r)
	if !requireSessionKey(w, r, active) {
		return
	}
	keys := r.Header.Values("Idempotency-Key")
	offset, ok := mailboxBatchOffset(r.URL.RawQuery, maxMailboxBatch)
	if !ok || len(keys) != 1 || !batchUUID.MatchString(keys[0]) {
		fail(w, 400, "批次标识或进度无效")
		return
	}
	p := api.batchProgress.Load()
	if p == nil || p.sessionKey != active.publicKey() || p.offset != offset ||
		p.key != strings.ToLower(keys[0]) || !active.allowDomain(p.domain) {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	answer(w, http.StatusOK, p)
}

type mailboxBatchInput struct {
	Domain         string
	Count          int
	Prefix         string
	LocalParts     []string
	SharedPassword *string
}

// Explicit names are sent one page at a time, with a distinct idempotency key
// per page. Never fall back to random names for an empty or invalid list.
func (in mailboxBatchInput) validNames() bool {
	if in.LocalParts == nil {
		return batchPrefix.MatchString(in.Prefix)
	}
	if in.Prefix != "" || in.Count != len(in.LocalParts) || in.Count < 1 || in.Count > mailboxBatchPage {
		return false
	}
	seen := make(map[string]bool, in.Count)
	for _, local := range in.LocalParts {
		if !domain.ValidLocalPart(local) || seen[local] {
			return false
		}
		seen[local] = true
	}
	return true
}

// Reject ambiguous duplicate keys and nulls. Omission alone selects random passwords.
func (in *mailboxBatchInput) UnmarshalJSON(raw []byte) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	if tok, err := dec.Token(); err != nil || tok != json.Delim('{') {
		return domain.ErrMailbox
	}
	fields := map[string]any{
		"domain": &in.Domain, "count": &in.Count, "prefix": &in.Prefix,
		"localParts": &in.LocalParts, "sharedPassword": &in.SharedPassword,
	}
	for dec.More() {
		key, err := dec.Token()
		if err != nil {
			return err
		}
		name, ok := key.(string)
		dst := fields[name]
		if !ok || dst == nil {
			return domain.ErrMailbox
		}
		delete(fields, name)
		var value json.RawMessage
		if err := dec.Decode(&value); err != nil {
			return err
		}
		if string(value) == "null" {
			return domain.ErrMailbox
		}
		if err := json.Unmarshal(value, dst); err != nil {
			return err
		}
	}
	_, err := dec.Token()
	return err
}

// Only this type is ever checkpointed or passed to idempotency storage.
type mailboxBatchReceipt struct {
	Results []mailboxBatchItem `json:"results"`
	Created int                `json:"created"`
	Failed  int                `json:"failed"`
	Stopped bool               `json:"stopped,omitempty"`
}

type mailboxBatchItem struct {
	Address string `json:"address"`
	Error   string `json:"error,omitempty"`
}

const (
	batchInterrupted = "批次中断，请核对邮箱状态"
	batchStopped     = "批次已停止，未创建此邮箱"
	batchUnconfirmed = "创建结果未确认，请从内核同步并核对邮箱"
	batchConflict    = "邮箱地址已存在"
	batchFailed      = "邮箱创建失败"
)

// 32 symbols allow an unbiased five-bit draw. Omit 0/o and 1/l.
const batchAlphabet = "abcdefghijkmnpqrstuvwxyz23456789"

func batchSuffix() string {
	var buf [8]byte
	for {
		rand.Read(buf[:])
		digits := 0
		for i, v := range buf {
			buf[i] = batchAlphabet[v&31]
			if buf[i] <= '9' {
				digits++
			}
		}
		if digits > 0 && digits < len(buf) {
			return string(buf[:])
		}
	}
}

func newMailboxBatch(in mailboxBatchInput) mailboxBatchReceipt {
	return planMailboxBatch(in, batchSuffix)
}

func planMailboxBatch(in mailboxBatchInput, suffix func() string) mailboxBatchReceipt {
	b := mailboxBatchReceipt{Results: make([]mailboxBatchItem, in.Count), Failed: in.Count}
	seen := make(map[string]bool, in.Count)
	for i := range b.Results {
		if in.LocalParts != nil {
			b.Results[i] = mailboxBatchItem{Address: in.LocalParts[i] + "@" + in.Domain, Error: batchInterrupted}
			continue
		}
		address := in.Prefix + suffix() + "@" + in.Domain
		for seen[address] {
			address = in.Prefix + suffix() + "@" + in.Domain
		}
		seen[address] = true
		b.Results[i] = mailboxBatchItem{Address: address, Error: batchInterrupted}
	}
	return b
}

func batchPassword() string {
	var raw [24]byte
	rand.Read(raw[:])
	password := base64.RawURLEncoding.EncodeToString(raw[:])
	// Keep the full 192 bits even when the first character is unsafe for CSV.
	if password[0] == '-' || password[0] == '_' {
		return "M" + password
	}
	return password
}

func (b mailboxBatchReceipt) canAdvance() bool {
	if b.Stopped || len(b.Results) != mailboxBatchPage {
		return false
	}
	for _, item := range b.Results {
		switch item.Error {
		case "", batchConflict, batchFailed:
		default:
			return false
		}
	}
	return true
}

func (api *API) answerMailboxBatch(w http.ResponseWriter, b mailboxBatchReceipt, passwords []string, total, offset int, in mailboxBatchInput) {
	type exportedItem struct {
		mailboxBatchItem
		Password string `json:"password,omitempty"`
	}
	results := make([]exportedItem, len(b.Results))
	for i, item := range b.Results {
		results[i].mailboxBatchItem = item
		if in.SharedPassword == nil && item.Error == "" && i < len(passwords) {
			results[i].Password = passwords[i]
		}
	}
	body := map[string]any{"results": results, "created": b.Created, "failed": b.Failed}
	if in.SharedPassword != nil {
		body["passwordMode"] = "shared"
	}
	if in.LocalParts != nil {
		body["canContinue"] = b.canAdvance()
	}
	if total > mailboxBatchPage {
		body["total"], body["offset"] = total, offset
		if next := offset + len(results); next < total && b.canAdvance() {
			body["nextOffset"] = next
		}
	}
	if api.ExportIMAPHost != "" {
		body["imapHost"], body["imapPort"] = api.ExportIMAPHost, api.ExportIMAPPort
	}
	answer(w, http.StatusOK, body)
}

func readMailboxBatchReceipt(res integration.IdempotencyReservation, in mailboxBatchInput) (mailboxBatchReceipt, bool) {
	var b mailboxBatchReceipt
	dec := json.NewDecoder(bytes.NewReader(res.Body))
	dec.DisallowUnknownFields()
	if res.Status != http.StatusOK || dec.Decode(&b) != nil || dec.Decode(new(any)) != io.EOF || len(b.Results) != in.Count {
		return mailboxBatchReceipt{}, false
	}
	created := 0
	seen := make(map[string]bool, in.Count)
	for i, item := range b.Results {
		local, name, _ := strings.Cut(item.Address, "@")
		if name != in.Domain || seen[local] {
			return mailboxBatchReceipt{}, false
		}
		if in.LocalParts != nil {
			if i >= len(in.LocalParts) || local != in.LocalParts[i] || !domain.ValidLocalPart(local) {
				return mailboxBatchReceipt{}, false
			}
		} else if suffix, ok := strings.CutPrefix(local, in.Prefix); !ok || suffix == "" || len(local) > 64 || strings.Trim(suffix, "abcdefghijklmnopqrstuvwxyz0123456789") != "" {
			return mailboxBatchReceipt{}, false
		}
		seen[local] = true
		switch item.Error {
		case "":
			created++
		case batchInterrupted, batchStopped, batchUnconfirmed, batchConflict, batchFailed:
		default:
			return mailboxBatchReceipt{}, false
		}
	}
	return b, created == b.Created && in.Count-created == b.Failed
}

type batchDirectory interface {
	CreateMailboxWithOptions(context.Context, string, string, string, domain.CreateMailboxOptions, []domain.AliasInput, func(string) bool, func(context.Context, pgx.Tx, string, []domain.MailboxAlias) error) (domain.MailboxRecord, error)
}

func (b *mailboxBatchReceipt) create(ctx context.Context, dir batchDirectory, target domain.Entry, shared *string, allow func(string) bool, checkpoint func(context.Context, pgx.Tx) error, progress func(int)) []string {
	passwords := make([]string, len(b.Results))
	stopped := false
	for i := range b.Results {
		item := &b.Results[i]
		if stopped || ctx.Err() != nil {
			item.Error = batchStopped
			continue
		}
		local, _, _ := strings.Cut(item.Address, "@")
		var password string
		if shared != nil {
			password = *shared
		} else {
			password = batchPassword()
		}
		var checkpointErr error
		beforeCommit := func(save context.Context, tx pgx.Tx, address string, _ []domain.MailboxAlias) error {
			if address != item.Address {
				return domain.ErrChanged
			}
			item.Error = ""
			b.Created++
			b.Failed--
			checkpointErr = checkpoint(save, tx)
			return checkpointErr
		}
		work, cancel := context.WithTimeout(ctx, 15*time.Second)
		_, err := dir.CreateMailboxWithOptions(work, target.ID, local, password, domain.CreateMailboxOptions{Batch: true}, nil, func(name string) bool {
			return name == target.Name && allow(name)
		}, beforeCommit)
		cancel()
		if err == nil {
			// Only server-generated credentials belong in the one-time response.
			if shared == nil {
				passwords[i] = password
			}
			progress(i + 1)
			continue
		}
		// A callback may have run in a transaction that subsequently rolled back.
		if item.Error == "" {
			b.Created--
			b.Failed++
		}
		switch {
		case errors.Is(err, domain.ErrAliasRollback), errors.Is(err, domain.ErrPartialMutation):
			item.Error, stopped = batchUnconfirmed, true
		case checkpointErr != nil, errors.Is(err, domain.ErrForbiddenDomain), errors.Is(err, domain.ErrChanged),
			errors.Is(err, domain.ErrDisabled), errors.Is(err, domain.ErrAllocationDisabled), errors.Is(err, domaincore.ErrNotFound):
			item.Error, stopped = batchStopped, true
		case errors.Is(err, domaincore.ErrConflict):
			item.Error = batchConflict
		case errors.Is(err, domain.ErrCreateNotApplied), errors.Is(err, domaincore.ErrInvalidRequest):
			item.Error = batchFailed
		default:
			// Never expose upstream error text or retry an uncertain mutation.
			item.Error, stopped = batchUnconfirmed, true
		}
		progress(i + 1)
	}
	return passwords
}

func (api *API) createMailboxBatch(open bool) http.HandlerFunc {
	// At most one executing batch per route. Replays never need a slot.
	var running sync.Mutex
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		started := time.Now()
		actor, kind, action := "", "admin", "mailbox.batch.create"
		active := adminSession(r)
		allow := active.allowDomain
		claim := openClaim{store: api.Integrations}
		if open {
			key := api.openKey(r)
			actor, kind, action = openActor(key), "open_api", "open.mailbox.batch.create"
			claim.keyID, allow = key.ID, key.AllowsDomain
		} else {
			if !requireSessionKey(w, r, active) {
				return
			}
			if principal := api.principal(active); principal != "" {
				claim.keyID = "admin:" + auth.TokenHash(principal)
			}
		}
		var in mailboxBatchInput
		var auditDomain string
		var receipt mailboxBatchReceipt
		var total, offset int
		status := "error"
		defer func() {
			ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 2*time.Second)
			defer cancel()
			meta := map[string]any{"count": in.Count, "total": total, "offset": offset, "created": receipt.Created, "failed": receipt.Failed,
				"replayed": w.Header().Get("X-Idempotency-Replayed") == "true", "elapsedMs": time.Since(started).Milliseconds()}
			if len(receipt.Results) > 0 {
				meta["results"] = receipt.Results
			}
			api.audit(r.WithContext(ctx), actor, kind, action, "domain", auditDomain, "批量创建邮箱", status, meta)
		}()
		if api.Directory == nil || api.Integrations == nil {
			fail(w, 503, "邮箱目录或幂等服务未初始化")
			return
		}
		keys := r.Header.Values("Idempotency-Key")
		if len(keys) != 1 || !batchUUID.MatchString(keys[0]) {
			fail(w, 400, "请为每个批次提供唯一的 UUID 作为 Idempotency-Key")
			return
		}
		claim.idemKey = strings.ToLower(keys[0])
		hash, ok := readOpenJSON(w, r, &in, 4<<10)
		if !ok {
			return
		}
		var err error
		in.Domain, err = domain.Normalize(in.Domain)
		if err != nil {
			directoryError(w, err)
			return
		}
		total = in.Count
		offset, ok = mailboxBatchOffset(r.URL.RawQuery, total)
		if p := in.SharedPassword; p != nil && (!domain.ValidMailboxPassword(*p) || strings.TrimSpace(*p) == "") {
			fail(w, 400, "统一密码须为 12–128 个字符，不能全为空白或含换行、空字符")
			return
		}
		if !ok || !in.validNames() {
			if in.LocalParts != nil {
				fail(w, 400, "指定邮箱名每组 1 到 50 个，数量需与 count 一致，不能重复或同时指定 prefix，请检查邮箱名格式")
				return
			}
			fail(w, 400, "数量须为 1 到 5000 的整数，前缀最多 16 位小写英文字母或数字，续建请使用上次返回的 offset")
			return
		}
		if claim.keyID == "" || !allow(in.Domain) {
			fail(w, 403, "未授权在此域名下创建邮箱")
			return
		}
		auditDomain = in.Domain
		timeout := 75 * time.Second
		if api.BulkTimeout > 0 {
			timeout = min(timeout, api.BulkTimeout)
		}
		ctx, cancel := context.WithTimeout(r.Context(), timeout)
		defer cancel()
		r = r.WithContext(ctx)
		if offset > 0 {
			root := claim.idemKey
			previous, err := claim.store.PreviousBatchReceipt(ctx, claim.keyID, root,
				mailboxPageKey(root, offset-mailboxBatchPage), r.URL.Path, hash)
			if err != nil && !errors.Is(err, integration.ErrIdempotencyMismatch) {
				fail(w, 503, "无法读取上一组创建记录，请稍后重试")
				return
			}
			prior := in
			prior.Count = mailboxBatchPage
			saved, valid := readMailboxBatchReceipt(previous, prior)
			if err != nil || !valid || !saved.canAdvance() {
				fail(w, 409, "无法续建，请核对原批次、当前进度和 24 小时有效期")
				return
			}
			claim.idemKey = mailboxPageKey(root, offset)
		}
		in.Count = min(mailboxBatchPage, total-offset)
		respond := func(passwords []string) {
			status = "ok"
			if receipt.Created == 0 {
				status = "error"
			} else if receipt.Failed > 0 {
				status = "partial"
			}
			api.answerMailboxBatch(w, receipt, passwords, total, offset, in)
		}
		claim, ok = claim.reserve(w, r, hash, func(res integration.IdempotencyReservation) {
			saved, valid := readMailboxBatchReceipt(res, in)
			if !valid {
				fail(w, 409, "无法验证批量创建回执")
				return
			}
			receipt = saved
			respond(nil)
		})
		if !ok {
			return
		}
		if !running.TryLock() {
			w.Header().Set("Retry-After", "2")
			claim.respond(w, r, 429, map[string]string{"error": "已有批次正在创建，请稍后重试"}, true)
			return
		}
		defer running.Unlock()
		target, err := api.Directory.FindDomainByName(ctx, in.Domain)
		if err == nil {
			switch {
			case !target.Enabled:
				err = domain.ErrDisabled
			case !target.AllocationEnabled:
				err = domain.ErrAllocationDisabled
			}
		}
		if err != nil {
			code, msg := directoryFailure(err)
			claim.respond(w, r, code, map[string]string{"error": msg}, true)
			return
		}
		receipt = newMailboxBatch(in)
		checkpoint := func(save context.Context, tx pgx.Tx) error {
			raw, err := json.Marshal(receipt)
			if err != nil {
				return err
			}
			return claim.store.CheckpointIdempotency(save, tx, claim.keyID, claim.idemKey, claim.lease, raw)
		}
		// Persist every planned address before contacting Stalwart. A crash
		// cannot turn a retry into a second set of accounts.
		if err := checkpoint(ctx, nil); err != nil {
			fail(w, 500, "无法保存批量创建计划")
			return
		}
		progress := func(int) {}
		if !open {
			progress = func(processed int) {
				api.batchProgress.Store(&mailboxBatchProgress{
					sessionKey: active.publicKey(), key: strings.ToLower(keys[0]), domain: in.Domain, offset: offset,
					Processed: processed, Created: receipt.Created, Failed: processed - receipt.Created,
				})
			}
			progress(0)
			defer api.batchProgress.Store(nil)
		}
		var passwords []string
		if target.EffectiveDefaultQuotaBytes > 0 {
			// Account-specific quota writes retain the original compensation path.
			passwords = receipt.create(ctx, api.Directory, target, in.SharedPassword, allow, checkpoint, progress)
		} else {
			passwords = receipt.createGroups(ctx, api.Directory, target, in.SharedPassword, allow, checkpoint, progress)
		}
		if !claim.finalize(w, r, http.StatusOK, receipt, false) {
			if receipt.Created > 0 {
				status = "partial"
			}
			return
		}
		respond(passwords)
	}
}
