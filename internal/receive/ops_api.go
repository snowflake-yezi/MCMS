package receive

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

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
	router.Get("/mailboxes/access", api.adminMailboxAccess)
	router.Put("/mailboxes/{address}/access", api.adminSetMailboxAccess)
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

type ruleWorkers struct {
	mu                        sync.Mutex
	closed                    bool
	wg                        sync.WaitGroup
	cancel                    context.CancelFunc
	queue                     chan inbox.Item
	dropped, executed, errors atomic.Uint64
}

// StartRuleWorkers is called once at startup, before any sync can publish.
func (api *API) StartRuleWorkers(ctx context.Context) {
	r := &api.rules
	r.queue = make(chan inbox.Item, 256)
	exec, cancel := context.WithCancel(context.WithoutCancel(ctx))
	r.cancel = cancel
	context.AfterFunc(ctx, r.stopAdmission)
	for range 2 {
		r.wg.Go(func() {
			for item := range r.queue {
				if exec.Err() != nil {
					r.dropped.Add(1)
					continue
				}
				job, cancel := context.WithTimeout(exec, 10*time.Second)
				err := api.ApplyInboundRules(job, inbox.NewMessageEvent{Item: item})
				if err != nil || job.Err() != nil {
					r.errors.Add(1)
				}
				cancel()
				r.executed.Add(1)
			}
		})
	}
}

func (r *ruleWorkers) stopAdmission() {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.closed && r.queue != nil {
		close(r.queue)
	}
	r.closed = true
}

func (r *ruleWorkers) drain(ctx context.Context) error {
	err := waitWorkers(ctx, &r.wg)
	if r.cancel != nil {
		r.cancel()
	}
	if err != nil && r.queue != nil {
		for range r.queue {
			r.dropped.Add(1)
		}
	}
	return err
}

func (api *API) QueueInboundRules(ev inbox.NewMessageEvent) {
	// Do not retain bodies or attachments in the queue.
	api.rules.mu.Lock()
	defer api.rules.mu.Unlock()
	if !api.rules.closed && api.serverContext().Err() == nil {
		select {
		case api.rules.queue <- ev.Item:
			return
		default:
		}
	}
	api.rules.dropped.Add(1)
}

// ApplyInboundRules evaluates enabled rules against newly received mail and executes JMAP actions.
func (api *API) ApplyInboundRules(ctx context.Context, ev inbox.NewMessageEvent) error {
	if api.Ops == nil || api.Store == nil || ev.Item.MailboxUID == "" {
		return inbox.ErrMailboxChanged
	}
	matched, err := api.Ops.MatchRules(ctx, ops.RuleSample{
		Mailbox:        ev.Item.MailboxID,
		From:           ev.Item.From,
		Subject:        ev.Item.Subject,
		HasAttachments: ev.Item.HasAttachments,
	})
	if err != nil || len(matched) == 0 {
		return err
	}
	var failure error
	for _, rule := range matched {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		client := api.clientForUID(ev.Item.MailboxID, ev.Item.MailboxUID)
		if client == nil || client.MailboxUID() != ev.Item.MailboxUID || api.Store.VerifyOwner(ctx, ev.Item.MailboxID, ev.Item.MailboxUID) != nil {
			return inbox.ErrMailboxChanged
		}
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
				failure = err
				continue
			}
			upd.FolderID = fid
			if api.clientForUID(ev.Item.MailboxID, ev.Item.MailboxUID) != client || api.Store.VerifyOwner(ctx, ev.Item.MailboxID, ev.Item.MailboxUID) != nil {
				return inbox.ErrMailboxChanged
			}
		}
		if err := client.Update(ctx, ev.Item.ID, upd); err != nil {
			slog.Warn("rule action failed", "rule", rule.ID, "mailbox", ev.Item.MailboxID, "error", err)
			failure = err
			continue
		}
		if err := api.Store.Refresh(ctx, ev.Item.MailboxID, client, ev.Item.ID); err != nil {
			failure = err
		}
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
	return failure
}

const quarantineLimit = 50

func (api *API) batchOwners(w http.ResponseWriter, r *http.Request, active session, managed bool, ids []string) (map[string]string, bool) {
	s := api.sessionMailboxScope(active, managed)
	if api.persisted(s) {
		owners, err := api.Store.ResolveOwners(r.Context(), s, ids)
		if err != nil {
			mailboxReadError(w, err)
			return nil, false
		}
		return owners, true
	}
	scope, status, msg := api.resolveMailboxScope(r, active)
	if status != 0 {
		fail(w, status, msg)
		return nil, false
	}
	owners := make(map[string]string, len(ids))
	for _, id := range ids {
		if !managed || active.allowDomain(addressDomain(id)) {
			owners[id] = scope.owners[id]
		}
	}
	return owners, true
}

func (api *API) adminListQuarantine(w http.ResponseWriter, r *http.Request) {
	if api.Store == nil {
		fail(w, 503, "索引尚未就绪")
		return
	}
	params := r.URL.Query()
	mb := strings.ToLower(strings.TrimSpace(params.Get("mailbox")))
	limit, err := strconv.Atoi(params.Get("limit"))
	if err != nil || limit < 1 || limit > quarantineLimit {
		limit = quarantineLimit
	}
	query := inbox.Query{Text: params.Get("q"), Folder: "junk", Limit: limit}
	active := adminSession(r)
	s := api.sessionMailboxScope(active, true)
	if mb != "" {
		owners, ok := api.batchOwners(w, r, active, true, []string{mb})
		if !ok {
			return
		}
		if owners[mb] == "" {
			answer(w, 200, inbox.Result{Items: []inbox.Item{}})
			return
		}
		query.MailboxIDs = []string{mb}
		query.Owners = owners
	} else if api.persisted(s) {
		query.ScopeAll = s.AllManaged
		query.ScopeDomains = s.Domains
		query.ScopeStaticOwners = s.StaticOwners
		query.ExcludedAddresses = s.ExcludedAddresses
	} else {
		scope, status, msg := api.resolveMailboxScope(r, active)
		if status != 0 {
			fail(w, status, msg)
			return
		}
		for _, id := range scope.ids {
			if active.allowDomain(addressDomain(id)) {
				query.MailboxIDs = append(query.MailboxIDs, id)
			}
		}
		query.Owners = scope.owners
	}
	res, err := api.Store.Search(r.Context(), query)
	if err != nil {
		if errors.Is(err, inbox.ErrInvalidQuery) {
			fail(w, 400, err.Error())
			return
		}
		fail(w, 500, "无法查询隔离区邮件")
		return
	}
	answer(w, 200, res)
}

type quarantineRef struct {
	MailboxID  string `json:"mailboxId"`
	MailboxUID string `json:"mailboxUid"`
	EmailID    string `json:"emailId"`
}

type quarantineFailure struct {
	MailboxID string `json:"mailboxId"`
	EmailID   string `json:"emailId"`
	Reason    string `json:"reason"`
}

type junkFolders map[*stalwart.Client]string

func (cache junkFolders) messageState(ctx context.Context, client *stalwart.Client, id string) (string, error) {
	junk, ok := cache[client]
	if !ok {
		folders, err := client.Folders(ctx)
		if err != nil {
			return "", err
		}
		for _, folder := range folders {
			if folder.Role == "junk" {
				junk = folder.ID
				break
			}
		}
		cache[client] = junk
	}
	if junk == "" {
		return "", nil
	}
	msgs, _, err := client.Get(ctx, []string{id})
	if err != nil {
		return "", err
	}
	if len(msgs) != 1 || msgs[0].ID != id || !slices.Contains(msgs[0].FolderIDs, junk) {
		return "", nil
	}
	if msgs[0].State == "" {
		return "", errors.New("missing message state")
	}
	return msgs[0].State, nil
}

func (api *API) adminQuarantineRelease(w http.ResponseWriter, r *http.Request) {
	api.mutateQuarantine(w, r, false)
}

func (api *API) adminQuarantineDelete(w http.ResponseWriter, r *http.Request) {
	api.mutateQuarantine(w, r, true)
}

func (api *API) mutateQuarantine(w http.ResponseWriter, r *http.Request, destroy bool) {
	var body struct {
		Items []quarantineRef `json:"items"`
	}
	if !readJSON(w, r, &body) {
		return
	}
	if len(body.Items) == 0 || len(body.Items) > quarantineLimit {
		fail(w, 400, "请提供 1–50 封隔离邮件")
		return
	}
	ids := make([]string, 0, len(body.Items))
	for _, ref := range body.Items {
		ids = append(ids, ref.MailboxID)
		if !adminSession(r).allowDomain(addressDomain(ref.MailboxID)) {
			fail(w, 403, "未授权的邮箱")
			return
		}
	}
	owners, ok := api.batchOwners(w, r, adminSession(r), true, ids)
	if !ok {
		return
	}
	ctx := r.Context()
	junk := junkFolders{}
	failedItems := []quarantineFailure{}
	skipped, applied, indexPending := 0, 0, 0
	for _, ref := range body.Items {
		reject := func(reason string) {
			failedItems = append(failedItems, quarantineFailure{ref.MailboxID, ref.EmailID, reason})
		}
		client := api.clientForUID(ref.MailboxID, ref.MailboxUID)
		if ref.MailboxUID == "" || owners[ref.MailboxID] != ref.MailboxUID || client == nil {
			skipped++
			reject("邮箱身份已变更或不可用")
			continue
		}
		if ref.EmailID == "" {
			skipped++
			reject("缺少邮件 ID")
			continue
		}
		state, err := junk.messageState(ctx, client, ref.EmailID)
		if err != nil {
			reject("读取隔离邮件失败")
			continue
		}
		if state == "" {
			skipped++
			reject("邮件不存在或已移出隔离区")
			continue
		}
		if destroy {
			err = client.Destroy(ctx, ref.EmailID, state)
		} else {
			var inboxID string
			inboxID, err = client.EnsureFolder(ctx, "inbox")
			if err == nil {
				err = client.Update(ctx, ref.EmailID, stalwart.Update{FolderID: inboxID, IfInState: state})
			}
		}
		if err != nil {
			reject("邮件内核操作失败")
			continue
		}
		applied++
		if api.Store == nil {
			indexPending++
			continue
		}
		if destroy {
			api.promoteMailboxes(ref.MailboxID)
			api.refreshUsage(ref.MailboxID)
			err = api.Store.DeleteMessageForUID(ctx, ref.MailboxID, ref.MailboxUID, ref.EmailID)
		} else {
			err = api.Store.Refresh(ctx, ref.MailboxID, client, ref.EmailID)
		}
		if err != nil {
			indexPending++
			slog.Warn("quarantine index update pending", "mailbox", ref.MailboxID, "error", err)
			api.scheduler.PromoteNow(ref.MailboxID)
		}
	}
	action, key, label := "quarantine.release", "released", "释放"
	if destroy {
		action, key, label = "quarantine.delete", "deleted", "永久销毁"
	}
	result := map[string]any{key: applied, "skipped": skipped, "failed": len(failedItems) - skipped, "failedItems": failedItems, "indexPending": indexPending}
	api.audit(r, "", "admin", action, "quarantine", strconv.Itoa(applied), label+"隔离邮件 "+strconv.Itoa(applied)+" 封", "ok", map[string]any{"requested": len(body.Items), key: applied, "skipped": skipped, "failed": len(failedItems) - skipped, "indexPending": indexPending})
	answer(w, 200, result)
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
		pgSize, _ = api.Store.DatabaseSize(r.Context())
	}
	if api.Directory != nil {
		var err error
		_, totalUsed, totalQuota, err = api.Directory.MailboxStorage(r.Context())
		if err != nil {
			directoryError(w, err)
			return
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
	report := ops.RunDiagnostics(r.Context(), mxHost, addresses, api.WebHost, api.StalwartHost, api.PGHost, pgSize, totalUsed, totalQuota, api.Ops.StartedAt())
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
	scope, ok := api.authorizedBox(w, r, strings.ToLower(r.URL.Query().Get("mailbox")))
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
			if errors.Is(err, inbox.ErrInvalidQuery) {
				fail(w, 400, err.Error())
				return
			}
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
	id := routeParam(r, "id")
	var f struct {
		FromMailbox string `json:"fromMailbox"`
		To          string `json:"to"`
	}
	if !readJSON(w, r, &f) {
		return
	}
	scope, ok := api.authorizedBox(w, r, f.FromMailbox)
	if !ok || !api.requireOps(w) {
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
