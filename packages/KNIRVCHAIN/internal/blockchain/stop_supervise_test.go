package blockchain

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"KNIRVCHAIN/internal/p2p"
	"KNIRVCHAIN/internal/safego"
)

// panickingDiscovery stands in for the discovery manager. Only Close is used by
// Stop; any other method would panic on the nil embedded interface.
type panickingDiscovery struct {
	p2p.DiscoveryService
}

func (panickingDiscovery) Close() {
	panic("discovery close blew up")
}

// slowPanickingDiscovery's Close takes a while and then panics.
type slowPanickingDiscovery struct {
	p2p.DiscoveryService
	sleep time.Duration
}

func (d slowPanickingDiscovery) Close() {
	time.Sleep(d.sleep)
	panic("discovery close blew up after a slow close")
}

// Stop must wait for the whole discovery Close, including its slow part, before it
// returns. An early close of discoveryDone (before Close runs) would let Stop return
// while Close is still working.
func TestStopWaitsForDiscoveryCloseBeforeReturning(t *testing.T) {
	captureLog(t)
	const slow = 300 * time.Millisecond
	bcs := &BlockchainServer{discoveryManager: slowPanickingDiscovery{sleep: slow}}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	start := time.Now()
	if err := bcs.Stop(ctx); err != nil {
		t.Fatalf("Stop returned error: %v", err)
	}
	if elapsed := time.Since(start); elapsed < slow {
		t.Fatalf("Stop returned after %s, before the %s discovery Close finished: discoveryDone was closed early", elapsed, slow)
	}
}

// Stop must return promptly even when the discovery close panics: the deferred
// close(discoveryDone) runs during the unwind, and the deferred Recover then
// swallows the panic. Without the deferred close, Stop would wait out its 5s
// discovery timeout.
func TestStopReturnsWhenDiscoveryClosePanics(t *testing.T) {
	captureLog(t)
	bcs := &BlockchainServer{discoveryManager: panickingDiscovery{}}
	start := time.Now()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := bcs.Stop(ctx); err != nil {
		t.Fatalf("Stop returned error: %v", err)
	}
	if elapsed := time.Since(start); elapsed > 3*time.Second {
		t.Fatalf("Stop took %s: discoveryDone was not closed after the panic", elapsed)
	}
}

// Health reports the supervision state alongside the existing fields.
func TestHealthReportsDegradedLoops(t *testing.T) {
	captureLog(t)
	const loop = "blockchain.testHealthLoop"
	safego.Supervise(loop, func() { panic("always") }, safego.SuperviseOpts{
		MaxRestarts: 1,
		After: func(time.Duration) <-chan time.Time {
			ch := make(chan time.Time, 1)
			ch <- time.Time{}
			return ch
		},
	})
	bcs := &BlockchainServer{port: 8082}
	rec := httptest.NewRecorder()
	bcs.handleHealth(rec, httptest.NewRequest(http.MethodGet, "/health", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("health status %d", rec.Code)
	}
	var body struct {
		Status    string   `json:"status"`
		Port      string   `json:"port"`
		Degraded  bool     `json:"degraded"`
		DeadLoops []string `json:"dead_loops"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode health: %v (%s)", err, rec.Body.String())
	}
	if body.Status == "" || body.Port != "8082" {
		t.Fatalf("existing fields changed: %+v", body)
	}
	if !body.Degraded {
		t.Fatalf("degraded = false after a loop gave up: %s", rec.Body.String())
	}
	found := false
	for _, n := range body.DeadLoops {
		if n == loop {
			found = true
		}
	}
	if !found {
		t.Fatalf("dead_loops %v does not list %q", body.DeadLoops, loop)
	}
}
