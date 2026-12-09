package receive

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"
	"mcms/internal/domain"
	"mcms/internal/inbox"
	"mcms/internal/integration"
	"mcms/internal/ops"
	"mcms/internal/receiveconfig"
	"mcms/internal/stalwart"
)

type session struct {
	MailboxUIDs map[string]string
	user        receiveconfig.User
	expires     time.Time
}
type API struct {
	openRates                 openRateLimiter
	OpenReadRPM, OpenWriteRPM int
	sends                     sendLimiter
	Config                    receiveconfig.Config
	Store                     *inbox.Store
	Clients                   map[string]*stalwart.Client
	Directory                 *domain.Directory
	Registry                  *domain.Registry
	Integrations              *integration.Store
	Ops                       *ops.Store
	MXAddresses               string
	StalwartHost              string
	PGHost                    string
	JMAPURL                   string
	boxesMutex                sync.RWMutex
	Secure                    bool
	mutex                     sync.Mutex
	sessions                  map[[32]byte]session
	loginSlots                chan struct{}
	failures                  int
	window                    time.Time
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
	if err := decoder.Decode(into); err != nil {
		fail(w, 400, "请求格式无效")
		return false
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		fail(w, 400, "请求格式无效")
		return false
	}
	return true
}
func (api *API) current(r *http.Request) (receiveconfig.User, bool) {
	s, ok := api.currentSession(r)
	return s.user, ok
}
func (api *API) currentSession(r *http.Request) (session, bool) {
	cookie, err := r.Cookie("mcms_session")
	if err != nil {
		return session{}, false
	}
	key := sha256.Sum256([]byte(cookie.Value))
	api.mutex.Lock()
	defer api.mutex.Unlock()
	saved, ok := api.sessions[key]
	if !ok || time.Now().After(saved.expires) {
		delete(api.sessions, key)
		return session{}, false
	}
	return saved, true
}
func (api *API) Register(router chi.Router) {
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
	group.Get("/api/v1/session", func(w http.ResponseWriter, r *http.Request) {
		var identity any
		if user, ok := api.current(r); ok {
			identity = map[string]any{"name": user.Name, "admin": user.Admin}
		}
		answer(w, 200, map[string]any{"user": identity, "configured": len(api.Config.Users) > 0})
	})
	group.Post("/api/v1/login", api.login)
	group.Post("/api/v1/logout", func(w http.ResponseWriter, r *http.Request) {
		if cookie, err := r.Cookie("mcms_session"); err == nil {
			api.mutex.Lock()
			delete(api.sessions, sha256.Sum256([]byte(cookie.Value)))
			api.mutex.Unlock()
		}
		api.cookie(w, "", -1)
		answer(w, 200, map[string]bool{"ok": true})
	})
	group.Get("/api/v1/mailboxes", api.listBoxes)
	group.Get("/api/v1/messages", api.listMessages)
	group.Get("/api/v1/send/capabilities", api.sendCapabilities)
	group.Post("/api/v1/messages/send", api.sendMessage)
	group.Get("/api/v1/sent", api.listSent)
	group.Get("/api/v1/sent/{id}", api.getSent)
	group.Delete("/api/v1/sent/{id}", api.deleteSent)
	group.Get("/api/v1/mailboxes/{mailbox}/messages/{id}", api.message)
	group.Patch("/api/v1/mailboxes/{mailbox}/messages/{id}", api.message)
	group.Get("/api/v1/mailboxes/{mailbox}/messages/{id}/raw", api.message)
	group.Get("/api/v1/mailboxes/{mailbox}/messages/{id}/attachments/{part}", api.message)
	group.Route("/api/v1/admin", api.registerAdmin)
	api.registerOpenAPI(router)
}
func (api *API) cookie(w http.ResponseWriter, token string, seconds int) {
	http.SetCookie(w, &http.Cookie{Name: "mcms_session", Value: token, Path: "/", MaxAge: seconds, Secure: api.Secure, HttpOnly: true, SameSite: http.SameSiteLaxMode})
}
func (api *API) login(w http.ResponseWriter, r *http.Request) {
	var form struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if !readJSON(w, r, &form) {
		return
	}
	if len(api.Config.Users) == 0 {
		fail(w, 503, "收件账号尚未配置")
		return
	}
	if len(form.Password) > 1024 || len(form.Username) > 254 {
		fail(w, 400, "账号或密码过长")
		return
	}
	api.mutex.Lock()
	if time.Since(api.window) > time.Minute {
		api.window = time.Now()
		api.failures = 0
	}
	limited := api.failures >= 30
	api.mutex.Unlock()
	if limited {
		w.Header().Set("Retry-After", "60")
		fail(w, 429, "尝试过多，请稍后重试")
		return
	}
	select {
	case api.loginSlots <- struct{}{}:
		defer func() { <-api.loginSlots }()
	default:
		fail(w, 429, "请稍后重试")
		return
	}
	var matched *receiveconfig.User
	hash := api.Config.Users[0].Hash
	for index := range api.Config.Users {
		if api.Config.Users[index].Name == strings.TrimSpace(form.Username) {
			matched = &api.Config.Users[index]
			hash = matched.Hash
			break
		}
	}
	// Capture identities before checking credentials. A concurrent replacement must
	// invalidate the resulting session, never bind old credentials to the new UID.
	var records map[string]domain.MailboxRecord
	if matched == nil || !matched.Admin {
		var err error
		records, err = api.mailboxRecords(r)
		if err != nil {
			fail(w, 503, "读取邮箱身份失败")
			return
		}
	}
	valid := receiveconfig.Verify(form.Password, hash) && matched != nil
	if matched == nil {
		address := strings.ToLower(strings.TrimSpace(form.Username))
		if api.JMAPURL != "" && api.client(address) != nil {
			err := api.mailboxLogin(r.Context(), address, form.Password, records[address].AccountID)
			if errors.Is(err, domain.ErrChanged) {
				fail(w, 503, "邮箱身份已变更，请在目录同步后重试")
				return
			}
			if err == nil {
				matched = &receiveconfig.User{Name: address, Mailboxes: []string{address}}
				valid = true
			}
		}
	}
	if !valid {
		api.mutex.Lock()
		api.failures++
		api.mutex.Unlock()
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
	api.mutex.Lock()
	now := time.Now()
	for key, saved := range api.sessions {
		if now.After(saved.expires) {
			delete(api.sessions, key)
		}
	}
	api.sessions[sha256.Sum256([]byte(token))] = active
	api.mutex.Unlock()
	api.cookie(w, token, 12*3600)
	api.audit(r, matched.Name, "admin", "auth.login", "session", matched.Name, "控制台登录成功", "ok", map[string]any{"admin": matched.Admin})
	answer(w, 200, map[string]any{"user": map[string]any{"name": matched.Name, "admin": matched.Admin}})
}
func (api *API) allowed(w http.ResponseWriter, r *http.Request) ([]string, bool) {
	scope, ok := api.authorizedMailboxes(w, r)
	return scope.ids, ok
}
func (api *API) mailboxRecords(r *http.Request) (map[string]domain.MailboxRecord, error) {
	if api.Directory == nil {
		return nil, nil
	}
	return api.Directory.ListMailboxRecords(r.Context())
}
func (api *API) mailboxIdentity(addr string, records map[string]domain.MailboxRecord) (string, bool) {
	if rec, ok := records[addr]; ok {
		return rec.MailboxUID, rec.MailboxUID != ""
	}
	for _, box := range api.Config.Mailboxes {
		if box.Address == addr {
			return "static:" + addr, true
		}
	}
	return "", false
}
func (api *API) bindingsMatch(active session, records map[string]domain.MailboxRecord) bool {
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
	ids     []string
	owners  map[string]string
	records map[string]domain.MailboxRecord
	user    receiveconfig.User
}

func (api *API) authorizedMailboxes(w http.ResponseWriter, r *http.Request) (mailboxScope, bool) {
	var scope mailboxScope
	active, ok := api.currentSession(r)
	if !ok {
		fail(w, 401, "请先登录")
		return scope, false
	}
	records, err := api.mailboxRecords(r)
	if err != nil {
		fail(w, 503, "读取邮箱身份失败")
		return scope, false
	}
	scope.records = records
	scope.user = active.user
	if !active.user.Admin {
		if !api.bindingsMatch(active, records) {
			fail(w, 403, "邮箱身份已变更，请重新登录")
			return scope, false
		}
		scope.ids = active.user.Mailboxes
		scope.owners = active.MailboxUIDs
		return scope, true
	}
	scope.owners = map[string]string{}
	for _, addr := range api.addresses() {
		if uid, ok := api.mailboxIdentity(addr, records); ok {
			scope.owners[addr] = uid
			scope.ids = append(scope.ids, addr)
		}
	}
	return scope, true
}
func has(values []string, value string) bool {
	for _, item := range values {
		if item == value {
			return true
		}
	}
	return false
}
func (api *API) listBoxes(w http.ResponseWriter, r *http.Request) {
	scope, ok := api.authorizedMailboxes(w, r)
	ids, records := scope.ids, scope.records
	if !ok {
		return
	}
	var stats map[string]inbox.MailboxStats
	if api.Store != nil && len(ids) > 0 {
		if loaded, err := api.Store.Stats(r.Context(), ids); err == nil {
			stats = loaded
		}
	}
	type mailboxSummary struct {
		ID             string                `json:"id"`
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
		LastReceivedAt *time.Time            `json:"lastReceivedAt,omitempty"`
	}
	boxes := make([]mailboxSummary, 0, len(ids))
	var totalMsgs, totalUnread, totalStarred, totalInbox, totalInboxUnread, totalArchive, totalJunk, totalTrash int64
	for _, id := range ids {
		domainName := ""
		if _, after, found := strings.Cut(id, "@"); found {
			domainName = after
		}
		st := stats[id]
		rec := records[id]
		aliases := rec.Aliases
		if aliases == nil {
			aliases = []domain.MailboxAlias{}
		}
		boxes = append(boxes, mailboxSummary{
			ID:             id,
			Address:        id,
			Domain:         domainName,
			Description:    rec.Description,
			UsedBytes:      rec.UsedBytes,
			QuotaBytes:     rec.QuotaBytes,
			Aliases:        aliases,
			MessageCount:   st.TotalCount,
			UnreadCount:    st.UnreadCount,
			StarredCount:   st.StarredCount,
			InboxCount:     st.InboxCount,
			InboxUnread:    st.InboxUnread,
			ArchiveCount:   st.ArchiveCount,
			JunkCount:      st.JunkCount,
			TrashCount:     st.TrashCount,
			LastReceivedAt: st.LastReceivedAt,
		})
		totalMsgs += st.TotalCount
		totalUnread += st.UnreadCount
		totalStarred += st.StarredCount
		totalInbox += st.InboxCount
		totalInboxUnread += st.InboxUnread
		totalArchive += st.ArchiveCount
		totalJunk += st.JunkCount
		totalTrash += st.TrashCount
	}
	mxHost := ""
	if api.Directory != nil {
		mxHost = api.Directory.MXHost()
	}
	answer(w, 200, map[string]any{
		"mailboxes": boxes,
		"mxHost":    mxHost,
		"summary": map[string]int64{
			"total":       totalMsgs,
			"unread":      totalUnread,
			"starred":     totalStarred,
			"inbox":       totalInbox,
			"inboxUnread": totalInboxUnread,
			"archive":     totalArchive,
			"junk":        totalJunk,
			"trash":       totalTrash,
		},
	})
}
func (api *API) listMessages(w http.ResponseWriter, r *http.Request) {
	ids, ok := api.allowed(w, r)
	if !ok {
		return
	}
	params := r.URL.Query()
	if box := params.Get("mailbox"); box != "" {
		if !has(ids, box) {
			fail(w, 404, "找不到邮箱")
			return
		}
		ids = []string{box}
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
	if api.Store == nil {
		fail(w, 503, "索引尚未就绪")
		return
	}
	result, err := api.Store.Search(r.Context(), inbox.Query{
		MailboxIDs:         ids,
		Text:               params.Get("q"),
		Folder:             params.Get("folder"),
		UnreadOnly:         params.Get("unread") == "true",
		StarredOnly:        params.Get("starred") == "true",
		HasAttachmentsOnly: params.Get("attachments") == "true",
		Limit:              limit,
		Offset:             offset,
	})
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
