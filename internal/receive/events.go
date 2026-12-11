package receive

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"sync"
	"time"

	"mcms/internal/inbox"
)

type mailChange struct {
	mailboxUID   string
	MailboxID    string   `json:"mailboxId"`
	CreatedCount int      `json:"createdCount"`
	Folders      []string `json:"folders"`
}
type subscription struct {
	principal  string
	owners     map[string]string
	checkScope func() bool
	events     chan mailChange
}
type eventHub struct {
	mu          sync.Mutex
	subscribers map[*subscription]struct{}
}

func (h *eventHub) subscribe(scope mailboxScope, checkScope func() bool) *subscription {
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.subscribers) >= 256 {
		return nil
	}
	count := 0
	for sub := range h.subscribers {
		if sub.principal == scope.draftOwner {
			count++
		}
	}
	if count >= 4 {
		return nil
	}
	if h.subscribers == nil {
		h.subscribers = make(map[*subscription]struct{})
	}
	sub := &subscription{principal: scope.draftOwner, owners: maps.Clone(scope.owners), checkScope: checkScope, events: make(chan mailChange, 32)}
	h.subscribers[sub] = struct{}{}
	return sub
}
func (h *eventHub) unsubscribe(sub *subscription) {
	h.mu.Lock()
	defer h.mu.Unlock()
	delete(h.subscribers, sub)
}
func (api *API) PublishMailboxChange(mailboxID, mailboxUID string, created []inbox.NewMessageEvent) {
	if mailboxUID == "" {
		return
	}
	api.boxesMutex.RLock()
	current := api.Clients[mailboxID].uid
	api.boxesMutex.RUnlock()
	if current != mailboxUID {
		return
	}
	api.promoteMailboxes(mailboxID)
	api.refreshUsage(mailboxID)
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
	var targets []*subscription
	for sub := range h.subscribers {
		if sub.owners[mailboxID] == mailboxUID {
			targets = append(targets, sub)
		}
	}
	h.mu.Unlock()
	// Run independent bounded session reads outside the hub lock. A slow
	// subscriber must not stall handshakes, teardown, or other deliveries.
	var checks sync.WaitGroup
	for _, sub := range targets {
		checks.Go(func() {
			if sub.checkScope() {
				select {
				case sub.events <- change:
				default:
				}
			}
		})
	}
	checks.Wait()
}

// Reload grants without extending the session or probing upstream accounts.
func (api *API) liveEventScope(ctx context.Context, r *http.Request) (mailboxScope, bool) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	active, ok := api.loadSession(r.WithContext(ctx), false)
	if !ok {
		return mailboxScope{}, false
	}
	scope := mailboxScope{draftOwner: api.principal(active), owners: map[string]string{}}
	api.boxesMutex.RLock()
	defer api.boxesMutex.RUnlock()
	for addr, entry := range api.Clients {
		if entry.uid != "" && (active.allowDomain(addressDomain(addr)) || active.MailboxUIDs[addr] == entry.uid) {
			scope.owners[addr] = entry.uid
		}
	}
	return scope, scope.draftOwner != "" && ctx.Err() == nil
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
	checkScope := func() bool {
		live, ok := api.liveEventScope(ctx, r)
		if !ok || live.draftOwner != scope.draftOwner || !maps.Equal(live.owners, scope.owners) {
			cancel()
			return false
		}
		return true
	}
	sub := api.events.subscribe(scope, checkScope)
	if sub == nil {
		fail(w, 429, "邮件实时连接过多")
		return
	}
	defer api.events.unsubscribe(sub)
	if len(scope.owners) <= 8 {
		api.promoteMailboxes(slices.Collect(maps.Keys(scope.owners))...)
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
		// Middleware caches the handshake snapshot. Long-lived streams must reload it.
		if !checkScope() {
			return
		}
		frame := ": ping\n\n"
		if change.MailboxID != "" {
			if sub.owners[change.MailboxID] != change.mailboxUID {
				return
			}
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
