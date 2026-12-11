package receive

import (
	"context"
	"log/slog"
	"maps"
	"mcms/internal/inbox"
	"net/http"
	"sync"
	"time"
)

type syncLimiter struct {
	mu   sync.Mutex
	next map[string]time.Time
}

func (l *syncLimiter) allow(principal string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := time.Now()
	if now.Before(l.next[principal]) {
		return false
	}
	if l.next == nil {
		l.next = map[string]time.Time{}
	}
	maps.DeleteFunc(l.next, func(_ string, t time.Time) bool { return !t.After(now) })
	l.next[principal] = now.Add(2 * time.Second)
	return true
}

type syncCoordinator struct {
	mu       sync.Mutex
	inFlight map[[2]string]*syncJob
	slots    chan struct{}
}

type syncJob struct {
	done chan struct{}
	err  error // readable after done closes
}

// Pollers and HTTP waiters share the same result and the mailbox worker lifetime.
func (api *API) scheduleSync(addr, uid string) *syncJob {
	api.boxesMutex.RLock()
	entry := api.Clients[addr]
	api.boxesMutex.RUnlock()
	if uid == "" || entry.uid != uid || entry.client == nil {
		job := &syncJob{make(chan struct{}), inbox.ErrMailboxChanged}
		close(job.done)
		return job
	}
	ctx := entry.work
	if ctx == nil {
		ctx = api.serverContext()
	}
	c := &api.syncs
	key := [2]string{addr, uid}
	c.mu.Lock()
	defer c.mu.Unlock()
	if job := c.inFlight[key]; job != nil {
		return job
	}
	if c.inFlight == nil {
		c.inFlight = make(map[[2]string]*syncJob)
		c.slots = make(chan struct{}, 4)
	}
	job := &syncJob{done: make(chan struct{})}
	c.inFlight[key] = job
	go func() {
		defer func() {
			c.mu.Lock()
			delete(c.inFlight, key)
			close(job.done)
			c.mu.Unlock()
		}()
		select {
		case c.slots <- struct{}{}:
			defer func() { <-c.slots }()
		case <-ctx.Done():
			job.err = ctx.Err()
			return
		}
		if api.clientForUID(addr, uid) != entry.client {
			job.err = inbox.ErrMailboxChanged
			return
		}
		job.err = api.Store.Sync(ctx, addr, entry.client)
	}()
	return job
}

func (api *API) pollMailbox(ctx context.Context, addr, uid string) {
	const interval = 2 * time.Second
	delay := interval
	for ctx.Err() == nil {
		job := api.scheduleSync(addr, uid)
		select {
		case <-ctx.Done():
			return
		case <-job.done:
		}
		if job.err != nil && ctx.Err() == nil {
			slog.Warn("mailbox sync will retry", "mailbox", addr, "error", job.err)
			delay = min(delay*2, 2*time.Minute)
		} else {
			delay = interval
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(delay):
		}
	}
}

func (api *API) syncMailboxes(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
	defer cancel()
	active, ok := api.currentSession(r)
	if !ok {
		fail(w, 401, "请先登录")
		return
	}
	if !requireSessionKey(w, r, active) {
		return
	}
	scope, ok := api.authorizedMailboxes(w, r.WithContext(ctx))
	if !ok {
		return
	}
	ids := scope.ids
	if box := r.URL.Query().Get("mailbox"); box != "" {
		if !has(ids, box) {
			fail(w, 404, "找不到邮箱")
			return
		}
		ids = []string{box}
	}
	if !api.syncRates.allow(scope.draftOwner) {
		w.Header().Set("Retry-After", "2")
		fail(w, 429, "请稍后刷新")
		return
	}
	if api.Store == nil {
		fail(w, 503, "索引尚未就绪")
		return
	}
	jobs := make([]*syncJob, 0, len(ids))
	for _, id := range ids {
		jobs = append(jobs, api.scheduleSync(id, scope.owners[id]))
	}
	synced, timedOut := 0, 0
	for _, job := range jobs {
		select {
		case <-job.done:
		case <-ctx.Done():
		}
		select {
		case <-job.done:
			if job.err == nil {
				synced++
			}
		default:
			timedOut++
		}
	}
	total := len(jobs)
	failed := total - synced
	result := map[string]any{"ok": failed == 0, "partial": synced > 0 && failed > 0, "synced": synced, "failed": failed, "timedOut": timedOut, "total": total}
	status := http.StatusOK
	if failed > 0 && synced == 0 {
		status = http.StatusBadGateway
		if timedOut == total {
			status = http.StatusServiceUnavailable
		}
		result["error"] = "暂时无法同步邮箱，请稍后重试"
	}
	answer(w, status, result)
}
