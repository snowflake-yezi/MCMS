package receive

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"math/big"
	"mime"
	"net/http"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"
	"mcms/internal/domain"
	"mcms/internal/domaincore"
	"mcms/internal/inbox"
	"mcms/internal/integration"
)

type openKeyCtxKey struct{}

func (api *API) openKey(r *http.Request) integration.APIKey {
	k, _ := r.Context().Value(openKeyCtxKey{}).(integration.APIKey)
	return k
}

func (api *API) registerOpenAPI(router chi.Router) {
	router.Route("/open/v1", func(r chi.Router) {
		r.Use(func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				w.Header().Set("Cache-Control", "no-store")
				w.Header().Set("X-Content-Type-Options", "nosniff")
				if api.Integrations == nil {
					fail(w, 503, "开放平台服务未初始化")
					return
				}
				authHeader := strings.TrimSpace(req.Header.Get("Authorization"))
				token, ok := strings.CutPrefix(authHeader, "Bearer ")
				if !ok || strings.TrimSpace(token) == "" {
					fail(w, 401, "缺少 Authorization: Bearer <API Key>")
					return
				}
				key, err := api.Integrations.Authenticate(req.Context(), token)
				if err != nil {
					fail(w, 401, "API 密钥无效或已停用")
					return
				}
				next.ServeHTTP(w, req.WithContext(context.WithValue(req.Context(), openKeyCtxKey{}, key)))
			})
		})

		r.Get("/health", api.openHealth)
		r.Get("/domains", api.requireScope("domains:read", api.openListDomains))
		r.Post("/domains", api.requireScope("domains:write", api.openCreateDomain))
		r.Get("/domains/{id}/dns", api.requireScope("domains:read", api.openDomainDNS))

		r.Get("/mailboxes", api.requireScope("mailboxes:read", api.openListMailboxes))
		r.Post("/mailboxes", api.requireScope("mailboxes:write", api.openCreateMailbox))
		r.Patch("/mailboxes/{address}/settings", api.requireScope("mailboxes:write", api.openUpdateMailboxSettings))
		r.Patch("/mailboxes/{address}/password", api.requireScope("mailboxes:write", api.openResetMailboxPassword))
		r.Put("/mailboxes/{address}/aliases", api.requireScope("mailboxes:write", api.openUpdateMailboxAliases))
		r.Delete("/mailboxes/{address}", api.requireScope("mailboxes:write", api.openDeleteMailbox))

		r.Get("/messages", api.requireScope("messages:read", api.openListMessages))
		r.Get("/messages/{mailbox}/{id}", api.requireScope("messages:read", api.openMessageDetail))
		r.Get("/messages/{mailbox}/{id}/raw", api.requireScope("messages:read", api.openMessageRaw))
		r.Get("/messages/{mailbox}/{id}/attachments/{part}", api.requireScope("messages:read", api.openMessageAttachment))
		r.Get("/sync/messages", api.requireScope("messages:read", api.openSyncMessages))
		r.Get("/export/messages", api.requireScope("messages:read", api.openExportMessages))
	})
}

func (api *API) requireScope(scope string, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !api.openKey(r).HasScope(scope) {
			fail(w, 403, "API 密钥缺少所需权限："+scope)
			return
		}
		next(w, r)
	}
}

func (api *API) openAllowedMailboxes(key integration.APIKey, domainFilter, mailboxFilter string) ([]string, bool) {
	all := api.addresses()
	domainFilter = strings.ToLower(strings.TrimSpace(domainFilter))
	mailboxFilter = strings.ToLower(strings.TrimSpace(mailboxFilter))
	out := make([]string, 0, len(all))
	for _, addr := range all {
		if !key.AllowsAddress(addr) {
			continue
		}
		_, dom, _ := strings.Cut(addr, "@")
		if domainFilter != "" && dom != domainFilter {
			continue
		}
		if mailboxFilter != "" && addr != mailboxFilter {
			continue
		}
		out = append(out, addr)
	}
	if mailboxFilter != "" && len(out) == 0 {
		return nil, false
	}
	return out, true
}

func (api *API) openHealth(w http.ResponseWriter, r *http.Request) {
	key := api.openKey(r)
	mxHost := ""
	if api.Directory != nil {
		mxHost = api.Directory.MXHost()
	}
	answer(w, 200, map[string]any{
		"ok":             true,
		"keyId":          key.ID,
		"keyName":        key.Name,
		"scopes":         key.Scopes,
		"allowedDomains": key.AllowedDomains,
		"mxHost":         mxHost,
	})
}

func (api *API) openListDomains(w http.ResponseWriter, r *http.Request) {
	if api.Directory == nil {
		fail(w, 503, "目录服务未启用")
		return
	}
	key := api.openKey(r)
	items, err := api.Directory.List(r.Context())
	if err != nil {
		directoryError(w, err)
		return
	}
	filtered := make([]domain.Entry, 0, len(items))
	for _, item := range items {
		if key.AllowsDomain(item.Name) {
			filtered = append(filtered, item)
		}
	}
	answer(w, 200, map[string]any{"domains": filtered})
}

func (api *API) openCreateDomain(w http.ResponseWriter, r *http.Request) {
	if api.Directory == nil {
		fail(w, 503, "目录服务未启用")
		return
	}
	var input struct {
		Name string `json:"name"`
	}
	if !readJSON(w, r, &input) {
		return
	}
	key := api.openKey(r)
	if !key.AllowsDomain(input.Name) {
		fail(w, 403, "此 API 密钥未授权操作该域名")
		return
	}
	item, err := api.Directory.Create(r.Context(), input.Name)
	if errors.Is(err, domaincore.ErrConflict) {
		fail(w, 409, "该域名已存在")
		return
	}
	if err != nil {
		directoryError(w, err)
		return
	}
	answer(w, 201, map[string]any{"domain": item})
}

func (api *API) openDomainDNS(w http.ResponseWriter, r *http.Request) {
	if api.Directory == nil {
		fail(w, 503, "目录服务未启用")
		return
	}
	id := routeParam(r, "id")
	key := api.openKey(r)
	all, err := api.Directory.List(r.Context())
	if err != nil {
		directoryError(w, err)
		return
	}
	var matched *domain.Entry
	for i := range all {
		if all[i].ID == id || strings.EqualFold(all[i].Name, id) {
			matched = &all[i]
			break
		}
	}
	if matched == nil || !key.AllowsDomain(matched.Name) {
		fail(w, 404, "找不到指定域名")
		return
	}
	view, err := api.Directory.DNS(r.Context(), matched.ID, r.URL.Query().Get("check") == "true")
	if err != nil {
		directoryError(w, err)
		return
	}
	answer(w, 200, view)
}

func (api *API) openListMailboxes(w http.ResponseWriter, r *http.Request) {
	key := api.openKey(r)
	ids, _ := api.openAllowedMailboxes(key, r.URL.Query().Get("domain"), "")
	var stats map[string]inbox.MailboxStats
	if api.Store != nil && len(ids) > 0 {
		if loaded, err := api.Store.Stats(r.Context(), ids); err == nil {
			stats = loaded
		}
	}
	var records map[string]domain.MailboxRecord
	if api.Directory != nil {
		if loaded, err := api.Directory.ListMailboxRecords(r.Context()); err == nil {
			records = loaded
		}
	}
	items := make([]map[string]any, 0, len(ids))
	for _, addr := range ids {
		_, dom, _ := strings.Cut(addr, "@")
		st := stats[addr]
		rec := records[addr]
		aliases := rec.Aliases
		if aliases == nil {
			aliases = []domain.MailboxAlias{}
		}
		items = append(items, map[string]any{
			"id":             addr,
			"address":        addr,
			"domain":         dom,
			"description":    rec.Description,
			"usedBytes":      rec.UsedBytes,
			"quotaBytes":     rec.QuotaBytes,
			"aliases":        aliases,
			"messageCount":   st.TotalCount,
			"unreadCount":    st.UnreadCount,
			"lastReceivedAt": st.LastReceivedAt,
		})
	}
	answer(w, 200, map[string]any{"mailboxes": items})
}

func generateRandomPassword(length int) string {
	const alphabet = "ABCDEFGHJKLMNPQRSTUVWXYZabcdefghijkmnopqrstuvwxyz23456789-_!@#"
	out := make([]byte, length)
	max := big.NewInt(int64(len(alphabet)))
	for i := range out {
		n, err := rand.Int(rand.Reader, max)
		if err != nil {
			out[i] = alphabet[i%len(alphabet)]
		} else {
			out[i] = alphabet[n.Int64()]
		}
	}
	return string(out)
}

func (api *API) openCreateMailbox(w http.ResponseWriter, r *http.Request) {
	if api.Directory == nil {
		fail(w, 503, "目录服务未启用")
		return
	}
	key := api.openKey(r)
	idemKey := strings.TrimSpace(r.Header.Get("Idempotency-Key"))
	if len(idemKey) > 128 {
		fail(w, 400, "Idempotency-Key 过长")
		return
	}
	if idemKey != "" {
		status, cached, hit, err := api.Integrations.CheckIdempotency(r.Context(), key.ID, idemKey, r.Method, r.URL.Path)
		if err != nil {
			fail(w, 409, err.Error())
			return
		}
		if hit {
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			w.Header().Set("X-Idempotency-Replayed", "true")
			w.WriteHeader(status)
			_, _ = w.Write(cached)
			return
		}
	}

	var input struct {
		Domain               string              `json:"domain"`
		DomainID             string              `json:"domainId"`
		LocalPart            string              `json:"localPart"`
		Password             string              `json:"password"`
		AutoGeneratePassword bool                `json:"autoGeneratePassword"`
		Aliases              []domain.AliasInput `json:"aliases"`
	}
	if !readJSON(w, r, &input) {
		return
	}
	var target domain.Entry
	var err error
	if strings.TrimSpace(input.DomainID) != "" {
		all, listErr := api.Directory.List(r.Context())
		if listErr != nil {
			directoryError(w, listErr)
			return
		}
		found := false
		for _, item := range all {
			if item.ID == input.DomainID {
				target = item
				found = true
				break
			}
		}
		if !found {
			fail(w, 404, "找不到指定的 domainId")
			return
		}
	} else if strings.TrimSpace(input.Domain) != "" {
		target, err = api.Directory.FindDomainByName(r.Context(), input.Domain)
		if err != nil {
			directoryError(w, err)
			return
		}
	} else {
		fail(w, 400, "请提供 domain 或 domainId")
		return
	}

	if !key.AllowsDomain(target.Name) {
		fail(w, 403, "此 API 密钥未授权在该域名下创建邮箱")
		return
	}
	password := input.Password
	generated := false
	if password == "" && input.AutoGeneratePassword {
		password = generateRandomPassword(24)
		generated = true
	}
	address, err := api.Directory.CreateMailbox(r.Context(), target.ID, input.LocalPart, password)
	if errors.Is(err, domaincore.ErrConflict) {
		fail(w, 409, "该邮箱地址已存在")
		return
	}
	if err != nil {
		directoryError(w, err)
		return
	}
	aliases := []domain.MailboxAlias{}
	if len(input.Aliases) > 0 {
		if saved, aliasErr := api.Directory.UpdateMailboxAliases(r.Context(), address, input.Aliases); aliasErr == nil {
			aliases = saved
		}
	}
	mxHost := api.Directory.MXHost()
	respBody := map[string]any{
		"mailbox": map[string]any{
			"id":      address,
			"address": address,
			"domain":  target.Name,
			"aliases": aliases,
		},
		"connection": map[string]any{
			"host":           mxHost,
			"imapPort":       993,
			"smtpPort":       465,
			"submissionPort": 587,
			"jmapUrl":        "https://" + mxHost + "/.well-known/jmap",
		},
	}
	if generated {
		respBody["password"] = password
	}
	raw, _ := json.Marshal(respBody)
	if idemKey != "" {
		_ = api.Integrations.SaveIdempotency(r.Context(), key.ID, idemKey, r.Method, r.URL.Path, 201, raw)
	}
	api.audit(r, key.Name+" ("+key.KeyPrefix+")", "open_api", "open.mailbox.create", "mailbox", address, "Open API 远程创建邮箱: "+address, "ok", map[string]any{"domain": target.Name, "aliases": len(aliases)})
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(201)
	_, _ = w.Write(raw)
}

func (api *API) openUpdateMailboxSettings(w http.ResponseWriter, r *http.Request) {
	if api.Directory == nil {
		fail(w, 503, "目录服务未启用")
		return
	}
	address := strings.ToLower(strings.TrimSpace(routeParam(r, "address")))
	key := api.openKey(r)
	if !key.AllowsAddress(address) {
		fail(w, 403, "此 API 密钥未授权操作该邮箱")
		return
	}
	var input struct {
		QuotaBytes  *int64  `json:"quotaBytes"`
		Description *string `json:"description"`
	}
	if !readJSON(w, r, &input) {
		return
	}
	rec, err := api.Directory.UpdateMailboxSettings(r.Context(), address, input.QuotaBytes, input.Description)
	if err != nil {
		directoryError(w, err)
		return
	}
	api.audit(r, key.Name+" ("+key.KeyPrefix+")", "open_api", "open.mailbox.settings", "mailbox", address, "Open API 更新邮箱配额/备注", "ok", map[string]any{"quotaBytes": rec.QuotaBytes})
	answer(w, 200, map[string]any{"mailbox": rec})
}

func (api *API) openResetMailboxPassword(w http.ResponseWriter, r *http.Request) {
	if api.Directory == nil {
		fail(w, 503, "目录服务未启用")
		return
	}
	address := strings.ToLower(strings.TrimSpace(routeParam(r, "address")))
	if !api.openKey(r).AllowsAddress(address) {
		fail(w, 403, "此 API 密钥未授权操作该邮箱")
		return
	}
	var input struct {
		Password             string `json:"password"`
		AutoGeneratePassword bool   `json:"autoGeneratePassword"`
	}
	if !readJSON(w, r, &input) {
		return
	}
	password := input.Password
	generated := false
	if password == "" && input.AutoGeneratePassword {
		password = generateRandomPassword(24)
		generated = true
	}
	if err := api.Directory.ResetMailboxPassword(r.Context(), address, password); err != nil {
		directoryError(w, err)
		return
	}
	out := map[string]any{"ok": true, "address": address}
	if generated {
		out["password"] = password
	}
	answer(w, 200, out)
}

func (api *API) openUpdateMailboxAliases(w http.ResponseWriter, r *http.Request) {
	if api.Directory == nil {
		fail(w, 503, "目录服务未启用")
		return
	}
	address := strings.ToLower(strings.TrimSpace(routeParam(r, "address")))
	if !api.openKey(r).AllowsAddress(address) {
		fail(w, 403, "此 API 密钥未授权操作该邮箱")
		return
	}
	var input struct {
		Aliases []domain.AliasInput `json:"aliases"`
	}
	if !readJSON(w, r, &input) {
		return
	}
	saved, err := api.Directory.UpdateMailboxAliases(r.Context(), address, input.Aliases)
	if err != nil {
		directoryError(w, err)
		return
	}
	answer(w, 200, map[string]any{"address": address, "aliases": saved})
}

func (api *API) openDeleteMailbox(w http.ResponseWriter, r *http.Request) {
	if api.Directory == nil {
		fail(w, 503, "目录服务未启用")
		return
	}
	address := strings.ToLower(strings.TrimSpace(routeParam(r, "address")))
	if !api.openKey(r).AllowsAddress(address) {
		fail(w, 403, "此 API 密钥未授权操作该邮箱")
		return
	}
	if err := api.Directory.DeleteMailbox(r.Context(), address); err != nil {
		directoryError(w, err)
		return
	}
	answer(w, 200, map[string]any{"deleted": true, "address": address})
}

func (api *API) openListMessages(w http.ResponseWriter, r *http.Request) {
	if api.Store == nil {
		fail(w, 503, "索引尚未就绪")
		return
	}
	params := r.URL.Query()
	ids, ok := api.openAllowedMailboxes(api.openKey(r), params.Get("domain"), params.Get("mailbox"))
	if !ok {
		fail(w, 404, "找不到指定邮箱或无权限")
		return
	}
	limit, offset := 30, 0
	var err error
	if v := params.Get("limit"); v != "" {
		if limit, err = strconv.Atoi(v); err != nil || limit < 1 || limit > 100 {
			fail(w, 400, "limit 必须在 1–100 之间")
			return
		}
	}
	if v := params.Get("offset"); v != "" {
		if offset, err = strconv.Atoi(v); err != nil || offset < 0 {
			fail(w, 400, "offset 无效")
			return
		}
	}
	folder := params.Get("folder")
	if folder == "" {
		folder = "all"
	}
	res, err := api.Store.Search(r.Context(), inbox.Query{
		MailboxIDs:         ids,
		Text:               params.Get("q"),
		Folder:             folder,
		UnreadOnly:         params.Get("unread") == "true",
		StarredOnly:        params.Get("starred") == "true",
		HasAttachmentsOnly: params.Get("attachments") == "true",
		Limit:              limit,
		Offset:             offset,
	})
	if errors.Is(err, inbox.ErrInvalidQuery) {
		fail(w, 400, "检索参数无效")
		return
	}
	if err != nil {
		fail(w, 503, "暂时无法读取索引")
		return
	}
	answer(w, 200, res)
}

func (api *API) openFetchMessage(w http.ResponseWriter, r *http.Request, mode string) {
	box := strings.ToLower(strings.TrimSpace(routeParam(r, "mailbox")))
	id := routeParam(r, "id")
	ids, ok := api.openAllowedMailboxes(api.openKey(r), "", box)
	if !ok || len(ids) == 0 {
		fail(w, 404, "找不到邮箱或无权限")
		return
	}
	client := api.client(box)
	if client == nil {
		fail(w, 503, "邮箱未连接")
		return
	}
	messages, _, err := client.Get(r.Context(), []string{id})
	if err != nil {
		fail(w, 502, "暂时无法读取邮件")
		return
	}
	if len(messages) != 1 || messages[0].ID != id {
		fail(w, 404, "邮件不存在")
		return
	}
	msg := messages[0]
	if mode == "raw" || mode == "attachment" {
		blob, name := msg.BlobID, "message.eml"
		if mode == "attachment" {
			part := routeParam(r, "part")
			blob = ""
			for _, att := range msg.Attachments {
				if att.BlobID == part {
					blob, name = att.BlobID, att.Name
					break
				}
			}
		}
		if blob == "" {
			fail(w, 404, "找不到附件")
			return
		}
		stream, err := client.Download(r.Context(), blob)
		if err != nil {
			fail(w, 502, "暂时无法下载内容")
			return
		}
		defer stream.Close()
		w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": name}))
		w.Header().Set("Content-Type", "application/octet-stream")
		_, _ = io.Copy(w, stream)
		return
	}
	attachments := make([]map[string]any, 0, len(msg.Attachments))
	for _, att := range msg.Attachments {
		attachments = append(attachments, map[string]any{"id": att.BlobID, "name": att.Name, "type": att.Type, "size": att.Size})
	}
	answer(w, 200, struct {
		inbox.Item
		Text        string           `json:"text"`
		HTML        string           `json:"html,omitempty"`
		Truncated   bool             `json:"truncated"`
		Attachments []map[string]any `json:"attachments"`
	}{inbox.Summarize(box, msg), msg.Text, msg.HTML, msg.BodyTruncated, attachments})
}

func (api *API) openMessageDetail(w http.ResponseWriter, r *http.Request) {
	api.openFetchMessage(w, r, "detail")
}

func (api *API) openMessageRaw(w http.ResponseWriter, r *http.Request) {
	api.openFetchMessage(w, r, "raw")
}

func (api *API) openMessageAttachment(w http.ResponseWriter, r *http.Request) {
	api.openFetchMessage(w, r, "attachment")
}

func (api *API) openSyncMessages(w http.ResponseWriter, r *http.Request) {
	if api.Store == nil {
		fail(w, 503, "索引尚未就绪")
		return
	}
	params := r.URL.Query()
	ids, ok := api.openAllowedMailboxes(api.openKey(r), params.Get("domain"), params.Get("mailbox"))
	if !ok {
		fail(w, 404, "找不到指定邮箱或无权限")
		return
	}
	var cursor int64
	limit := 50
	var err error
	if v := params.Get("cursor"); v != "" {
		if cursor, err = strconv.ParseInt(v, 10, 64); err != nil || cursor < 0 {
			fail(w, 400, "cursor 必须是非负整数")
			return
		}
	}
	if v := params.Get("limit"); v != "" {
		if limit, err = strconv.Atoi(v); err != nil || limit < 1 || limit > 200 {
			fail(w, 400, "limit 必须在 1–200 之间")
			return
		}
	}
	page, err := api.Store.SyncAfter(r.Context(), ids, cursor, limit)
	if err != nil {
		fail(w, 503, "增量同步查询失败")
		return
	}
	answer(w, 200, page)
}

func (api *API) openExportMessages(w http.ResponseWriter, r *http.Request) {
	if api.Store == nil {
		fail(w, 503, "索引尚未就绪")
		return
	}
	params := r.URL.Query()
	ids, ok := api.openAllowedMailboxes(api.openKey(r), params.Get("domain"), params.Get("mailbox"))
	if !ok {
		fail(w, 404, "找不到指定邮箱或无权限")
		return
	}
	limit := 1000
	if v := params.Get("limit"); v != "" {
		parsed, err := strconv.Atoi(v)
		if err != nil || parsed < 1 || parsed > 5000 {
			fail(w, 400, "limit 必须在 1–5000 之间")
			return
		}
		limit = parsed
	}
	folder := params.Get("folder")
	if folder == "" {
		folder = "all"
	}
	w.Header().Set("Content-Type", "application/x-ndjson; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="mcms-messages.jsonl"`)
	w.WriteHeader(200)
	_ = api.Store.ExportJSONL(r.Context(), inbox.Query{
		MailboxIDs: ids,
		Text:       params.Get("q"),
		Folder:     folder,
		Limit:      limit,
	}, w)
}
