package receive

import (
	"cmp"
	"container/heap"
	"container/list"
	"context"
	"hash/fnv"
	"slices"
	"sync"
	"time"

	"mcms/internal/auth"
)

type scheduledMailbox struct {
	rank              int
	order             uint64
	global, local     *list.Element
	addr, uid         string
	activeAt, nextRun time.Time
	backoff           time.Duration
	index             int       // -1 while running
	promoted          time.Time // desired due time if promoted during a sync
}

type mailboxHeap []*scheduledMailbox

func (h mailboxHeap) Len() int           { return len(h) }
func (h mailboxHeap) Less(i, j int) bool { return h[i].nextRun.Before(h[j].nextRun) }
func (h mailboxHeap) Swap(i, j int)      { h[i], h[j] = h[j], h[i]; h[i].index = i; h[j].index = j }
func (h *mailboxHeap) Push(x any)        { m := x.(*scheduledMailbox); m.index = len(*h); *h = append(*h, m) }
func (h *mailboxHeap) Pop() any {
	a := *h
	i := len(a) - 1
	m := a[i]
	a[i] = nil
	*h = a[:i]
	m.index = -1
	return m
}

type syncScheduler struct {
	tiers                                    [3]list.List
	domains                                  map[string]*[3]list.List
	sequence                                 uint64
	backoffs                                 int
	mu                                       sync.Mutex
	boxes                                    map[string]*scheduledMailbox
	queue                                    mailboxHeap
	wake                                     chan struct{}
	done                                     chan struct{}
	running                                  int
	totalSyncs, errorSyncs                   uint64
	syncTime                                 time.Duration
	maxWorkers                               int
	hot, warm, cold, jitter, hotFor, warmFor time.Duration
}

func (s *syncScheduler) initLocked() {
	if s.boxes != nil {
		return
	}
	s.boxes = make(map[string]*scheduledMailbox)
	s.domains = make(map[string]*[3]list.List)
	s.wake = make(chan struct{}, 1)
	if s.maxWorkers == 0 {
		s.maxWorkers = 8
	}
	if s.hot == 0 {
		s.hot = 2 * time.Second
	}
	if s.warm == 0 {
		s.warm = 15 * time.Second
	}
	if s.cold == 0 {
		s.cold = 90 * time.Second
	}
	if s.jitter == 0 {
		s.jitter = 10 * time.Second
	}
	if s.hotFor == 0 {
		s.hotFor = 5 * time.Minute
	}
	if s.warmFor == 0 {
		s.warmFor = 30 * time.Minute
	}
}
func (s *syncScheduler) signal() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}
func (s *syncScheduler) SetMailboxes(wanted map[string]string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.initLocked()
	now := time.Now()
	for addr, m := range s.boxes {
		if uid, ok := wanted[addr]; !ok || uid != m.uid {
			if m.index >= 0 {
				heap.Remove(&s.queue, m.index)
			}
			s.unlink(m)
			if m.backoff > 0 {
				s.backoffs--
			}
			delete(s.boxes, addr)
		}
	}
	// Reconciliation is not user activity. Space additions evenly, including
	// startup, and let the create handlers explicitly activate new addresses.
	added := len(wanted) - len(s.boxes)
	var offset time.Duration
	for addr, uid := range wanted {
		if s.boxes[addr] == nil {
			m := &scheduledMailbox{addr: addr, uid: uid, nextRun: now.Add(offset)}
			offset += s.cold / time.Duration(added)
			s.enqueueTier(m, 2)
			s.boxes[addr] = m
			heap.Push(&s.queue, m)
		}
	}
	s.signal()
}
func (s *syncScheduler) unlink(m *scheduledMailbox) {
	s.tiers[m.rank].Remove(m.global)
	domain := addressDomain(m.addr)
	group := s.domains[domain]
	group[m.rank].Remove(m.local)
	if group[0].Len()+group[1].Len()+group[2].Len() == 0 {
		delete(s.domains, domain)
	}
}

func (s *syncScheduler) enqueueTier(m *scheduledMailbox, rank int) {
	domain := addressDomain(m.addr)
	if s.domains[domain] == nil {
		s.domains[domain] = new([3]list.List)
	}
	s.sequence++
	m.rank, m.order = rank, s.sequence
	m.global = s.tiers[rank].PushBack(m)
	m.local = s.domains[domain][rank].PushBack(m)
}

// Promotions append in activity order. Only the expired prefix can change tier.
// Bound each critical section even when thousands of promotions expire together.
func (s *syncScheduler) ageBatch(now time.Time) bool {
	remaining := 256
	for rank := range 2 {
		for s.tiers[rank].Len() > 0 {
			m := s.tiers[rank].Front().Value.(*scheduledMailbox)
			if s.tier(m, now) == rank {
				break
			}
			s.unlink(m)
			s.enqueueTier(m, rank+1)
			remaining--
			if remaining == 0 {
				return true
			}
		}
	}
	return false
}

func (s *syncScheduler) lockCurrent() {
	now := time.Now()
	s.mu.Lock()
	for s.ageBatch(now) {
		s.mu.Unlock()
		s.mu.Lock()
	}
}

func (s *syncScheduler) tier(m *scheduledMailbox, now time.Time) int {
	age := now.Sub(m.activeAt)
	switch {
	case age < s.hotFor:
		return 0
	case age < s.hotFor+s.warmFor:
		return 1
	default:
		return 2
	}
}
func (s *syncScheduler) interval(m *scheduledMailbox, now time.Time) time.Duration {
	switch s.tier(m, now) {
	case 0:
		return s.hot
	case 1:
		return s.warm
	default:
		h := fnv.New32a()
		_, _ = h.Write([]byte(m.addr))
		return s.cold + time.Duration(h.Sum32())%(s.jitter/time.Millisecond+1)*time.Millisecond
	}
}
func (s *syncScheduler) Promote(addrs ...string)    { s.promote(false, false, addrs) }
func (s *syncScheduler) PromoteNow(addrs ...string) { s.promote(true, false, addrs) }

// Sync newly provisioned addresses immediately. A bulk import alone should
// not keep thousands of unused inboxes on the hot polling interval.
func (s *syncScheduler) syncAdded(addrs []string) {
	if len(addrs) != 0 {
		s.promote(true, len(addrs) > 1, addrs)
	}
}

func (s *syncScheduler) promote(immediate, bulk bool, addrs []string) {
	s.lockCurrent()
	defer s.mu.Unlock()
	now := time.Now()
	due := now
	if !immediate {
		due = now.Add(s.hot)
	}
	for _, addr := range addrs {
		if m := s.boxes[addr]; m != nil {
			if !bulk {
				s.unlink(m)
				s.enqueueTier(m, 0)
				m.activeAt = now
			} else if m.rank == 2 {
				s.unlink(m)
				s.enqueueTier(m, 1)
				m.activeAt = now.Add(-s.hotFor)
			}
			if m.backoff > 0 {
				s.backoffs--
			}
			m.backoff = 0
			if m.index < 0 {
				if m.promoted.IsZero() || due.Before(m.promoted) {
					m.promoted = due
				}
			} else if due.Before(m.nextRun) {
				m.nextRun = due
				heap.Fix(&s.queue, m.index)
			}
		}
	}
	s.signal()
}

type SchedulerSnapshot struct {
	Active           int     `json:"-"` // compatibility for internal callers
	Total            int     `json:"total"`
	Hot              int     `json:"hot"`
	Warm             int     `json:"warm"`
	Cold             int     `json:"cold"`
	Running          int     `json:"running"`
	Queued           int     `json:"queued"`
	Overdue          int     `json:"overdue"`
	OldestOverdueSec int64   `json:"oldestOverdueSec"`
	TotalSyncs       uint64  `json:"totalSyncs"`
	ErrorSyncs       uint64  `json:"errorSyncs"`
	BackoffCount     int     `json:"backoffCount"`
	AvgSyncMs        float64 `json:"avgSyncMs"`
}

func (s *syncScheduler) Snapshot() SchedulerSnapshot {
	s.lockCurrent()
	defer s.mu.Unlock()
	now := time.Now()
	out := SchedulerSnapshot{Active: len(s.boxes), Total: len(s.boxes), Running: s.running, Queued: len(s.queue), TotalSyncs: s.totalSyncs, ErrorSyncs: s.errorSyncs}
	if s.totalSyncs > 0 {
		out.AvgSyncMs = float64(s.syncTime) / float64(time.Millisecond) / float64(s.totalSyncs)
	}
	out.Hot, out.Warm, out.Cold = s.tiers[0].Len(), s.tiers[1].Len(), s.tiers[2].Len()
	out.BackoffCount = s.backoffs
	if out.Queued > 0 && now.After(s.queue[0].nextRun) {
		out.OldestOverdueSec = int64(now.Sub(s.queue[0].nextRun) / time.Second)
		// Overdue is a sample. Yield the lock between chunks under deep backlog.
		for start := 0; start < min(out.Queued, len(s.queue)); start += 256 {
			for _, m := range s.queue[start:min(start+256, out.Queued, len(s.queue))] {
				if now.After(m.nextRun) {
					out.Overdue++
				}
			}
			s.mu.Unlock()
			s.mu.Lock()
		}
	}
	return out
}

// Merge by enqueue order across tiers. Promotion moves the selected entries
// behind every untouched mailbox, including cold ones.
func (s *syncScheduler) priority(active session, limit int) ([]string, int) {
	s.lockCurrent()
	defer s.mu.Unlock()
	total := 0
	best := make([]*scheduledMailbox, 0, limit+1)
	consider := func(m *scheduledMailbox) bool {
		i, _ := slices.BinarySearchFunc(best, m, func(a, b *scheduledMailbox) int {
			return cmp.Compare(a.order, b.order)
		})
		if i >= limit {
			return false
		}
		best = slices.Insert(best, i, m)
		best = best[:min(len(best), limit)]
		return true
	}
	add := func(group *[3]list.List) {
		if group == nil {
			return
		}
		for i := range group {
			total += group[i].Len()
			for e := group[i].Front(); e != nil; e = e.Next() {
				if !consider(e.Value.(*scheduledMailbox)) {
					break
				}
			}
		}
	}
	if active.role() == auth.SuperAdmin {
		add(&s.tiers)
	} else {
		if active.role() == auth.DomainAdmin {
			for _, domain := range active.identity.DomainGrants {
				add(s.domains[domain])
			}
		}
		for addr, uid := range active.MailboxUIDs {
			if m := s.boxes[addr]; m != nil && uid == m.uid && !active.allowDomain(addressDomain(addr)) {
				total++
				consider(m)
			}
		}
	}
	ids := make([]string, len(best))
	for i, m := range best {
		ids[i] = m.addr
	}
	return ids, total
}
func (s *syncScheduler) Start(ctx context.Context, dispatch func(string, string) *syncJob) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.initLocked()
	if s.done != nil {
		return
	}
	s.done = make(chan struct{})
	go s.run(ctx, dispatch)
}
func (s *syncScheduler) run(ctx context.Context, dispatch func(string, string) *syncJob) {
	var workers sync.WaitGroup
	defer close(s.done)
	defer workers.Wait()
	timer := time.NewTimer(time.Hour)
	defer timer.Stop()
	for ctx.Err() == nil {
		s.mu.Lock()
		var tick <-chan time.Time
		if s.running < s.maxWorkers && len(s.queue) > 0 {
			delay := time.Until(s.queue[0].nextRun)
			if delay <= 0 {
				m := heap.Pop(&s.queue).(*scheduledMailbox)
				s.running++
				s.mu.Unlock()
				workers.Go(func() { s.execute(ctx, m, dispatch) })
				continue
			}
			timer.Reset(delay)
			tick = timer.C
		}
		s.mu.Unlock()
		select {
		case <-ctx.Done():
			return
		case <-s.wake:
		case <-tick:
		}
	}
}
func (s *syncScheduler) execute(ctx context.Context, m *scheduledMailbox, dispatch func(string, string) *syncJob) {
	start := time.Now()
	var completed bool
	var err error
	var more bool
	if ctx.Err() == nil {
		job := dispatch(m.addr, m.uid)
		select {
		case <-ctx.Done():
		case <-job.done:
			err, more = job.err, job.more
			completed = !job.deferred
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.running--
	if completed {
		s.totalSyncs++
		s.syncTime += time.Since(start)
		if err != nil {
			s.errorSyncs++
		}
	}
	if ctx.Err() == nil && s.boxes[m.addr] == m {
		now := time.Now()
		s.ageBatch(now)
		delay := s.interval(m, now)
		if more && err == nil {
			delay = min(s.hot, 500*time.Millisecond)
		}
		if err != nil && m.promoted.IsZero() {
			if m.backoff == 0 {
				s.backoffs++
				m.backoff = delay
			}
			m.backoff = min(2*m.backoff, 5*time.Minute)
			delay = m.backoff
		} else {
			if m.backoff > 0 {
				s.backoffs--
			}
			m.backoff = 0
		}
		m.nextRun = now.Add(delay)
		if !m.promoted.IsZero() && m.promoted.Before(m.nextRun) {
			m.nextRun = m.promoted
		}
		m.promoted = time.Time{}
		heap.Push(&s.queue, m)
	}
	s.signal()
}
func (api *API) promoteMailboxes(addrs ...string) { api.scheduler.Promote(addrs...) }
