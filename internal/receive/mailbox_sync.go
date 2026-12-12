package receive

import (
	"context"
	"maps"
	"net/http"
	"sync"
	"time"

	"mcms/internal/inbox"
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
	closed   bool
	wg       sync.WaitGroup
	mu       sync.Mutex
	inFlight map[[2]string]*syncJob
	workers  int
	queue    []func()
}

type syncJob struct {
	done     chan struct{}
	err      error // results readable after done closes
	more     bool
	deferred bool
}

// Pollers and HTTP waiters share the same result and the mailbox worker lifetime.
func (api *API) scheduleSync(addr, uid string) *syncJob {
	api.boxesMutex.RLock()
	entry := api.Clients[addr]
	api.boxesMutex.RUnlock()
	if uid == "" || entry.uid != uid || entry.client == nil {
		job := &syncJob{done: make(chan struct{}), err: inbox.ErrMailboxChanged}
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
	}
	job := &syncJob{done: make(chan struct{})}
	if c.closed || ctx.Err() != nil || len(c.queue) >= 64 {
		job.deferred = true
		job.more = true
		close(job.done)
		return job
	}
	c.inFlight[key] = job
	run := func() {
		defer func() {
			c.mu.Lock()
			delete(c.inFlight, key)
			close(job.done)
			c.mu.Unlock()
		}()
		if api.clientForUID(addr, uid) != entry.client {
			job.err = inbox.ErrMailboxChanged
			return
		}
		job.more, job.err = api.Store.SyncBounded(ctx, addr, entry.client, 4, 15*time.Second)
	}
	if c.workers < 8 {
		c.workers++
		c.wg.Go(func() { c.work(run) })
	} else {
		c.queue = append(c.queue, run)
	}
	return job
}

func (c *syncCoordinator) work(run func()) {
	for {
		run()
		c.mu.Lock()
		if len(c.queue) == 0 {
			c.workers--
			c.mu.Unlock()
			return
		}
		run = c.queue[0]
		c.queue[0] = nil
		c.queue = c.queue[1:]
		c.mu.Unlock()
	}
}

func (api *API) syncMailboxes(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
	defer cancel()
	active, ok := api.mailboxSession(w, r)
	if !ok {
		return
	}
	if !requireSessionKey(w, r, active) {
		return
	}
	if !api.syncRates.allow(api.principal(active)) {
		w.Header().Set("Retry-After", "2")
		fail(w, 429, "请稍后刷新")
		return
	}
	if api.Store == nil {
		fail(w, 503, "索引尚未就绪")
		return
	}
	box := r.URL.Query().Get("mailbox")
	ids, total := []string{box}, 1
	if box == "" {
		ids, total = api.scheduler.priority(active, 64)
	}
	deferred := total - len(ids)
	owners := map[string]string{}
	if len(ids) > 0 {
		s := api.sessionMailboxScope(active, false, ids...)
		s.ExplicitOwners = map[string]string{}
		for _, id := range ids {
			if uid := active.MailboxUIDs[id]; uid != "" {
				s.ExplicitOwners[id] = uid
			}
		}
		if box != "" {
			scope, ok := api.resolveOne(w, r.WithContext(ctx), s, box)
			if !ok {
				return
			}
			if len(scope.ids) == 0 {
				fail(w, 404, "找不到邮箱")
				return
			}
			owners = scope.owners
		} else {
			var err error
			owners, err = api.Store.ResolveOwners(ctx, s, ids)
			if err != nil {
				mailboxReadError(w, err)
				return
			}
		}
	}
	api.promoteMailboxes(ids...)
	jobs := make([]*syncJob, 0, len(ids))
	for _, id := range ids {
		jobs = append(jobs, api.scheduleSync(id, owners[id]))
	}
	synced, timedOut := 0, 0
	for i, job := range jobs {
		for {
			select {
			case <-job.done:
			case <-ctx.Done():
			}
			select {
			case <-job.done:
				if job.deferred {
					deferred++
				} else if job.err == nil && job.more {
					if ctx.Err() != nil {
						timedOut++
					} else {
						job = api.scheduleSync(ids[i], owners[ids[i]])
						continue
					}
				} else if job.err == nil {
					synced++
				}
			default:
				timedOut++
			}
			break
		}
	}
	failed := total - deferred - synced
	result := map[string]any{"ok": failed == 0 && deferred == 0, "partial": deferred > 0 || synced > 0 && failed > 0, "synced": synced, "failed": failed, "timedOut": timedOut, "total": total}
	if deferred > 0 {
		result["deferred"] = deferred
	}
	status := http.StatusOK
	if synced == 0 && (failed > 0 || deferred > 0) {
		status = http.StatusBadGateway
		if timedOut+deferred == total {
			status = http.StatusServiceUnavailable
		}
		result["error"] = "暂时无法同步邮箱，请稍后重试"
	}
	answer(w, status, result)
}
