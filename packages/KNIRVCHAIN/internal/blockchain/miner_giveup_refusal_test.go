package blockchain

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"KNIRVCHAIN/internal/safego"
)

// giveUpChain returns a chain whose miner panics on every pass until its restart
// budget is spent, so the miner has given up when the function returns.
func giveUpChain(t *testing.T) *BlockchainStruct {
	t.Helper()
	fastMinerSupervision(t, safego.SuperviseOpts{MinBackoff: time.Millisecond, MaxBackoff: time.Millisecond, MaxRestarts: 2, Window: time.Minute, After: immediateAfter})
	cm := &flakyMiningCM{}
	cm.panicsLeft.Store(1 << 30)
	bc := miningChainWithCM(t, cm)
	bc.StartMining()
	if !mineWaitUntil(15*time.Second, func() bool { return !minerRunning(bc) }) {
		t.Fatal("miner still running after its restart budget was used up")
	}
	return bc
}

// miningDoneOf returns the running miner's done channel (nil when none runs).
func miningDoneOf(bc *BlockchainStruct) chan struct{} {
	bc.Lock()
	defer bc.Unlock()
	return bc.miningDone
}

// After the miner gave up, a StartMining must be refused: the restart budget is not
// reset, no miner starts, and the refusal is logged.
func TestMinerGaveUpRefusesStartMining(t *testing.T) {
	sink := captureLog(t)
	bc := giveUpChain(t)

	err := bc.startMining()
	if !errors.Is(err, errMinerGaveUp) {
		t.Fatalf("startMining err = %v, want errMinerGaveUp", err)
	}
	if minerRunning(bc) || bc.IsActivelyMining() {
		t.Fatal("refused StartMining still started a miner")
	}
	bc.StartMining() // the void form must refuse the same way
	if minerRunning(bc) {
		t.Fatal("StartMining after a give-up started a miner")
	}
	if !strings.Contains(sink.String(), "StartMining refused") {
		t.Fatalf("refusal was not logged: %q", sink.String())
	}
}

// A normal stop then start is not refused: exactly one miner runs, and a second start
// while it runs is a no-op.
func TestNormalStopStartToggleStartsOneMiner(t *testing.T) {
	captureLog(t)
	bc := miningChainWithCM(t, &idleMiningCM{})

	if err := bc.startMining(); err != nil {
		t.Fatalf("first start refused: %v", err)
	}
	if !minerRunning(bc) {
		t.Fatal("first start did not run a miner")
	}
	bc.StopMiningGracefully()
	if err := bc.startMining(); err != nil {
		t.Fatalf("restart after a normal stop refused: %v", err)
	}
	first := miningDoneOf(bc)
	if first == nil {
		t.Fatal("restart after a normal stop did not run a miner")
	}
	if err := bc.startMining(); err != nil {
		t.Fatalf("second start while running refused: %v", err)
	}
	if miningDoneOf(bc) != first {
		t.Fatal("a second miner was started while one was running")
	}
	if bc.minerGaveUp {
		t.Fatal("minerGaveUp set on a normal stop/start")
	}
	bc.StopMiningGracefully()
}

// The PoAu-D enable handler surfaces a refused restart as 409 Conflict.
func TestPoAuDToggleSurfacesGiveUpRefusal(t *testing.T) {
	captureLog(t)
	t.Setenv(internalAuthTokenEnv, poaudGateTestToken)
	bc := giveUpChain(t)
	bcs := &BlockchainServer{BlockchainPtr: bc}

	rec := httptest.NewRecorder()
	bcs.EnablePoAuD(rec, poaudRequest(http.MethodPost, "/poaud/enable", "", poaudGateTestToken))
	if rec.Code != http.StatusConflict {
		t.Fatalf("enable after give-up: status %d, want 409 (body %q)", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "not restarted") {
		t.Fatalf("409 body does not explain the refusal: %q", rec.Body.String())
	}
	if minerRunning(bc) {
		t.Fatal("handler started a miner after a give-up")
	}
}

// A normal PoAu-D toggle through the handler keeps its 200 response and starts one miner.
func TestPoAuDToggleNormalStillStartsMiner(t *testing.T) {
	captureLog(t)
	t.Setenv(internalAuthTokenEnv, poaudGateTestToken)
	bc := miningChainWithCM(t, &idleMiningCM{})
	bcs := &BlockchainServer{BlockchainPtr: bc}

	rec := httptest.NewRecorder()
	bcs.EnablePoAuD(rec, poaudRequest(http.MethodPost, "/poaud/enable", "", poaudGateTestToken))
	if rec.Code != http.StatusOK {
		t.Fatalf("normal enable: status %d, want 200 (body %q)", rec.Code, rec.Body.String())
	}
	if !minerRunning(bc) {
		t.Fatal("normal enable did not start the miner")
	}
	bc.StopMiningGracefully()
}

// A stop during the restart backoff (context cancelled) must not mark the miner as
// gave up: the next start is accepted.
func TestMinerStopDuringBackoffIsNotSticky(t *testing.T) {
	sink := captureLog(t)
	fastMinerSupervision(t, safego.SuperviseOpts{MinBackoff: time.Hour, MaxBackoff: time.Hour, MaxRestarts: 5, Window: time.Minute})
	cm := &flakyMiningCM{}
	cm.panicsLeft.Store(1)
	bc := miningChainWithCM(t, cm)
	bc.StartMining()
	if !mineWaitUntil(10*time.Second, func() bool { return strings.Contains(sink.String(), "restarting in") }) {
		t.Fatal("no panic and backoff were seen")
	}
	bc.StopMiningGracefully()
	if !mineWaitUntil(10*time.Second, func() bool { return !minerRunning(bc) }) {
		t.Fatal("miner did not exit after stop during backoff")
	}
	bc.Lock()
	gave := bc.minerGaveUp
	bc.Unlock()
	if gave {
		t.Fatal("stop during backoff marked the miner as gave up")
	}
	if err := bc.startMining(); err != nil {
		t.Fatalf("restart after stop during backoff refused: %v", err)
	}
	bc.StopMiningGracefully()
}

// DisablePoAuD must surface a refused restart after a give-up as 409 Conflict.
func TestDisablePoAuDAfterGiveUpReturns409(t *testing.T) {
	captureLog(t)
	t.Setenv(internalAuthTokenEnv, poaudGateTestToken)
	bc := giveUpChain(t)
	bcs := &BlockchainServer{BlockchainPtr: bc}
	rec := httptest.NewRecorder()
	bcs.DisablePoAuD(rec, poaudRequest(http.MethodPost, "/poaud/disable", "", poaudGateTestToken))
	if rec.Code != http.StatusConflict {
		t.Fatalf("disable after give-up: status %d, want 409 (body %q)", rec.Code, rec.Body.String())
	}
	if minerRunning(bc) {
		t.Fatal("handler started a miner after a give-up")
	}
}
