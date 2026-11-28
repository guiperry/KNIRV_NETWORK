package oracle

import (
	"path/filepath"
	"testing"
	"time"

	"go.uber.org/zap"
)

// Stop cancels the oracle context and then closes the ledger. A periodic tick
// that is already ready when the context is cancelled must not run after
// teardown: select picks between ready cases at random, so the old loop could
// still take the tick branch and produce a head against a closed ledger.
// Every trial gets a fresh source with a 1ns ticker, so the first select sees
// the ticker ready and the context cancelled at the same time.
func TestReplicationTickAfterCancelProducesNoHead(t *testing.T) {
	o, err := NewOracle(newStartupTestConfig(t, t.TempDir()), zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	defer o.ledger.Close()
	o.cancel()

	const trials = 200
	produced := 0
	for i := 0; i < trials; i++ {
		s := &ReplicationSource{
			oracle:   o,
			logger:   zap.NewNop(),
			signer:   o.replication.signer,
			path:     filepath.Join(t.TempDir(), "heads.json"),
			epoch:    1,
			interval: time.Nanosecond,
		}
		s.run()
		produced += len(s.heads)
	}
	if produced != 0 {
		t.Fatalf("periodic loop produced %d head(s) after its context was cancelled; want 0", produced)
	}
}

// TestReplicationTickIntervalDefaultUnchanged pins the production cadence: the
// seam exists for tests, so the default source must still tick every 30 seconds.
func TestReplicationTickIntervalDefaultUnchanged(t *testing.T) {
	if replicationTickInterval != 30*time.Second {
		t.Fatalf("replicationTickInterval = %v, want 30s", replicationTickInterval)
	}
	o, err := NewOracle(newStartupTestConfig(t, t.TempDir()), zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		// Bounded: a Stop that never returns must fail the test, not hang the package.
		done := make(chan error, 1)
		go func() { done <- o.Stop() }()
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			t.Error("Stop did not return within 10s")
		}
	})
	if o.replication == nil {
		t.Fatal("active oracle has no replication source")
	}
	if got := o.replication.interval; got != 30*time.Second {
		t.Fatalf("source interval = %v, want 30s", got)
	}
}

// TestStopWaitsForPeriodicLoopBeforeClosingLedger parks the periodic loop inside
// ProduceHeadIfChanged by holding the source lock, then calls Stop. Stop must
// wait for the loop to exit, and the ledger must stay open until it has.
func TestStopWaitsForPeriodicLoopBeforeClosingLedger(t *testing.T) {
	prev := replicationTickInterval
	replicationTickInterval = time.Millisecond
	t.Cleanup(func() { replicationTickInterval = prev })

	o, err := NewOracle(newStartupTestConfig(t, t.TempDir()), zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	if o.Mode() != ModeActive || o.replication == nil || o.replication.signer == nil {
		t.Fatal("fixture must be an active oracle with a replication signer")
	}
	src := o.replication

	// Every 1ms tick now reaches ProduceHeadIfChanged and blocks on src.mu. The
	// first such tick parks the loop, so after the sleep it is parked for sure.
	src.mu.Lock()
	held := true
	defer func() {
		if held {
			src.mu.Unlock()
		}
	}()
	time.Sleep(100 * time.Millisecond)

	stopped := make(chan error, 1)
	go func() { stopped <- o.Stop() }()

	select {
	case <-stopped:
		t.Fatal("Stop returned while the periodic loop was still inside ProduceHeadIfChanged; it must wait for the loop to exit")
	case <-time.After(100 * time.Millisecond):
	}

	// Stop is still waiting, so the ledger must still be open for the loop.
	if _, err := o.ledger.Append("test.stop_probe", map[string]string{"phase": "during_stop"}); err != nil {
		t.Fatalf("ledger closed while the periodic loop was still running: %v", err)
	}

	src.mu.Unlock()
	held = false
	select {
	case err := <-stopped:
		if err != nil {
			t.Fatalf("stop: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Stop did not return after the periodic loop was released")
	}

	src.mu.Lock()
	before := len(src.heads)
	src.mu.Unlock()
	time.Sleep(20 * time.Millisecond)
	src.mu.Lock()
	after := len(src.heads)
	src.mu.Unlock()
	if after != before {
		t.Fatalf("heads grew from %d to %d after Stop returned; the loop must have exited", before, after)
	}
}
