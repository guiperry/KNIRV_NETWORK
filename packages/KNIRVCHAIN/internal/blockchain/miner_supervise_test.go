package blockchain

import (
	"runtime"
	"sync/atomic"
	"testing"
	"time"

	"KNIRVCHAIN/internal/safego"
)

// flakyMiningCM panics on its first panicsLeft lock-state calls, then behaves
// normally. A huge panicsLeft makes every call panic.
type flakyMiningCM struct {
	idleMiningCM
	calls      atomic.Int32
	panicsLeft atomic.Int32
	panicked   atomic.Int32
}

func (c *flakyMiningCM) GetMiningLockState() bool {
	c.calls.Add(1)
	if c.panicsLeft.Add(-1) >= 0 {
		c.panicked.Add(1)
		panic("injected miner panic")
	}
	return false
}

// stopThenPanicCM sets StopMining WITHOUT cancelling the miner context, then
// panics once. A restart must see the stop request and not run a miner.
type stopThenPanicCM struct {
	idleMiningCM
	bc       *BlockchainStruct
	fired    atomic.Bool
	panicked atomic.Int32
}

func (c *stopThenPanicCM) GetMiningLockState() bool {
	if c.fired.CompareAndSwap(false, true) {
		c.bc.Lock()
		c.bc.StopMining = true
		c.bc.Unlock()
		c.panicked.Add(1)
		panic("injected miner panic after stop request")
	}
	return false
}

// fastMinerSupervision sets the miner restart policy for one test.
func fastMinerSupervision(t *testing.T, opts safego.SuperviseOpts) {
	t.Helper()
	prev := minerSuperviseOpts
	minerSuperviseOpts = opts
	t.Cleanup(func() { minerSuperviseOpts = prev })
}

func immediateAfter(time.Duration) <-chan time.Time {
	ch := make(chan time.Time, 1)
	ch <- time.Time{}
	return ch
}

func blockedAfter(time.Duration) <-chan time.Time {
	return make(chan time.Time)
}

// One panic: the miner restarts once, keeps mining, and a second StartMining
// does not start another miner.
func TestMinerPanicOnceRestartsOnceAndKeepsMining(t *testing.T) {
	captureLog(t)
	fastMinerSupervision(t, safego.SuperviseOpts{MinBackoff: time.Millisecond, MaxBackoff: time.Millisecond, After: immediateAfter})
	cm := &flakyMiningCM{}
	cm.panicsLeft.Store(1)
	bc := miningChainWithCM(t, cm)

	bc.StartMining()
	if !mineWaitUntil(10*time.Second, func() bool { return cm.calls.Load() >= 3 }) {
		t.Fatalf("miner did not keep running after one panic (calls=%d)", cm.calls.Load())
	}
	if got := cm.panicked.Load(); got != 1 {
		t.Fatalf("panics = %d, want 1", got)
	}
	bc.Lock()
	first := bc.miningDone
	bc.Unlock()
	if first == nil {
		t.Fatal("no miner running after the restart")
	}
	// The miner is idle between blocks at some moments and searching at others,
	// so keep calling StartMining across both: no call may start a second miner.
	until := time.Now().Add(2 * time.Second)
	for time.Now().Before(until) {
		bc.StartMining()
		bc.Lock()
		cur := bc.miningDone
		bc.Unlock()
		if cur != first {
			t.Fatal("StartMining started a second miner while the restarted miner runs")
		}
		time.Sleep(time.Millisecond)
	}
	bc.StopMiningGracefully()
	if !mineWaitUntil(5*time.Second, func() bool { return !minerRunning(bc) }) {
		t.Fatal("miner did not stop after StopMiningGracefully")
	}
}

// A stop during the backoff wait ends supervision: no restart happens.
func TestMinerStopDuringBackoffDoesNotRestart(t *testing.T) {
	captureLog(t)
	fastMinerSupervision(t, safego.SuperviseOpts{MinBackoff: time.Hour, After: blockedAfter})
	cm := &flakyMiningCM{}
	cm.panicsLeft.Store(1)
	bc := miningChainWithCM(t, cm)

	bc.StartMining()
	if !mineWaitUntil(10*time.Second, func() bool { return cm.panicked.Load() == 1 }) {
		t.Fatal("miner did not panic")
	}
	bc.StopMiningGracefully()
	if !mineWaitUntil(5*time.Second, func() bool { return !minerRunning(bc) }) {
		t.Fatal("supervision did not end after stop during backoff")
	}
	calls := cm.calls.Load()
	time.Sleep(50 * time.Millisecond)
	if cm.calls.Load() != calls {
		t.Fatal("miner ran again after an intentional stop")
	}
}

// Shutdown during the backoff wait ends supervision, and a later StartMining is a no-op.
func TestMinerShutdownDuringBackoffDoesNotRestart(t *testing.T) {
	captureLog(t)
	fastMinerSupervision(t, safego.SuperviseOpts{MinBackoff: time.Hour, After: blockedAfter})
	cm := &flakyMiningCM{}
	cm.panicsLeft.Store(1)
	bc := miningChainWithCM(t, cm)

	bc.StartMining()
	if !mineWaitUntil(10*time.Second, func() bool { return cm.panicked.Load() == 1 }) {
		t.Fatal("miner did not panic")
	}
	bc.Shutdown()
	if !mineWaitUntil(5*time.Second, func() bool { return !minerRunning(bc) }) {
		t.Fatal("supervision did not end after shutdown during backoff")
	}
	bc.StartMining()
	if minerRunning(bc) {
		t.Fatal("StartMining after shutdown started a miner")
	}
}

// A panic on every pass uses the restart budget, then the miner is dead and the
// process is marked degraded.
func TestMinerBudgetExhaustedMarksDegraded(t *testing.T) {
	captureLog(t)
	fastMinerSupervision(t, safego.SuperviseOpts{MinBackoff: time.Millisecond, MaxBackoff: time.Millisecond, MaxRestarts: 2, Window: time.Minute, After: immediateAfter})
	cm := &flakyMiningCM{}
	cm.panicsLeft.Store(1 << 30)
	bc := miningChainWithCM(t, cm)

	bc.StartMining()
	if !mineWaitUntil(15*time.Second, func() bool { return !minerRunning(bc) }) {
		t.Fatal("miner still running after its restart budget was used up")
	}
	// one initial run plus MaxRestarts=2 restarts
	if got := cm.panicked.Load(); got != 3 {
		t.Fatalf("panics = %d, want 3 (1 run + 2 restarts)", got)
	}
	if !safego.Degraded() {
		t.Fatal("budget exhausted but the process is not marked degraded")
	}
	found := false
	for _, n := range safego.DeadLoops() {
		if n == minerLoopName {
			found = true
		}
	}
	if !found {
		t.Fatalf("DeadLoops() = %v, want it to list %q", safego.DeadLoops(), minerLoopName)
	}
	if bc.IsActivelyMining() {
		t.Fatal("isActivelyMining still set after the miner gave up")
	}
}

// A stop requested inside a panicking pass (context not cancelled) must stop the
// restart: the restarted pass returns at once and the miner exits.
func TestMinerRestartAfterStopRequestDoesNotRun(t *testing.T) {
	captureLog(t)
	fastMinerSupervision(t, safego.SuperviseOpts{MinBackoff: time.Millisecond, MaxBackoff: time.Millisecond, After: immediateAfter})
	cm := &stopThenPanicCM{}
	bc := miningChainWithCM(t, cm)
	cm.bc = bc

	bc.StartMining()
	if !mineWaitUntil(10*time.Second, func() bool { return !minerRunning(bc) }) {
		t.Fatal("restart ran a miner after a stop was requested")
	}
	if got := cm.panicked.Load(); got != 1 {
		t.Fatalf("panics = %d, want 1", got)
	}
}

// Stop during the backoff wait, then StartMining immediately: must not block
// forever, and must start exactly one new miner.
func TestStopThenStartWhileBackingOff(t *testing.T) {
	captureLog(t)
	fastMinerSupervision(t, safego.SuperviseOpts{MinBackoff: time.Hour, After: blockedAfter})
	cm := &flakyMiningCM{}
	cm.panicsLeft.Store(1)
	bc := miningChainWithCM(t, cm)
	bc.StartMining()
	if !mineWaitUntil(10*time.Second, func() bool { return cm.panicked.Load() == 1 }) {
		t.Fatal("miner did not panic")
	}
	bc.Lock()
	old := bc.miningDone
	bc.Unlock()
	bc.StopMiningGracefully()
	ret := make(chan struct{})
	go func() { bc.StartMining(); close(ret) }()
	select {
	case <-ret:
	case <-time.After(5 * time.Second):
		t.Fatal("StartMining blocked after stop during backoff")
	}
	bc.Lock()
	cur := bc.miningDone
	bc.Unlock()
	if cur == nil || cur == old {
		t.Fatalf("no new miner after stop+start (cur nil=%v same=%v)", cur == nil, cur == old)
	}
	if !mineWaitUntil(5*time.Second, func() bool { return cm.calls.Load() >= 3 }) {
		t.Fatal("new miner not mining")
	}
	bc.StopMiningGracefully()
	if !mineWaitUntil(5*time.Second, func() bool { return !minerRunning(bc) }) {
		bc.Lock()
		t.Logf("StopMining=%v shuttingDown=%v isActive=%v miningDone nil=%v", bc.StopMining, bc.shuttingDown, bc.isActivelyMining, bc.miningDone == nil)
		bc.Unlock()
		buf := make([]byte, 1<<20)
		n := runtime.Stack(buf, true)
		t.Logf("goroutine dump:\n%s", buf[:n])
		t.Fatal("not stopped")
	}
	if bc.IsActivelyMining() {
		t.Fatal("isActivelyMining stuck true")
	}
}
