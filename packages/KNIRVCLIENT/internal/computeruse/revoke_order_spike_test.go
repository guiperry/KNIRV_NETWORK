package computeruse

import (
	"sync"
	"testing"
	"time"
)

// Spike (t2j, T-1029 tests, rewritten after t2h BLOCKER: deadlock on rev2).
// RevokePairing snapshots the revoke list, then calls store.Save. Two racing
// revokes can persist out of order: an older snapshot saved last drops the
// newer revoke from disk. The revoke still holds in memory, so only a restart
// shows the loss.
//
// Deadlock-free design: the first Save blocks on `release`. The second revoke
// runs in a goroutine. We wait up to settle for it to finish; on rev2 it blocks
// on saveMu, so we time out and close release anyway. Every wait is bounded,
// so the test fails with a message instead of hanging.
//   rev1: p2 finishes during settle -> release -> last save {p1} -> FAIL (SPIKE CONFIRMED)
//   rev2: p2 blocked on saveMu -> release -> p1 done -> p2 saves {p1,p2} last -> PASS

const spikeSettle = 500 * time.Millisecond

type orderStore struct {
	mu      sync.Mutex
	saves   [][]string
	first   bool
	entered chan struct{}
	release chan struct{}
	once    sync.Once
}

func (o *orderStore) Load() ([]string, error) { return nil, nil }

func (o *orderStore) Save(ids []string) error {
	o.mu.Lock()
	block := !o.first
	o.first = true
	o.mu.Unlock()
	if block {
		o.once.Do(func() { close(o.entered) })
		<-o.release
	}
	o.mu.Lock()
	o.saves = append(o.saves, append([]string(nil), ids...))
	o.mu.Unlock()
	return nil
}

func (o *orderStore) last() []string {
	o.mu.Lock()
	defer o.mu.Unlock()
	if len(o.saves) == 0 {
		return nil
	}
	return o.saves[len(o.saves)-1]
}

func TestSpikeOutOfOrderSaveLosesRevoke(t *testing.T) {
	st := &orderStore{entered: make(chan struct{}), release: make(chan struct{})}
	c := newRevokeCore(t, st, "p9")

	done1 := make(chan error, 1)
	go func() { done1 <- c.RevokePairing("p1") }()

	select {
	case <-st.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("spike setup: first Save never reached")
	}

	done2 := make(chan error, 1)
	go func() { done2 <- c.RevokePairing("p2") }()

	// Let the second revoke finish if it can (rev1). If it cannot (rev2:
	// blocked on saveMu), time out and continue; nothing waits on it here.
	select {
	case err := <-done2:
		if err != nil {
			t.Fatalf("second revoke: %v", err)
		}
		done2 <- nil // keep the value for the final read below
	case <-time.After(spikeSettle):
	}
	close(st.release)

	select {
	case err := <-done1:
		if err != nil {
			t.Fatalf("first revoke: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("spike: first revoke did not return after release")
	}
	select {
	case err := <-done2:
		if err != nil {
			t.Fatalf("second revoke: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("spike: second revoke did not return (deadlock)")
	}

	got := st.last()
	have := map[string]bool{}
	for _, id := range got {
		have[id] = true
	}
	if !have["p1"] || !have["p2"] {
		t.Fatalf("SPIKE CONFIRMED: last persisted list %v drops a revoke held in memory (lost on restart)", got)
	}
}
