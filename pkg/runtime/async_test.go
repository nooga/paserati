package runtime

import (
	"runtime"
	"sync/atomic"
	"testing"
	"time"
)

func drainUntilIdle(rt AsyncRuntime) {
	iterations := 0
	for {
		if rt.RunNextTicks() {
			iterations++
			continue
		}
		if rt.RunUntilIdle() {
			iterations++
			continue
		}
		if rt.RunDueTimers() {
			iterations++
			continue
		}
		if rt.RunMacrotasks() {
			iterations++
			continue
		}
		if rt.HasPendingExternalOps() {
			rt.WaitForExternalOp()
			iterations++
			continue
		}
		if rt.HasPendingTimers() {
			rt.WaitForIdleProgress()
			iterations++
			continue
		}
		if !rt.HasPendingWork() {
			return
		}
		iterations++
		if iterations > 1_000_000 {
			return
		}
	}
}

func TestNextTickBeforeMicrotasks(t *testing.T) {
	rt := NewDefaultAsyncRuntime()
	var order []string

	rt.ScheduleMicrotask(func() {
		order = append(order, "micro")
	})
	rt.ScheduleNextTick(func() {
		order = append(order, "nextTick")
	})

	drainUntilIdle(rt)

	if len(order) != 2 || order[0] != "nextTick" || order[1] != "micro" {
		t.Fatalf("expected [nextTick micro], got %v", order)
	}
}

func TestMicrotasksBeforeTimerZero(t *testing.T) {
	rt := NewDefaultAsyncRuntime()
	var order []string

	rt.ScheduleTimer(0, func() {
		order = append(order, "timer")
	})
	rt.ScheduleMicrotask(func() {
		order = append(order, "micro")
	})

	drainUntilIdle(rt)

	if len(order) != 2 || order[0] != "micro" || order[1] != "timer" {
		t.Fatalf("expected [micro timer], got %v", order)
	}
}

func TestScheduleTimerWaitsForDelay(t *testing.T) {
	rt := NewDefaultAsyncRuntime()
	var ran atomic.Bool

	rt.ScheduleTimer(30*time.Millisecond, func() {
		ran.Store(true)
	})

	start := time.Now()
	drainUntilIdle(rt)
	elapsed := time.Since(start)

	if !ran.Load() {
		t.Fatal("timer callback did not run")
	}
	if elapsed < 25*time.Millisecond {
		t.Fatalf("expected to wait ~30ms, only waited %v", elapsed)
	}
}

func TestCancelTimerPreventsCallback(t *testing.T) {
	rt := NewDefaultAsyncRuntime()
	var ran atomic.Bool

	id := rt.ScheduleTimer(10*time.Millisecond, func() {
		ran.Store(true)
	})
	rt.CancelTimer(id)

	drainUntilIdle(rt)

	if ran.Load() {
		t.Fatal("cancelled timer callback should not run")
	}
}

func TestResetClearsPendingTimer(t *testing.T) {
	rt := NewDefaultAsyncRuntime()
	var ran atomic.Bool

	rt.ScheduleTimer(50*time.Millisecond, func() {
		ran.Store(true)
	})
	rt.Reset()

	done := make(chan struct{})
	go func() {
		rt.WaitForIdleProgress()
		close(done)
	}()

	select {
	case <-done:
	case <-time.After(200 * time.Millisecond):
		t.Fatal("WaitForIdleProgress blocked after Reset with no pending work")
	}

	if ran.Load() {
		t.Fatal("reset timer callback should not run")
	}
	if rt.HasPendingTimers() {
		t.Fatal("expected no pending timers after Reset")
	}
}

// TestUnrefTimerAloneDoesNotBlockDrain is the regression test for #374: an
// unref'd timer must not, by itself, keep the drain loop waiting out its
// delay - HasPendingTimers/HasPendingWork must ignore it while it's still
// pending, exactly like Node's timer.unref().
func TestUnrefTimerAloneDoesNotBlockDrain(t *testing.T) {
	rt := NewDefaultAsyncRuntime()
	var ran atomic.Bool

	rt.ScheduleUnrefTimer(2*time.Second, func() {
		ran.Store(true)
	})

	if rt.HasPendingTimers() {
		t.Fatal("a pending unref'd timer should not count as a pending (ref'd) timer")
	}
	if rt.HasPendingWork() {
		t.Fatal("a pending unref'd timer alone should not count as pending work")
	}

	start := time.Now()
	drainUntilIdle(rt)
	elapsed := time.Since(start)

	if elapsed > 200*time.Millisecond {
		t.Fatalf("drain loop should return immediately with only an unref'd timer pending, took %v", elapsed)
	}
	if ran.Load() {
		t.Fatal("unref'd timer should not have run before the drain loop gave up waiting on it")
	}
}

// TestUnrefTimerStillFiresAlongsideOtherWork is the flip side: an unref'd
// timer must still run normally once it's due, as long as something else
// (here, a pending external op) is keeping the loop alive for it to be
// picked up - unref only means "doesn't justify waiting by itself".
func TestUnrefTimerStillFiresAlongsideOtherWork(t *testing.T) {
	rt := NewDefaultAsyncRuntime()
	var ran atomic.Bool

	rt.ScheduleUnrefTimer(20*time.Millisecond, func() {
		ran.Store(true)
	})

	rt.BeginExternalOp()
	go func() {
		time.Sleep(80 * time.Millisecond)
		rt.EndExternalOp()
	}()

	drainUntilIdle(rt)

	if !ran.Load() {
		t.Fatal("unref'd timer should have fired while another op kept the loop alive")
	}
}

// TestCancelUnrefTimerPreventsCallback confirms CancelTimer works the same
// way for unref'd timers as it does for ordinary ones.
func TestCancelUnrefTimerPreventsCallback(t *testing.T) {
	rt := NewDefaultAsyncRuntime()
	var ran atomic.Bool

	id := rt.ScheduleUnrefTimer(10*time.Millisecond, func() {
		ran.Store(true)
	})
	rt.CancelTimer(id)

	rt.BeginExternalOp()
	go func() {
		time.Sleep(50 * time.Millisecond)
		rt.EndExternalOp()
	}()

	drainUntilIdle(rt)

	if ran.Load() {
		t.Fatal("cancelled unref'd timer callback should not run")
	}
}

// Timers that come due together fire in deadline order, FIFO among equal
// deadlines, regardless of whose expiry runs first (#564).
func TestTimersFireInScheduleOrder(t *testing.T) {
	for run := 0; run < 20; run++ {
		rt := NewDefaultAsyncRuntime()
		var seq []int
		// A longer timer scheduled first fires last.
		rt.ScheduleTimer(20*time.Millisecond, func() { seq = append(seq, -1) })
		for i := 0; i < 50; i++ {
			i := i
			rt.ScheduleTimer(time.Millisecond, func() { seq = append(seq, i) })
		}
		time.Sleep(25 * time.Millisecond)
		drainUntilIdle(rt)
		if len(seq) != 51 || seq[50] != -1 {
			t.Fatalf("run %d: got %v", run, seq)
		}
		for i, v := range seq[:50] {
			if v != i {
				t.Fatalf("run %d: timers out of order: %v", run, seq)
			}
		}
	}
}

// Cancelling a timer that is already due in the same batch as the running
// callback prevents it from firing.
func TestCancelDueTimerFromEarlierCallback(t *testing.T) {
	rt := NewDefaultAsyncRuntime()
	var secondRan atomic.Bool
	var second uint64
	rt.ScheduleTimer(time.Millisecond, func() { rt.CancelTimer(second) })
	second = rt.ScheduleTimer(time.Millisecond, func() { secondRan.Store(true) })
	time.Sleep(5 * time.Millisecond)
	drainUntilIdle(rt)
	if secondRan.Load() {
		t.Fatal("timer cancelled by an earlier callback in the same batch ran")
	}
}

// #746: work queued (and signalled) before WaitForExternalOp is called must
// not be slept through while a long-lived external operation stays open.
func TestWaitForExternalOpReturnsWhenWorkQueued(t *testing.T) {
	for name, queue := range map[string]func(rt *DefaultAsyncRuntime){
		"nextTick":  func(rt *DefaultAsyncRuntime) { rt.ScheduleNextTick(func() {}) },
		"macrotask": func(rt *DefaultAsyncRuntime) { rt.ScheduleMacrotask(func() {}) },
		"timer":     func(rt *DefaultAsyncRuntime) { rt.ScheduleTimer(5*time.Millisecond, func() {}) },
	} {
		t.Run(name, func(t *testing.T) {
			rt := NewDefaultAsyncRuntime()
			rt.BeginExternalOp() // a keep-alive that never ends during the test
			queue(rt)
			done := make(chan struct{})
			go func() {
				rt.WaitForExternalOp()
				close(done)
			}()
			select {
			case <-done:
			case <-time.After(2 * time.Second):
				t.Fatal("WaitForExternalOp slept with work queued")
			}
		})
	}
}

// #819: a cancelled timer releases what was waiting for its deadline at once.
func TestCancelledTimersLeaveNoGoroutines(t *testing.T) {
	rt := NewDefaultAsyncRuntime()
	before := runtime.NumGoroutine()
	const n = 2000
	ids := make([]uint64, n)
	for i := range ids {
		ids[i] = rt.ScheduleTimer(time.Hour, func() { t.Error("cancelled timer ran") })
	}
	if waiting := runtime.NumGoroutine() - before; waiting > n/10 {
		t.Errorf("%d goroutines wait for %d timers", waiting, n)
	}
	for _, id := range ids {
		rt.CancelTimer(id)
	}
	if left := runtime.NumGoroutine() - before; left > n/10 {
		t.Errorf("%d goroutines left after cancelling %d timers", left, n)
	}
	if rt.HasPendingTimers() || rt.HasPendingWork() {
		t.Error("cancelled timers still count as pending work")
	}
	rt.WaitForIdleProgress() // must not wait for a cancelled deadline
}

// A host that waits for the only timer must wake when it is cancelled.
func TestCancelTimerWakesIdleWaiter(t *testing.T) {
	for name, external := range map[string]bool{"timer only": false, "with an external operation": true} {
		t.Run(name, func(t *testing.T) {
			rt := NewDefaultAsyncRuntime()
			if external {
				rt.BeginExternalOp()
			}
			id := rt.ScheduleTimer(time.Hour, func() {})
			done := make(chan struct{})
			go func() {
				rt.WaitForIdleProgress()
				close(done)
			}()
			time.Sleep(10 * time.Millisecond)
			rt.CancelTimer(id)
			select {
			case <-done:
			case <-time.After(2 * time.Second):
				t.Fatal("still waiting for a cancelled timer")
			}
		})
	}
}

// An interval is a timer that schedules its successor: cancelling it from its
// own callback, or the successor from another timer, ends it.
func TestCancelIntervalFromCallback(t *testing.T) {
	rt := NewDefaultAsyncRuntime()
	ticks, others := 0, 0
	var own, other uint64
	var tick, tock func()
	tick = func() {
		ticks++
		own = rt.ScheduleTimer(time.Millisecond, tick)
		if ticks == 3 {
			rt.CancelTimer(own)
			rt.CancelTimer(other)
		}
	}
	tock = func() { others++; other = rt.ScheduleTimer(time.Hour, tock) }
	own = rt.ScheduleTimer(0, tick)
	other = rt.ScheduleTimer(0, tock)
	start := time.Now()
	drainUntilIdle(rt)
	if ticks != 3 || others != 1 || time.Since(start) > 10*time.Second {
		t.Fatalf("ticks %d, others %d after %v", ticks, others, time.Since(start))
	}
}

// Timer ids start over after Reset, so a timer from before it must not fire
// one that has its id now.
func TestTimerFromBeforeResetDoesNotFireNewTimer(t *testing.T) {
	rt := NewDefaultAsyncRuntime()
	old := rt.ScheduleTimer(10*time.Millisecond, func() {})
	rt.Reset()
	ran := false
	if id := rt.ScheduleTimer(time.Hour, func() { ran = true }); id != old {
		t.Fatalf("id %d, want %d again", id, old)
	}
	time.Sleep(30 * time.Millisecond)
	rt.RunDueTimers()
	if ran {
		t.Fatal("a timer fired an hour early")
	}
}

// Clearing timers that fired together must not search the whole batch each
// time: 100,000 of them took about 12 seconds.
func TestCancelFiredTimersIsNotQuadratic(t *testing.T) {
	rt := NewDefaultAsyncRuntime()
	const n = 100_000
	ids := make([]uint64, n)
	ran := 0
	for i := range ids {
		ids[i] = rt.ScheduleTimer(0, func() {
			rt.CancelTimer(ids[i])
			ran++
		})
	}
	start := time.Now()
	for ran < n && time.Since(start) < 10*time.Second {
		if !rt.RunDueTimers() {
			rt.WaitForIdleProgress()
		}
	}
	if took := time.Since(start); ran != n || took > 5*time.Second {
		t.Fatalf("%d of %d timers ran in %v", ran, n, took)
	}
}
