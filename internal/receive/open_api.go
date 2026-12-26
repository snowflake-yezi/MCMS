package receive

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"maps"
	"math/big"
	"mime"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
	"github.com/jackc/pgx/v5"
	"mcms/docs"
	"mcms/internal/domain"

	"mcms/internal/inbox"
	"mcms/internal/integration"
)

type openKeyCtxKey struct{}

func (api *API) openKey(r *http.Request) integration.APIKey {
	k, _ := r.Context().Value(openKeyCtxKey{}).(integration.APIKey)
	return k
}

func (api *API) authorizeOpen(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		if api.Integrations == nil {
			fail(w, 503, "开放平台服务未初始化")
			return
		}
		ip := api.clientIP(req)
		window, retry := api.openRates.beginAuth(ip, time.Now())
		if retry > 0 {
			w.Header().Set("Retry-After", strconv.Itoa(retry))
			fail(w, 429, "认证尝试过多，请稍后重试")
			return
		}
		authHeader := strings.TrimSpace(req.Header.Get("Authorization"))
		token, ok := strings.CutPrefix(authHeader, "Bearer ")
		if !ok || strings.TrimSpace(token) == "" {
			fail(w, 401, "缺少 Authorization: Bearer <API Key>")
			return
		}
		// Each token identifies one key. Admit by digest so an exhausted
		// bucket needs neither a credential lookup nor a usage write.
		token = strings.TrimSpace(token)
		digest := sha256.Sum256([]byte(token))
		bucketID := hex.EncodeToString(digest[:])
		if !api.allowOpenRequest(w, req.Method, bucketID) {
			api.openRates.refundAuth(ip, window)
			return
		}
		key, err := api.Integrations.Authenticate(req.Context(), token)
		if !errors.Is(err, integration.ErrInvalidAPIKey) {
			api.openRates.refundAuth(ip, window)
		}
		if err != nil {
			if errors.Is(err, integration.ErrInvalidAPIKey) {
				api.openRates.forget(bucketID)
				fail(w, 401, integration.ErrInvalidAPIKey.Error())
			} else {
				bucket, _, burst := api.openQuota(req.Method, bucketID)
				api.openRates.refund(bucket, burst)
				fail(w, 503, "开放平台认证服务暂不可用")
			}
			return
		}

		api.Integrations.TouchKeyUsed(key.ID)
		next.ServeHTTP(w, req.WithContext(context.WithValue(req.Context(), openKeyCtxKey{}, key)))
	})
}

func (api *API) registerOpenAPI(router chi.Router) {
	router.Route("/open/v1", func(r chi.Router) {
		r.Use(api.authorizeOpen)
		r.Get("/openapi.yaml", serveOpenSpec)
		r.Get("/health", api.openHealth)
		r.Get("/domains", api.requireScope("domains:read", api.openListDomains))
		r.Post("/domains", api.requireScope("domains:write", api.openCreateDomain))
		r.Get("/domains/{id}/dns", api.requireScope("domains:read", api.openDomainDNS))

		r.Get("/mailboxes", api.requireScope("mailboxes:read", api.openListMailboxes))
		r.Post("/mailboxes", api.requireScope("mailboxes:write", api.openCreateMailbox))
		r.Post("/mailboxes/batch", api.requireScope("mailboxes:write", api.createMailboxBatch(true)))
		r.Post("/mailboxes/direct", api.requireScope("mailboxes:write", api.openCreateDirectMailbox))
		r.Patch("/mailboxes/{address}/settings", api.requireScope("mailboxes:write", api.openUpdateMailboxSettings))
		r.Patch("/mailboxes/{address}/password", api.requireScope("mailboxes:write", api.openResetMailboxPassword))
		r.Put("/mailboxes/{address}/aliases", api.requireScope("mailboxes:write", api.openUpdateMailboxAliases))
		r.Delete("/mailboxes/{address}", api.requireScope("mailboxes:write", api.openDeleteMailbox))

		r.Post("/messages/send", api.requireScope("messages:send", api.sendMessage))
		r.Get("/sent", api.requireAnyScope(api.listSent, "messages:send", "messages:read"))
		r.Get("/sent/{id}", api.requireAnyScope(api.getSent, "messages:send", "messages:read"))
		r.Get("/messages", api.requireScope("messages:read", api.openListMessages))
		r.Get("/messages/{mailbox}/{id}", api.requireScope("messages:read", api.openMessageDetail))
		r.Get("/messages/{mailbox}/{id}/raw", api.requireScope("messages:read", api.openMessageRaw))
		r.Get("/messages/{mailbox}/{id}/attachments/{part}", api.requireScope("messages:read", api.openMessageAttachment))
		r.Get("/sync/messages", api.requireScope("messages:read", api.openSyncMessages))
		r.Get("/export/messages", api.requireScope("messages:read", api.openExportMessages))
	})
}

func (api *API) requireScope(scope string, next http.HandlerFunc) http.HandlerFunc {
	return api.requireAnyScope(next, scope)
}
func (api *API) requireAnyScope(next http.HandlerFunc, scopes ...string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !slices.ContainsFunc(scopes, api.openKey(r).HasScope) {
			fail(w, 403, "API 密钥缺少所需权限："+strings.Join(scopes, " / "))
			return
		}
		next(w, r)
	}
}

func (api *API) openMailboxScope(key integration.APIKey, target ...string) inbox.MailboxScope {
	s := api.mailboxScopeBase(target...)
	s.Domains = key.AllowedDomains
	s.RestrictAliasDomains = len(s.Domains) > 0
	s.AllManaged = len(s.Domains) == 0
	for addr := range s.StaticOwners {
		if !key.AllowsAddress(addr) {
			delete(s.StaticOwners, addr)
		}
	}
	return s
}

// Static identities come from the currently admitted client registry. A row
// left in the database by a removed or isolated client is insufficient.
func (api *API) openStaticOwners(key integration.APIKey, dom, box string, excluded []string) map[string]string {
	owners := map[string]string{}
	api.boxesMutex.RLock()
	defer api.boxesMutex.RUnlock()
	for addr, entry := range api.Clients {
		if entry.static && entry.uid != "" && openAddressAllowed(key, addr, dom, box, excluded) {
			owners[addr] = entry.uid
		}
	}
	return owners
}

func openAddressAllowed(key integration.APIKey, addr, dom, box string, excluded []string) bool {
	return key.AllowsAddress(addr) && (dom == "" || dom == addressDomain(addr)) && (box == "" || box == addr) && !slices.Contains(excluded, addr)
}

func (api *API) resolveOpenScope(ctx context.Context, key integration.APIKey, dom, box string) ([]string, map[string]string, map[string]domain.MailboxRecord, bool, error) {
	dom = strings.ToLower(strings.TrimSpace(dom))
	box = strings.ToLower(strings.TrimSpace(box))
	if box != "" {
		s := api.openMailboxScope(key, box)
		if api.persisted(s) {
			if !openAddressAllowed(key, box, dom, box, s.ExcludedAddresses) {
				return nil, nil, nil, false, nil
			}
			b, found, err := api.Store.ResolveMailbox(ctx, s, box)
			if err != nil || !found {
				return nil, nil, nil, false, err
			}
			return []string{box}, map[string]string{box: b.MailboxUID}, map[string]domain.MailboxRecord{box: b.MailboxRecord}, true, nil
		}
	}
	var excluded []string
	var records map[string]domain.MailboxRecord
	if api.Directory != nil {
		var err error
		records, err = api.Directory.ListMailboxRecords(ctx)
		if err != nil {
			return nil, nil, nil, false, err
		}
		excluded = api.Directory.ExcludedAddresses()
	}
	owners := api.openStaticOwners(key, dom, box, excluded)
	if api.Auth == nil && api.JMAPURL == "" {
		for _, mb := range api.Config.Mailboxes {
			addr := mb.Address
			if owners[addr] == "" && openAddressAllowed(key, addr, dom, box, excluded) {
				owners[addr] = "static:" + addr
			}
		}
	}
	for addr, rec := range records {
		delete(owners, addr) // Managed records always take precedence, including unresolved ones.
		if rec.AccountID != "" && rec.MailboxUID != "" && openAddressAllowed(key, addr, dom, box, excluded) {
			owners[addr] = rec.MailboxUID
		}
	}
	ids := slices.Sorted(maps.Keys(owners))
	return ids, owners, records, box == "" || len(ids) > 0, nil
}

func serveOpenSpec(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/yaml; charset=utf-8")
	if r.URL.Query().Get("download") == "1" {
		w.Header().Set("Content-Disposition", `attachment; filename="mcms-open-v1.openapi.yaml"`)
	}
	_, _ = w.Write(docs.OpenAPIOpenV1)
}

func (api *API) openConnectionInfo() map[string]any {
	connection := map[string]any{}
	if api.PublicIMAPHost != "" {
		connection["imap"] = map[string]any{"host": api.PublicIMAPHost, "port": api.PublicIMAPPort, "security": "TLS"}
	}
	if api.PublicSMTPHost != "" {
		connection["smtp"] = map[string]any{"host": api.PublicSMTPHost, "sslPort": api.PublicSMTPSSLPort, "starttlsPort": api.PublicSMTPStartTLSPort}
	}
	if api.PublicJMAPURL != "" {
		connection["jmap"] = map[string]string{"url": api.PublicJMAPURL}
	}
	return connection
}

func (api *API) openHealth(w http.ResponseWriter, r *http.Request) {
	key := api.openKey(r)
	mxHost := ""
	if api.Directory != nil {
		mxHost = api.Directory.MXHost()
	}
	body := map[string]any{
		"ok":             true,
		"keyId":          key.ID,
		"keyName":        key.Name,
		"scopes":         key.Scopes,
		"allowedDomains": key.AllowedDomains,
		"mxHost":         mxHost,
	}
	if connection := api.openConnectionInfo(); len(connection) > 0 {
		body["connection"] = connection
	}
	answer(w, 200, body)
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
	audit := api.mutationAudit(w, r, "open.domain.create", "domain")
	w = audit.writer
	defer audit.finish()
	if api.Directory == nil {
		fail(w, 503, "目录服务未启用")
		return
	}
	var input struct {
		Name string `json:"name"`
	}
	hash, ok := readOpenJSON(w, r, &input, 16<<10)
	if !ok {
		return
	}
	key := api.openKey(r)
	if !key.AllowsDomain(input.Name) {
		fail(w, 403, "此 API 密钥未授权操作该域名")
		return
	}
	claim, ok := api.reserveOpen(w, r, hash)
	if !ok {
		return
	}
	item, err := api.Directory.Create(r.Context(), input.Name)
	if err != nil {
		audit.markPartial(err)
		status, msg := directoryFailure(err)
		claim.respond(w, r, status, map[string]string{"error": msg}, status < 500)
		return
	}
	audit.id = item.ID
	body := map[string]any{"domain": item}
	if claim.finalize(w, r, 201, body, false) {
		answer(w, 201, body)
	} else {
		audit.partial = true
	}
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
	page, err := parseMailboxPage(r.URL.Query())
	if err != nil {
		fail(w, 400, err.Error())
		return
	}
	s := api.openMailboxScope(key, page.target()...)
	if api.persisted(s) {
		api.writeSQLMailboxPage(w, r, page, s)
		return
	}
	ids, owners, records, _, err := api.resolveOpenScope(r.Context(), key, "", page.address)
	if err != nil {
		directoryError(w, err)
		return
	}
	if page.exact && page.address == "" {
		ids = nil
	}
	var stats map[string]inbox.MailboxStats
	if api.Store != nil && len(ids) > 0 {
		stats, err = api.Store.StatsVerified(r.Context(), ids, owners)
		if errors.Is(err, inbox.ErrMailboxChanged) {
			fail(w, 409, "邮箱身份已变更")
			return
		}
		if err != nil {
			fail(w, 503, "暂时无法读取索引")
			return
		}
	}
	var excluded []string
	if api.Directory != nil {
		excluded = api.Directory.ExcludedAddresses()
	}
	allowsAlias := func(addr string) bool { return key.AllowsAddress(addr) && !slices.Contains(excluded, addr) }
	if records == nil {
		records = make(map[string]domain.MailboxRecord, len(ids))
	}
	for _, addr := range ids {
		if _, found := records[addr]; !found {
			records[addr] = domain.MailboxRecord{Address: addr, MailboxUID: owners[addr]}
		}
	}
	api.writeMailboxPage(w, r, page, ids, records, stats, allowsAlias, api.openConnectionInfo())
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

type openMailboxCreateInput struct {
	direct               bool
	Domain               string              `json:"domain"`
	DomainID             string              `json:"domainId"`
	LocalPart            string              `json:"localPart"`
	Password             string              `json:"password"`
	QuotaBytes           *int64              `json:"quotaBytes"`
	Description          string              `json:"description"`
	AutoGeneratePassword bool                `json:"autoGeneratePassword"`
	Aliases              []domain.AliasInput `json:"aliases"`
}

func (api *API) openCreateMailbox(w http.ResponseWriter, r *http.Request) {
	audit := api.mutationAudit(w, r, "open.mailbox.create", "mailbox")
	w = audit.writer
	defer audit.finish()
	if api.Directory == nil {
		fail(w, 503, "目录服务未启用")
		return
	}
	key := api.openKey(r)
	var input openMailboxCreateInput
	hash, ok := readOpenJSON(w, r, &input, 16<<10)
	if !ok {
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
			audit.markPartial(err)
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
	claim, ok := api.reserveOpen(w, r, hash)
	if !ok {
		return
	}
	api.createOpenMailbox(r, audit, claim, target, input)
}

func (api *API) createOpenMailbox(r *http.Request, audit *mutationAudit, claim openClaim, target domain.Entry, input openMailboxCreateInput) {
	w := audit.writer
	key := api.openKey(r)
	password := input.Password
	generated := false
	if password == "" && input.AutoGeneratePassword {
		password = generateRandomPassword(24)
		generated = true
	}
	var respBody map[string]any
	var receipt json.RawMessage
	beforeCommit := func(ctx context.Context, tx pgx.Tx, address string, aliases []domain.MailboxAlias) error {
		var quota int64
		var desc string
		if err := tx.QueryRow(ctx, `SELECT quota_bytes,description FROM mcms_managed_mailbox WHERE address=$1`, address).Scan(&quota, &desc); err != nil {
			return err
		}
		respBody = map[string]any{
			"mailbox": map[string]any{
				"id":      address,
				"address": address,
				"domain":  target.Name, "quotaBytes": quota, "description": desc,
				"aliases": aliases,
			},
		}
		connection := api.openConnectionInfo()
		if len(connection) > 0 {
			respBody["connection"] = connection
		}
		if generated {
			respBody["passwordOnlyReturnedOnce"] = true
		}
		if claim.idemKey == "" {
			return nil
		}
		raw, err := json.Marshal(respBody)
		if err != nil {
			return err
		}
		receipt, err = integration.CompleteIdempotencyTx(ctx, tx, claim.keyID, claim.idemKey, claim.lease, 201, raw)
		return err
	}
	rec, err := api.Directory.CreateMailboxWithOptions(r.Context(), target.ID, input.LocalPart, password, domain.CreateMailboxOptions{QuotaBytes: input.QuotaBytes, Description: input.Description}, input.Aliases, key.AllowsDomain, beforeCommit)
	if err != nil {
		audit.markPartial(err)
		status, msg := directoryFailure(err)
		// The domain may have stopped accepting new accounts while creation
		// waited for its lock. Match the direct endpoint's empty-pool response.
		if input.direct && (errors.Is(err, domain.ErrAllocationDisabled) || errors.Is(err, domain.ErrDisabled)) {
			status, msg = http.StatusConflict, noAllocatableDomain
		}
		claim.respond(w, r, status, map[string]string{"error": msg}, status < 500 || errors.Is(err, domain.ErrCreateNotApplied))
		return
	}
	audit.id = rec.Address
	api.scheduler.PromoteNow(rec.Address)

	if generated {
		respBody["password"] = password
	} else if receipt != nil {
		answer(w, 201, receipt)
		return
	}
	answer(w, 201, respBody)
}

func (api *API) openUpdateMailboxSettings(w http.ResponseWriter, r *http.Request) {
	audit := api.mutationAudit(w, r, "open.mailbox.settings", "mailbox")
	w = audit.writer
	defer audit.finish()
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
		audit.markPartial(err)
		directoryError(w, err)
		return
	}
	audit.id = address
	rec.Aliases = slices.DeleteFunc(rec.Aliases, func(a domain.MailboxAlias) bool { return !key.AllowsAddress(a.Address) })
	answer(w, 200, map[string]any{"mailbox": rec})
}

func (api *API) openResetMailboxPassword(w http.ResponseWriter, r *http.Request) {
	audit := api.mutationAudit(w, r, "open.mailbox.password.reset", "mailbox")
	w = audit.writer
	defer audit.finish()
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
	if err := api.Directory.ResetMailboxPasswordScoped(r.Context(), address, password, api.openKey(r).AllowsDomain); err != nil {
		audit.markPartial(err)
		directoryError(w, err)
		return
	}
	out := map[string]any{"ok": true, "address": address}
	if generated {
		out["password"] = password
	}
	audit.id = address
	answer(w, 200, out)
}

func (api *API) openUpdateMailboxAliases(w http.ResponseWriter, r *http.Request) {
	audit := api.mutationAudit(w, r, "open.mailbox.aliases.update", "mailbox")
	w = audit.writer
	defer audit.finish()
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
	saved, err := api.Directory.UpdateMailboxAliasesScoped(r.Context(), address, input.Aliases, api.openKey(r).AllowsDomain)
	if err != nil {
		audit.markPartial(err)
		directoryError(w, err)
		return
	}
	audit.id = address
	answer(w, 200, map[string]any{"address": address, "aliases": saved})
}

func (api *API) openDeleteMailbox(w http.ResponseWriter, r *http.Request) {
	audit := api.mutationAudit(w, r, "open.mailbox.delete", "mailbox")
	w = audit.writer
	defer audit.finish()
	if api.Directory == nil {
		fail(w, 503, "目录服务未启用")
		return
	}
	address := strings.ToLower(strings.TrimSpace(routeParam(r, "address")))
	if !api.openKey(r).AllowsAddress(address) {
		fail(w, 403, "此 API 密钥未授权操作该邮箱")
		return
	}
	if err := api.Directory.DeleteMailboxScoped(r.Context(), address, api.openKey(r).AllowsDomain); err != nil {
		audit.markPartial(err)
		directoryError(w, err)
		return
	}
	audit.id = address
	answer(w, 200, map[string]any{"deleted": true, "address": address})
}

func (api *API) openListMessages(w http.ResponseWriter, r *http.Request) {
	if api.Store == nil {
		fail(w, 503, "索引尚未就绪")
		return
	}
	params := r.URL.Query()
	searchIn := params.Get("searchIn")
	if len(params["searchIn"]) > 1 || (searchIn != "" && searchIn != "all" && searchIn != "body") ||
		(searchIn == "body" && (len(params["q"]) != 1 || strings.TrimSpace(params.Get("q")) == "")) {
		fail(w, http.StatusBadRequest, "检索范围或正文关键词无效")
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
	query := inbox.Query{
		Sender: params.Get("sender"), After: params.Get("after"), Before: params.Get("before"), MessageID: params.Get("messageId"),
		Text:               params.Get("q"),
		BodyOnly:           searchIn == "body",
		Folder:             folder,
		UnreadOnly:         params.Get("unread") == "true",
		StarredOnly:        params.Get("starred") == "true",
		HasAttachmentsOnly: params.Get("attachments") == "true",
		Limit:              limit,
		Offset:             offset,
	}
	key := api.openKey(r)
	box := strings.ToLower(strings.TrimSpace(params.Get("mailbox")))
	dom := strings.ToLower(strings.TrimSpace(params.Get("domain")))
	s := api.openMailboxScope(key, box)
	if box == "" {
		s = api.openMailboxScope(key)
	}
	if api.Directory != nil {
		query.ExcludedAddresses = api.Directory.ExcludedAddresses()
	}
	switch {
	case dom != "" && !key.AllowsDomain(dom):
		answer(w, 200, inbox.Result{Items: []inbox.Item{}, SearchIn: searchIn})
		return
	case box == "" && api.persisted(s):
		query.ScopeStaticOwners = s.StaticOwners
		query.ScopeDomains = s.Domains
		if dom != "" {
			query.ScopeDomains = []string{dom}
		}
		query.ScopeAll = len(query.ScopeDomains) == 0
	default:
		ids, owners, _, ok, err := api.resolveOpenScope(r.Context(), key, dom, box)
		if err != nil {
			directoryError(w, err)
			return
		}
		query.Owners = owners
		if !ok {
			fail(w, 404, "找不到指定邮箱或无权限")
			return
		}
		query.MailboxIDs = ids
		if box != "" {
			api.promoteMailboxes(box)
		}
	}
	res, err := api.Store.Search(r.Context(), query)
	if errors.Is(err, inbox.ErrMailboxChanged) {
		fail(w, 409, "邮箱身份已变更")
		return
	}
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
	ids, owners, _, ok, err := api.resolveOpenScope(r.Context(), api.openKey(r), "", box)
	if err != nil {
		directoryError(w, err)
		return
	}
	if !ok || len(ids) == 0 {
		fail(w, 404, "找不到邮箱或无权限")
		return
	}
	client := api.clientForUID(box, owners[box])
	if client == nil {
		fail(w, 409, "邮箱身份已变更")
		return
	}
	api.promoteMailboxes(box)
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
		copyDownload(w, stream)
		return
	}
	api.writeMessageDetail(w, r, client, box, owners[box], msg)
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

// Static templates remain configured while an unsuccessful probe isolates
// their clients. Read the startup set independently of the admitted registry.
func (api *API) configuredOpenStatics(key integration.APIKey, dom string, excluded []string) []string {
	api.boxesMutex.RLock()
	defer api.boxesMutex.RUnlock()
	configured := api.staticAddresses
	if configured == nil {
		for addr, entry := range api.Clients {
			if entry.static {
				configured = append(configured, addr)
			}
		}
	}
	var allowed []string
	for _, addr := range configured {
		if openAddressAllowed(key, addr, dom, "", excluded) {
			allowed = append(allowed, addr)
		}
	}
	return allowed
}

func (api *API) openSyncMessages(w http.ResponseWriter, r *http.Request) {
	if api.Store == nil {
		fail(w, 503, "索引尚未就绪")
		return
	}
	params := r.URL.Query()
	var err error
	var cursor int64
	limit := 50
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
	key := api.openKey(r)
	dom, box := strings.ToLower(strings.TrimSpace(params.Get("domain"))), strings.ToLower(strings.TrimSpace(params.Get("mailbox")))
	scope := api.openMailboxScope(key)
	var page inbox.SyncPage
	if box == "" && (api.persisted(scope) || api.Auth != nil) {
		if dom != "" {
			if !scope.AllManaged && !slices.Contains(scope.Domains, dom) {
				answer(w, 200, inbox.SyncPage{Items: []inbox.Item{}, NextCursor: cursor})
				return
			}
			scope.AllManaged = false
			scope.Domains = []string{dom}
		}
		configured := api.configuredOpenStatics(key, dom, scope.ExcludedAddresses)
		if api.Directory == nil {
			// Static-only installations must never admit leftover managed rows.
			scope.AllManaged = false
			scope.Domains = nil
			scope.ExplicitOwners = make(map[string]string, len(configured))
			for _, addr := range configured {
				if uid := scope.StaticOwners[addr]; uid != "" {
					scope.ExplicitOwners[addr] = uid
				}
			}
		}
		page, err = api.Store.SyncAfterScoped(r.Context(), scope, configured, cursor, limit)
	} else {
		ids, owners, _, ok, e := api.resolveOpenScope(r.Context(), key, dom, box)
		if e != nil {
			directoryError(w, e)
			return
		}
		if !ok {
			fail(w, 404, "找不到指定邮箱或无权限")
			return
		}
		page, err = api.Store.SyncAfterVerified(r.Context(), ids, owners, cursor, limit)
	}
	if errors.Is(err, inbox.ErrMailboxChanged) {
		fail(w, 409, "邮箱身份已变更")
		return
	}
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
	ids, owners, _, ok, err := api.resolveOpenScope(r.Context(), api.openKey(r), params.Get("domain"), params.Get("mailbox"))
	if err != nil {
		directoryError(w, err)
		return
	}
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
	stream, err := api.Store.OpenExportJSONL(r.Context(), inbox.Query{
		MailboxIDs: ids, Owners: owners,
		Text:   params.Get("q"),
		Folder: folder,
		Limit:  limit,
	})
	if errors.Is(err, inbox.ErrMailboxChanged) {
		fail(w, 409, "邮箱身份已变更")
		return
	}
	if errors.Is(err, inbox.ErrInvalidQuery) {
		fail(w, 400, "检索参数无效")
		return
	}
	if err != nil {
		fail(w, 503, "暂时无法读取索引")
		return
	}
	w.Header().Set("Content-Type", "application/x-ndjson; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="mcms-messages.jsonl"`)
	w.WriteHeader(200)
	if err := stream(w); err != nil {
		slog.Warn("Open API export interrupted", "error", err)
		panic(http.ErrAbortHandler)
	}
}

type mutationAudit struct {
	writer  middleware.WrapResponseWriter
	id      string
	partial bool
	record  func(string, string)
}

func (api *API) mutationAudit(w http.ResponseWriter, r *http.Request, action, resource string) *mutationAudit {
	return &mutationAudit{writer: middleware.NewWrapResponseWriter(w, r.ProtoMajor), id: routeParam(r, "address"), record: func(id, status string) { api.openAudit(r, action, resource, id, status) }}
}
func (a *mutationAudit) markPartial(err error) {
	a.partial = errors.Is(err, domain.ErrPartialMutation) || errors.Is(err, domain.ErrAliasRollback)
}
func (a *mutationAudit) finish() {
	status := "error"
	if a.partial {
		status = "partial"
	} else if code := a.writer.Status(); code >= 200 && code < 300 {
		status = "ok"
	}
	a.record(a.id, status)
}

func openActor(key integration.APIKey) string { return key.Name + " (" + key.KeyPrefix + ")" }
func (api *API) openAudit(r *http.Request, action, resource, id, status string) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 10*time.Second)
	defer cancel()
	api.audit(r.WithContext(ctx), openActor(api.openKey(r)), "open_api", action, resource, id, action, status, nil)
}

// Hash the bytes as the bounded decoder consumes them, including trailing whitespace.
func readOpenJSON(w http.ResponseWriter, r *http.Request, into any, limit int64) (string, bool) {
	key := strings.TrimSpace(r.Header.Get("Idempotency-Key"))
	if key == "" {
		return "", readLimitedJSON(w, r, into, limit)
	}
	if len(key) > 128 {
		fail(w, 400, "Idempotency-Key 过长")
		return "", false
	}
	h := sha256.New()
	body := r.Body
	defer func() { r.Body = body }()
	r.Body = io.NopCloser(io.TeeReader(body, h))
	ok := readLimitedJSON(w, r, into, limit)
	return hex.EncodeToString(h.Sum(nil)), ok
}

type openClaim struct {
	store          *integration.Store
	keyID, idemKey string
	lease          time.Time
}

func (api *API) reserveOpen(w http.ResponseWriter, r *http.Request, hash string) (openClaim, bool) {
	return api.reserveOpenWithReplay(w, r, hash, nil)
}
func (api *API) reserveOpenWithReplay(w http.ResponseWriter, r *http.Request, hash string, replay func(integration.IdempotencyReservation)) (openClaim, bool) {
	c := openClaim{store: api.Integrations, keyID: api.openKey(r).ID, idemKey: strings.TrimSpace(r.Header.Get("Idempotency-Key"))}
	return c.reserve(w, r, hash, replay)
}

func (c openClaim) reserve(w http.ResponseWriter, r *http.Request, hash string, replay func(integration.IdempotencyReservation)) (openClaim, bool) {
	if c.idemKey == "" {
		return c, true
	}
	res, err := c.store.ReserveIdempotency(r.Context(), c.keyID, c.idemKey, r.Method, r.URL.Path, hash)
	switch {
	case errors.Is(err, integration.ErrIdempotencyInProgress):
		w.Header().Set("Retry-After", "2")
		fail(w, 409, err.Error())
	case errors.Is(err, integration.ErrIdempotencyMismatch):
		fail(w, 409, err.Error())
	case err != nil:
		fail(w, 500, "无法获取幂等请求记录")
	case res.Replayed:
		w.Header().Set("X-Idempotency-Replayed", "true")
		if replay != nil {
			replay(res)
		} else {
			answer(w, res.Status, json.RawMessage(res.Body))
		}
	default:
		c.lease = res.LeaseUntil
		return c, true
	}
	return c, false
}

func (c openClaim) respond(w http.ResponseWriter, r *http.Request, status int, body any, release bool) {
	if c.finalize(w, r, status, body, release) {
		answer(w, status, body)
	}
}

// Finish before writing headers. Callers supply a replay-safe response body.
func (c openClaim) finalize(w http.ResponseWriter, r *http.Request, status int, body any, release bool) bool {
	if c.idemKey == "" {
		return true
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 10*time.Second)
	defer cancel()
	var err error
	if release {
		err = c.store.ReleaseIdempotency(ctx, c.keyID, c.idemKey, c.lease)
	} else {
		var raw []byte
		raw, err = json.Marshal(body)
		if err == nil {
			err = c.store.CompleteIdempotency(ctx, c.keyID, c.idemKey, c.lease, status, raw)
		}
	}
	if err != nil {
		slog.Error("finalizing Open API request", "error", err)
		fail(w, 500, "无法保存幂等请求结果")
		return false
	}
	return true
}
