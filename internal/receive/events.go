package receive

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"mcms/internal/auth"
	"mcms/internal/inbox"
)

type mailChange struct {
	mailboxUID   string
	MailboxID    string   `json:"mailboxId"`
	CreatedCount int      `json:"createdCount"`
	Folders      []string `json:"folders"`
}
type eventScope struct {
	principal  string
	allManaged bool
	domains    map[string]bool
	explicit   map[string]string
	credential *inbox.MailboxCredentialCheck
}

func (s eventScope) matches(id, uid string) bool {
	return uid != "" && (s.allManaged || s.explicit[id] == uid || s.domains[addressDomain(id)])
}

type subscription struct {
	eventScope
	overflow atomic.Bool
	events   chan mailChange
}
type eventHub struct {
	dropped     uint64
	mu          sync.Mutex
	subscribers map[*subscription]struct{}
}

func (h *eventHub) subscribe(scope eventScope) *subscription {
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.subscribers) >= 256 {
		return nil
	}
	count := 0
	for sub := range h.subscribers {
		if sub.principal == scope.principal {
			count++
		}
	}
	if count >= 4 {
		return nil
	}
	if h.subscribers == nil {
		h.subscribers = make(map[*subscription]struct{})
	}
	sub := &subscription{eventScope: scope, events: make(chan mailChange, 32)}
	h.subscribers[sub] = struct{}{}
	return sub
}
func (h *eventHub) unsubscribe(sub *subscription) {
	h.mu.Lock()
	defer h.mu.Unlock()
	delete(h.subscribers, sub)
}
func (api *API) PublishMailboxChange(mailboxID, mailboxUID string, created []inbox.NewMessageEvent) {
	api.publishChange(mailboxID, mailboxUID, created, true)
}

func (api *API) PublishMailboxSnapshot(mailboxID, mailboxUID string) {
	api.publishChange(mailboxID, mailboxUID, nil, false)
}

func (api *API) publishChange(mailboxID, mailboxUID string, created []inbox.NewMessageEvent, live bool) {
	if mailboxUID == "" {
		return
	}
	api.boxesMutex.RLock()
	current := api.Clients[mailboxID].uid
	api.boxesMutex.RUnlock()
	if current != mailboxUID {
		return
	}
	if live {
		api.promoteMailboxes(mailboxID)
		api.refreshUsage(mailboxID)
	}
	change := mailChange{MailboxID: mailboxID, mailboxUID: mailboxUID, CreatedCount: len(created), Folders: []string{}}
	for _, event := range created {
		for _, role := range event.Item.FolderRoles {
			if !slices.Contains(change.Folders, role) {
				change.Folders = append(change.Folders, role)
			}
		}
	}
	h := &api.events
	h.mu.Lock()
	defer h.mu.Unlock()
	for sub := range h.subscribers {
		if !sub.matches(mailboxID, mailboxUID) {
			continue
		}
		select {
		case sub.events <- change:
		default:
			sub.overflow.Store(true)
			h.dropped++
		}
	}
}

// Reload grants without extending the session or probing upstream accounts.
func (api *API) liveEventScope(ctx context.Context, r *http.Request) (eventScope, bool) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	active, ok := api.loadSession(r.WithContext(ctx), false)
	if !ok {
		return eventScope{}, false
	}
	scope := eventScope{principal: api.principal(active), explicit: active.MailboxUIDs, credential: active.credentialCheck()}
	switch active.role() {
	case auth.SuperAdmin:
		scope.allManaged = true
		scope.explicit = nil
	case auth.DomainAdmin:
		scope.domains = make(map[string]bool, len(active.identity.DomainGrants))
		for _, domain := range active.identity.DomainGrants {
			scope.domains[domain] = true
		}
	}
	return scope, scope.principal != "" && ctx.Err() == nil
}

func (api *API) validEvent(ctx context.Context, r *http.Request, scope eventScope, change mailChange) bool {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	live, ok := api.liveEventScope(ctx, r)
	if !ok || live.principal != scope.principal || live.allManaged != scope.allManaged || !maps.Equal(live.domains, scope.domains) || !maps.Equal(live.explicit, scope.explicit) {
		return false
	}
	if change.MailboxID == "" {
		return true
	}
	id := change.MailboxID
	if api.Store == nil || !live.matches(id, change.mailboxUID) {
		return false
	}
	s := api.mailboxScopeBase(id)
	s.AllManaged = live.allManaged
	s.MailboxSessionCheck = live.credential
	if domain := addressDomain(id); live.domains[domain] {
		s.Domains = []string{domain}
	}
	if uid := live.explicit[id]; uid != "" {
		s.ExplicitOwners = map[string]string{id: uid}
	}
	box, found, err := api.Store.ResolveMailbox(ctx, s, id)
	if err != nil || !found || box.MailboxUID != change.mailboxUID {
		return false
	}
	api.boxesMutex.RLock()
	defer api.boxesMutex.RUnlock()
	return api.Clients[id].uid == change.mailboxUID
}

func (api *API) streamEvents(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithCancel(r.Context())
	stop := context.AfterFunc(api.serverContext(), cancel)
	defer stop()
	defer cancel()
	scope, ok := api.liveEventScope(ctx, r)
	if !ok {
		fail(w, 401, "请先登录")
		return
	}
	sub := api.events.subscribe(scope)
	if sub == nil {
		fail(w, 429, "邮件实时连接过多")
		return
	}
	defer api.events.unsubscribe(sub)
	if len(scope.explicit) <= 8 {
		api.promoteMailboxes(slices.Collect(maps.Keys(scope.explicit))...)
	}
	rc := http.NewResponseController(w)
	_ = rc.SetWriteDeadline(time.Time{})
	w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache, no-store")
	w.Header().Set("X-Accel-Buffering", "no")
	writeFrame := func(frame string) bool {
		_ = rc.SetWriteDeadline(time.Now().Add(2 * time.Second))
		defer rc.SetWriteDeadline(time.Time{})
		_, err := fmt.Fprint(w, frame)
		return err == nil && rc.Flush() == nil
	}
	if !writeFrame(": connected\n\n") {
		return
	}
	ticker := time.NewTicker(25 * time.Second)
	defer ticker.Stop()
	for {
		var change mailChange
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		case change = <-sub.events:
		}
		overflow := sub.overflow.Swap(false)
		if overflow {
			change = mailChange{} // A resync frame carries no mailbox identity.
		}
		// Middleware caches the handshake snapshot. Long-lived streams must reload it.
		if !api.validEvent(ctx, r, scope, change) {
			return
		}
		frame := ": ping\n\n"
		if overflow {
			frame = "event: resync\ndata: {}\n\n"
		} else if change.MailboxID != "" {
			data, _ := json.Marshal(change)
			frame = "event: mail\ndata: " + string(data) + "\n\n"
		}
		if !writeFrame(frame) {
			return
		}
	}
}

func (api *API) refreshUsage(addr string) {
	if api.Directory == nil {
		return
	}
	api.Directory.QueueMailboxUsage(api.serverContext(), addr)
}
