package receive

import (
	"container/heap"
	"context"
	"hash/fnv"
	"sync"
	"time"
)

type scheduledMailbox struct {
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
	mu                                       sync.Mutex
	boxes                                    map[string]*scheduledMailbox
	queue                                    mailboxHeap
	wake                                     chan struct{}
	done                                     chan struct{}
	running                                  int
	maxWorkers                               int
	hot, warm, cold, jitter, hotFor, warmFor time.Duration
}

func (s *syncScheduler) initLocked() {
	if s.boxes != nil {
		return
	}
	s.boxes = make(map[string]*scheduledMailbox)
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
			delete(s.boxes, addr)
		}
	}
	for addr, uid := range wanted {
		if s.boxes[addr] == nil {
			m := &scheduledMailbox{addr: addr, uid: uid, activeAt: now, nextRun: now}
			s.boxes[addr] = m
			heap.Push(&s.queue, m)
		}
	}
	s.signal()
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
func (s *syncScheduler) Promote(addrs ...string)    { s.promote(false, addrs) }
func (s *syncScheduler) PromoteNow(addrs ...string) { s.promote(true, addrs) }
func (s *syncScheduler) promote(immediate bool, addrs []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	due := now
	if !immediate {
		due = now.Add(s.hot)
	}
	for _, addr := range addrs {
		if m := s.boxes[addr]; m != nil {
			m.activeAt = now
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

type schedulerSnapshot struct{ Active, Running, Hot, Warm, Cold int }

func (s *syncScheduler) Snapshot() schedulerSnapshot {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	out := schedulerSnapshot{Active: len(s.boxes), Running: s.running}
	for _, m := range s.boxes {
		switch s.tier(m, now) {
		case 0:
			out.Hot++
		case 1:
			out.Warm++
		case 2:
			out.Cold++
		}
	}
	return out
}

// Stable tier partitioning keeps the selection linear even for large directories.
func (s *syncScheduler) priority(ids []string, limit int) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	out := make([]string, 0, limit)
	for tier := range 3 {
		for _, id := range ids {
			rank := 2
			if m := s.boxes[id]; m != nil {
				rank = s.tier(m, now)
			}
			if rank == tier {
				out = append(out, id)
				if len(out) == limit {
					return out
				}
			}
		}
	}
	return out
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
	var err error
	var more bool
	if ctx.Err() == nil {
		job := dispatch(m.addr, m.uid)
		select {
		case <-ctx.Done():
		case <-job.done:
			err, more = job.err, job.more
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.running--
	if ctx.Err() == nil && s.boxes[m.addr] == m {
		now := time.Now()
		delay := s.interval(m, now)
		if more && err == nil {
			delay = min(s.hot, 500*time.Millisecond)
		}
		if err != nil && m.promoted.IsZero() {
			if m.backoff == 0 {
				m.backoff = delay
			}
			m.backoff = min(2*m.backoff, 5*time.Minute)
			delay = m.backoff
		} else {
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
