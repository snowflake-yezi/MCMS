package receive

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"mcms/internal/domain"
	"mcms/internal/inbox"
	"mcms/internal/stalwart"
)

func TestBulkAddSyncsNowWithoutCoolingActiveMailboxes(t *testing.T) {
	var s syncScheduler
	s.SetMailboxes(map[string]string{"active": "1", "new": "2", "other": "3", "single": "4"})
	s.Promote("active")
	s.syncAdded([]string{"active", "new", "other"})
	now := time.Now()
	for _, addr := range []string{"active", "new", "other"} {
		if s.boxes[addr].nextRun.After(now) {
			t.Fatalf("%s has no immediate first sync", addr)
		}
	}
	if snap := s.Snapshot(); snap.Hot != 1 || snap.Warm != 2 || snap.Cold != 1 || s.interval(s.boxes["new"], now) != s.warm {
		t.Fatalf("unexpected initial tiers: %+v", snap)
	}
	s.PromoteNow("other")
	s.syncAdded([]string{"single"})
	if snap := s.Snapshot(); snap.Hot != 3 || snap.Warm != 1 || s.interval(s.boxes["other"], time.Now()) != s.hot {
		t.Fatalf("activity failed to promote mailbox: %+v", snap)
	}
}

func completedSync(err error) *syncJob {
	job := &syncJob{done: make(chan struct{}), err: err}
	close(job.done)
	return job
}

type historicalMail struct{}

func (historicalMail) Folders(context.Context) ([]stalwart.Folder, error) { return nil, nil }
func (historicalMail) State(context.Context) (string, error)              { return "initial", nil }
func (historicalMail) Changes(context.Context, string, int) (stalwart.Delta, error) {
	return stalwart.Delta{State: "initial"}, nil
}
func (historicalMail) ListIDs(_ context.Context, offset, limit int) (stalwart.ListResult, error) {
	var ids []string
	for i := offset; i < min(64, offset+limit); i++ {
		ids = append(ids, fmt.Sprint(i))
	}
	return stalwart.ListResult{IDs: ids, QueryState: "q"}, nil
}
func (historicalMail) GetForIndex(_ context.Context, ids []string) ([]stalwart.Message, []string, error) {
	var messages []stalwart.Message
	for _, id := range ids {
		messages = append(messages, stalwart.Message{ID: id, ReceivedAt: time.Now()})
	}
	return messages, nil, nil
}

func TestSchedulerColdAfterBootstrap(t *testing.T) {
	ctx := t.Context()
	pool := openAPITestDB(t)
	if err := domain.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	api := API{Store: inbox.New(pool), Clients: map[string]clientEntry{}}
	if err := api.Store.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	api.Store.OnSnapshotComplete = api.PublishMailboxSnapshot
	api.Store.OnMailboxChanged = func(_ context.Context, id, uid string, created []inbox.NewMessageEvent) {
		api.PublishMailboxChange(id, uid, created)
	}
	wanted := map[string]string{}
	for i := range 8 {
		addr := fmt.Sprintf("box%d@example.org", i)
		wanted[addr] = "static:" + addr
		api.Clients[addr] = clientEntry{uid: wanted[addr]}
	}
	api.scheduler.SetMailboxes(wanted)
	sub := api.events.subscribe(eventScope{allManaged: true})
	for id := range wanted {
		for page := range 4 {
			more, err := api.Store.SyncBounded(ctx, id, historicalMail{}, 1, 0)
			if err != nil || more != (page < 3) {
				t.Fatal(page, more, err)
			}
		}
	}
	if snap := api.scheduler.Snapshot(); snap.Cold != len(wanted) || snap.Hot != 0 || len(sub.events) != len(wanted) {
		t.Fatal(snap, len(sub.events))
	}
}

func TestSchedulerBulkSpread(t *testing.T) {
	var s syncScheduler
	wanted := map[string]string{}
	for i := range 500 {
		wanted[fmt.Sprintf("mail%d@test.org", i)] = "uid"
	}
	start := time.Now()
	s.SetMailboxes(wanted)
	if snap := s.Snapshot(); snap.Cold != 500 || snap.Queued != 500 || snap.Hot != 0 {
		t.Fatal(snap)
	}
	var bins [10]int
	for _, m := range s.boxes {
		d := m.nextRun.Sub(start)
		if d < 0 || d > s.cold+time.Second {
			t.Fatal(d)
		}
		bins[min(9, d*10/s.cold)]++
	}
	for _, count := range bins {
		if count < 20 || count > 80 {
			t.Fatal(bins)
		}
	}
	wanted["new"] = "uid"
	s.SetMailboxes(wanted)
	if s.Snapshot().Hot != 0 {
		t.Fatal("reconciliation activated a mailbox")
	}
	s.PromoteNow("new")
	if s.Snapshot().Hot != 1 {
		t.Fatal(s.Snapshot())
	}
}

func TestSchedulerBoundAndShutdown(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		s := syncScheduler{maxWorkers: 4}
		wanted := map[string]string{}
		for i := range 50 {
			wanted[fmt.Sprint(i)] = "uid"
		}
		s.SetMailboxes(wanted)
		for id := range wanted {
			s.PromoteNow(id)
		}
		jobs := make(chan *syncJob, 50)
		s.Start(ctx, func(string, string) *syncJob { j := &syncJob{done: make(chan struct{})}; jobs <- j; return j })
		s.Start(ctx, func(string, string) *syncJob { panic("started twice") })
		for i := 0; i < 46; i++ {
			synctest.Wait()
			if n := len(jobs); n != 4 {
				t.Fatalf("step %d: %d jobs in flight", i, n)
			}
			close((<-jobs).done)
		}
		synctest.Wait()
		if snap := s.Snapshot(); snap.Total != 50 || snap.Hot != 50 || snap.Running != 4 || snap.TotalSyncs != 46 {
			t.Fatal(snap)
		}
		cancel()
		<-s.done
		if s.Snapshot().Running != 0 {
			t.Fatal("workers still running")
		}
	})
}
func TestSchedulerTiersAndPromotion(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		s := syncScheduler{hot: time.Second, warm: 2 * time.Second, cold: time.Minute, jitter: time.Millisecond, hotFor: 2 * time.Second, warmFor: 2 * time.Second}
		var callCount atomic.Int32
		s.SetMailboxes(map[string]string{"a": "one"})
		s.PromoteNow("a")
		s.Start(ctx, func(string, string) *syncJob { callCount.Add(1); return completedSync(nil) })
		synctest.Wait()
		if int(callCount.Load()) != 1 || s.Snapshot().Hot != 1 {
			t.Fatal(int(callCount.Load()), s.Snapshot())
		}
		time.Sleep(2 * time.Second)
		synctest.Wait()
		if int(callCount.Load()) != 3 || s.Snapshot().Warm != 1 {
			t.Fatal(int(callCount.Load()), s.Snapshot())
		}
		time.Sleep(2 * time.Second)
		synctest.Wait()
		if int(callCount.Load()) != 4 || s.Snapshot().Cold != 1 {
			t.Fatal(int(callCount.Load()), s.Snapshot())
		}
		time.Sleep(10 * time.Second)
		synctest.Wait()
		if int(callCount.Load()) != 4 {
			t.Fatal("unexpected cold poll")
		}
		s.Promote("a")
		if s.Snapshot().Hot != 1 {
			t.Fatal(s.Snapshot())
		}
		time.Sleep(time.Second)
		synctest.Wait()
		if int(callCount.Load()) != 5 {
			t.Fatal("promotion did not advance due time", int(callCount.Load()))
		}
		s.PromoteNow("a")
		synctest.Wait()
		if int(callCount.Load()) != 6 {
			t.Fatal(int(callCount.Load()))
		}
		cancel()
		<-s.done
	})
}
func TestSchedulerErrorBackoff(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		s := syncScheduler{hot: time.Second, hotFor: time.Hour}
		s.SetMailboxes(map[string]string{"a": "one"})
		s.PromoteNow("a")
		var fail atomic.Bool
		fail.Store(true)
		var callCount atomic.Int32
		s.Start(ctx, func(string, string) *syncJob {
			callCount.Add(1)
			if fail.Load() {
				return completedSync(errors.New("upstream"))
			}
			return completedSync(nil)
		})
		synctest.Wait()
		for i, delay := range []time.Duration{2, 4, 8, 16, 32, 64, 128, 256, 300, 300} {
			time.Sleep(delay*time.Second - time.Nanosecond)
			synctest.Wait()
			if int(callCount.Load()) != i+1 {
				t.Fatal("early retry", i, int(callCount.Load()))
			}
			time.Sleep(time.Nanosecond)
			synctest.Wait()
			if int(callCount.Load()) != i+2 {
				t.Fatal("late retry", i, int(callCount.Load()))
			}
		}
		s.PromoteNow("a")
		synctest.Wait()
		fail.Store(false)
		time.Sleep(2 * time.Second)
		synctest.Wait()
		if int(callCount.Load()) != 13 {
			t.Fatal("promotion failed to reset backoff", int(callCount.Load()))
		}
		time.Sleep(time.Second)
		synctest.Wait()
		if int(callCount.Load()) != 14 {
			t.Fatal("success failed to reset interval", int(callCount.Load()))
		}
		cancel()
		<-s.done
	})
}
func TestSchedulerReplacesIncarnations(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		s := syncScheduler{}
		s.SetMailboxes(map[string]string{"a": "old"})
		old := &syncJob{done: make(chan struct{})}
		calls := make(chan string, 8)
		s.Start(ctx, func(_, uid string) *syncJob {
			calls <- uid
			if uid == "old" {
				return old
			}
			return completedSync(nil)
		})
		synctest.Wait()
		if <-calls != "old" {
			t.Fatal("missing initial poll")
		}
		s.SetMailboxes(map[string]string{"a": "new"})
		s.PromoteNow("a")
		synctest.Wait()
		if <-calls != "new" {
			t.Fatal("missing replacement poll")
		}
		close(old.done)
		s.SetMailboxes(map[string]string{"a": "new"})
		synctest.Wait()
		if len(calls) != 0 {
			t.Fatal("unchanged mailbox restarted")
		}
		time.Sleep(s.hot)
		synctest.Wait()
		if len(calls) != 1 || <-calls != "new" {
			t.Fatal("wrong incarnation")
		}
		s.SetMailboxes(nil)
		time.Sleep(time.Hour)
		synctest.Wait()
		if len(calls) != 0 || s.Snapshot().Total != 0 {
			t.Fatal("removed mailbox polled")
		}
		cancel()
		<-s.done
	})
}

func TestSchedulerBusyMailboxesYield(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		s := syncScheduler{hot: time.Hour}
		wanted := map[string]string{}
		for i := range 8 {
			wanted[fmt.Sprint(i)] = "busy"
		}
		s.SetMailboxes(wanted)
		for id := range wanted {
			s.PromoteNow(id)
		}
		gate := make(chan struct{})
		var busy, ninth atomic.Int32
		s.Start(ctx, func(addr, uid string) *syncJob {
			if uid == "busy" {
				busy.Add(1)
				return &syncJob{done: gate, more: true}
			}
			ninth.Add(1)
			return completedSync(nil)
		})
		synctest.Wait()
		if busy.Load() != 8 {
			t.Fatal(busy.Load())
		}
		wanted["ninth"] = "short"
		s.SetMailboxes(wanted)
		close(gate)
		synctest.Wait()
		if ninth.Load() != 1 || busy.Load() != 8 {
			t.Fatal(ninth.Load(), busy.Load())
		}
		time.Sleep(500 * time.Millisecond)
		synctest.Wait()
		if busy.Load() != 16 {
			t.Fatal("unfinished mailboxes did not resume", busy.Load())
		}
		cancel()
		<-s.done
	})
}
