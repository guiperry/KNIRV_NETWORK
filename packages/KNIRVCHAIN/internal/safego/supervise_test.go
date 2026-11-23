package safego

import (
	"context"
	"runtime"
	"sync/atomic"
	"testing"
	"time"
)

// resetSupervisionForTest clears the process-wide degraded state so each test
// starts clean.
func resetSupervisionForTest(t *testing.T) {
	t.Helper()
	degraded.Store(false)
	deadMu.Lock()
	deadLoops = map[string]struct{}{}
	deadMu.Unlock()
}

// fakeClock records every backoff requested and fires each one at once.
type fakeClock struct {
	waits []time.Duration
}

func (c *fakeClock) after(d time.Duration) <-chan time.Time {
	c.waits = append(c.waits, d)
	ch := make(chan time.Time, 1)
	ch <- time.Time{}
	return ch
}

func TestSuperviseNormalReturnIsNotRestarted(t *testing.T) {
	resetSupervisionForTest(t)
	var calls atomic.Int32
	done := make(chan struct{})
	go func() {
		defer close(done)
		Supervise("unit.normal", func() {
			// Bounded: a loop that restarts after a normal return is stopped here
			// by Goexit, so the count assertion below fails without a timeout.
			if calls.Add(1) >= 50 {
				runtime.Goexit()
			}
		}, SuperviseOpts{})
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Supervise did not return after a normal return")
	}
	if calls.Load() != 1 {
		t.Fatalf("fn ran %d times, want 1 (normal return must not restart)", calls.Load())
	}
	if Degraded() {
		t.Fatal("normal return marked the process degraded")
	}
}

func TestSuperviseRestartsOnceAfterPanic(t *testing.T) {
	resetSupervisionForTest(t)
	captureLog(t)
	clock := &fakeClock{}
	var calls atomic.Int32
	Supervise("unit.once", func() {
		if calls.Add(1) == 1 {
			panic("first run fails")
		}
	}, SuperviseOpts{After: clock.after})
	if calls.Load() != 2 {
		t.Fatalf("fn ran %d times, want 2 (one panic, one restart)", calls.Load())
	}
	if len(clock.waits) != 1 || clock.waits[0] != time.Second {
		t.Fatalf("backoff waits = %v, want [1s]", clock.waits)
	}
	if Degraded() {
		t.Fatal("a loop that recovered on restart must not degrade the process")
	}
}

func TestSuperviseBackoffScheduleIsCapped(t *testing.T) {
	resetSupervisionForTest(t)
	captureLog(t)
	clock := &fakeClock{}
	var calls atomic.Int32
	Supervise("unit.backoff", func() {
		// Bounded: a loop that ignores the budget stops after 100 panics, so the
		// schedule assertions below fail instead of the test hanging.
		if calls.Add(1) > 100 {
			return
		}
		panic("always")
	}, SuperviseOpts{MaxRestarts: 7, After: clock.after})
	want := []time.Duration{
		time.Second, 2 * time.Second, 4 * time.Second, 8 * time.Second,
		16 * time.Second, 32 * time.Second, time.Minute, // capped at MaxBackoff
	}
	if len(clock.waits) != len(want) {
		t.Fatalf("waits = %v, want %v", clock.waits, want)
	}
	for i := range want {
		if clock.waits[i] != want[i] {
			t.Fatalf("wait[%d] = %s, want %s (full: %v)", i, clock.waits[i], want[i], clock.waits)
		}
	}
	if calls.Load() != 8 {
		t.Fatalf("fn ran %d times, want 8 (1 run + 7 restarts)", calls.Load())
	}
}

func TestSuperviseGivesUpAtBudgetAndSetsDegraded(t *testing.T) {
	resetSupervisionForTest(t)
	captureLog(t)
	clock := &fakeClock{}
	var calls atomic.Int32
	Supervise("unit.forever", func() {
		// Bounded: a loop that ignores the budget stops after 100 panics and
		// returns normally, so the count assertion below fails with no timeout.
		if calls.Add(1) > 100 {
			return
		}
		panic("forever")
	}, SuperviseOpts{MaxRestarts: 3, After: clock.after})
	if calls.Load() != 4 {
		t.Fatalf("fn ran %d times, want 4 (1 run + 3 restarts, then give up)", calls.Load())
	}
	if len(clock.waits) != 3 {
		t.Fatalf("backoff waits = %v, want 3 (one per restart)", clock.waits)
	}
	if !Degraded() {
		t.Fatal("budget exhausted but the process is not marked degraded")
	}
	dead := DeadLoops()
	if len(dead) != 1 || dead[0] != "unit.forever" {
		t.Fatalf("DeadLoops() = %v, want [unit.forever]", dead)
	}
}

func TestSuperviseWindowForgetsOldRestarts(t *testing.T) {
	resetSupervisionForTest(t)
	captureLog(t)
	clock := &fakeClock{}
	now := time.Unix(1_000_000, 0)
	var calls atomic.Int32
	// Each panic happens 11 minutes after the last, so the 10 minute window
	// never holds more than the current one. With MaxRestarts 2 the loop must
	// not give up while panicking; it returns once it stops panicking.
	Supervise("unit.window", func() {
		n := calls.Add(1)
		now = now.Add(11 * time.Minute)
		if n <= 5 {
			panic("spaced out")
		}
	}, SuperviseOpts{MaxRestarts: 2, After: clock.after, Now: func() time.Time { return now }})
	if calls.Load() != 6 {
		t.Fatalf("fn ran %d times, want 6 (5 spaced panics, then a clean return)", calls.Load())
	}
	if Degraded() {
		t.Fatal("panics outside the window must not exhaust the budget")
	}
}

func TestSuperviseShutdownDuringBackoffStops(t *testing.T) {
	resetSupervisionForTest(t)
	captureLog(t)
	ctx, cancel := context.WithCancel(context.Background())
	var calls atomic.Int32
	never := func(time.Duration) <-chan time.Time { return make(chan time.Time) }
	done := make(chan struct{})
	go func() {
		Supervise("unit.shutdown", func() {
			calls.Add(1)
			panic("then shutdown")
		}, SuperviseOpts{Ctx: ctx, After: never})
		close(done)
	}()
	// Wait until the loop is parked in its backoff wait, then cancel.
	deadline := time.Now().Add(5 * time.Second)
	for calls.Load() < 1 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	time.Sleep(20 * time.Millisecond)
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Supervise did not return after shutdown during backoff")
	}
	if calls.Load() != 1 {
		t.Fatalf("fn ran %d times, want 1 (no restart after shutdown)", calls.Load())
	}
	if Degraded() {
		t.Fatal("shutdown must not mark the process degraded")
	}
}

func TestSuperviseCancelledBeforeStartDoesNotRun(t *testing.T) {
	resetSupervisionForTest(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	var calls atomic.Int32
	Supervise("unit.precancel", func() { calls.Add(1) }, SuperviseOpts{Ctx: ctx})
	if calls.Load() != 0 {
		t.Fatalf("fn ran %d times after cancel, want 0", calls.Load())
	}
}

func TestSuperviseGoReturnsWithoutWaiting(t *testing.T) {
	resetSupervisionForTest(t)
	block := make(chan struct{})
	defer close(block)
	returned := make(chan struct{})
	SuperviseGo("unit.bg", func() { <-block }, SuperviseOpts{})
	close(returned)
	select {
	case <-returned:
	case <-time.After(time.Second):
		t.Fatal("SuperviseGo blocked the caller")
	}
}

// runWindowSchedule runs a loop that panics at each offset from t0 (its clock
// is set just before each run) and returns normally after the last one. It
// returns how many times fn ran. MaxRestarts is 2, so a third restart counted
// inside the window gives up.
func runWindowSchedule(t *testing.T, name string, window time.Duration, offsets []time.Duration) int32 {
	t.Helper()
	t0 := time.Unix(2_000_000, 0)
	now := t0
	clock := &fakeClock{}
	var calls atomic.Int32
	Supervise(name, func() {
		i := int(calls.Add(1)) - 1
		if i >= len(offsets) {
			return
		}
		now = t0.Add(offsets[i])
		panic("scheduled")
	}, SuperviseOpts{MaxRestarts: 2, Window: window, After: clock.after, Now: func() time.Time { return now }})
	return calls.Load()
}

// The window rule is strict: a restart counts only while now.Sub(restart) is
// less than Window. A restart exactly Window old has expired.
func TestSuperviseWindowBoundaryExpiresExactlyAtWindow(t *testing.T) {
	resetSupervisionForTest(t)
	captureLog(t)
	const w = 10 * time.Minute
	// Restarts at 0 and W/2 are both inside the window at the third panic (W).
	// The restart at 0 is exactly W old, so it has expired: the loop must not give up.
	calls := runWindowSchedule(t, "unit.boundary.expired", w, []time.Duration{0, w / 2, w})
	if calls != 4 {
		t.Fatalf("fn ran %d times, want 4 (restart exactly Window old must not count)", calls)
	}
	if Degraded() {
		t.Fatal("a restart exactly Window old counted toward the budget")
	}
}

// One nanosecond inside the window the same restart still counts, so the loop gives up.
func TestSuperviseWindowBoundaryCountsJustInside(t *testing.T) {
	resetSupervisionForTest(t)
	captureLog(t)
	const w = 10 * time.Minute
	calls := runWindowSchedule(t, "unit.boundary.inside", w, []time.Duration{0, w / 2, w - time.Nanosecond})
	if calls != 3 {
		t.Fatalf("fn ran %d times, want 3 (a restart W-1ns old is still inside Window and must count)", calls)
	}
	if !Degraded() {
		t.Fatal("budget exhausted inside the window but the process is not degraded")
	}
}
