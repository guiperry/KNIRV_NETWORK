package blockchain

import (
	"bytes"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"KNIRVCHAIN/internal/database"
	"KNIRVCHAIN/internal/safego"
)

// nilCMServer returns a chain with a real LevelDB in t.TempDir() and NO
// consensus manager (ConsensusManager stays nil, as on every production path
// today). StartMining on it spawns a real miner goroutine. t.Cleanup stops that
// miner and waits for it to exit.
func nilCMServer(t *testing.T, enabled bool) (*BlockchainStruct, *BlockchainServer) {
	t.Helper()
	db, err := database.NewLevelDB(filepath.Join(t.TempDir(), "chain.db"))
	if err != nil {
		t.Fatalf("open leveldb: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	bc := &BlockchainStruct{
		db:             db,
		Reflections:    map[string]bool{},
		NetworkAuthors: map[string]bool{},
		PoAuDEnabled:   enabled,
		WalletAddress:  "test-miner-wallet",
	}
	t.Cleanup(func() { stopAndWaitMiner(t, bc) })
	return bc, &BlockchainServer{BlockchainPtr: bc}
}

// panicCM is a consensus manager whose lock query panics, standing in for any
// unexpected miner panic.
type panicCM struct{ idleMiningCM }

func (panicCM) GetMiningLockState() bool { panic("injected miner panic") }

func blockCount(bc *BlockchainStruct) int {
	bc.Lock()
	defer bc.Unlock()
	return len(bc.Blocks)
}

// (1) Starting mining with no consensus manager: no panic, the loop keeps
// running, and it can be stopped.
func TestConsensusNil_MinerRunsAndStops(t *testing.T) {
	t.Setenv(internalAuthTokenEnv, "")
	bc, _ := nilCMServer(t, false)

	bc.StartMining()
	time.Sleep(1500 * time.Millisecond)
	if !minerRunning(bc) {
		t.Fatal("miner with nil ConsensusManager is not running after 1.5s (panicked and exited?)")
	}
	bc.StopMiningGracefully()
	deadline := time.Now().Add(5 * time.Second)
	for minerRunning(bc) {
		if time.Now().After(deadline) {
			t.Fatal("miner did not stop within 5s")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// (2) POST /poaud/disable and /poaud/enable on a nil-manager chain return 200
// and the miner is still running (or exited cleanly) 1.5s later. Covers the
// token-set gate (correct token). The token-unset case is refused with 503
// (TestPoAuDGate_TokenUnset_FailsClosed).
func TestConsensusNil_PoAuDisableEnableSurvive(t *testing.T) {
	for _, tc := range []struct {
		name, token, sent string
	}{
		{"token-set", "nil-cm-test-token", "nil-cm-test-token"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv(internalAuthTokenEnv, tc.token)
			bc, bcs := nilCMServer(t, true)

			for _, path := range []string{"/poaud/disable", "/poaud/enable"} {
				rec := httptest.NewRecorder()
				handler := bcs.DisablePoAuD
				if path == "/poaud/enable" {
					handler = bcs.EnablePoAuD
				}
				if !runWithin(3*time.Second, func() {
					handler(rec, poaudRequest("POST", path, "", tc.sent))
				}) {
					t.Fatalf("%s did not return within 3s", path)
				}
				if rec.Code != 200 {
					t.Fatalf("%s: got %d, want 200", path, rec.Code)
				}
			}

			time.Sleep(1500 * time.Millisecond)
			// Reaching this line means the process survived. The miner is either
			// running, or it exited cleanly with miningDone cleared. Both are fine.
			_ = minerRunning(bc)
		})
	}
}

// (3a) A locked consensus manager is honoured: the miner produces no block.
func TestConsensusNil_LockedManagerProducesNoBlock(t *testing.T) {
	t.Setenv(internalAuthTokenEnv, "")
	bc, _ := poaudMiningServer(t, false) // idleMiningCM: lock always held
	before := blockCount(bc)

	bc.StartMining()
	time.Sleep(1200 * time.Millisecond)
	if !minerRunning(bc) {
		t.Fatal("miner with a locked manager exited instead of waiting")
	}
	if after := blockCount(bc); after != before {
		t.Fatalf("block produced while mining lock held: blocks %d -> %d", before, after)
	}
}

// (3b) SetP2PConsensusManager(nil) must not panic and must leave both the
// pointer and the interface field nil (no typed nil in the interface).
func TestConsensusNil_SetNilManagerLeavesNil(t *testing.T) {
	bc, _ := nilCMServer(t, false)
	bc.SetP2PConsensusManager(nil)
	if bc.P2PConsensusMgr != nil {
		t.Fatal("P2PConsensusMgr is not nil after SetP2PConsensusManager(nil)")
	}
	if bc.ConsensusManager != nil {
		t.Fatal("ConsensusManager interface holds a typed nil")
	}
}

// (4a) A miner panic is recovered and logged: the miner stops, miningDone is
// cleared, isActivelyMining is cleared, and StartMining can run again.
func TestConsensusNil_PanicRecoveredAndRestartable(t *testing.T) {
	t.Setenv(internalAuthTokenEnv, "")
	bc, _ := nilCMServer(t, false)
	bc.ConsensusManager = panicCM{}

	fastMinerSupervision(t, safego.SuperviseOpts{MinBackoff: time.Millisecond, MaxBackoff: time.Millisecond, MaxRestarts: 2, After: immediateAfter})

	bc.StartMining()
	deadline := time.Now().Add(5 * time.Second)
	for minerRunning(bc) {
		if time.Now().After(deadline) {
			t.Fatal("panicking miner did not exit within 5s")
		}
		time.Sleep(5 * time.Millisecond)
	}
	if !safego.Degraded() {
		t.Fatal("restart budget exhausted but the process is not marked degraded")
	}
	bc.Lock()
	active := bc.isActivelyMining
	bc.Unlock()
	if active {
		t.Fatal("isActivelyMining still set after recovered panic; restart would be blocked")
	}

	// The budget is spent, so a restart is refused: a fresh budget must not
	// revive a dead node. The refused start runs no miner.
	bc.ConsensusManager = idleMiningCM{}
	if err := bc.startMining(); err != errMinerGaveUp {
		t.Fatalf("StartMining after the budget was spent: err = %v, want errMinerGaveUp", err)
	}
	if minerRunning(bc) {
		t.Fatal("refused StartMining started a miner")
	}
}

// (4b) Same panic, observed in a child process. Without the recover wrapper the
// panic kills the process, so the parent sees a non-zero exit and fails.
func TestConsensusNil_PanicRecoveredInChild(t *testing.T) {
	if os.Getenv("KNIRV_NIL_CM_CHILD") == "1" {
		TestConsensusNil_PanicRecoveredAndRestartable(t)
		return
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestConsensusNil_PanicRecoveredInChild$", "-test.v", "-test.count=1")
	cmd.Env = append(os.Environ(), "KNIRV_NIL_CM_CHILD=1")
	var out bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &out
	if err := cmd.Run(); err != nil {
		t.Fatalf("child process died (panic not recovered): %v\n%s", err, out.String())
	}
	if !bytes.Contains(out.Bytes(), []byte("--- PASS: TestConsensusNil_PanicRecoveredInChild")) {
		t.Fatalf("child did not report PASS:\n%s", out.String())
	}
}

// spyLockCM holds the mining lock and counts how often the miner asks for it.
type spyLockCM struct {
	idleMiningCM
	calls *atomic.Int32
}

func (s spyLockCM) GetMiningLockState() bool {
	s.calls.Add(1)
	return true
}

// (3c) The miner must consult the lock state: a lock that is never read is
// ignored, and the test chain would not show that by block count alone.
func TestConsensusNil_LockStateConsulted(t *testing.T) {
	t.Setenv(internalAuthTokenEnv, "")
	bc, _ := nilCMServer(t, false)
	calls := &atomic.Int32{}
	bc.ConsensusManager = spyLockCM{calls: calls}
	before := blockCount(bc)

	bc.StartMining()
	time.Sleep(1 * time.Second)
	if calls.Load() == 0 {
		t.Fatal("miner never consulted GetMiningLockState")
	}
	if after := blockCount(bc); after != before {
		t.Fatalf("block produced while mining lock held: blocks %d -> %d", before, after)
	}
}

// latePanicCM lets the miner run past its first lock checks, then panics on the
// third lock query. By then the miner has set isActivelyMining, and the test
// records that the flag was set at a panic (the first one, at minimum).
type latePanicCM struct {
	idleMiningCM
	bc            *BlockchainStruct
	calls         *atomic.Int32
	activeAtPanic *atomic.Bool
}

func (c latePanicCM) GetMiningLockState() bool {
	if c.calls.Add(1) < 3 {
		return false
	}
	c.bc.Lock()
	active := c.bc.isActivelyMining
	c.bc.Unlock()
	// Sticky: a restart clears the flag before the next pass, so the final
	// panic (budget exhaustion) can run with it clear. Record any panic with it set.
	if active {
		c.activeAtPanic.Store(true)
	}
	panic("injected late miner panic")
}

// (4c) A panic while isActivelyMining is set is recovered, and the flag is
// cleared, so a later StartMining is not blocked.
func TestConsensusNil_PanicInNonceLoopRecovered(t *testing.T) {
	t.Setenv(internalAuthTokenEnv, "")
	// createTestBlockchain includes a genesis block, so the miner reaches the nonce loop.
	bc := createTestBlockchain(t)
	t.Cleanup(func() { stopAndWaitMiner(t, bc) })
	calls := &atomic.Int32{}
	activeAtPanic := &atomic.Bool{}
	bc.ConsensusManager = latePanicCM{bc: bc, calls: calls, activeAtPanic: activeAtPanic}

	fastMinerSupervision(t, safego.SuperviseOpts{MinBackoff: time.Millisecond, MaxBackoff: time.Millisecond, MaxRestarts: 2, After: immediateAfter})

	bc.StartMining()
	deadline := time.Now().Add(5 * time.Second)
	for minerRunning(bc) {
		if time.Now().After(deadline) {
			t.Fatal("panicking miner did not exit within 5s")
		}
		time.Sleep(5 * time.Millisecond)
	}
	if !activeAtPanic.Load() {
		t.Fatal("panic was raised before isActivelyMining was set; test does not cover the flag")
	}
	if !safego.Degraded() {
		t.Fatal("restart budget exhausted but the process is not marked degraded")
	}
	bc.Lock()
	active := bc.isActivelyMining
	bc.Unlock()
	if active {
		t.Fatal("isActivelyMining still set after recovered panic; restart would be blocked")
	}

	// The budget is spent, so a restart is refused (see the test above).
	bc.ConsensusManager = idleMiningCM{}
	if err := bc.startMining(); err != errMinerGaveUp {
		t.Fatalf("StartMining after the nonce-loop budget was spent: err = %v, want errMinerGaveUp", err)
	}
	if minerRunning(bc) {
		t.Fatal("refused StartMining started a miner")
	}
}

// (5) A panic inside the locked section of addBlockInternal must release bc.mu.
// A nil block panics in validateValidationProofMintsInBlock (block.Transactions)
// after bc.Lock() is taken. Before the deferred unlock, bc.mu stayed held and
// every later bc.Lock() (recoverMiner included) hung.
func TestConsensusNil_PanicUnderChainLockReleasesMutex(t *testing.T) {
	t.Setenv(internalAuthTokenEnv, "")
	bc := createTestBlockchain(t)

	panicked := make(chan interface{}, 1)
	go func() {
		defer func() { panicked <- recover() }()
		_ = bc.addBlockInternal(nil)
	}()
	select {
	case r := <-panicked:
		if r == nil {
			t.Fatal("addBlockInternal(nil) did not panic: the test no longer exercises a panic under bc.mu")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("addBlockInternal(nil) did not return")
	}

	acquired := make(chan struct{})
	go func() {
		bc.Lock()
		bc.Unlock()
		close(acquired)
	}()
	select {
	case <-acquired:
	case <-time.After(time.Second):
		t.Fatal("chain mutex still held after a panic inside addBlockInternal: node wedged")
	}
}

// (6) The chain mutex is free when the post-commit checkpoint hook runs. The
// hook runs after the DB write, so this pins the early release before that
// write: a release moved later would hold bc.mu through the write and the hook.
func TestConsensusNil_ChainLockFreeAtCheckpointHook(t *testing.T) {
	t.Setenv(internalAuthTokenEnv, "")
	bc := createTestBlockchain(t)

	hookLockFree := make(chan bool, 1)
	bc.SetCheckpointHook(func(uint64) {
		acquired := make(chan struct{})
		go func() {
			bc.Lock()
			bc.Unlock()
			close(acquired)
		}()
		select {
		case <-acquired:
			hookLockFree <- true
		case <-time.After(time.Second):
			hookLockFree <- false
		}
	})

	blk := mineRewardBlock(bc.Blocks[0].Hash(), 1)
	if err := bc.AddBlock(blk); err != nil {
		t.Fatalf("AddBlock of a valid block failed: %v", err)
	}
	select {
	case free := <-hookLockFree:
		if !free {
			t.Fatal("chain mutex still held when the checkpoint hook ran (lock held through the DB write)")
		}
	default:
		t.Fatal("checkpoint hook did not run after a successful AddBlock")
	}
}

// (7) HybridMining (PoAu-D on) with no consensus manager keeps running.
func TestConsensusNil_HybridNilManagerStaysRunning(t *testing.T) {
	t.Setenv(internalAuthTokenEnv, "")
	bc, _ := nilCMServer(t, true)
	bc.StartMining()
	time.Sleep(1500 * time.Millisecond)
	if !minerRunning(bc) {
		t.Fatal("hybrid miner with nil ConsensusManager is not running after 1.5s (panicked and exited?)")
	}
}

// (8) A panic on the HybridMining path is recovered: the process survives, the
// miner exits, and its running flag is cleared.
func TestConsensusNil_HybridPanicRecovered(t *testing.T) {
	t.Setenv(internalAuthTokenEnv, "")
	bc, _ := nilCMServer(t, true)
	bc.ConsensusManager = panicCM{}
	fastMinerSupervision(t, safego.SuperviseOpts{MinBackoff: time.Millisecond, MaxBackoff: time.Millisecond, MaxRestarts: 2, After: immediateAfter})

	bc.StartMining()
	deadline := time.Now().Add(5 * time.Second)
	for minerRunning(bc) {
		if time.Now().After(deadline) {
			t.Fatal("hybrid miner with a panicking ConsensusManager did not exit")
		}
		time.Sleep(5 * time.Millisecond)
	}
	if !safego.Degraded() {
		t.Fatal("restart budget exhausted but the process is not marked degraded")
	}
}
