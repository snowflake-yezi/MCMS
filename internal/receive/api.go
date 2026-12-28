package receive

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"mcms/internal/auth"
	"mime"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
	"mcms/internal/domain"
	"mcms/internal/inbox"
	"mcms/internal/integration"
	"mcms/internal/ops"
	"mcms/internal/receiveconfig"
	"net/netip"
)

type session struct {
	identity    auth.SessionRecord
	MailboxUIDs map[string]string
	user        receiveconfig.User
	expires     time.Time
}

func (s session) publicKey() string { return auth.TokenHash("session:" + s.identity.TokenHash) }

type API struct {
	batchProgress                                             atomic.Pointer[mailboxBatchProgress]
	background                                                sync.WaitGroup
	rules                                                     ruleWorkers
	ShutdownCtx                                               context.Context
	scheduler                                                 syncScheduler
	syncs                                                     syncCoordinator
	events                                                    eventHub
	syncRates                                                 syncLimiter
	WebHost, SMTPProbeAddr                                    string
	ProbeMXTLS                                                func(context.Context, string, string) domain.MXTLSReport
	tlsProbeOnce                                              sync.Once
	tlsProbeSlots                                             chan struct{}
	TrustedProxies                                            []netip.Prefix
	TrustedProxyHosts                                         []string
	LookupIP                                                  func(context.Context, string, string) ([]netip.Addr, error)
	proxyCache                                                proxyCache
	PublicIMAPHost, PublicSMTPHost, PublicJMAPURL             string
	ExportIMAPHost                                            string
	ExportIMAPPort                                            int
	PublicIMAPPort, PublicSMTPSSLPort, PublicSMTPStartTLSPort int
	BulkTimeout                                               time.Duration
	Auth                                                      *auth.Store
	openRates                                                 openRateLimiter
	OpenReadRPM, OpenWriteRPM                                 int
	sends                                                     sendLimiter
	Config                                                    receiveconfig.Config
	Store                                                     *inbox.Store
	Clients                                                   map[string]clientEntry
	staticAddresses                                           []string
	Directory                                                 *domain.Directory
	Registry                                                  *domain.Registry
	Integrations                                              *integration.Store
	Ops                                                       *ops.Store
	MXAddresses                                               string
	StalwartHost                                              string
	PGHost                                                    string
	JMAPURL                                                   string
	boxesMutex                                                sync.RWMutex
	Secure                                                    bool
	MailHubCompat                                             bool
	mutex                                                     sync.Mutex
	sessions                                                  map[[32]byte]session
	loginSlots                                                chan struct{}
	failures                                                  map[string]failureWindow
	sweep                                                     time.Time
	refreshStatic                                             func(context.Context) error
	probeStatic                                               func(context.Context, string) error
}

// Close joins workers after the application has canceled ShutdownCtx.
func (api *API) Close(ctx context.Context) error {
	api.syncs.mu.Lock()
	api.syncs.closed = true
	api.syncs.mu.Unlock()
	api.rules.stopAdmission()
	var joins sync.WaitGroup
	var mu sync.Mutex
	var result error
	join := func(name string, wait func(context.Context) error) {
		joins.Go(func() {
			if err := wait(ctx); err != nil {
				mu.Lock()
				result = errors.Join(result, fmt.Errorf("%s: %w", name, err))
				mu.Unlock()
			}
		})
	}
	if api.Directory != nil {
		join("directory", api.Directory.Close)
	}
	if api.Integrations != nil {
		join("integrations", api.Integrations.Wait)
	}
	if done := api.scheduler.done; done != nil {
		join("scheduler", func(ctx context.Context) error {
			select {
			case <-done:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		})
	}
	join("coordinator", func(ctx context.Context) error { return waitWorkers(ctx, &api.syncs.wg) })
	join("static refresh", func(ctx context.Context) error { return waitWorkers(ctx, &api.background) })
	join("inbound rules", api.rules.drain)
	joins.Wait()
	return result
}

func waitWorkers(ctx context.Context, workers *sync.WaitGroup) error {
	done := make(chan struct{})
	go func() { workers.Wait(); close(done) }()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (api *API) serverContext() context.Context {
	if api.ShutdownCtx != nil {
		return api.ShutdownCtx
	}
	return context.Background()
}

func requireSessionKey(w http.ResponseWriter, r *http.Request, active session) bool {
	keys := r.Header.Values("X-MCMS-Session-Key")
	if len(keys) == 1 && keys[0] != "" && keys[0] == active.publicKey() {
		return true
	}
	answer(w, http.StatusConflict, map[string]string{"error": "登录会话已变更，请刷新后重试", "code": "session_changed"})
	return false
}

func answer(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}
func fail(w http.ResponseWriter, status int, msg string) {
	answer(w, status, map[string]string{"error": msg})
}
func readJSON(w http.ResponseWriter, r *http.Request, into any) bool {
	return readLimitedJSON(w, r, into, 16<<10)
}

func readLimitedJSON(w http.ResponseWriter, r *http.Request, into any, limit int64) bool {
	mediaType, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if mediaType != "application/json" {
		fail(w, 415, "请使用 JSON 请求")
		return false
	}
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, limit))
	decoder.DisallowUnknownFields()
	err := decoder.Decode(into)
	if err == nil {
		if _, err = decoder.Token(); errors.Is(err, io.EOF) {
			return true
		}
	}
	var maxErr *http.MaxBytesError
	if errors.As(err, &maxErr) {
		answer(w, http.StatusRequestEntityTooLarge, map[string]string{"code": "payload_too_large", "error": "请求内容过大，请精简后再试"})
	} else {
		fail(w, 400, "请求格式无效")
	}
	return false

}
func (api *API) current(r *http.Request) (receiveconfig.User, bool) {
	s, ok := api.currentSession(r)
	return s.user, ok
}
func (api *API) currentSession(r *http.Request) (session, bool) {
	if cached, ok := r.Context().Value(sessionKey{}).(session); ok {
		return cached, !cached.expires.IsZero()
	}
	return api.loadSession(r, true)
}

type sessionKey struct{}

// Bootstrap credentials and grants can change while the database outlives a deployment.
func configVersion(user receiveconfig.User) int64 {
	encoded, _ := json.Marshal(user)
	sum := sha256.Sum256(encoded)
	return int64(binary.BigEndian.Uint64(sum[:8]))
}
func (api *API) loadSession(r *http.Request, refresh bool) (session, bool) {
	cookie, err := r.Cookie("mcms_session")
	if err != nil {
		return session{}, false
	}
	if api.Auth != nil {
		load := api.Auth.LoadSession
		if !refresh {
			load = api.Auth.CheckSession
		}
		rec, err := load(r.Context(), cookie.Value)
		if err != nil {
			return session{}, false
		}
		if rec.AuthSource == auth.ConfigUser && !slices.ContainsFunc(api.Config.Users, func(u receiveconfig.User) bool { return u.Name == rec.Username && configVersion(u) == rec.TokenVersion }) {
			return session{}, false
		}
		return sessionFromRecord(rec), true
	}
	key := sha256.Sum256([]byte(cookie.Value))
	api.mutex.Lock()
	saved, ok := api.sessions[key]
	if !ok || time.Now().After(saved.expires) || (saved.identity.AuthSource == auth.ConfigUser && api.principal(saved) == "") {
		delete(api.sessions, key)
		api.mutex.Unlock()
		return session{}, false
	}
	api.mutex.Unlock()
	if saved.identity.AuthSource == auth.Mailbox {
		records, err := api.mailboxRecords(r)
		if err != nil || !api.bindingsMatch(saved, records) {
			return session{}, false
		}
	}
	return saved, true
}
func (api *API) Register(router chi.Router) {
	if len(api.TrustedProxyHosts) > 0 {
		api.refreshProxyHosts()
	}
	api.mutex.Lock()
	api.sessions = make(map[[32]byte]session)
	api.mutex.Unlock()
	api.loginSlots = make(chan struct{}, 2)
	group := router.With(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Cache-Control", "no-store")
			w.Header().Set("X-Content-Type-Options", "nosniff")
			next.ServeHTTP(w, r)
		})
	}, http.NewCrossOriginProtection().Handler)
	// Cache one live authorization snapshot for the duration of this request only.
	group = group.With(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/api/v1/login" && r.URL.Path != "/api/v1/logout" {
				// A mutation may rotate or revoke this token. Only renew on reads.
				active, ok := api.loadSession(r, r.Method == http.MethodGet)
				switch r.Method {
				case "POST", "PUT", "PATCH", "DELETE":
					if keys := r.Header.Values("X-MCMS-Session-Key"); keys != nil && !isIngressMutation(r) && (!ok || len(keys) != 1 || keys[0] != active.publicKey()) {
						answer(w, http.StatusConflict, map[string]string{"code": "session_changed", "error": "登录会话已变更，请重新确认当前账号"})
						return
					}
				}
				r = r.WithContext(context.WithValue(r.Context(), sessionKey{}, active))
			}
			next.ServeHTTP(w, r)
		})
	})
	group.Get("/api/v1/session", func(w http.ResponseWriter, r *http.Request) {
		var identity any
		if active, ok := api.currentSession(r); ok {
			identity = api.publicUser(active)
		}
		answer(w, 200, map[string]any{"user": identity, "configured": len(api.Config.Users) > 0 || api.Auth != nil || api.JMAPURL != ""})
	})
	group.Post("/api/v1/login", api.login)
	group.Post("/api/v1/logout", func(w http.ResponseWriter, r *http.Request) {
		if cookie, err := r.Cookie("mcms_session"); err == nil {
			if api.Auth != nil {
				if err := api.Auth.RevokeSession(r.Context(), cookie.Value); err != nil {
					fail(w, 503, "无法结束会话")
					return
				}
			} else {
				api.mutex.Lock()
				delete(api.sessions, sha256.Sum256([]byte(cookie.Value)))
				api.mutex.Unlock()
			}
		}
		api.cookie(w, "", -1)
		answer(w, 200, map[string]bool{"ok": true})
	})
	group.Get("/api/v1/events", api.streamEvents)
	group.Post("/api/v1/mailboxes/sync", api.syncMailboxes)
	group.Get("/api/v1/mailboxes", api.listBoxes)
	group.Get("/api/v1/messages", api.listMessages)
	group.Get("/api/v1/send/capabilities", api.sendCapabilities)
	group.Get("/api/v1/send/recipients", api.recentRecipients)
	group.Post("/api/v1/send", api.sendMessage)
	group.Post("/api/v1/messages/send", api.sendMessage)
	group.Post("/api/v1/messages/bulk", api.bulkMessages)
	group.Get("/api/v1/drafts", api.drafts)
	group.Get("/api/v1/drafts/count", api.draftCount)
	group.Get("/api/v1/drafts/{id}", api.drafts)
	group.Post("/api/v1/drafts", api.drafts)
	group.Put("/api/v1/drafts/{id}", api.drafts)
	group.Delete("/api/v1/drafts", api.drafts)
	group.Delete("/api/v1/drafts/{id}", api.drafts)
	group.Get("/api/v1/sent/count", api.countSent)
	group.Get("/api/v1/sent", api.listSent)
	group.Get("/api/v1/sent/{id}", api.getSent)
	group.Delete("/api/v1/sent/{id}", api.deleteSent)
	group.Get("/api/v1/mailboxes/{mailbox}/messages/{id}", api.message)
	group.Patch("/api/v1/mailboxes/{mailbox}/messages/{id}", api.message)
	group.Get("/api/v1/mailboxes/{mailbox}/messages/{id}/raw", api.message)
	group.Get("/api/v1/mailboxes/{mailbox}/messages/{id}/attachments/{part}", api.message)
	group.Get("/api/v1/mailboxes/{mailbox}/messages/{id}/attachments/{part}/preview", api.attachmentPreview)
	group.Get("/api/v1/mailboxes/{mailbox}/messages/{id}/related", api.relatedMessages)
	group.Post("/api/v1/account/password", api.accountPassword)
	group.Post("/api/v1/account/sessions/revoke-others", api.accountRevokeOthers)
	group.Route("/api/v1/admin", api.registerAdmin)
	api.registerOpenAPI(router)
	if api.MailHubCompat {
		api.registerMailHub(router)
	}
}

// PostgreSQL enforces the sliding idle timeout. Only login and rotation
// issue cookies, so a delayed read cannot restore a revoked token.
const sessionCookieSeconds = 30 * 24 * 3600

func (api *API) cookie(w http.ResponseWriter, token string, seconds int) {
	http.SetCookie(w, &http.Cookie{Name: "mcms_session", Value: token, Path: "/", MaxAge: seconds, Secure: api.Secure, HttpOnly: true, SameSite: http.SameSiteLaxMode})
}
func principalID(rec auth.SessionRecord) string {
	if rec.UserID != "" {
		return rec.UserID
	}
	return rec.AuthSource + ":" + rec.Username
}

type failureWindow struct {
	count int
	end   time.Time
}

func (api *API) clientIP(r *http.Request) string {
	peer, err := netip.ParseAddrPort(r.RemoteAddr)
	ip := peer.Addr()
	if err != nil {
		ip, err = netip.ParseAddr(r.RemoteAddr)
		if err != nil {
			return r.RemoteAddr
		}
	}
	ip = ip.Unmap()
	if !api.trusted(ip) {
		return ip.String()
	}
	if raw := r.Header.Get("X-Real-IP"); raw != "" {
		if real, err := netip.ParseAddr(strings.TrimSpace(raw)); err == nil && real.Zone() == "" {
			return real.Unmap().String()
		}
		return ip.String()
	}
	chain := strings.Split(strings.Join(r.Header.Values("X-Forwarded-For"), ","), ",")
	for _, raw := range slices.Backward(chain) {
		forwarded, err := netip.ParseAddr(strings.TrimSpace(raw))
		if err != nil || forwarded.Zone() != "" {
			continue
		}
		ip = forwarded.Unmap()
		if !api.trusted(ip) {
			break
		}
	}
	return ip.String()
}

func (api *API) authKeys(r *http.Request, name string) [2]string {
	return [2]string{"ip:" + api.clientIP(r), "account:" + strings.ToLower(strings.TrimSpace(name))}
}
func (api *API) authFailure(r *http.Request, name string) {
	api.mutex.Lock()
	defer api.mutex.Unlock()
	now := time.Now()
	if api.failures == nil {
		api.failures = map[string]failureWindow{}
	}
	for _, key := range api.authKeys(r, name) {
		v, ok := api.failures[key]
		if !ok && len(api.failures) >= 16384 {
			continue
		}
		if !now.Before(v.end) {
			v = failureWindow{end: now.Add(time.Minute)}
		}
		v.count++
		api.failures[key] = v
	}
}
func (api *API) admitAuth(w http.ResponseWriter, r *http.Request, name string) bool {
	api.mutex.Lock()
	now := time.Now()
	if !now.Before(api.sweep) {
		maps.DeleteFunc(api.failures, func(_ string, v failureWindow) bool { return !now.Before(v.end) })
		api.sweep = now.Add(time.Minute)
	}
	limited := false
	for _, k := range api.authKeys(r, name) {
		v, ok := api.failures[k]
		limited = limited || !ok && len(api.failures) >= 16384 || v.count >= 30 && now.Before(v.end)
	}
	api.mutex.Unlock()
	if limited {
		w.Header().Set("Retry-After", "60")
		fail(w, 429, "尝试过多，请稍后重试")
	}
	return !limited
}
func (api *API) hashSlot(w http.ResponseWriter) bool {
	select {
	case api.loginSlots <- struct{}{}:
		return true
	default:
		fail(w, 429, "请稍后重试")
		return false
	}
}
func (api *API) login(w http.ResponseWriter, r *http.Request) {
	var form struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if !readJSON(w, r, &form) {
		return
	}
	if len(api.Config.Users) == 0 && api.Auth == nil && api.JMAPURL == "" {
		fail(w, 503, "收件账号尚未配置")
		return
	}
	if len(form.Password) > 1024 || len(form.Username) > 254 {
		fail(w, 400, "账号或密码过长")
		return
	}
	if !api.admitAuth(w, r, form.Username) {
		return
	}

	var matched *receiveconfig.User
	rec := auth.SessionRecord{Role: auth.Member, AuthSource: auth.ConfigUser}
	for index := range api.Config.Users {
		if strings.EqualFold(api.Config.Users[index].Name, strings.TrimSpace(form.Username)) {
			matched = &api.Config.Users[index]
			rec.TokenVersion = configVersion(*matched)
			if matched.Admin {
				rec.Role = auth.SuperAdmin
			}
			break
		}
	}
	if matched != nil {
		if !api.hashSlot(w) {
			return
		}
		valid := receiveconfig.Verify(form.Password, matched.Hash)
		<-api.loginSlots
		if !valid {
			api.authFailure(r, form.Username)
			fail(w, 401, "账号或密码错误")
			return
		}
	}
	if matched == nil && api.Auth != nil {
		if !api.hashSlot(w) {
			return
		}
		u, err := api.Auth.AuthenticateUser(r.Context(), form.Username, form.Password)
		<-api.loginSlots
		if err == nil {
			rec = auth.SessionRecord{AuthSource: auth.DBUser, Role: u.Role, UserID: u.ID, Username: u.Username, TokenVersion: u.TokenVersion, DisplayName: u.DisplayName, DomainGrants: u.DomainGrants}
			matched = &receiveconfig.User{Name: u.Username, Admin: u.Role == auth.SuperAdmin}
		} else if errors.Is(err, auth.ErrCredentials) {
			api.authFailure(r, form.Username)
			fail(w, 401, "账号或密码错误")
			return
		} else if !errors.Is(err, pgx.ErrNoRows) {
			fail(w, 503, "无法验证账号")
			return
		}
	}
	if matched == nil {
		if err := api.verifyStaticAccount(r.Context(), strings.ToLower(strings.TrimSpace(form.Username))); err != nil {
			fail(w, 401, "账号或密码错误")
			return
		}
	}
	// Capture identities before checking credentials. A concurrent replacement must
	// invalidate the resulting session, never bind old credentials to the new UID.
	var records map[string]domain.MailboxRecord
	if rec.AuthSource != auth.DBUser && (matched == nil || !matched.Admin) {
		var err error
		records, err = api.mailboxRecords(r)
		if err != nil {
			fail(w, 503, "读取邮箱身份失败")
			return
		}
	}
	valid := matched != nil
	if matched == nil {
		address := strings.ToLower(strings.TrimSpace(form.Username))
		if api.JMAPURL != "" && api.client(address) != nil {
			before := records[address]
			if before.CredResetPending {
				fail(w, 401, auth.ErrResetPending.Error())
				return
			}
			err := api.mailboxLogin(r.Context(), address, form.Password, before.AccountID)
			if errors.Is(err, domain.ErrChanged) {
				fail(w, 503, "邮箱身份已变更，请在目录同步后重试")
				return
			}
			if err == nil {
				matched = &receiveconfig.User{Name: address, Mailboxes: []string{address}}
				rec.AuthSource = auth.Mailbox
				rec.CredVersion = before.CredVersion
				valid = true
			}
		}
	}
	if !valid {
		api.authFailure(r, form.Username)
		fail(w, 401, "账号或密码错误")
		return
	}
	active := session{user: *matched, expires: time.Now().Add(12 * time.Hour), MailboxUIDs: map[string]string{}}
	if !matched.Admin {
		for _, addr := range matched.Mailboxes {
			uid, ok := api.mailboxIdentity(addr, records)
			if !ok {
				fail(w, 403, "邮箱身份不可用")
				return
			}
			active.MailboxUIDs[addr] = uid
		}
	}
	token := receiveconfig.RandomString(32)
	rec.TokenHash = auth.TokenHash(token)
	rec.Username = matched.Name
	rec.MailboxBindings = active.MailboxUIDs
	rec.ExpiresAt = active.expires
	active.identity = rec
	if api.Auth != nil {
		// CreateSession checks the pre-auth UID and credential version under
		// FOR SHARE in the same transaction that inserts the session.
		if err := api.Auth.CreateSession(r.Context(), rec); err != nil {
			if errors.Is(err, auth.ErrResetPending) {
				fail(w, 401, auth.ErrResetPending.Error())
				return
			}
			if rec.AuthSource == auth.Mailbox && (errors.Is(err, pgx.ErrNoRows) || errors.Is(err, auth.ErrCredentials)) {
				fail(w, 401, "密码已变更，请使用新密码重新登录")
				return
			}
			fail(w, 503, "无法保存会话")
			return
		}
	} else {
		if rec.AuthSource == auth.Mailbox {
			current, err := api.mailboxRecords(r)
			if err != nil {
				fail(w, 503, "读取邮箱身份失败")
				return
			}
			if current[rec.Username].CredResetPending {
				fail(w, 401, auth.ErrResetPending.Error())
				return
			}
			if !api.bindingsMatch(active, current) {
				fail(w, 401, "密码已变更，请使用新密码重新登录")
				return
			}
		}
		api.mutex.Lock()
		now := time.Now()
		for key, saved := range api.sessions {
			if now.After(saved.expires) {
				delete(api.sessions, key)
			}
		}
		api.sessions[sha256.Sum256([]byte(token))] = active
		api.mutex.Unlock()
	}
	api.cookie(w, token, sessionCookieSeconds)
	api.audit(r, matched.Name, "admin", "auth.login", "session", matched.Name, "控制台登录成功", "ok", map[string]any{"admin": matched.Admin, "principalId": principalID(rec), "authSource": rec.AuthSource})
	answer(w, 200, map[string]any{"user": api.publicUser(active)})
}
func (api *API) mailboxRecords(r *http.Request) (map[string]domain.MailboxRecord, error) {
	records := map[string]domain.MailboxRecord{}
	if api.Directory != nil {
		var err error
		records, err = api.Directory.ListMailboxRecords(r.Context())
		if err != nil {
			return nil, err
		}
	}
	if api.refreshStatic != nil {
		api.boxesMutex.RLock()
		defer api.boxesMutex.RUnlock()
		for addr, entry := range api.Clients {
			if entry.static {
				if _, managed := records[addr]; !managed {
					records[addr] = domain.MailboxRecord{Address: addr, MailboxUID: entry.uid, AccountID: entry.accountID}
				}
			}
		}
	}
	return records, nil
}
func (api *API) mailboxIdentity(addr string, records map[string]domain.MailboxRecord) (string, bool) {
	if rec, ok := records[addr]; ok {
		return rec.MailboxUID, rec.MailboxUID != ""
	}
	for _, box := range api.Config.Mailboxes {
		if box.Address == addr && (api.Auth == nil || api.JMAPURL == "") {
			return "static:" + addr, true
		}
	}
	return "", false
}
func (api *API) bindingsMatch(active session, records map[string]domain.MailboxRecord) bool {
	if active.identity.AuthSource == auth.Mailbox {
		rec := records[active.user.Name]
		if rec.CredResetPending || rec.CredVersion != active.identity.CredVersion {
			return false
		}
	}
	for _, addr := range active.user.Mailboxes {
		uid, ok := api.mailboxIdentity(addr, records)
		bound, exists := active.MailboxUIDs[addr]
		if !ok || !exists || bound != uid {
			return false
		}
	}
	return true
}

// The address list, bound UIDs and alias records come from one directory snapshot.
type mailboxScope struct {
	directory   *inbox.MailboxScope
	draftOwner  string
	senderScope []string
	ids         []string
	owners      map[string]string
	records     map[string]domain.MailboxRecord
	user        receiveconfig.User
}

func (api *API) authorizedMailboxes(w http.ResponseWriter, r *http.Request) (mailboxScope, bool) {
	return api.authorizedMailboxPage(w, r, mailboxPage{})
}

// ManagedClients captures static templates before managed clients are added.
// Only a live, admitted client can authorize a persisted static identity.
func (api *API) mailboxScopeBase(target ...string) inbox.MailboxScope {
	s := inbox.MailboxScope{StaticOwners: map[string]string{}}
	if api.Directory != nil {
		s.ExcludedAddresses = api.Directory.ExcludedAddresses()
	}
	api.boxesMutex.RLock()
	defer api.boxesMutex.RUnlock()
	add := func(addr string) {
		if e := api.Clients[addr]; e.static && e.uid != "" {
			s.StaticOwners[addr] = e.uid
		}
	}
	if len(target) > 0 {
		for _, addr := range target {
			add(addr)
		}
	} else if api.staticAddresses != nil {
		for _, addr := range api.staticAddresses {
			add(addr)
		}
	} else {
		for addr := range api.Clients {
			add(addr)
		}
	}
	return s
}

func (active session) credentialCheck() *inbox.MailboxCredentialCheck {
	if active.identity.AuthSource != auth.Mailbox {
		return nil
	}
	addr := active.identity.Username
	return &inbox.MailboxCredentialCheck{Address: addr, MailboxUID: active.MailboxUIDs[addr], CredVersion: active.identity.CredVersion}
}

func (api *API) sessionMailboxScope(active session, requireManaged bool, target ...string) inbox.MailboxScope {
	s := api.mailboxScopeBase(target...)
	s.AllManaged = active.role() == auth.SuperAdmin
	if active.role() == auth.DomainAdmin {
		s.Domains = active.identity.DomainGrants
		s.RestrictAliasDomains = len(s.Domains) > 0
	}
	s.MailboxSessionCheck = active.credentialCheck()
	s.ExplicitOwners = active.MailboxUIDs
	s.RequireManaged = requireManaged
	return s
}

func (api *API) persisted(s inbox.MailboxScope) bool {
	if api.Store == nil || api.Directory == nil {
		return false
	}
	if api.Auth != nil {
		return true
	}
	allowed := func(addr string) bool {
		return s.AllManaged || slices.Contains(s.Domains, addressDomain(addr)) || (!s.RequireManaged && s.ExplicitOwners[addr] != "")
	}
	for _, mb := range api.Config.Mailboxes {
		if allowed(mb.Address) {
			return false
		}
	}
	for addr, uid := range s.StaticOwners {
		if allowed(addr) && strings.HasPrefix(uid, "static:") {
			return false
		}
	}
	return true
}

func (api *API) mailboxSession(w http.ResponseWriter, r *http.Request) (session, bool) {
	active, ok := api.currentSession(r)
	if !ok {
		fail(w, 401, "请先登录")
		return active, false
	}
	if api.principal(active) == "" {
		fail(w, 403, "登录身份已变更")
		return active, false
	}
	return active, true
}

func mailboxReadError(w http.ResponseWriter, err error) {
	if errors.Is(err, inbox.ErrMailboxChanged) {
		fail(w, 409, "邮箱身份已变更")
		return
	}
	fail(w, 503, "暂时无法读取索引")
}

func (api *API) resolveOne(w http.ResponseWriter, r *http.Request, s inbox.MailboxScope, box string) (mailboxScope, bool) {
	result := mailboxScope{directory: &s, owners: map[string]string{}, records: map[string]domain.MailboxRecord{}}
	b, found, err := api.Store.ResolveMailbox(r.Context(), s, box)
	if err != nil {
		mailboxReadError(w, err)
		return result, false
	}
	if found && b.Address == box {
		result.ids = []string{box}
		result.owners[box] = b.MailboxUID
		result.records[box] = b.MailboxRecord
	}
	return result, true
}

func (api *API) authorizedBox(w http.ResponseWriter, r *http.Request, box string) (mailboxScope, bool) {
	if box == "" {
		return api.authorizedMailboxes(w, r)
	}
	active, ok := api.mailboxSession(w, r)
	if !ok {
		return mailboxScope{}, false
	}
	s := api.sessionMailboxScope(active, false, box)
	if !api.persisted(s) {
		return api.authorizedMailboxes(w, r)
	}
	result, ok := api.resolveOne(w, r, s, box)
	result.user = active.user
	result.draftOwner = api.principal(active)
	result.senderScope = active.senderDomains()
	return result, ok
}

func (api *API) authorizedMailboxPage(w http.ResponseWriter, r *http.Request, page mailboxPage) (mailboxScope, bool) {
	active, ok := api.currentSession(r)
	if !ok {
		fail(w, 401, "请先登录")
		return mailboxScope{}, false
	}
	scope, status, msg := api.resolveMailboxScope(r, active)
	if status != 0 {
		fail(w, status, msg)
		return mailboxScope{}, false
	}
	if page.exact || page.managed {
		// Scope both the stats read and its identity check without mutating session grants.
		var ids []string
		owners := make(map[string]string)
		for _, id := range scope.ids {
			if (page.exact && id != page.address) || (page.managed && !active.allowDomain(addressDomain(id))) {
				continue
			}
			ids = append(ids, id)
			owners[id] = scope.owners[id]
		}
		scope.ids, scope.owners = ids, owners
	}
	return scope, true
}

func (api *API) resolveMailboxScope(r *http.Request, active session) (mailboxScope, int, string) {
	var scope mailboxScope
	records, err := api.mailboxRecords(r)
	if err != nil {
		return scope, 503, "读取邮箱身份失败"
	}
	scope.records = records
	scope.user = active.user
	scope.draftOwner = api.principal(active)
	if scope.draftOwner == "" {
		return scope, 403, "登录身份已变更"
	}
	scope.senderScope = active.senderDomains()
	if !active.user.Admin && active.identity.AuthSource != auth.DBUser {
		if !api.bindingsMatch(active, records) {
			return scope, 403, "邮箱身份已变更，请重新登录"
		}
		scope.ids = active.user.Mailboxes
		scope.owners = active.MailboxUIDs
		return scope, 0, ""
	}
	scope.owners = map[string]string{}
	for _, addr := range api.addresses() {
		if uid, ok := api.mailboxIdentity(addr, records); ok {
			if !active.allowDomain(addressDomain(addr)) && active.MailboxUIDs[addr] != uid {
				continue
			}
			scope.owners[addr] = uid
			scope.ids = append(scope.ids, addr)
		}
	}
	return scope, 0, ""
}
func has(values []string, value string) bool {
	for _, item := range values {
		if item == value {
			return true
		}
	}
	return false
}

type mailboxSummary struct {
	ID             string                `json:"id"`
	MailboxUID     string                `json:"mailboxUid,omitempty"`
	Address        string                `json:"address"`
	Domain         string                `json:"domain"`
	Description    string                `json:"description"`
	UsedBytes      int64                 `json:"usedBytes"`
	QuotaBytes     int64                 `json:"quotaBytes"`
	Aliases        []domain.MailboxAlias `json:"aliases"`
	MessageCount   int64                 `json:"messageCount"`
	UnreadCount    int64                 `json:"unreadCount"`
	StarredCount   int64                 `json:"starredCount"`
	InboxCount     int64                 `json:"inboxCount"`
	InboxUnread    int64                 `json:"inboxUnread"`
	ArchiveCount   int64                 `json:"archiveCount"`
	JunkCount      int64                 `json:"junkCount"`
	TrashCount     int64                 `json:"trashCount"`
	LastReceivedAt *time.Time            `json:"lastReceivedAt"`
}

type domainSummary struct {
	Name        string `json:"name"`
	Count       int    `json:"count"`
	UnreadCount int64  `json:"unreadCount"`
}
type mailboxPage struct {
	term, domain, order, address string
	unread, managed, exact       bool
	limit, offset                int
}

func (p mailboxPage) target() []string {
	if p.exact {
		return []string{p.address}
	}
	return nil
}

func parseMailboxPage(params url.Values) (mailboxPage, error) {
	normalized := func(key string) string { return strings.ToLower(strings.TrimSpace(params.Get(key))) }
	p := mailboxPage{
		address: normalized("address"), exact: params.Has("address"), managed: params.Get("managed") == "true",
		term: normalized("q"), domain: normalized("domain"), order: params.Get("sort"), unread: params.Get("unreadOnly") == "true",
	}
	switch p.order {
	case "", "address", "usage", "unread", "recent":
	default:
		return p, errors.New("sort 无效")
	}
	var err error
	if params.Has("limit") {
		p.limit, err = strconv.Atoi(params.Get("limit"))
		if err != nil || p.limit < 1 || p.limit > 200 {
			return p, errors.New("limit 无效")
		}
	}
	if params.Has("offset") {
		p.offset, err = strconv.Atoi(params.Get("offset"))
		if err != nil || p.offset < 0 {
			return p, errors.New("offset 无效")
		}
	}
	return p, nil
}
func (p mailboxPage) matches(b mailboxSummary) bool {
	if p.domain != "" && !strings.EqualFold(b.Domain, p.domain) || p.unread && b.UnreadCount == 0 {
		return false
	}
	if strings.Contains(strings.ToLower(b.Address), p.term) || strings.Contains(strings.ToLower(b.Description), p.term) {
		return true
	}
	for _, a := range b.Aliases {
		if strings.Contains(strings.ToLower(a.Address), p.term) {
			return true
		}
	}
	return false
}

// Unlimited mailboxes have a usage ratio of zero. Equal ratios sort by bytes, then address.
func usageRatio(b mailboxSummary) float64 {
	if b.QuotaBytes <= 0 {
		return 0
	}
	return float64(b.UsedBytes) / float64(b.QuotaBytes)
}
func (p mailboxPage) compare(a, b mailboxSummary) int {
	var c int
	switch p.order {
	case "", "address":
		if p.term != "" && a.Address != b.Address {
			if a.Address == p.term {
				return -1
			}
			if b.Address == p.term {
				return 1
			}
		}
	case "unread":
		c = cmp.Compare(b.UnreadCount, a.UnreadCount)
	case "usage":
		c = cmp.Or(cmp.Compare(usageRatio(b), usageRatio(a)), cmp.Compare(b.UsedBytes, a.UsedBytes))
	case "recent":
		switch {
		case a.LastReceivedAt != nil && b.LastReceivedAt != nil:
			c = b.LastReceivedAt.Compare(*a.LastReceivedAt)
		case a.LastReceivedAt != nil:
			return -1
		case b.LastReceivedAt != nil:
			return 1
		}
	}
	return cmp.Or(c, strings.Compare(a.Address, b.Address))
}
func (api *API) listBoxes(w http.ResponseWriter, r *http.Request) {
	page, err := parseMailboxPage(r.URL.Query())
	if err != nil {
		fail(w, 400, err.Error())
		return
	}
	active, ok := api.mailboxSession(w, r)
	if !ok {
		return
	}
	sqlScope := api.sessionMailboxScope(active, page.managed, page.target()...)
	if api.persisted(sqlScope) {
		api.writeSQLMailboxPage(w, r, page, sqlScope)
		return
	}
	scope, ok := api.authorizedMailboxPage(w, r, page)
	if !ok {
		return
	}
	ids, records := scope.ids, scope.records
	var stats map[string]inbox.MailboxStats
	if api.Store != nil && len(ids) > 0 {
		stats, err = api.Store.StatsVerified(r.Context(), ids, scope.owners)
		if errors.Is(err, inbox.ErrMailboxChanged) {
			fail(w, 409, "邮箱身份已变更")
			return
		}
		if err != nil {
			fail(w, 503, "暂时无法读取索引")
			return
		}
	}

	api.writeMailboxPage(w, r, page, ids, records, stats, scope.allowsSender, api.openConnectionInfo())
}

func (api *API) writeSQLMailboxPage(w http.ResponseWriter, r *http.Request, page mailboxPage, s inbox.MailboxScope) {
	p, err := api.Store.ListMailboxesPage(r.Context(), s, inbox.MailboxListQuery{Q: page.term, Domain: page.domain, Address: page.address, Exact: page.exact, UnreadOnly: page.unread, Sort: page.order, Limit: page.limit, Offset: page.offset})
	if err != nil {
		mailboxReadError(w, err)
		return
	}
	boxes := make([]mailboxSummary, 0, len(p.Mailboxes))
	for _, b := range p.Mailboxes {
		boxes = append(boxes, publicMailbox(b.Address, b.MailboxRecord, b.Stats, b.Aliases))
	}
	body := map[string]any{"mailboxes": boxes, "summary": p.Summary, "domains": p.Domains, "total": p.Total, "totalAll": p.TotalAll, "hasMore": p.HasMore, "defaultQuotaBytes": p.DefaultQuotaBytes, "mxHost": api.Directory.MXHost()}
	if c := api.openConnectionInfo(); len(c) > 0 {
		body["connection"] = c
	}
	answer(w, 200, body)
}

func publicMailbox(id string, rec domain.MailboxRecord, st inbox.MailboxStats, aliases []domain.MailboxAlias) mailboxSummary {
	return mailboxSummary{ID: id, MailboxUID: rec.MailboxUID, Address: id, Domain: addressDomain(id), Description: rec.Description, UsedBytes: rec.UsedBytes, QuotaBytes: rec.QuotaBytes, Aliases: aliases,
		MessageCount: st.TotalCount, UnreadCount: st.UnreadCount, StarredCount: st.StarredCount, InboxCount: st.InboxCount, InboxUnread: st.InboxUnread, ArchiveCount: st.ArchiveCount, JunkCount: st.JunkCount, TrashCount: st.TrashCount, LastReceivedAt: st.LastReceivedAt}
}

func (api *API) writeMailboxPage(w http.ResponseWriter, r *http.Request, page mailboxPage, ids []string, records map[string]domain.MailboxRecord, stats map[string]inbox.MailboxStats, allowsAlias func(string) bool, connection map[string]any) {
	boxes := make([]mailboxSummary, 0, len(ids))
	var used, quota, aliasCount int64
	byDomain := map[string]domainSummary{}
	var totalMsgs, totalUnread, totalStarred, totalInbox, totalInboxUnread, totalArchive, totalJunk, totalTrash int64
	for _, id := range ids {
		domainName := ""
		if _, after, found := strings.Cut(id, "@"); found {
			domainName = after
		}
		st := stats[id]
		rec := records[id]
		aliases := slices.DeleteFunc(slices.Clone(rec.Aliases), func(a domain.MailboxAlias) bool { return !allowsAlias(a.Address) })
		if aliases == nil {
			aliases = []domain.MailboxAlias{}
		}
		box := publicMailbox(id, rec, st, aliases)
		if box.MailboxUID == "" {
			box.MailboxUID, _ = api.mailboxIdentity(id, records)
		}
		if page.matches(box) {
			boxes = append(boxes, box)
		}
		d := byDomain[domainName]
		d.Name = domainName
		d.Count++
		d.UnreadCount += st.UnreadCount
		byDomain[domainName] = d
		used += rec.UsedBytes
		quota += rec.QuotaBytes
		aliasCount += int64(len(aliases))
		totalMsgs += st.TotalCount
		totalUnread += st.UnreadCount
		totalStarred += st.StarredCount
		totalInbox += st.InboxCount
		totalInboxUnread += st.InboxUnread
		totalArchive += st.ArchiveCount
		totalJunk += st.JunkCount
		totalTrash += st.TrashCount
	}
	slices.SortFunc(boxes, page.compare)
	total := len(boxes)
	start := min(total, page.offset)
	end := total
	if page.limit > 0 {
		end = start + min(page.limit, total-start)
	}
	boxes = boxes[start:end]
	domains := make([]domainSummary, 0, len(byDomain))
	for _, d := range byDomain {
		domains = append(domains, d)
	}
	slices.SortFunc(domains, func(a, b domainSummary) int { return strings.Compare(a.Name, b.Name) })
	var err error
	var global int64
	mxHost := ""
	if api.Directory != nil {
		mxHost = api.Directory.MXHost()
		global, err = api.Directory.DefaultQuotaBytes(r.Context())
		if err != nil {
			directoryError(w, err)
			return
		}
	}
	body := map[string]any{
		"mailboxes":         boxes,
		"total":             total,
		"totalAll":          len(ids),
		"hasMore":           end < total,
		"domains":           domains,
		"defaultQuotaBytes": global,
		"mxHost":            mxHost,
		"summary": map[string]int64{
			"total":        totalMsgs,
			"usedBytes":    used,
			"quotaBytes":   quota,
			"aliasCount":   aliasCount,
			"mailboxCount": int64(len(ids)),
			"unread":       totalUnread,
			"starred":      totalStarred,
			"inbox":        totalInbox,
			"inboxUnread":  totalInboxUnread,
			"archive":      totalArchive,
			"junk":         totalJunk,
			"trash":        totalTrash,
		},
	}
	if len(connection) > 0 {
		body["connection"] = connection
	}
	answer(w, 200, body)
}
func (api *API) listMessages(w http.ResponseWriter, r *http.Request) {
	params := r.URL.Query()
	box := params.Get("mailbox")
	active, ok := api.mailboxSession(w, r)
	if !ok {
		return
	}
	limit, offset := 30, 0
	var err error
	if value := params.Get("limit"); value != "" {
		limit, err = strconv.Atoi(value)
		if err != nil || limit < 1 || limit > 100 {
			fail(w, 400, "limit 无效")
			return
		}
	}
	if value := params.Get("offset"); value != "" {
		offset, err = strconv.Atoi(value)
		if err != nil || offset < 0 {
			fail(w, 400, "offset 无效")
			return
		}
	}
	query := inbox.Query{
		MailboxSessionCheck: active.credentialCheck(),
		Sender:              params.Get("sender"), Domain: params.Get("domain"), After: params.Get("after"), Before: params.Get("before"), Text: params.Get("q"),
		Folder:             params.Get("folder"),
		UnreadOnly:         params.Get("unread") == "true",
		StarredOnly:        params.Get("starred") == "true",
		HasAttachmentsOnly: params.Get("attachments") == "true",
		Limit:              limit,
		Offset:             offset,
	}
	if api.Directory != nil {
		query.ExcludedAddresses = api.Directory.ExcludedAddresses()
	}
	if box == "" {
		s := api.sessionMailboxScope(active, false)
		if api.persisted(s) {
			query.ScopeAll = s.AllManaged
			query.ScopeDomains = s.Domains
			query.ScopeStaticOwners = s.StaticOwners
			query.ScopeBindings = s.ExplicitOwners
			query.MailboxIDs = slices.Collect(maps.Keys(s.ExplicitOwners))
			if !s.AllManaged && len(s.Domains) == 0 && len(query.MailboxIDs) <= 8 {
				api.promoteMailboxes(query.MailboxIDs...)
			}
		} else {
			scope, ok := api.authorizedMailboxes(w, r)
			if !ok {
				return
			}
			query.MailboxIDs, query.Owners = scope.ids, scope.owners
			if len(scope.ids) <= 8 {
				api.promoteMailboxes(scope.ids...)
			}
		}
	} else {
		scope, ok := api.authorizedBox(w, r, box)
		if !ok {
			return
		}
		if !has(scope.ids, box) {
			fail(w, 404, "找不到邮箱")
			return
		}
		api.promoteMailboxes(box)
		query.MailboxIDs = []string{box}
		query.Owners = map[string]string{box: scope.owners[box]}
	}
	if api.Store == nil {
		fail(w, 503, "索引尚未就绪")
		return
	}
	result, err := api.Store.Search(r.Context(), query)
	if errors.Is(err, inbox.ErrMailboxChanged) {
		fail(w, 409, "邮箱身份已变更")
		return
	}
	if errors.Is(err, inbox.ErrInvalidQuery) {
		fail(w, 400, "检索条件无效")
		return
	}
	if err != nil {
		fail(w, 503, "暂时无法读取索引")
		return
	}
	answer(w, 200, result)
}

func sessionFromRecord(rec auth.SessionRecord) session {
	return session{identity: rec, MailboxUIDs: rec.MailboxBindings, user: receiveconfig.User{Name: rec.Username, Admin: rec.Role == auth.SuperAdmin, Mailboxes: slices.Sorted(maps.Keys(rec.MailboxBindings))}, expires: rec.ExpiresAt}
}
func (s session) role() string {
	if s.identity.Role != "" {
		return s.identity.Role
	}
	if s.user.Admin {
		return auth.SuperAdmin
	}
	return auth.Member
}

// Revoking the last domain leaves a domain admin with no sender authority.
// A nil sender filter, in contrast, means unrestricted.
func (s session) senderDomains() []string {
	if s.role() == auth.DomainAdmin {
		return append([]string{}, s.identity.DomainGrants...)
	}
	return nil
}

func (s session) allowDomain(name string) bool {
	return s.role() == auth.SuperAdmin || (s.role() == auth.DomainAdmin && slices.Contains(s.identity.DomainGrants, name))
}
func addressDomain(addr string) string {
	_, name, _ := strings.Cut(strings.ToLower(strings.TrimSpace(addr)), "@")
	return name
}
func configPrincipalKey(u receiveconfig.User) string {
	tuple, _ := json.Marshal([]string{"mcms/config-principal/v1", strings.ToLower(strings.TrimSpace(u.Name)), u.ID, u.Hash})
	return auth.TokenHash(string(tuple))
}
func (api *API) principal(s session) string {
	switch s.identity.AuthSource {
	case auth.DBUser:
		if s.identity.UserID != "" {
			return "user:" + s.identity.UserID
		}
	case auth.Mailbox:
		if uid := s.MailboxUIDs[s.user.Name]; uid != "" {
			return "mailbox:" + uid
		}
	case auth.ConfigUser:
		for _, u := range api.Config.Users {
			if u.Name == s.user.Name && configVersion(u) == s.identity.TokenVersion {
				return "config:" + configPrincipalKey(u)
			}
		}
	}
	return ""
}
func (api *API) publicUser(s session) any {
	owner := api.principal(s)
	if owner == "" {
		return nil
	}
	domains := s.identity.DomainGrants
	if domains == nil {
		domains = []string{}
	}
	return map[string]any{
		"principalKey": auth.TokenHash("principal:" + owner), "sessionKey": s.publicKey(), "id": s.identity.UserID, "name": s.user.Name, "displayName": s.identity.DisplayName,
		"role": s.role(), "admin": s.role() == auth.SuperAdmin, "superAdmin": s.role() == auth.SuperAdmin,
		"domainAdmin": s.role() == auth.DomainAdmin, "authSource": s.identity.AuthSource, "allowedDomains": domains,
	}
}
