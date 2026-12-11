package receive

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"
	"mcms/internal/delivery"
	"mcms/internal/inbox"
	"mcms/internal/ops"
	"mcms/internal/stalwart"
)

func (api *API) requireOps(w http.ResponseWriter) bool {
	if api.Ops == nil {
		fail(w, 503, "运维控制面尚未初始化")
		return false
	}
	return true
}

func (api *API) audit(r *http.Request, actor, actorType, action, resourceType, resourceID, summary, status string, meta map[string]any) {
	if api.Ops == nil {
		return
	}
	if active, ok := r.Context().Value(sessionKey{}).(session); ok && active.identity.AuthSource != "" {
		if meta == nil {
			meta = map[string]any{}
		}
		meta["authSource"] = active.identity.AuthSource
		meta["principalId"] = principalID(active.identity)
	}
	if actor == "" {
		if u, ok := api.current(r); ok {
			actor = u.Name
		} else {
			actor = "admin"
		}
	}
	api.Ops.RecordAudit(r.Context(), ops.AuditInput{
		Actor:        actor,
		ActorType:    actorType,
		Action:       action,
		ResourceType: resourceType,
		ResourceID:   resourceID,
		Summary:      summary,
		Status:       status,
		IPAddress:    api.clientIP(r),
		Metadata:     meta,
	})
}

func (api *API) registerOpsAdmin(router, scoped chi.Router) {
	scoped.Patch("/mailboxes/{address}/settings", api.adminUpdateMailboxSettings)
	scoped.Get("/mailboxes/{address}/vacation", api.adminGetMailboxVacation)
	scoped.Put("/mailboxes/{address}/vacation", api.adminSetMailboxVacation)

	router.Get("/rules", api.adminListRules)
	router.Post("/rules", api.adminCreateRule)
	router.Put("/rules/{id}", api.adminUpdateRule)
	router.Delete("/rules/{id}", api.adminDeleteRule)
	router.Post("/rules/test", api.adminTestRules)

	scoped.Get("/quarantine", api.adminListQuarantine)
	scoped.Post("/quarantine/release", api.adminQuarantineRelease)
	scoped.Post("/quarantine/delete", api.adminQuarantineDelete)

	router.Get("/relays", api.adminListRelays)
	router.Post("/relays", api.adminCreateRelay)
	router.Put("/relays/{id}", api.adminUpdateRelay)
	router.Delete("/relays/{id}", api.adminDeleteRelay)
	router.Post("/relays/{id}/test-send", api.adminRelaySend)
	router.Post("/relays/{id}/test", api.adminTestRelay)

	router.Get("/relay-routes", api.adminListRelayRoutes)
	router.Put("/relay-routes/{domain}", api.adminSetRelayRoute)
	router.Delete("/relay-routes/{domain}", api.adminDeleteRelayRoute)

	router.Get("/diagnostics", api.adminDiagnostics)
	router.Post("/diagnostics/run", api.adminDiagnostics)

	router.Get("/logs/audit", api.adminListAuditLogs)
	scoped.Get("/logs/deliveries", api.adminListDeliveryLogs)
}

func (api *API) adminUpdateMailboxSettings(w http.ResponseWriter, r *http.Request) {
	address := strings.ToLower(strings.TrimSpace(routeParam(r, "address")))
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
	api.audit(r, "", "admin", "mailbox.settings.update", "mailbox", address, "更新邮箱配额或备注配置", "ok", map[string]any{
		"quotaBytes":  rec.QuotaBytes,
		"description": rec.Description,
	})
	rec.Aliases = adminSession(r).visibleAliases(rec.Aliases)
	answer(w, 200, map[string]any{"mailbox": rec})
}

func (api *API) adminGetMailboxVacation(w http.ResponseWriter, r *http.Request) {
	address := strings.ToLower(strings.TrimSpace(routeParam(r, "address")))
	client := api.client(address)
	if client == nil {
		fail(w, 404, "邮箱尚未就绪或不存在")
		return
	}
	vac, err := client.GetVacation(r.Context())
	if err != nil {
		fail(w, 502, "无法从内核读取自动回复设置")
		return
	}
	answer(w, 200, map[string]any{"address": address, "vacation": vac})
}

func (api *API) adminSetMailboxVacation(w http.ResponseWriter, r *http.Request) {
	address := strings.ToLower(strings.TrimSpace(routeParam(r, "address")))
	client := api.client(address)
	if client == nil {
		fail(w, 404, "邮箱尚未就绪或不存在")
		return
	}
	var input stalwart.VacationResponse
	if !readJSON(w, r, &input) {
		return
	}
	if input.FromDate != nil && strings.TrimSpace(*input.FromDate) == "" {
		input.FromDate = nil
	}
	if input.ToDate != nil && strings.TrimSpace(*input.ToDate) == "" {
		input.ToDate = nil
	}
	if err := client.SetVacation(r.Context(), input); err != nil {
		fail(w, 502, "保存自动回复设置失败: "+err.Error())
		return
	}
	api.audit(r, "", "admin", "mailbox.vacation.update", "mailbox", address, "更新假期自动回复规则", "ok", map[string]any{
		"isEnabled": input.IsEnabled,
	})
	answer(w, 200, map[string]any{"address": address, "vacation": input})
}

func (api *API) adminListRules(w http.ResponseWriter, r *http.Request) {
	if !api.requireOps(w) {
		return
	}
	rules, err := api.Ops.ListRules(r.Context())
	if err != nil {
		fail(w, 500, "无法读取分拣规则")
		return
	}
	answer(w, 200, map[string]any{"rules": rules})
}

func (api *API) adminCreateRule(w http.ResponseWriter, r *http.Request) {
	if !api.requireOps(w) {
		return
	}
	var in ops.RuleInput
	if !readJSON(w, r, &in) {
		return
	}
	rule, err := api.Ops.CreateRule(r.Context(), in)
	if err != nil {
		fail(w, 400, err.Error())
		return
	}
	api.audit(r, "", "admin", "rule.create", "rule", rule.ID, "新建入站分拣规则: "+rule.Name, "ok", map[string]any{"action": rule.Action})
	answer(w, 201, map[string]any{"rule": rule})
}

func (api *API) adminUpdateRule(w http.ResponseWriter, r *http.Request) {
	if !api.requireOps(w) {
		return
	}
	var in ops.RuleInput
	if !readJSON(w, r, &in) {
		return
	}
	rule, err := api.Ops.UpdateRule(r.Context(), routeParam(r, "id"), in)
	if errors.Is(err, ops.ErrNotFound) {
		fail(w, 404, err.Error())
		return
	}
	if err != nil {
		fail(w, 400, err.Error())
		return
	}
	api.audit(r, "", "admin", "rule.update", "rule", rule.ID, "更新入站分拣规则: "+rule.Name, "ok", map[string]any{"enabled": rule.Enabled, "action": rule.Action})
	answer(w, 200, map[string]any{"rule": rule})
}

func (api *API) adminDeleteRule(w http.ResponseWriter, r *http.Request) {
	if !api.requireOps(w) {
		return
	}
	id := routeParam(r, "id")
	err := api.Ops.DeleteRule(r.Context(), id)
	if errors.Is(err, ops.ErrNotFound) {
		fail(w, 404, err.Error())
		return
	}
	if err != nil {
		fail(w, 500, "删除分拣规则失败")
		return
	}
	api.audit(r, "", "admin", "rule.delete", "rule", id, "删除入站分拣规则", "ok", nil)
	answer(w, 200, map[string]bool{"deleted": true})
}

func (api *API) adminTestRules(w http.ResponseWriter, r *http.Request) {
	if !api.requireOps(w) {
		return
	}
	var sample ops.RuleSample
	if !readJSON(w, r, &sample) {
		return
	}
	matched, err := api.Ops.MatchRules(r.Context(), sample)
	if err != nil {
		fail(w, 500, "规则匹配模拟失败")
		return
	}
	answer(w, 200, map[string]any{"matched": matched, "count": len(matched)})
}

// ApplyInboundRules evaluates enabled rules against newly received mail and executes JMAP actions.
func (api *API) ApplyInboundRules(ctx context.Context, ev inbox.NewMessageEvent) {
	if api.Ops == nil || api.Store == nil {
		return
	}
	matched, err := api.Ops.MatchRules(ctx, ops.RuleSample{
		Mailbox:        ev.Item.MailboxID,
		From:           ev.Item.From,
		Subject:        ev.Item.Subject,
		HasAttachments: ev.Item.HasAttachments,
	})
	if err != nil || len(matched) == 0 {
		return
	}
	client := api.client(ev.Item.MailboxID)
	if client == nil {
		return
	}
	for _, rule := range matched {
		var upd stalwart.Update
		var role string
		switch rule.Action {
		case "move_junk":
			role = "junk"
		case "move_archive":
			role = "archive"
		case "move_trash":
			role = "trash"
		case "mark_read":
			v := true
			upd.Seen = &v
		case "star":
			v := true
			upd.Flagged = &v
		default:
			continue
		}
		if role != "" {
			fid, err := client.EnsureFolder(ctx, role)
			if err != nil {
				slog.Warn("rule folder lookup failed", "rule", rule.ID, "role", role, "error", err)
				continue
			}
			upd.FolderID = fid
		}
		if err := client.Update(ctx, ev.Item.ID, upd); err != nil {
			slog.Warn("rule action failed", "rule", rule.ID, "mailbox", ev.Item.MailboxID, "error", err)
			continue
		}
		_ = api.Store.Refresh(ctx, ev.Item.MailboxID, client, ev.Item.ID)
		api.Ops.RecordRuleMatch(ctx, rule.ID)
		api.Ops.RecordAudit(ctx, ops.AuditInput{
			Actor:        "rule:" + rule.Name,
			ActorType:    "rule",
			Action:       "rule.triggered",
			ResourceType: "message",
			ResourceID:   ev.Item.MailboxID + "/" + ev.Item.ID,
			Summary:      "规则 [" + rule.Name + "] 命中并执行 " + rule.Action,
			Status:       "ok",
			Metadata:     map[string]any{"ruleId": rule.ID, "action": rule.Action, "subject": ev.Item.Subject},
		})
	}
}

func (api *API) adminListQuarantine(w http.ResponseWriter, r *http.Request) {
	if api.Store == nil {
		fail(w, 503, "索引尚未就绪")
		return
	}
	all := api.adminAddresses(r)
	params := r.URL.Query()
	ids := all
	if mb := strings.ToLower(strings.TrimSpace(params.Get("mailbox"))); mb != "" {
		if has(all, mb) {
			ids = []string{mb}
		} else {
			ids = []string{}
		}
	}
	limit := 50
	if v := params.Get("limit"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n >= 1 && n <= 100 {
			limit = n
		}
	}
	res, err := api.Store.Search(r.Context(), inbox.Query{
		MailboxIDs: ids,
		Text:       params.Get("q"),
		Folder:     "junk",
		Limit:      limit,
	})
	if err != nil {
		fail(w, 500, "无法查询隔离区邮件")
		return
	}
	answer(w, 200, res)
}

type quarantineRef struct {
	MailboxID string `json:"mailboxId"`
	ID        string `json:"id"`
}

type junkFolders map[*stalwart.Client]string

func (cache junkFolders) messageState(ctx context.Context, client *stalwart.Client, id string) string {
	if client == nil {
		return ""
	}
	junk, ok := cache[client]
	if !ok {
		folders, err := client.Folders(ctx)
		if err == nil {
			for _, folder := range folders {
				if folder.Role == "junk" {
					junk = folder.ID
					break
				}
			}
		}
		cache[client] = junk
	}
	if junk == "" {
		return ""
	}
	msgs, _, err := client.Get(ctx, []string{id})
	if err == nil && len(msgs) == 1 && msgs[0].ID == id && slices.Contains(msgs[0].FolderIDs, junk) {
		return msgs[0].State
	}
	return ""
}
func (api *API) adminQuarantineRelease(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Items []quarantineRef `json:"items"`
	}
	if !readJSON(w, r, &body) {
		return
	}
	if len(body.Items) == 0 || len(body.Items) > 50 {
		fail(w, 400, "请提供 1–50 封待释放邮件")
		return
	}
	released := 0
	for _, ref := range body.Items {
		if !adminSession(r).allowDomain(addressDomain(ref.MailboxID)) {
			fail(w, 403, "未授权的邮箱")
			return
		}
	}
	junk := junkFolders{}
	for _, ref := range body.Items {
		client := api.client(ref.MailboxID)
		state := junk.messageState(r.Context(), client, ref.ID)
		if state == "" {
			continue
		}
		inboxID, err := client.EnsureFolder(r.Context(), "inbox")
		if err != nil {
			continue
		}
		if err := client.Update(r.Context(), ref.ID, stalwart.Update{FolderID: inboxID, IfInState: state}); err != nil {
			continue
		}
		_ = api.Store.Refresh(r.Context(), ref.MailboxID, client, ref.ID)
		released++
	}
	api.audit(r, "", "admin", "quarantine.release", "quarantine", strconv.Itoa(released), "从隔离区释放 "+strconv.Itoa(released)+" 封邮件至收件箱", "ok", map[string]any{"requested": len(body.Items), "released": released})
	answer(w, 200, map[string]int{"released": released})
}

func (api *API) adminQuarantineDelete(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Items []quarantineRef `json:"items"`
	}
	if !readJSON(w, r, &body) {
		return
	}
	if len(body.Items) == 0 || len(body.Items) > 50 {
		fail(w, 400, "请提供 1–50 封待销毁邮件")
		return
	}
	deleted, indexPending := 0, 0
	for _, ref := range body.Items {
		if !adminSession(r).allowDomain(addressDomain(ref.MailboxID)) {
			fail(w, 403, "未授权的邮箱")
			return
		}
	}
	junk := junkFolders{}
	for _, ref := range body.Items {
		client := api.client(ref.MailboxID)
		state := junk.messageState(r.Context(), client, ref.ID)
		if state == "" {
			continue
		}
		if err := client.Destroy(r.Context(), ref.ID, state); err != nil {
			continue
		}
		api.promoteMailboxes(ref.MailboxID)
		api.refreshUsage(ref.MailboxID)
		if err := api.Store.DeleteMessage(r.Context(), ref.MailboxID, ref.ID); err != nil {
			indexPending++
			slog.Warn("quarantine delete index cleanup pending", "mailbox", ref.MailboxID, "error", err)
			api.scheduler.PromoteNow(ref.MailboxID)
		}
		deleted++
	}
	api.audit(r, "", "admin", "quarantine.delete", "quarantine", strconv.Itoa(deleted), "永久销毁隔离区 "+strconv.Itoa(deleted)+" 封邮件", "ok", map[string]any{"requested": len(body.Items), "deleted": deleted, "indexPending": indexPending})
	answer(w, 200, map[string]int{"deleted": deleted, "indexPending": indexPending})
}

func (api *API) adminListRelays(w http.ResponseWriter, r *http.Request) {
	if !api.requireOps(w) {
		return
	}
	relays, err := api.Ops.ListRelays(r.Context())
	if err != nil {
		fail(w, 500, "无法读取中继通道列表")
		return
	}
	routes, err := api.Ops.ListDomainRoutes(r.Context())
	if err != nil {
		fail(w, 500, "无法读取域名发信路由")
		return
	}
	answer(w, 200, map[string]any{"relays": relays, "routes": routes, "beta": true})
}

func (api *API) adminCreateRelay(w http.ResponseWriter, r *http.Request) {
	if !api.requireOps(w) {
		return
	}
	var in ops.RelayInput
	if !readJSON(w, r, &in) {
		return
	}
	relay, err := api.Ops.CreateRelay(r.Context(), in)
	if err != nil {
		fail(w, 400, err.Error())
		return
	}
	api.audit(r, "", "admin", "relay.create", "relay", relay.ID, "新增发信中继通道: "+relay.Name, "ok", map[string]any{"provider": relay.Provider, "host": relay.Host, "port": relay.Port})
	answer(w, 201, map[string]any{"relay": relay})
}

func (api *API) adminUpdateRelay(w http.ResponseWriter, r *http.Request) {
	if !api.requireOps(w) {
		return
	}
	var in ops.RelayInput
	if !readJSON(w, r, &in) {
		return
	}
	relay, err := api.Ops.UpdateRelay(r.Context(), routeParam(r, "id"), in)
	if errors.Is(err, ops.ErrNotFound) {
		fail(w, 404, err.Error())
		return
	}
	if err != nil {
		fail(w, 400, err.Error())
		return
	}
	api.audit(r, "", "admin", "relay.update", "relay", relay.ID, "更新发信中继通道: "+relay.Name, "ok", map[string]any{"host": relay.Host, "port": relay.Port})
	answer(w, 200, map[string]any{"relay": relay})
}

func (api *API) adminDeleteRelay(w http.ResponseWriter, r *http.Request) {
	if !api.requireOps(w) {
		return
	}
	id := routeParam(r, "id")
	err := api.Ops.DeleteRelay(r.Context(), id)
	if errors.Is(err, ops.ErrNotFound) {
		fail(w, 404, err.Error())
		return
	}
	if err != nil {
		fail(w, 500, "删除中继通道失败")
		return
	}
	api.audit(r, "", "admin", "relay.delete", "relay", id, "删除发信中继通道", "ok", nil)
	answer(w, 200, map[string]bool{"deleted": true})
}

func (api *API) adminTestRelay(w http.ResponseWriter, r *http.Request) {
	if !api.requireOps(w) {
		return
	}
	id := routeParam(r, "id")
	res, err := api.Ops.TestRelay(r.Context(), id)
	if errors.Is(err, ops.ErrNotFound) {
		fail(w, 404, err.Error())
		return
	}
	if err != nil {
		fail(w, 500, "测试中继通道失败")
		return
	}
	status := "ok"
	if !res.OK {
		status = "error"
	}
	api.audit(r, "", "admin", "relay.test", "relay", id, "测试 SMTP 握手连通性: "+res.Message, status, map[string]any{"latencyMs": res.LatencyMs, "tls": res.TLS})
	answer(w, 200, map[string]any{"result": res})
}

func (api *API) adminListRelayRoutes(w http.ResponseWriter, r *http.Request) {
	if !api.requireOps(w) {
		return
	}
	routes, err := api.Ops.ListDomainRoutes(r.Context())
	if err != nil {
		fail(w, 500, "无法读取域名发信路由")
		return
	}
	answer(w, 200, map[string]any{"routes": routes})
}

func (api *API) adminSetRelayRoute(w http.ResponseWriter, r *http.Request) {
	if !api.requireOps(w) {
		return
	}
	domainName := routeParam(r, "domain")
	var in struct {
		Mode    string `json:"mode"`
		RelayID string `json:"relayId"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	route, err := api.Ops.SetDomainRoute(r.Context(), domainName, in.Mode, in.RelayID)
	if err != nil {
		fail(w, 400, err.Error())
		return
	}
	api.audit(r, "", "admin", "relay.route.set", "domain", domainName, "绑定域名发信路由 ("+route.Mode+")", "ok", map[string]any{"relayId": route.RelayID})
	answer(w, 200, map[string]any{"route": route})
}

func (api *API) adminDeleteRelayRoute(w http.ResponseWriter, r *http.Request) {
	if !api.requireOps(w) {
		return
	}
	domainName := routeParam(r, "domain")
	err := api.Ops.DeleteDomainRoute(r.Context(), domainName)
	if errors.Is(err, ops.ErrNotFound) {
		fail(w, 404, err.Error())
		return
	}
	if err != nil {
		fail(w, 500, "解绑域名发信路由失败")
		return
	}
	api.audit(r, "", "admin", "relay.route.delete", "domain", domainName, "重置域名为默认发信路由", "ok", nil)
	answer(w, 200, map[string]bool{"deleted": true})
}

func (api *API) adminDiagnostics(w http.ResponseWriter, r *http.Request) {
	if !api.requireOps(w) {
		return
	}
	var pgSize, totalUsed, totalQuota int64
	if api.Store != nil {
		pgSize = api.Store.DatabaseSize(r.Context())
	}
	if api.Directory != nil {
		if recs, err := api.Directory.ListMailboxRecords(r.Context()); err == nil {
			for _, rec := range recs {
				totalUsed += rec.UsedBytes
				totalQuota += rec.QuotaBytes
			}
		}
	}
	mxHost, addresses := "", api.MXAddresses
	if api.Directory != nil {
		settings, err := api.Directory.IngressSettings(r.Context())
		if err != nil {
			directoryError(w, err)
			return
		}
		mxHost, addresses = settings.EffectiveMXHost, settings.EffectiveAddresses
	}
	report := ops.RunDiagnostics(r.Context(), mxHost, addresses, api.StalwartHost, api.PGHost, pgSize, totalUsed, totalQuota, api.Ops.StartedAt())
	if r.Method == http.MethodPost {
		api.audit(r, "", "admin", "diagnostics.run", "server", mxHost, "执行邮局 DNSBL / TLS / 端口全面体检", "ok", nil)
	}
	answer(w, 200, report)
}

func (api *API) adminListAuditLogs(w http.ResponseWriter, r *http.Request) {
	if !api.requireOps(w) {
		return
	}
	q := r.URL.Query()
	limit := 100
	if v := q.Get("limit"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n >= 1 && n <= 200 {
			limit = n
		}
	}
	entries, err := api.Ops.ListAudit(r.Context(), q.Get("actorType"), q.Get("action"), q.Get("q"), limit)
	if err != nil {
		fail(w, 500, "无法读取操作审计日志")
		return
	}
	answer(w, 200, map[string]any{"entries": entries})
}

func (api *API) adminListDeliveryLogs(w http.ResponseWriter, r *http.Request) {
	scope, ok := api.authorizedMailboxes(w, r)
	if !ok {
		return
	}
	q := r.URL.Query()
	direction := q.Get("direction")
	if direction == "" {
		direction = "all"
	}
	if !has([]string{"all", "inbound", "outbound"}, direction) {
		fail(w, 400, "direction 无效")
		return
	}
	limit := 80
	if v := q.Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > 100 {
			fail(w, 400, "limit 无效")
			return
		}
		limit = n
	}
	domain := strings.ToLower(q.Get("domain"))
	box := strings.ToLower(q.Get("mailbox"))
	owners := map[string]string{}
	ids := []string{}
	for _, addr := range scope.ids {
		if !adminSession(r).allowDomain(addressDomain(addr)) || domain != "" && addressDomain(addr) != domain || box != "" && box != addr {
			continue
		}
		owners[addr] = scope.owners[addr]
		ids = append(ids, addr)
	}
	cursor, err := delivery.Parse(q.Get("cursor"))
	if err != nil {
		fail(w, 400, err.Error())
		return
	}
	more := false
	entries := []ops.DeliveryEntry{}
	if direction != "outbound" {
		if api.Store == nil {
			fail(w, 503, "索引尚未就绪")
			return
		}
		res, err := api.Store.Search(r.Context(), inbox.Query{Cursor: cursor, MailboxIDs: ids, Owners: owners, Text: q.Get("q"), Folder: "all", Limit: limit})
		if err != nil {
			fail(w, 503, "无法读取入站流水")
			return
		}
		more = res.HasMore
		for _, m := range res.Items {
			entries = append(entries, ops.DeliveryEntry{ID: m.ID, Direction: "inbound", Status: "delivered", Mailbox: m.MailboxID, From: m.From, To: m.To, Subject: m.Subject, Timestamp: m.ReceivedAt, HasAttachments: m.HasAttachments})
		}
	}
	if direction != "inbound" {
		if !api.requireOps(w) {
			return
		}
		out, err := api.Ops.ListSentForAdmin(r.Context(), owners, q.Get("q"), limit+1, scope.senderScope, cursor)
		if err != nil {
			fail(w, 500, "无法读取出站流水")
			return
		}
		entries = append(entries, out...)
	}
	key := func(e ops.DeliveryEntry) delivery.Cursor {
		return delivery.Cursor{Timestamp: e.Timestamp, Direction: e.Direction, Mailbox: e.Mailbox, ID: e.ID}
	}
	slices.SortFunc(entries, func(a, b ops.DeliveryEntry) int { return delivery.Compare(key(a), key(b)) })
	more = more || len(entries) > limit
	entries = entries[:min(len(entries), limit)]
	next := ""
	if more {
		next = key(entries[len(entries)-1]).Encode()
	}
	answer(w, 200, map[string]any{"entries": entries, "hasMore": more, "nextCursor": next})
}

func (api *API) adminRelaySend(w http.ResponseWriter, r *http.Request) {
	scope, ok := api.authorizedMailboxes(w, r)
	if !ok || !api.requireOps(w) {
		return
	}
	id := routeParam(r, "id")
	var f struct {
		FromMailbox string `json:"fromMailbox"`
		To          string `json:"to"`
	}
	if !readJSON(w, r, &f) {
		return
	}
	if !has(scope.ids, f.FromMailbox) {
		fail(w, 403, "不可使用该邮箱发信")
		return
	}
	if !api.sends.acquire(scope.user.Name) {
		fail(w, 429, "当前发信请求过多")
		return
	}
	defer api.sends.release(scope.user.Name)
	msg, err := api.Ops.SendMail(r.Context(), ops.SendMailInput{MailboxUID: scope.owners[f.FromMailbox], MailboxID: f.FromMailbox, FromAddress: f.FromMailbox, To: []string{f.To}, Subject: "MCMS 中继连通性测试", Text: "这是一封 MCMS 中继连通性测试邮件。", RelayID: id, Actor: scope.user.Name})
	status := sendResponse(w, msg, err)
	api.audit(r, scope.user.Name, "admin", "relay.test_send", "relay", id, "中继发信实测", status, map[string]any{"sentId": msg.ID})
}
