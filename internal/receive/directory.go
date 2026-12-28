package receive

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"golang.org/x/sync/semaphore"
	"mcms/internal/auth"
	"mcms/internal/domain"
	"mcms/internal/domaincore"
	"mcms/internal/inbox"
	"mcms/internal/integration"
	"mcms/internal/stalwart"
)

type clientEntry struct {
	client         *stalwart.Client
	uid, accountID string
	static         bool
	work           context.Context
}

func (api *API) clientForUID(addr, uid string) *stalwart.Client {
	api.boxesMutex.RLock()
	defer api.boxesMutex.RUnlock()
	e := api.Clients[addr]
	if uid == "" || e.uid != uid {
		return nil
	}
	return e.client
}
func (api *API) AddStaticClient(address string, c *stalwart.Client) {
	api.boxesMutex.Lock()
	defer api.boxesMutex.Unlock()
	if api.Clients == nil {
		api.Clients = map[string]clientEntry{}
	}
	api.Clients[address] = clientEntry{client: c, static: true}
}
func (api *API) client(address string) *stalwart.Client {
	api.boxesMutex.RLock()
	defer api.boxesMutex.RUnlock()
	return api.Clients[address].client
}

func (api *API) addresses() []string {
	api.boxesMutex.RLock()
	defer api.boxesMutex.RUnlock()
	seen := make(map[string]bool, len(api.Clients))
	for address := range api.Clients {
		seen[address] = true
	}
	for _, box := range api.Config.Mailboxes {
		seen[box.Address] = true
	}
	list := make([]string, 0, len(seen))
	for address := range seen {
		list = append(list, address)
	}
	slices.Sort(list)
	return list
}

func (api *API) mailboxLogin(ctx context.Context, address, password, expectedID string) error {
	ctx, cancel := context.WithTimeout(ctx, 7*time.Second)
	defer cancel()
	client, err := stalwart.New(api.JMAPURL, address, password)
	if err != nil {
		return err
	}
	id, err := client.AccountID(ctx)
	if err != nil {
		return err
	}
	if expectedID != "" && expectedID != id {
		return domain.ErrChanged
	}
	_, err = client.State(ctx)
	return err
}

// Only credential, grant and send boundaries probe upstream. Reads use the
// admitted registry; managed addresses never wait on a static probe.
func (api *API) verifyStaticAccount(ctx context.Context, addr string) error {
	if api.Auth == nil || api.JMAPURL == "" || api.probeStatic == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, 7*time.Second)
	defer cancel()
	return api.probeStatic(ctx, addr)
}

func (api *API) ManagedClients(ctx context.Context, username, password string) func(map[string]domain.MailboxRecord) {
	// At startup Clients contains the credentials from receive.json. Keep these
	// available if an overlapping managed account is later removed.
	api.boxesMutex.Lock()
	staticClients := api.Clients
	api.staticAddresses = append([]string{}, slices.Collect(maps.Keys(staticClients))...)
	api.Clients = map[string]clientEntry{}
	api.boxesMutex.Unlock()
	type worker struct {
		uid    string
		cancel context.CancelFunc
	}
	workers := map[string]worker{}
	if api.Store != nil {
		api.scheduler.Start(ctx, api.scheduleSync)
	}
	updateScheduler := func() {
		if api.Store != nil {
			wanted := make(map[string]string, len(workers))
			for addr, w := range workers {
				wanted[addr] = w.uid
			}
			api.scheduler.SetMailboxes(wanted)
		}
	}
	// Serialize probe and reconciliation work. Readers only need boxesMutex.
	staticProbeMu := semaphore.NewWeighted(1)
	managed := map[string]domain.MailboxRecord{}
	refreshOne := func(probeCtx context.Context, addr string, template clientEntry) (bool, error) {
		if _, ok := managed[addr]; ok {
			return false, nil
		}
		c := template.client
		uid := "static:" + addr
		accountID := ""
		if api.Auth != nil && api.JMAPURL != "" {
			c = c.Fresh()
			var err error
			accountID, err = c.AccountID(probeCtx)
			if err == nil && ctx.Err() == nil {
				uid, err = api.Auth.StaticIdentity(probeCtx, addr, accountID)
			}
			if probeCtx.Err() != nil || ctx.Err() != nil {
				return false, errors.Join(probeCtx.Err(), ctx.Err())
			}
			if err != nil {
				slog.Warn("static mailbox probe failed; isolating mailbox", "mailbox", addr, "error", err)
				w, ok := workers[addr]
				if ok {
					w.cancel()
					delete(workers, addr)
				}
				api.boxesMutex.Lock()
				delete(api.Clients, addr)
				api.boxesMutex.Unlock()
				return ok, err
			}
			c.PinAccount(accountID, uid)
		}
		if w, ok := workers[addr]; ok {
			if w.uid == uid {
				return false, nil
			}
			w.cancel()
		}
		api.boxesMutex.Lock()
		work, cancel := context.WithCancel(ctx)
		api.Clients[addr] = clientEntry{client: c, uid: uid, accountID: accountID, static: true, work: work}
		api.boxesMutex.Unlock()
		workers[addr] = worker{uid, cancel}
		return true, nil
	}
	refresh := func(probeCtx context.Context) bool {
		changed := false
		for addr, template := range staticClients {
			if probeCtx.Err() != nil || ctx.Err() != nil {
				break
			}
			updated, _ := refreshOne(probeCtx, addr, template)
			changed = changed || updated
		}
		return changed
	}
	api.probeStatic = func(probeCtx context.Context, addr string) error {
		template, ok := staticClients[addr]
		if !ok {
			return nil
		}
		if err := staticProbeMu.Acquire(probeCtx, 1); err != nil {
			return err
		}
		defer staticProbeMu.Release(1)
		if err := probeCtx.Err(); err != nil {
			return err
		}
		changed, err := refreshOne(probeCtx, addr, template)
		if changed {
			updateScheduler()
			if err == nil {
				return domain.ErrChanged
			}
		}
		return err
	}
	api.refreshStatic = func(ctx context.Context) error {
		if err := staticProbeMu.Acquire(ctx, 1); err != nil {
			return err
		}
		defer staticProbeMu.Release(1)
		if refresh(ctx) {
			updateScheduler()
		}
		return ctx.Err()
	}
	if len(staticClients) > 0 && api.Auth != nil && api.JMAPURL != "" {
		api.background.Go(func() {
			ticker := time.NewTicker(time.Minute)
			defer ticker.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-ticker.C:
					if err := api.refreshStatic(ctx); err != nil && ctx.Err() == nil {
						slog.Warn("static mailbox refresh failed", "error", err)
					}
				}
			}
		})
	}
	initialized := false
	return func(records map[string]domain.MailboxRecord) {
		_ = staticProbeMu.Acquire(context.Background(), 1)
		defer staticProbeMu.Release(1)
		var added []string
		if initialized {
			for addr, rec := range records {
				if managed[addr].MailboxUID != rec.MailboxUID {
					added = append(added, addr)
				}
			}
		}
		initialized = true
		managed = maps.Clone(records)
		refresh(ctx)
		api.mutex.Lock()
		for key, active := range api.sessions {
			if !active.user.Admin && !api.bindingsMatch(active, records) {
				delete(api.sessions, key)
			}
		}
		api.mutex.Unlock()
		wanted := map[string]string{}
		api.boxesMutex.RLock()
		for addr := range staticClients {
			if entry := api.Clients[addr]; entry.static && entry.uid != "" {
				wanted[addr] = entry.uid
			}
		}
		api.boxesMutex.RUnlock()
		for addr, rec := range records {
			wanted[addr] = rec.MailboxUID
		}
		if api.Auth != nil {
			valid := make(map[string]string, len(wanted))
			for _, box := range api.Config.Mailboxes {
				valid[box.Address] = wanted[box.Address]
			}
			for addr, rec := range records {
				valid[addr] = rec.MailboxUID
			}
			if err := api.Auth.RevokeStaleMailboxSessions(ctx, valid); err != nil {
				slog.Error("revoke stale mailbox sessions", "error", err)
			}
		}
		api.boxesMutex.Lock()
		defer api.boxesMutex.Unlock()
		for addr, w := range workers {
			uid, ok := wanted[addr]
			if !ok || uid != w.uid {
				w.cancel()
				delete(workers, addr)
				delete(api.Clients, addr)
			}
		}
		for addr, uid := range wanted {
			if _, running := workers[addr]; running {
				continue
			}
			client := staticClients[addr].client
			if rec, isManaged := records[addr]; isManaged {
				// Never publish an unpinned client for a managed row without an AccountID;
				// wait for reconciliation to resolve and bind the upstream account identity.
				if rec.AccountID == "" {
					delete(api.Clients, addr)
					slog.Warn("skipping unpinned managed mailbox pending reconciliation", "mailbox", addr)
					continue
				}
				var err error
				client, err = stalwart.New(api.JMAPURL, addr+"%"+username, password)
				if err != nil {
					delete(api.Clients, addr)
					slog.Error("could not configure mailbox sync", "mailbox", addr)
					continue
				}
			}
			work, cancel := context.WithCancel(ctx)
			workers[addr] = worker{uid, cancel}
			client.PinAccount(records[addr].AccountID, uid)
			api.Clients[addr] = clientEntry{work: work, client: client, uid: uid, accountID: records[addr].AccountID}
		}
		updateScheduler()
		api.scheduler.syncAdded(added)
	}
}

type adminSessionKey struct{}

func adminSession(r *http.Request) session {
	active, _ := r.Context().Value(adminSessionKey{}).(session)
	return active
}
func (api *API) requireSuperAdmin(next http.Handler) http.Handler {
	return api.requireAdmin(next, false)
}
func (api *API) requireDomainOrSuperAdmin(next http.Handler) http.Handler {
	return api.requireAdmin(next, true)
}
func (api *API) requireAdmin(next http.Handler, domainAllowed bool) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		active, ok := api.currentSession(r)
		if !ok {
			fail(w, 401, "请先登录")
			return
		}
		if active.role() != auth.SuperAdmin && !(domainAllowed && active.role() == auth.DomainAdmin) {
			fail(w, 403, "权限不足")
			return
		}
		if domainAllowed && active.role() == auth.DomainAdmin {
			if addr := routeParam(r, "address"); addr != "" && !active.allowDomain(addressDomain(addr)) {
				fail(w, 403, "未授权的域名")
				return
			}
			if id := routeParam(r, "id"); id != "" {
				if api.Directory == nil {
					fail(w, 503, "邮件目录未初始化")
					return
				}
				item, err := api.Directory.Entry(r.Context(), id)
				if err != nil {
					directoryError(w, err)
					return
				}
				if !active.allowDomain(item.Name) {
					fail(w, 403, "未授权的域名")
					return
				}
			}
		}
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), adminSessionKey{}, active)))
	})
}
func (api *API) registerAdmin(root chi.Router) {
	super := root.With(api.requireSuperAdmin)
	super.Get("/runtime", api.adminRuntime)
	api.registerUsers(super)
	directoryReady := func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if api.Directory == nil {
				fail(w, 503, "邮件目录未初始化")
				return
			}
			next.ServeHTTP(w, r)
		})
	}
	router := super.With(directoryReady)
	scoped := root.With(api.requireDomainOrSuperAdmin, directoryReady)
	root.With(api.requireDomainOrSuperAdmin).Get("/openapi.yaml", serveOpenSpec)
	scoped.Get("/mailbox-defaults", api.mailboxDefaults)
	router.Put("/mailbox-defaults", api.mailboxDefaults)
	scoped.Get("/ingress/tls", api.getIngressTLS)
	scoped.Get("/ingress", api.getIngressSettings)
	router.Put("/ingress", api.mutateIngress)
	router.Post("/ingress/detect", api.mutateIngress)
	scoped.Get("/overview", api.overview)
	scoped.Get("/domains", api.domains)
	router.Post("/domains", api.domains)
	router.Post("/domains/reconcile", api.reconcile)
	scoped.Patch("/domains/{id}", api.updateDomain)
	scoped.Get("/domains/{id}/dns", api.domainDNS)
	scoped.Post("/domains/{id}/dns/check", api.domainDNS)
	router.Post("/domains/{id}/dkim/rotate", api.rotate)
	scoped.Get("/domains/{id}/mailboxes", api.domainMailboxes)
	scoped.Post("/domains/{id}/mailboxes", api.domainMailboxes)
	scoped.Post("/mailboxes/batch", api.createMailboxBatch(false))
	scoped.Get("/mailboxes/batch/progress", api.mailboxBatchProgress)
	scoped.Patch("/mailboxes/{address}/password", api.adminResetMailboxPassword)
	scoped.Put("/mailboxes/{address}/aliases", api.adminUpdateMailboxAliases)
	scoped.Delete("/mailboxes/{address}", api.adminDeleteMailbox)
	router.Delete("/domains/{id}", api.deleteDomain)
	router.Get("/registration", api.registration)

	router.Get("/api-keys", api.adminListAPIKeys)
	router.Post("/api-keys", api.adminCreateAPIKey)
	router.Patch("/api-keys/{id}", api.adminUpdateAPIKey)
	router.Delete("/api-keys/{id}", api.adminDeleteAPIKey)

	router.Get("/webhooks", api.adminListWebhooks)
	router.Post("/webhooks", api.adminCreateWebhook)
	router.Patch("/webhooks/{id}", api.adminUpdateWebhook)
	router.Delete("/webhooks/{id}", api.adminDeleteWebhook)
	router.Post("/webhooks/{id}/rotate-secret", api.adminRotateWebhookSecret)
	router.Post("/webhooks/{id}/test", api.adminTestWebhook)
	router.Get("/webhook-deliveries", api.adminListWebhookDeliveries)
	router.Post("/webhook-deliveries/{id}/replay", api.adminReplayWebhookDelivery)

	api.registerOpsAdmin(router, scoped)
}

func (api *API) probeMXTLS(ctx context.Context, addr, host string) domain.MXTLSReport {
	if api.ProbeMXTLS != nil {
		return api.ProbeMXTLS(ctx, addr, host)
	}
	return domain.ProbeMXTLS(ctx, addr, host, nil, time.Now())
}

func (api *API) getIngressTLS(w http.ResponseWriter, r *http.Request) {
	api.tlsProbeOnce.Do(func() { api.tlsProbeSlots = make(chan struct{}, 2) })
	select {
	case api.tlsProbeSlots <- struct{}{}:
		defer func() { <-api.tlsProbeSlots }()
	default:
		w.Header().Set("Retry-After", "2")
		fail(w, http.StatusTooManyRequests, "证书检测请求过多，请稍后重试")
		return
	}
	settings, err := api.Directory.IngressSettings(r.Context())
	if err != nil {
		directoryError(w, err)
		return
	}
	host := settings.EffectiveMXHost
	if raw := r.URL.Query().Get("host"); raw != "" {
		host, err = domain.Normalize(raw)
		if err != nil {
			fail(w, 400, "MX 主机名格式无效")
			return
		}
	}
	report := api.probeMXTLS(r.Context(), api.SMTPProbeAddr, host)
	report.EffectiveAddresses = settings.EffectiveAddresses
	if adminSession(r).role() != auth.SuperAdmin {
		answer(w, http.StatusOK, map[string]any{
			"mxHost": report.MXHost, "effectiveAddresses": report.EffectiveAddresses,
			"status": report.Status, "validForMx": report.ValidForMX,
			"hostnameMatches": report.HostnameMatches, "chainTrusted": report.ChainTrusted,
			"starttlsSupported": report.StartTLSSupported, "issuer": report.Issuer,
			"notBefore": report.NotBefore, "notAfter": report.NotAfter, "daysRemaining": report.DaysRemaining,
			"probeSource": report.ProbeSource, "error": report.Error, "checkedAt": report.CheckedAt,
		})
		return
	}
	report.WebHost = api.WebHost
	answer(w, 200, report)
}

func (api *API) getIngressSettings(w http.ResponseWriter, r *http.Request) {
	settings, err := api.Directory.IngressSettings(r.Context())
	if err != nil {
		directoryError(w, err)
		return
	}
	if adminSession(r).role() == auth.DomainAdmin {
		answer(w, 200, map[string]any{"effectiveMxHost": settings.EffectiveMXHost, "effectiveAddresses": settings.EffectiveAddresses, "ipSource": settings.IPSource, "updatedAt": settings.UpdatedAt})
		return
	}
	answer(w, 200, settings)
}

// These routes enforce a mandatory session key inside the audited handler.
func isIngressMutation(r *http.Request) bool {
	return r.Method == http.MethodPut && (r.URL.Path == "/api/v1/admin/ingress" || r.URL.Path == "/api/v1/admin/mailbox-defaults") || r.Method == http.MethodPost && r.URL.Path == "/api/v1/admin/ingress/detect"
}
func (api *API) mutateIngress(w http.ResponseWriter, r *http.Request) {
	action, summary := "ingress.update", "更新邮局入口设置"
	if r.Method == http.MethodPost {
		action, summary = "ingress.detect_ip", "重新探测服务器公网 IP"
	}
	status, reason, host := "error", "invalid_request", ""
	defer func() {
		var metadata map[string]any
		if status == "error" {
			metadata = map[string]any{"reason": reason}
		}
		auditCtx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 2*time.Second)
		defer cancel()
		api.audit(r.WithContext(auditCtx), "", "admin", action, "ingress", host, summary, status, metadata)
	}()
	if !requireSessionKey(w, r, adminSession(r)) {
		reason = "session_changed"
		return
	}
	var settings domain.IngressSettings
	var err error
	if r.Method == http.MethodPut {
		var input domain.UpdateIngressInput
		if !readJSON(w, r, &input) {
			return
		}
		settings, err = api.Directory.UpdateIngressSettings(r.Context(), input)
	} else {
		if r.ContentLength != 0 && !readJSON(w, r, &struct{}{}) {
			return
		}
		settings, err = api.Directory.RefreshDetectedIPs(r.Context())
	}
	if err != nil {
		code, msg := directoryFailure(err)
		switch {
		case errors.Is(err, domain.ErrDetection):
			reason = "detection_failed"
		case code == 409:
			reason = "settings_changed"
		case code != 400:
			code, msg, reason = 500, "无法读写邮局入口设置", "database_error"
		}
		fail(w, code, msg)
		return
	}
	status, host = "ok", settings.EffectiveMXHost
	answer(w, 200, settings)
}

func (api *API) overview(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	domainList, settings, err := api.Directory.OverviewSnapshot(ctx)
	if err != nil {
		fail(w, 503, "无法读取概览")
		return
	}
	active := adminSession(r)
	domainList = slices.DeleteFunc(domainList, func(d domain.Entry) bool { return !active.allowDomain(d.Name) })
	var enabledDomains, pausedDomains, dnsOK, dnsAttention, dnsUnchecked int
	for _, item := range domainList {
		if item.Enabled {
			enabledDomains++
		} else {
			pausedDomains++
		}
		switch item.Health {
		case "ok":
			dnsOK++
		case "attention":
			dnsAttention++
		default:
			dnsUnchecked++
		}
	}
	stats := inbox.OverviewStats{RecentMessages: []inbox.Item{}, DailyVolume: []inbox.DayVolume{}}
	var dbBytes int64
	if api.Store != nil {
		stats, err = api.Store.OverviewAggregates(ctx, api.sessionMailboxScope(active, true), time.Now().Add(-24*time.Hour), 7)
		if err == nil && active.user.Admin {
			dbBytes, err = api.Store.DatabaseSize(ctx)
		}
	}
	var rulesEnabled, relaysEnabled, apiKeysActive, webhooksActive int
	if err == nil && api.Ops != nil && active.user.Admin {
		rulesEnabled, err = api.Ops.CountEnabledRules(ctx)
		if err == nil {
			relaysEnabled, err = api.Ops.CountRelays(ctx)
		}
	}
	if err == nil && api.Integrations != nil && active.user.Admin {
		apiKeysActive, err = api.Integrations.CountActiveKeys(ctx)
		if err == nil {
			webhooksActive, err = api.Integrations.CountActiveWebhooks(ctx)
		}
	}
	if err != nil {
		fail(w, 503, "无法读取概览")
		return
	}
	answer(w, 200, map[string]any{
		"mxHost": settings.EffectiveMXHost, "mxAddresses": settings.EffectiveAddresses,
		"serverTime": time.Now().UTC(),
		"domains": map[string]int{
			"total":        len(domainList),
			"enabled":      enabledDomains,
			"paused":       pausedDomains,
			"dnsOk":        dnsOK,
			"dnsAttention": dnsAttention,
			"dnsUnchecked": dnsUnchecked,
		},
		"mailboxes": map[string]int64{
			"total":   stats.MailboxCount,
			"aliases": stats.AliasCount,
		},
		"messages": map[string]int64{
			"total":   stats.Total,
			"unread":  stats.Unread,
			"starred": stats.Starred,
			"last24h": stats.Recent24h,
			"junk":    stats.Junk,
		},
		"storage": map[string]int64{
			"usedBytes":  stats.UsedBytes,
			"quotaBytes": stats.QuotaBytes,
			"dbBytes":    dbBytes,
		},
		"ops": map[string]int{
			"rulesEnabled":   rulesEnabled,
			"relaysEnabled":  relaysEnabled,
			"apiKeysActive":  apiKeysActive,
			"webhooksActive": webhooksActive,
		},
		"dailyVolume":    stats.DailyVolume,
		"domainList":     domainList,
		"recentMessages": stats.RecentMessages,
	})
}

func directoryError(w http.ResponseWriter, err error) {
	status, msg := directoryFailure(err)
	fail(w, status, msg)
}
func directoryFailure(err error) (int, string) {
	switch {
	case errors.Is(err, inbox.ErrMailboxChanged):
		return 409, "邮箱身份已变更"
	case errors.Is(err, domain.ErrAliasRollback):
		return 502, domain.ErrAliasRollback.Error()
	case errors.Is(err, domain.ErrForbiddenDomain):
		return 403, err.Error()
	case errors.Is(err, domain.ErrDetection):
		return 502, domain.ErrDetection.Error()
	case errors.Is(err, domain.ErrInvalidQuota), errors.Is(err, domain.ErrIPMode), errors.Is(err, domain.ErrAddress), errors.Is(err, domain.ErrInvalidAlias):
		return 400, err.Error()
	case errors.Is(err, domaincore.ErrNotFound):
		return 404, "找不到所选域名或邮箱，请刷新域名池"
	case errors.Is(err, domaincore.ErrDKIMPending):
		return 409, "请先在 DNS 服务商发布新选择器的 TXT 记录，等待解析生效后再次执行轮换"
	case errors.Is(err, domaincore.ErrConflict):
		return 409, "域名或邮箱已存在，请刷新列表或从内核同步"
	case errors.Is(err, domain.ErrChanged), errors.Is(err, domain.ErrDomainNotEmpty), errors.Is(err, domain.ErrMailboxReplaced):
		return 409, err.Error()
	case errors.Is(err, domain.ErrName), errors.Is(err, domain.ErrMailbox), errors.Is(err, domain.ErrPassword), errors.Is(err, domain.ErrRegistrable), errors.Is(err, domain.ErrTarget), errors.Is(err, domain.ErrDisabled), errors.Is(err, domain.ErrAllocationDisabled):
		return 400, err.Error()
	default:
		slog.Warn("directory operation failed", "error", err)
		return 502, "邮件目录暂时无法完成操作，请检查服务状态后从内核同步"
	}
}

func (api *API) domains(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodGet {
		items, err := api.Directory.List(r.Context())
		if err != nil {
			directoryError(w, err)
			return
		}
		if len(items) == 0 && adminSession(r).user.Admin {
			if err := api.Directory.Reconcile(r.Context()); err != nil {
				directoryError(w, err)
				return
			}
			items, err = api.Directory.List(r.Context())
			if err != nil {
				directoryError(w, err)
				return
			}
		}
		items = slices.DeleteFunc(items, func(d domain.Entry) bool { return !adminSession(r).allowDomain(d.Name) })
		answer(w, 200, map[string]any{"domains": items})
		return
	}
	var input struct {
		Name string `json:"name"`
	}
	if !readJSON(w, r, &input) {
		return
	}
	item, err := api.Directory.Create(r.Context(), input.Name)
	if errors.Is(err, domaincore.ErrConflict) {
		fail(w, 409, "这个域名已经接入，可在域名池中打开")
		return
	}
	if err != nil {
		directoryError(w, err)
		return
	}
	answer(w, 201, map[string]any{"domain": item})
	api.audit(r, "", "admin", "domain.create", "domain", item.Name, "接入托管域名: "+item.Name, "ok", map[string]any{"id": item.ID})
}

func (api *API) reconcile(w http.ResponseWriter, r *http.Request) {
	if err := api.Directory.Reconcile(r.Context()); err != nil {
		directoryError(w, err)
		return
	}
	answer(w, 200, map[string]bool{"ok": true})
}

func (api *API) domainDNS(w http.ResponseWriter, r *http.Request) {
	data, err := api.Directory.DNS(r.Context(), routeParam(r, "id"), r.Method == http.MethodPost)
	if err != nil {
		directoryError(w, err)
		return
	}
	answer(w, 200, data)
}

func (api *API) rotate(w http.ResponseWriter, r *http.Request) {
	item, err := api.Directory.Rotate(r.Context(), routeParam(r, "id"))
	if err != nil {
		directoryError(w, err)
		return
	}
	answer(w, 200, map[string]any{"domain": item})
}

type optionalField[T any] struct {
	Set   bool
	Value *T
}

func (o *optionalField[T]) UnmarshalJSON(b []byte) error {
	o.Set = true
	return json.Unmarshal(b, &o.Value)
}

func (api *API) mailboxDefaults(w http.ResponseWriter, r *http.Request) {
	var q int64
	var err error
	if r.Method == http.MethodPut {
		status, reason := "error", "invalid_request"
		defer func() {
			ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 2*time.Second)
			defer cancel()
			var meta map[string]any
			if reason != "" {
				meta = map[string]any{"reason": reason}
			}
			api.audit(r.WithContext(ctx), "", "admin", "mailbox.defaults.update", "mailbox_defaults", "", "更新默认邮箱配额", status, meta)
		}()
		if !requireSessionKey(w, r, adminSession(r)) {
			reason = "session_changed"
			return
		}
		var input struct {
			DefaultQuotaBytes *int64 `json:"defaultQuotaBytes"`
		}
		if !readJSON(w, r, &input) {
			return
		}
		if input.DefaultQuotaBytes == nil {
			directoryError(w, domain.ErrInvalidQuota)
			return
		}
		q, err = api.Directory.UpdateDefaultQuotaBytes(r.Context(), *input.DefaultQuotaBytes)
		if err == nil {
			status, reason = "ok", ""
		} else if !errors.Is(err, domain.ErrInvalidQuota) {
			reason = "database_error"
		}
	} else {
		q, err = api.Directory.DefaultQuotaBytes(r.Context())
	}
	if err != nil {
		directoryError(w, err)
		return
	}
	answer(w, 200, map[string]int64{"defaultQuotaBytes": q})
}
func (api *API) updateDomain(w http.ResponseWriter, r *http.Request) {
	var input struct {
		Enabled           optionalField[bool]   `json:"enabled"`
		AllocationEnabled optionalField[bool]   `json:"allocationEnabled"`
		CatchAll          optionalField[string] `json:"catchAll"`
		DefaultQuotaBytes optionalField[int64]  `json:"defaultQuotaBytes"`
	}
	if !readJSON(w, r, &input) {
		return
	}
	fields := 0
	for _, set := range []bool{input.Enabled.Set, input.AllocationEnabled.Set, input.CatchAll.Set, input.DefaultQuotaBytes.Set} {
		if set {
			fields++
		}
	}
	if fields != 1 {
		fail(w, 400, "每次请选择一个域名设置")
		return
	}
	id := routeParam(r, "id")
	var item domain.Entry
	var err error
	switch {
	case input.AllocationEnabled.Value != nil:
		enabled := *input.AllocationEnabled.Value
		item, err = api.Directory.UpdateAllocationEnabled(r.Context(), id, enabled, adminSession(r).domainScope())
		status := "ok"
		if err != nil {
			status = "error"
		}
		api.audit(r, "", "admin", "domain.allocation.update", "domain", id, "更新域名新邮箱分配设置", status, map[string]any{"allocationEnabled": enabled})
	case input.DefaultQuotaBytes.Set:
		item, err = api.Directory.UpdateDefaultQuota(r.Context(), id, input.DefaultQuotaBytes.Value)
		status := "ok"
		if err != nil {
			status = "error"
		}
		api.audit(r, "", "admin", "domain.default_quota.update", "domain", id, "更新域名默认配额", status, nil)
	case input.Enabled.Value != nil || input.CatchAll.Value != nil:
		if input.CatchAll.Value != nil && strings.TrimSpace(*input.CatchAll.Value) != "" && !adminSession(r).allowDomain(addressDomain(*input.CatchAll.Value)) {
			fail(w, 403, "未授权的目标邮箱")
			return
		}
		item, err = api.Directory.Update(r.Context(), id, input.Enabled.Value, input.CatchAll.Value)
	default:
		fail(w, 400, "域名设置不能为空")
		return
	}
	if err != nil {
		directoryError(w, err)
		return
	}
	answer(w, 200, map[string]any{"domain": item})
}

func (api *API) domainMailboxes(w http.ResponseWriter, r *http.Request) {
	id := routeParam(r, "id")
	if r.Method == http.MethodGet {
		items, err := api.Directory.Mailboxes(r.Context(), id)
		if err != nil {
			directoryError(w, err)
			return
		}
		boxes := make([]map[string]string, 0, len(items))
		for _, address := range items {
			boxes = append(boxes, map[string]string{"address": address, "id": address})
		}
		answer(w, 200, map[string]any{"mailboxes": boxes})
		return
	}
	var input struct {
		QuotaBytes  *int64              `json:"quotaBytes"`
		Description string              `json:"description"`
		Aliases     []domain.AliasInput `json:"aliases"`
		LocalPart   string              `json:"localPart"`
		Password    string              `json:"password"`
	}
	if !readJSON(w, r, &input) {
		return
	}
	rec, err := api.Directory.CreateMailboxWithOptions(r.Context(), id, input.LocalPart, input.Password, domain.CreateMailboxOptions{QuotaBytes: input.QuotaBytes, Description: input.Description}, input.Aliases, adminSession(r).domainScope(), nil)
	if errors.Is(err, domaincore.ErrConflict) {
		fail(w, 409, "这个邮箱地址已存在，可在「邮箱账号」中查看")
		return
	}
	if err != nil {
		directoryError(w, err)
		return
	}
	address := rec.Address
	api.scheduler.PromoteNow(address)
	api.audit(r, "", "admin", "mailbox.create", "mailbox", address, "创建邮箱账号: "+address, "ok", nil)
	answer(w, 201, map[string]any{"mailbox": map[string]any{"address": address, "id": address, "quotaBytes": rec.QuotaBytes, "description": rec.Description}})
}

func (api *API) registration(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 11*time.Second)
	defer cancel()
	result, err := api.Registry.Lookup(ctx, r.URL.Query().Get("name"))
	if err != nil {
		directoryError(w, err)
		return
	}
	answer(w, 200, result)
}

func (api *API) adminResetMailboxPassword(w http.ResponseWriter, r *http.Request) {
	address := routeParam(r, "address")
	var input struct {
		Password string `json:"password"`
	}
	if !readJSON(w, r, &input) {
		return
	}
	if err := api.Directory.ResetMailboxPasswordScoped(r.Context(), address, input.Password, adminSession(r).domainScope()); err != nil {
		directoryError(w, err)
		return
	}
	api.audit(r, "", "admin", "mailbox.password.reset", "mailbox", address, "重置邮箱密码: "+address, "ok", nil)
	answer(w, 200, map[string]any{"ok": true, "address": address})
}

func (api *API) adminUpdateMailboxAliases(w http.ResponseWriter, r *http.Request) {
	address := routeParam(r, "address")
	var input struct {
		Aliases []domain.AliasInput `json:"aliases"`
	}
	if !readJSON(w, r, &input) {
		return
	}
	saved, err := api.Directory.UpdateMailboxAliasesScoped(r.Context(), address, input.Aliases, adminSession(r).domainScope())
	if err != nil {
		directoryError(w, err)
		return
	}
	saved = adminSession(r).visibleAliases(saved)
	api.audit(r, "", "admin", "mailbox.aliases.update", "mailbox", address, "更新邮箱别名列表", "ok", map[string]any{"count": len(saved)})
	answer(w, 200, map[string]any{"address": address, "aliases": saved})
}

func (api *API) adminDeleteMailbox(w http.ResponseWriter, r *http.Request) {
	address := routeParam(r, "address")
	params, err := url.ParseQuery(r.URL.RawQuery)
	uid := params.Get("mailboxUid")
	if err != nil || (len(params) > 0 && (len(params) != 1 || len(params["mailboxUid"]) != 1 || strings.TrimSpace(uid) == "" || len(uid) > 128)) {
		fail(w, 400, "邮箱标识无效，请刷新后重新选择")
		return
	}
	if err := api.Directory.DeleteMailboxIfCurrent(r.Context(), address, uid, adminSession(r).domainScope()); err != nil {
		directoryError(w, err)
		return
	}
	api.audit(r, "", "admin", "mailbox.delete", "mailbox", address, "删除邮箱账号: "+address, "ok", nil)
	answer(w, 200, map[string]any{"deleted": true, "address": address})
}

func (api *API) requireIntegrations(w http.ResponseWriter) bool {
	if api.Integrations == nil {
		fail(w, 503, "开放集成服务尚未初始化")
		return false
	}
	return true
}

func (api *API) adminListAPIKeys(w http.ResponseWriter, r *http.Request) {
	if !api.requireIntegrations(w) {
		return
	}
	list, err := api.Integrations.ListKeys(r.Context())
	if err != nil {
		fail(w, 500, "无法读取 API 密钥列表")
		return
	}
	answer(w, 200, map[string]any{"keys": list, "availableScopes": integration.AllScopes})
}

func (api *API) adminCreateAPIKey(w http.ResponseWriter, r *http.Request) {
	if !api.requireIntegrations(w) {
		return
	}
	var input integration.CreateKeyInput
	if !readJSON(w, r, &input) {
		return
	}
	created, err := api.Integrations.CreateKey(r.Context(), input)
	if err != nil {
		fail(w, 400, err.Error())
		return
	}
	api.audit(r, "", "admin", "apikey.create", "api_key", created.ID, "签发第三方 API 密钥: "+created.Name, "ok", map[string]any{"scopes": created.Scopes})
	answer(w, 201, map[string]any{"key": created})
}

func (api *API) adminUpdateAPIKey(w http.ResponseWriter, r *http.Request) {
	if !api.requireIntegrations(w) {
		return
	}
	var input struct {
		Enabled bool `json:"enabled"`
	}
	if !readJSON(w, r, &input) {
		return
	}
	updated, err := api.Integrations.SetKeyEnabled(r.Context(), routeParam(r, "id"), input.Enabled)
	if errors.Is(err, integration.ErrNotFound) {
		fail(w, 404, err.Error())
		return
	}
	if err != nil {
		fail(w, 500, "更新 API 密钥失败")
		return
	}
	answer(w, 200, map[string]any{"key": updated})
}

func (api *API) adminDeleteAPIKey(w http.ResponseWriter, r *http.Request) {
	if !api.requireIntegrations(w) {
		return
	}
	err := api.Integrations.DeleteKey(r.Context(), routeParam(r, "id"))
	if errors.Is(err, integration.ErrNotFound) {
		fail(w, 404, err.Error())
		return
	}
	if err != nil {
		fail(w, 500, "删除 API 密钥失败")
		return
	}
	answer(w, 200, map[string]bool{"deleted": true})
}

func (api *API) adminListWebhooks(w http.ResponseWriter, r *http.Request) {
	if !api.requireIntegrations(w) {
		return
	}
	list, err := api.Integrations.ListWebhooks(r.Context())
	if err != nil {
		fail(w, 500, "无法读取 Webhook 列表")
		return
	}
	answer(w, 200, map[string]any{"webhooks": list})
}

func (api *API) adminCreateWebhook(w http.ResponseWriter, r *http.Request) {
	if !api.requireIntegrations(w) {
		return
	}
	var input integration.WebhookInput
	if !readJSON(w, r, &input) {
		return
	}
	created, err := api.Integrations.CreateWebhook(r.Context(), input)
	if err != nil {
		fail(w, 400, err.Error())
		return
	}
	api.audit(r, "", "admin", "webhook.create", "webhook", created.ID, "新建 Webhook 订阅: "+created.Name, "ok", map[string]any{"targetUrl": created.TargetURL})
	answer(w, 201, map[string]any{"webhook": created})
}

func (api *API) adminUpdateWebhook(w http.ResponseWriter, r *http.Request) {
	if !api.requireIntegrations(w) {
		return
	}
	var input integration.WebhookInput
	if !readJSON(w, r, &input) {
		return
	}
	updated, err := api.Integrations.UpdateWebhook(r.Context(), routeParam(r, "id"), input)
	if errors.Is(err, integration.ErrNotFound) {
		fail(w, 404, err.Error())
		return
	}
	if err != nil {
		fail(w, 400, err.Error())
		return
	}
	answer(w, 200, map[string]any{"webhook": updated})
}

func (api *API) adminDeleteWebhook(w http.ResponseWriter, r *http.Request) {
	if !api.requireIntegrations(w) {
		return
	}
	err := api.Integrations.DeleteWebhook(r.Context(), routeParam(r, "id"))
	if errors.Is(err, integration.ErrNotFound) {
		fail(w, 404, err.Error())
		return
	}
	if err != nil {
		fail(w, 500, "删除 Webhook 失败")
		return
	}
	answer(w, 200, map[string]bool{"deleted": true})
}

func (api *API) adminTestWebhook(w http.ResponseWriter, r *http.Request) {
	if !api.requireIntegrations(w) {
		return
	}
	delivery, err := api.Integrations.SendTest(r.Context(), routeParam(r, "id"))
	if errors.Is(err, integration.ErrNotFound) {
		fail(w, 404, err.Error())
		return
	}
	if err != nil {
		fail(w, 500, "发送测试事件失败")
		return
	}
	answer(w, 200, map[string]any{"delivery": delivery})
}

func (api *API) adminListWebhookDeliveries(w http.ResponseWriter, r *http.Request) {
	if !api.requireIntegrations(w) {
		return
	}
	subID := r.URL.Query().Get("subscriptionId")
	list, err := api.Integrations.ListDeliveries(r.Context(), subID, 50)
	if err != nil {
		fail(w, 500, "无法读取推送记录")
		return
	}
	answer(w, 200, map[string]any{"deliveries": list})
}

func (api *API) adminRotateWebhookSecret(w http.ResponseWriter, r *http.Request) {
	if !api.requireIntegrations(w) {
		return
	}
	id := routeParam(r, "id")
	updated, err := api.Integrations.RotateWebhookSecret(r.Context(), id)
	if errors.Is(err, integration.ErrNotFound) {
		fail(w, 404, err.Error())
		return
	}
	if err != nil {
		fail(w, 500, "轮换 Webhook 签名密钥失败")
		return
	}
	api.audit(r, "", "admin", "webhook.secret.rotate", "webhook", updated.ID, "轮换 Webhook 签名密钥: "+updated.Name, "ok", nil)
	answer(w, 200, map[string]any{"webhook": updated})
}

func (api *API) adminReplayWebhookDelivery(w http.ResponseWriter, r *http.Request) {
	if !api.requireIntegrations(w) {
		return
	}
	delivery, err := api.Integrations.ReplayDelivery(r.Context(), routeParam(r, "id"))
	if errors.Is(err, integration.ErrNotFound) {
		fail(w, 404, err.Error())
		return
	}
	if errors.Is(err, integration.ErrDeliveryInProgress) {
		fail(w, 409, err.Error())
		return
	}
	if err != nil {
		fail(w, 500, "重放推送失败")
		return
	}
	answer(w, 200, map[string]any{"delivery": delivery})
}

func (s session) domainScope() func(string) bool {
	if s.role() == auth.SuperAdmin {
		return nil
	}
	return s.allowDomain
}
func (api *API) deleteDomain(w http.ResponseWriter, r *http.Request) {
	id := routeParam(r, "id")
	if err := api.Directory.DeleteDomain(r.Context(), id); err != nil {
		if errors.Is(err, domaincore.ErrDKIMMutation) {
			fail(w, 502, "域名删除未完成，DKIM 签名可能已移除，请同步并检查 DNS 记录")
			return
		}
		directoryError(w, err)
		return
	}
	api.audit(r, "", "admin", "domain.delete", "domain", id, "删除域名", "ok", nil)
	answer(w, 200, map[string]bool{"deleted": true})
}

func (s session) visibleAliases(aliases []domain.MailboxAlias) []domain.MailboxAlias {
	return slices.DeleteFunc(aliases, func(a domain.MailboxAlias) bool {
		return s.role() == auth.DomainAdmin && !s.allowDomain(addressDomain(a.Address))
	})
}
