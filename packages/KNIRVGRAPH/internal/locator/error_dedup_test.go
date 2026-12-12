package locator

import (
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/KNIRV/KNIRV_NETWORK/KNIRVGRAPH/internal/storage"
)

// dedupKV is an in-memory ErrorNodeKV. Like the real stores, a missing key
// returns storage.ErrNotFound. failPutAfter, when >0, makes the
// (failPutAfter+1)-th and later Puts fail.
type dedupKV struct {
	mu           sync.Mutex
	rows         map[string][]byte
	puts         int
	failPutAfter int
}

func newDedupKV() *dedupKV { return &dedupKV{rows: map[string][]byte{}} }

func (k *dedupKV) Put(key, value []byte) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.puts++
	if k.failPutAfter > 0 && k.puts > k.failPutAfter {
		return errors.New("injected put failure")
	}
	k.rows[string(key)] = append([]byte(nil), value...)
	return nil
}

func (k *dedupKV) Get(key []byte) ([]byte, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	v, ok := k.rows[string(key)]
	if !ok {
		return nil, storage.ErrNotFound
	}
	return v, nil
}

func (k *dedupKV) ScanPrefix(prefix []byte) (map[string][]byte, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	out := map[string][]byte{}
	for key, v := range k.rows {
		if len(key) >= len(prefix) && key[:len(prefix)] == string(prefix) {
			out[key] = v
		}
	}
	return out, nil
}

// setClock replaces the sighting clock for one test and restores it after.
func setClock(t *testing.T, now time.Time) *time.Time {
	t.Helper()
	cur := now
	orig := errorSightingNow
	errorSightingNow = func() time.Time { return cur }
	t.Cleanup(func() { errorSightingNow = orig })
	return &cur
}

const dedupDesc = "nil pointer dereference in parser.go"

func submit(t *testing.T, sys *LocatorSystem, dve string) ErrorSubmitResult {
	t.Helper()
	res, err := sys.SubmitErrorNode(ErrorSubmission{ErrorType: "crash", Description: dedupDesc, Severity: 2, SubmitterDVEID: dve})
	if err != nil {
		t.Fatalf("submit by %q: %v", dve, err)
	}
	return res
}

func TestSameErrorTwoDVEsOneNodeCountTwoOneOriginator(t *testing.T) {
	setClock(t, time.Unix(1_700_000_000, 0))
	sys := NewLocatorSystem("peer", nil)

	first := submit(t, sys, "dve-a")
	if first.Outcome != ErrorOutcomeCreated || first.OriginatorDVEID != "dve-a" || first.Node.FailureCount != 1 {
		t.Fatalf("first submission: outcome=%s originator=%q count=%d", first.Outcome, first.OriginatorDVEID, first.Node.FailureCount)
	}
	second := submit(t, sys, "dve-b")
	if second.Outcome != ErrorOutcomeDuplicate {
		t.Fatalf("second outcome = %s, want duplicate", second.Outcome)
	}
	if second.Node.Id != first.Node.Id {
		t.Fatalf("second DVE got a second node: %s vs %s", second.Node.Id, first.Node.Id)
	}
	if second.Node.FailureCount != 2 || !second.CountIncremented {
		t.Fatalf("failure_count = %d (incremented=%v), want 2", second.Node.FailureCount, second.CountIncremented)
	}
	if second.OriginatorDVEID != "dve-a" {
		t.Fatalf("originator changed to %q", second.OriginatorDVEID)
	}
	if n := len(sys.GetAllErrorNodes()); n != 1 {
		t.Fatalf("node count = %d, want 1", n)
	}
}

func TestSameDVEWithinWindowDoesNotIncreaseCount(t *testing.T) {
	clock := setClock(t, time.Unix(1_700_000_000, 0))
	sys := NewLocatorSystem("peer", nil)
	submit(t, sys, "dve-a")

	*clock = clock.Add(time.Hour)
	again := submit(t, sys, "dve-a")
	if again.CountIncremented || again.Node.FailureCount != 1 {
		t.Fatalf("repeat inside window: incremented=%v count=%d, want no change", again.CountIncremented, again.Node.FailureCount)
	}
	if again.Outcome != ErrorOutcomeDuplicate {
		t.Fatalf("repeat outcome = %s, want duplicate", again.Outcome)
	}

	*clock = clock.Add(23 * time.Hour) // 24 h after the counted sighting
	later := submit(t, sys, "dve-a")
	if !later.CountIncremented || later.Node.FailureCount != 2 {
		t.Fatalf("sighting after window: incremented=%v count=%d, want count 2", later.CountIncremented, later.Node.FailureCount)
	}
}

func TestOtherDVEsCountInsideWindow(t *testing.T) {
	setClock(t, time.Unix(1_700_000_000, 0))
	sys := NewLocatorSystem("peer", nil)
	submit(t, sys, "dve-a")
	submit(t, sys, "dve-b")
	third := submit(t, sys, "dve-a")
	if third.Node.FailureCount != 2 {
		t.Fatalf("count after a,b,a = %d, want 2", third.Node.FailureCount)
	}
}

func TestIDStableAcrossRuns(t *testing.T) {
	setClock(t, time.Unix(1_700_000_000, 0))
	first := NewLocatorSystem("peer", nil)
	a := submit(t, first, "dve-a").Node.Id

	setClock(t, time.Date(2090, 1, 1, 0, 0, 0, 0, time.UTC))
	second := NewLocatorSystem("other-peer", nil)
	b := submit(t, second, "dve-z").Node.Id

	if a != b {
		t.Fatalf("ID depends on the clock or the peer: %s vs %s", a, b)
	}
	if want := errorNodeIDForSignature(ErrorSignature("crash", dedupDesc)); a != want {
		t.Fatalf("ID %s is not derived from the signature %s", a, want)
	}
	// Pinned: changing the derivation re-keys every stored node.
	const pinned = "eb94be15473ff46a89a665d9f0b4e21234adfc03ebd3fb54fcb47e9945e95328"
	if a != pinned {
		t.Fatalf("ID derivation changed: %s", a)
	}
}

func TestSignatureNormalisesVolatileParts(t *testing.T) {
	same := []string{
		"crash at 2026-11-16T10:00:00Z in /home/alice/app/parser.go",
		"crash at 2026-01-02 03:04:05.123+01:00 in /work/other/parser.go",
		"crash  at   2030-12-31T23:59:59.999Z   in /tmp/build/9f8e7d6c5b4a3f2e1d0c/parser.go",
	}
	base := ErrorSignature("crash", same[0])
	for _, d := range same[1:] {
		if ErrorSignature("crash", d) != base {
			t.Fatalf("signature differs for %q", d)
		}
	}
	if ErrorSignature("crash", "crash at main.go") == base {
		t.Fatal("different wording must not share a signature")
	}
	if ErrorSignature("leak", same[0]) == base {
		t.Fatal("different error type must not share a signature")
	}
}

func TestConcurrentCASLoserBecomesWitness(t *testing.T) {
	setClock(t, time.Unix(1_700_000_000, 0))
	sys := NewLocatorSystem("peer", nil)
	const n = 32
	results := make([]ErrorSubmitResult, n)
	errs := make([]error, n)
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			results[i], errs[i] = sys.SubmitErrorNode(ErrorSubmission{
				ErrorType: "crash", Description: dedupDesc, SubmitterDVEID: fmt.Sprintf("dve-%02d", i),
			})
		}(i)
	}
	close(start)
	wg.Wait()

	created, creator := 0, ""
	for i, res := range results {
		if errs[i] != nil {
			t.Fatalf("submit %d: %v", i, errs[i])
		}
		if res.Outcome == ErrorOutcomeCreated {
			created++
			creator = fmt.Sprintf("dve-%02d", i)
		}
	}
	if created != 1 {
		t.Fatalf("created = %d, want exactly 1", created)
	}
	final, _, err := sys.ErrorNodeDedup(results[0].Node.Id)
	if err != nil {
		t.Fatal(err)
	}
	if final.OriginatorDVEID != creator {
		t.Fatalf("originator %q is not the creating submission %q", final.OriginatorDVEID, creator)
	}
	for i, res := range results {
		if res.Node.Id != results[0].Node.Id {
			t.Fatalf("submission %d resolved to a second node", i)
		}
		if res.OriginatorDVEID != final.OriginatorDVEID {
			t.Fatalf("submission %d saw originator %q, final is %q", i, res.OriginatorDVEID, final.OriginatorDVEID)
		}
	}
	if final.OriginatorDVEID == "" {
		t.Fatal("no originator recorded")
	}
	stored := sys.GetAllErrorNodes()
	if len(stored) != 1 || stored[0].FailureCount != n {
		t.Fatalf("stored nodes = %d, failure_count = %d; want 1 node with count %d", len(stored), stored[0].FailureCount, n)
	}
}

func TestNearMatchIsFlaggedNotMerged(t *testing.T) {
	setClock(t, time.Unix(1_700_000_000, 0))
	sys := NewLocatorSystem("peer", nil)
	existing := submit(t, sys, "dve-a").Node.Id

	sys.SetNearMatchHook(func(sig string, sub ErrorSubmission) (NearMatch, bool) {
		return NearMatch{NodeID: existing, ClusterID: "cluster-1", Score: 0.91}, true
	})
	res, err := sys.SubmitErrorNode(ErrorSubmission{ErrorType: "crash", Description: "nil deref in lexer.go", SubmitterDVEID: "dve-b"})
	if err != nil {
		t.Fatal(err)
	}
	if res.Outcome != ErrorOutcomeCreated || res.Node.Id == existing {
		t.Fatalf("near match was merged: outcome=%s id=%s", res.Outcome, res.Node.Id)
	}
	if res.Node.ClusterId != "cluster-1" || res.SuspectedDuplicateOf != existing || res.SuspectedScore != 0.91 {
		t.Fatalf("near match not flagged: cluster=%q suspect=%q score=%v", res.Node.ClusterId, res.SuspectedDuplicateOf, res.SuspectedScore)
	}
	if len(sys.GetAllErrorNodes()) != 2 {
		t.Fatal("near match must leave two nodes")
	}
	view, _, err := sys.ErrorNodeDedup(res.Node.Id)
	if err != nil {
		t.Fatal(err)
	}
	if view.SuspectedDuplicateOf != existing {
		t.Fatalf("suspicion not recorded on the sidecar: %+v", view)
	}
}

func TestNearMatchDisabledByDefault(t *testing.T) {
	setClock(t, time.Unix(1_700_000_000, 0))
	sys := NewLocatorSystem("peer", nil)
	submit(t, sys, "dve-a")
	res, err := sys.SubmitErrorNode(ErrorSubmission{ErrorType: "crash", Description: "other failure", SubmitterDVEID: "dve-b"})
	if err != nil {
		t.Fatal(err)
	}
	if res.SuspectedDuplicateOf != "" || res.Node.ClusterId != "" {
		t.Fatalf("no hook is set, yet the node was flagged: %+v", res)
	}
}

func TestDedupSurvivesRestart(t *testing.T) {
	clock := setClock(t, time.Unix(1_700_000_000, 0))
	kv := newDedupKV()
	sys := NewLocatorSystem("peer", nil)
	if err := sys.SetErrorNodeStore(kv); err != nil {
		t.Fatal(err)
	}
	submit(t, sys, "dve-a")
	submit(t, sys, "dve-b")

	reloaded := NewLocatorSystem("peer", nil)
	if err := reloaded.SetErrorNodeStore(kv); err != nil {
		t.Fatal(err)
	}
	view, ok, err := reloaded.ErrorNodeDedup(errorNodeIDForSignature(ErrorSignature("crash", dedupDesc)))
	if err != nil {
		t.Fatal(err)
	}
	if !ok || view.OriginatorDVEID != "dve-a" {
		t.Fatalf("originator lost on reload: ok=%v view=%+v", ok, view)
	}
	*clock = clock.Add(time.Hour)
	again := submit(t, reloaded, "dve-b")
	if again.CountIncremented || again.Node.FailureCount != 2 {
		t.Fatalf("repeat after reload counted again: incremented=%v count=%d", again.CountIncremented, again.Node.FailureCount)
	}
}

func TestFailedPersistLeavesMemoryUnchanged(t *testing.T) {
	setClock(t, time.Unix(1_700_000_000, 0))
	kv := newDedupKV()
	sys := NewLocatorSystem("peer", nil)
	if err := sys.SetErrorNodeStore(kv); err != nil {
		t.Fatal(err)
	}
	submit(t, sys, "dve-a") // node put and record put: two puts
	kv.failPutAfter = kv.puts
	_, err := sys.SubmitErrorNode(ErrorSubmission{ErrorType: "crash", Description: dedupDesc, SubmitterDVEID: "dve-b"})
	if err == nil {
		t.Fatal("expected the persist failure to be returned")
	}
	nodes := sys.GetAllErrorNodes()
	if len(nodes) != 1 || nodes[0].FailureCount != 1 {
		t.Fatalf("memory changed after a failed write: nodes=%d count=%d", len(nodes), nodes[0].FailureCount)
	}
}

func TestInvalidSubmitterRefusedBeforeAnyWrite(t *testing.T) {
	setClock(t, time.Unix(1_700_000_000, 0))
	sys := NewLocatorSystem("peer", nil)
	for _, bad := range []string{"dve a", "dve/../x", "<b>", "\n"} {
		_, err := sys.SubmitErrorNode(ErrorSubmission{ErrorType: "crash", Description: dedupDesc, SubmitterDVEID: bad})
		if !errors.Is(err, ErrInvalidSubmitterDVE) {
			t.Fatalf("submitter %q: err = %v, want ErrInvalidSubmitterDVE", bad, err)
		}
	}
	if n := len(sys.GetAllErrorNodes()); n != 0 {
		t.Fatalf("refused submissions created %d nodes", n)
	}
}

// flakyKV wraps dedupKV and fails the next duplicate-record read once.
type flakyKV struct {
	*dedupKV
	failNext bool
}

func (f *flakyKV) Get(key []byte) ([]byte, error) {
	if f.failNext && strings.HasPrefix(string(key), errorDedupKeyPrefix) {
		f.failNext = false
		return nil, errors.New("injected transient get error")
	}
	return f.dedupKV.Get(key)
}

// A transient read error on the duplicate record must fail closed: the caller
// gets an error, nothing is counted, and once the store recovers the originator
// is still the first DVE (the blank record must not be cached).
func TestTransientDedupReadErrorFailsClosed(t *testing.T) {
	setClock(t, time.Unix(1_700_000_000, 0))
	kv := newDedupKV()
	sys := NewLocatorSystem("peer", nil)
	if err := sys.SetErrorNodeStore(kv); err != nil {
		t.Fatal(err)
	}
	submit(t, sys, "dve-a")

	reloaded := NewLocatorSystem("peer", nil)
	fk := &flakyKV{dedupKV: kv, failNext: true}
	if err := reloaded.SetErrorNodeStore(fk); err != nil {
		t.Fatal(err)
	}
	_, err := reloaded.SubmitErrorNode(ErrorSubmission{ErrorType: "crash", Description: dedupDesc, Severity: 2, SubmitterDVEID: "dve-b"})
	if err == nil {
		t.Fatal("transient read error must be returned to the caller")
	}
	nodes := reloaded.GetAllErrorNodes()
	if len(nodes) != 1 {
		t.Fatalf("read error changed the node set: %d nodes", len(nodes))
	}
	if nodes[0].FailureCount != 1 {
		t.Fatalf("read error changed failure_count: %d, want 1", nodes[0].FailureCount)
	}
	again := submit(t, reloaded, "dve-c")
	if again.OriginatorDVEID != "dve-a" {
		t.Fatalf("after recovery: originator=%q, want dve-a (blank record cached)", again.OriginatorDVEID)
	}
}

// corruptDedupKV wraps dedupKV. While corrupt is set, every duplicate-record
// read returns an undecodable value, as a damaged row would.
type corruptDedupKV struct {
	*dedupKV
	corrupt bool
}

func (c *corruptDedupKV) Get(key []byte) ([]byte, error) {
	if c.corrupt && strings.HasPrefix(string(key), errorDedupKeyPrefix) {
		return []byte("{not json"), nil
	}
	return c.dedupKV.Get(key)
}

// A corrupt duplicate record must fail closed, not be treated as missing (plan
// D5a.1). The caller gets an error, nothing is counted, and no fresh record
// replaces the stored originator. Once the row is repaired the originator is
// the first DVE again.
func TestCorruptDedupRecordFailsClosed(t *testing.T) {
	setClock(t, time.Unix(1_700_000_000, 0))
	kv := newDedupKV()
	sys := NewLocatorSystem("peer", nil)
	if err := sys.SetErrorNodeStore(kv); err != nil {
		t.Fatal(err)
	}
	submit(t, sys, "dve-a")

	reloaded := NewLocatorSystem("peer", nil)
	ck := &corruptDedupKV{dedupKV: kv, corrupt: true}
	if err := reloaded.SetErrorNodeStore(ck); err != nil {
		t.Fatal(err)
	}
	_, err := reloaded.SubmitErrorNode(ErrorSubmission{ErrorType: "crash", Description: dedupDesc, Severity: 2, SubmitterDVEID: "dve-b"})
	if err == nil {
		t.Fatal("corrupt duplicate record must be returned to the caller")
	}
	nodes := reloaded.GetAllErrorNodes()
	if len(nodes) != 1 || nodes[0].FailureCount != 1 {
		t.Fatalf("corrupt record changed the node set: nodes=%d, want 1 node at failure_count 1", len(nodes))
	}
	ck.corrupt = false
	again := submit(t, reloaded, "dve-c")
	if again.OriginatorDVEID != "dve-a" {
		t.Fatalf("after repair: originator=%q, want dve-a (corrupt record replaced by a fresh one)", again.OriginatorDVEID)
	}
}

// The empty-submitter rule (owner question Q6, star option): an empty submitter
// (the CLI commit and internal createError routes) is not a DVE. It creates a
// node once, but no repeat from it ever raises failure_count, not even after the
// sighting window has passed. Pinned so submitterMayCount cannot change silently.
func TestEmptySubmitterNeverRaisesCount(t *testing.T) {
	clock := setClock(t, time.Unix(1_700_000_000, 0))
	sys := NewLocatorSystem("peer", nil)
	first := submit(t, sys, "")
	if first.Outcome != ErrorOutcomeCreated || first.Node.FailureCount != 1 || first.OriginatorDVEID != "" {
		t.Fatalf("first empty submission: outcome=%s count=%d originator=%q, want created, 1, empty", first.Outcome, first.Node.FailureCount, first.OriginatorDVEID)
	}
	for i := 1; i <= 3; i++ {
		res := submit(t, sys, "")
		if res.Outcome != ErrorOutcomeDuplicate || res.CountIncremented || res.Node.FailureCount != 1 {
			t.Fatalf("empty repeat %d: outcome=%s incremented=%v count=%d, want duplicate, no increment, count 1", i, res.Outcome, res.CountIncremented, res.Node.FailureCount)
		}
		if res.Node.Id != first.Node.Id {
			t.Fatalf("empty repeat %d returned node %s, want existing %s", i, res.Node.Id, first.Node.Id)
		}
	}
	*clock = clock.Add(25 * time.Hour)
	late := submit(t, sys, "")
	if late.CountIncremented || late.Node.FailureCount != 1 {
		t.Fatalf("empty repeat after the window: incremented=%v count=%d, want no increment, count 1", late.CountIncremented, late.Node.FailureCount)
	}
	if n := len(sys.GetAllErrorNodes()); n != 1 {
		t.Fatalf("node count = %d, want 1", n)
	}
	dve := submit(t, sys, "dve-a")
	if !dve.CountIncremented || dve.Node.FailureCount != 2 || dve.OriginatorDVEID != "" {
		t.Fatalf("DVE after empty submissions: incremented=%v count=%d originator=%q, want true, 2, empty", dve.CountIncremented, dve.Node.FailureCount, dve.OriginatorDVEID)
	}
}
