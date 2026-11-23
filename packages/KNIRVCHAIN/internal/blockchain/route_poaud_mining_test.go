package blockchain

import (
	"context"
	"net/http/httptest"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"KNIRVCHAIN/internal/database"
	"KNIRVCHAIN/internal/p2p"
)

// idleMiningCM is a ConsensusManager whose mining lock is always held. A miner
// with it loops on its idle timer and never reads the transaction pool or the
// database, so a test can run real miner goroutines without side effects.
type idleMiningCM struct{}

func (idleMiningCM) StartConsensus(ctx context.Context) error              { return nil }
func (idleMiningCM) StopConsensus() error                                  { return nil }
func (idleMiningCM) ProposeValue(value interface{}) error                  { return nil }
func (idleMiningCM) VoteOnProposal(proposalID string, vote bool) error     { return nil }
func (idleMiningCM) GetConsensusState() p2p.ConsensusState                 { return p2p.ConsensusState{} }
func (idleMiningCM) AddParticipant(peerID string) error                    { return nil }
func (idleMiningCM) RemoveParticipant(peerID string) error                 { return nil }
func (idleMiningCM) GetParticipants() []string                             { return nil }
func (idleMiningCM) OnConsensusReached(handler p2p.ConsensusHandler) error { return nil }
func (idleMiningCM) OnProposalReceived(handler p2p.ProposalHandler) error  { return nil }
func (idleMiningCM) GetMiningLockState() bool                              { return true }
func (idleMiningCM) GetUpdateRequired() bool                               { return false }
func (idleMiningCM) SetEnabled(bool)                                       {}

// poaudMiningServer returns a chain with a real LevelDB in t.TempDir(), an idle
// consensus manager, and isActivelyMining clear, so StartMining spawns a real
// miner goroutine. t.Cleanup stops that miner and waits for it to exit.
func poaudMiningServer(t *testing.T, enabled bool) (*BlockchainStruct, *BlockchainServer) {
	t.Helper()
	db, err := database.NewLevelDB(filepath.Join(t.TempDir(), "chain.db"))
	if err != nil {
		t.Fatalf("open leveldb: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	bc := &BlockchainStruct{
		db:               db,
		Reflections:      map[string]bool{},
		NetworkAuthors:   map[string]bool{},
		PoAuDEnabled:     enabled,
		WalletAddress:    "test-miner-wallet",
		ConsensusManager: idleMiningCM{},
	}
	t.Cleanup(func() { stopAndWaitMiner(t, bc) })
	return bc, &BlockchainServer{BlockchainPtr: bc}
}

// stopAndWaitMiner requests a stop and waits until no miner goroutine is left.
func stopAndWaitMiner(t *testing.T, bc *BlockchainStruct) {
	t.Helper()
	bc.StopMiningGracefully()
	deadline := time.Now().Add(5 * time.Second)
	for {
		if !minerRunning(bc) {
			return
		}
		if time.Now().After(deadline) {
			t.Errorf("miner goroutine did not exit within 5s of stop")
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// minerRunning reports whether a miner goroutine is registered as running.
func minerRunning(bc *BlockchainStruct) bool {
	bc.Lock()
	defer bc.Unlock()
	return bc.miningDone != nil
}

// minerState returns the current miner context and whether a miner is running.
func minerState(bc *BlockchainStruct) (context.Context, bool) {
	bc.Lock()
	defer bc.Unlock()
	return bc.miningCtx, bc.miningDone != nil
}

// Test: enable stops the old miner and leaves a new one running. StopMining
// must be clear afterwards, otherwise the new miner exits at its first check
// (the F1 failure: StopMining set by Stop and never reset).
func TestPoAuDMining_EnableRestartsMiner(t *testing.T) {
	t.Setenv(internalAuthTokenEnv, poaudGateTestToken)
	bc, bcs := poaudMiningServer(t, false)

	bc.StartMining()
	oldCtx, running := minerState(bc)
	if !running {
		t.Fatal("initial StartMining did not register a miner")
	}

	rec := httptest.NewRecorder()
	if !runWithin(2*time.Second, func() {
		bcs.EnablePoAuD(rec, poaudRequest("POST", "/poaud/enable", "", poaudGateTestToken))
	}) {
		t.Fatal("enable did not return within 2s")
	}
	if rec.Code != 200 {
		t.Fatalf("enable: got %d, want 200", rec.Code)
	}

	if oldCtx.Err() == nil {
		t.Fatal("old miner context was not cancelled by enable")
	}
	newCtx, running := minerState(bc)
	if !running {
		t.Fatal("no miner running after enable")
	}
	if newCtx == oldCtx || newCtx.Err() != nil {
		t.Fatal("enable did not start a new live miner context")
	}
	// Let the new miner pass several idle ticks (500ms each) and check it is still alive.
	time.Sleep(700 * time.Millisecond)
	if bc.stopRequested() {
		t.Fatal("StopMining still set after enable: the new miner exits at its first check")
	}
	if !minerRunning(bc) {
		t.Fatal("new miner exited after enable")
	}
}

// Test: a disable/enable/disable sequence ends with exactly one miner, in PoW
// mode (the handler restarts mining after each flag change), and the flag
// matches the persisted value.
func TestPoAuDMining_DisableEnableDisableSequence(t *testing.T) {
	t.Setenv(internalAuthTokenEnv, poaudGateTestToken)
	bc, bcs := poaudMiningServer(t, true)
	bc.StartMining()

	steps := []struct {
		name string
		fn   func(*BlockchainServer, *httptest.ResponseRecorder)
	}{
		{"disable", func(s *BlockchainServer, r *httptest.ResponseRecorder) {
			s.DisablePoAuD(r, poaudRequest("POST", "/poaud/disable", "", poaudGateTestToken))
		}},
		{"enable", func(s *BlockchainServer, r *httptest.ResponseRecorder) {
			s.EnablePoAuD(r, poaudRequest("POST", "/poaud/enable", "", poaudGateTestToken))
		}},
		{"disable", func(s *BlockchainServer, r *httptest.ResponseRecorder) {
			s.DisablePoAuD(r, poaudRequest("POST", "/poaud/disable", "", poaudGateTestToken))
		}},
	}
	for _, st := range steps {
		rec := httptest.NewRecorder()
		if !runWithin(2*time.Second, func() { st.fn(bcs, rec) }) {
			t.Fatalf("%s did not return within 2s", st.name)
		}
		if rec.Code != 200 {
			t.Fatalf("%s: got %d, want 200", st.name, rec.Code)
		}
	}

	if bc.stopRequested() {
		t.Fatal("StopMining set after the sequence")
	}
	if !minerRunning(bc) {
		t.Fatal("no miner running after the sequence")
	}
	bc.Lock()
	enabled := bc.PoAuDEnabled
	bc.Unlock()
	if enabled {
		t.Fatal("PoAuDEnabled true after final disable")
	}
	persisted, err := bc.db.GetPoAuDEnabled()
	if err != nil {
		t.Fatalf("read persisted flag: %v", err)
	}
	if persisted {
		t.Fatal("persisted PoAu-D flag true after final disable")
	}
}

// Test: StartMining is idempotent. Repeated and concurrent calls while a miner
// runs do not replace the miner context, which only a spawn does.
func TestPoAuDMining_DoubleStartOneMiner(t *testing.T) {
	bc, _ := poaudMiningServer(t, false)

	bc.StartMining()
	first, running := minerState(bc)
	if !running {
		t.Fatal("first StartMining did not register a miner")
	}

	bc.StartMining()
	if ctx, _ := minerState(bc); ctx != first {
		t.Fatal("second StartMining replaced the running miner's context")
	}

	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			bc.StartMining()
		}()
	}
	wg.Wait()
	if ctx, _ := minerState(bc); ctx != first {
		t.Fatal("concurrent StartMining calls spawned another miner")
	}
	if first.Err() != nil {
		t.Fatal("the running miner's context was cancelled by StartMining")
	}
}

// Test: a stop followed by a start leaves exactly one live miner, with
// StopMining clear. Start waits for the stopped miner to exit first.
func TestPoAuDMining_StopThenStartWaitsForExit(t *testing.T) {
	bc, _ := poaudMiningServer(t, false)

	bc.StartMining()
	old, _ := minerState(bc)

	bc.StopMiningGracefully()
	bc.StartMining()

	if old.Err() == nil {
		t.Fatal("stopped miner's context was not cancelled")
	}
	ctx, running := minerState(bc)
	if !running || ctx == old || ctx.Err() != nil {
		t.Fatal("start after stop did not leave one new live miner")
	}
	if bc.stopRequested() {
		t.Fatal("StopMining still set after start")
	}
}

// Test: 60 goroutines doing enable, disable and status under -race. Every call
// must return within 2s, nothing races on StopMining, and the chain mutex is
// free at the end.
func TestPoAuDMining_StressEnableDisableStatus(t *testing.T) {
	t.Setenv(internalAuthTokenEnv, poaudGateTestToken)
	bc, bcs := poaudMiningServer(t, false)
	// No database: LevelDB fsync on this disk serialises 60 writers past the 2s
	// bound while the chain mutex is held. This test is about the lock, so the
	// handlers run without persistence (they skip it when db is nil).
	bc.db = nil
	bc.StartMining()

	const workers = 60
	const rounds = 3
	var wg sync.WaitGroup
	errs := make(chan string, workers*rounds*3)
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			for r := 0; r < rounds; r++ {
				switch (i + r) % 3 {
				case 0:
					rec := httptest.NewRecorder()
					if !runWithin(2*time.Second, func() {
						bcs.EnablePoAuD(rec, poaudRequest("POST", "/poaud/enable", "", poaudGateTestToken))
					}) {
						errs <- "enable did not return within 2s"
					}
				case 1:
					rec := httptest.NewRecorder()
					if !runWithin(2*time.Second, func() {
						bcs.DisablePoAuD(rec, poaudRequest("POST", "/poaud/disable", "", poaudGateTestToken))
					}) {
						errs <- "disable did not return within 2s"
					}
				default:
					rec := httptest.NewRecorder()
					if !runWithin(2*time.Second, func() {
						bcs.GetPoAuDStatus(rec, poaudRequest("GET", "/poaud/status", "", ""))
					}) {
						errs <- "status did not return within 2s"
					}
				}
			}
		}(i)
	}
	wg.Wait()
	close(errs)
	for e := range errs {
		t.Error(e)
	}
	if !chainMutexFree(bc, 2*time.Second) {
		t.Fatal("chain mutex still held after the stress run")
	}
}

// nonceStopCM stops the miner from inside its nonce loop. The first lock-state
// call made while isActivelyMining is set sets StopMining WITHOUT cancelling the
// miner context, so the next stopRequested() check in the nonce loop returns.
type nonceStopCM struct {
	idleMiningCM
	bc    *BlockchainStruct
	fired atomic.Bool
}

func (c *nonceStopCM) GetMiningLockState() bool {
	if c.bc != nil && c.bc.IsActivelyMining() && c.fired.CompareAndSwap(false, true) {
		c.bc.Lock()
		c.bc.StopMining = true
		c.bc.Unlock()
	}
	return false
}

// gatedMiningCM blocks the miner goroutine at its lock-state check (outside
// bc.mu) until open is called.
type gatedMiningCM struct {
	idleMiningCM
	gate    atomic.Bool
	entered atomic.Bool
	release chan struct{}
	once    sync.Once
}

func (c *gatedMiningCM) GetMiningLockState() bool {
	if c.gate.Load() {
		c.entered.Store(true)
		<-c.release
	}
	return false
}

func (c *gatedMiningCM) open() { c.once.Do(func() { close(c.release) }) }

// miningChainWithCM returns a chain with a LevelDB in t.TempDir() and the given
// consensus manager. t.Cleanup stops any miner it started.
func miningChainWithCM(t *testing.T, cm ConsensusManager) *BlockchainStruct {
	t.Helper()
	db, err := database.NewLevelDB(filepath.Join(t.TempDir(), "chain.db"))
	if err != nil {
		t.Fatalf("open leveldb: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	bc := &BlockchainStruct{
		db:               db,
		Reflections:      map[string]bool{},
		NetworkAuthors:   map[string]bool{},
		WalletAddress:    "test-miner-wallet",
		ConsensusManager: cm,
		Blocks:           []*Block{NewBlock([]byte{}, 0, 0)},
	}
	t.Cleanup(func() { stopAndWaitMiner(t, bc) })
	return bc
}

// mineWaitUntil polls cond until it holds or d elapses.
func mineWaitUntil(d time.Duration, cond func() bool) bool {
	deadline := time.Now().Add(d)
	for !cond() {
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(5 * time.Millisecond)
	}
	return true
}

// A stop taken inside the nonce loop must clear isActivelyMining on the way out;
// otherwise every later StartMining returns early and no miner runs.
func TestPoAuDMining_NonceLoopStopClearsActiveFlag(t *testing.T) {
	const trials = 12
	for i := 0; i < trials; i++ {
		cm := &nonceStopCM{}
		bc := miningChainWithCM(t, cm)
		cm.bc = bc
		bc.StartMining()
		if !mineWaitUntil(5*time.Second, cm.fired.Load) {
			t.Fatalf("trial %d: stop never reached the nonce loop", i)
		}
		if !mineWaitUntil(5*time.Second, func() bool { return !minerRunning(bc) }) {
			t.Fatalf("trial %d: miner did not exit after the nonce-loop stop", i)
		}
		if bc.IsActivelyMining() {
			t.Fatalf("trial %d: isActivelyMining still true after the miner exited; later StartMining is a no-op", i)
		}
		bc.StartMining()
		if !minerRunning(bc) {
			t.Fatalf("trial %d: StartMining after the nonce-loop stop spawned no miner", i)
		}
		stopAndWaitMiner(t, bc)
	}
}

// Shutdown during a StartMining that waits for a stopped miner must not be
// overridden: no miner runs afterwards, and later starts are no-ops.
func TestPoAuDMining_ShutdownDuringStartWaitStaysDown(t *testing.T) {
	cm := &gatedMiningCM{release: make(chan struct{})}
	bc := miningChainWithCM(t, cm)
	t.Cleanup(cm.open) // runs before stopAndWaitMiner (LIFO), so a failed test cannot hang
	cm.gate.Store(true)
	bc.StartMining()
	if !mineWaitUntil(5*time.Second, cm.entered.Load) {
		t.Fatal("miner never reached the gate")
	}
	bc.StopMiningGracefully()
	waiterDone := make(chan struct{})
	go func() { bc.StartMining(); close(waiterDone) }()
	time.Sleep(200 * time.Millisecond) // let the waiter reach its wait
	bc.Shutdown()
	cm.gate.Store(false)
	cm.open()
	select {
	case <-waiterDone:
	case <-time.After(5 * time.Second):
		t.Fatal("waiting StartMining did not return after the miner exited")
	}
	if minerRunning(bc) {
		t.Errorf("a miner runs after Shutdown: the waiting StartMining overrode the shutdown")
	}
	bc.StartMining()
	if minerRunning(bc) {
		t.Errorf("StartMining after Shutdown spawned a miner")
	}
}
