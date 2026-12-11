package receive

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

func completedSync(err error) *syncJob {
	job := &syncJob{done: make(chan struct{}), err: err}
	close(job.done)
	return job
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
		if snap := s.Snapshot(); snap.Active != 50 || snap.Hot != 50 || snap.Running != 4 {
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
		if len(calls) != 0 || s.Snapshot().Active != 0 {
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
