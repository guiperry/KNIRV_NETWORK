package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/KNIRV/KNIRV_NETWORK/KNIRVGRAPH/internal/drq"
	"github.com/KNIRV/KNIRV_NETWORK/KNIRVGRAPH/internal/locator"

	"go.uber.org/zap"
)

// embedByDescription returns a fake embedding keyed by the description in the
// DRQ failure context, and counts its calls.
func embedByDescription(vectors map[string][]float64, calls *atomic.Int64) func(context.Context, []byte) ([]float64, error) {
	return func(_ context.Context, failureContext []byte) ([]float64, error) {
		if calls != nil {
			calls.Add(1)
		}
		var fc struct {
			Description string `json:"description"`
		}
		if err := json.Unmarshal(failureContext, &fc); err != nil {
			return nil, err
		}
		v, ok := vectors[fc.Description]
		if !ok {
			return nil, fmt.Errorf("no vector for %q", fc.Description)
		}
		return v, nil
	}
}

// snapshotOf builds a snapshot from (id, description) public nodes with the
// matcher's own embedding.
func snapshotOf(m *nearMatcher, nodes ...*locator.ErrorNode) *nearMatchSnapshot {
	return buildNearMatchSnapshot(nodes, m.embedTimed, m.maxEntries)
}

func errNode(id, desc string) *locator.ErrorNode {
	return &locator.ErrorNode{Id: id, ErrorType: "runtime", Description: desc}
}

func submitPublic(t *testing.T, nrv *locator.LocatorSystem, desc string) locator.ErrorSubmitResult {
	t.Helper()
	res, err := nrv.SubmitErrorNode(locator.ErrorSubmission{ErrorType: "runtime", Description: desc, Severity: 2})
	if err != nil {
		t.Fatalf("submit %q: %v", desc, err)
	}
	return res
}

func errorNodeByID(nrv *locator.LocatorSystem, id string) *locator.ErrorNode {
	for _, n := range nrv.GetAllErrorNodes() {
		if n.Id == id {
			return n
		}
	}
	return nil
}

// newLiveRuntime is a DRQ runtime over a real locator and a real clustering
// manager with the deterministic hash embedding (no service), as production
// wires it but hermetic.
func newLiveRuntime(t *testing.T, nrv *locator.LocatorSystem) *drqRuntime {
	t.Helper()
	model := drq.NewEmbeddingModelWithService(drq.BERT_BASE, nil)
	clustering, err := drq.NewDRQClusterManager(model, drq.DefaultSimilarityThreshold, drq.DefaultMaxClusterSize)
	if err != nil {
		t.Fatal(err)
	}
	return &drqRuntime{
		clustering:     clustering,
		clusterManager: drq.NewClusterManager(drq.ClusterDeps{}),
		logger:         zap.NewNop(),
		errorSource:    nrv,
		ingested:       make(map[string]string),
		lastError:      make(map[string]string),
		nearMatch:      newNearMatcher(model.EncodeContext, drq.DefaultSimilarityThreshold),
		publicSource:   nrv,
	}
}

// Hard line (a) + happy path: a public near duplicate of a public node is
// FLAGGED (suspected_duplicate_of, score) and never merged: both nodes exist
// and the earlier node's failure_count is unchanged. No cluster id is set.
func TestNearMatchFlagsPublicNearDuplicateWithoutMerging(t *testing.T) {
	nrv := locator.NewLocatorSystem("p", nil)
	first := submitPublic(t, nrv, "nil pointer in handler")
	idA := first.Node.Id

	m := newNearMatcher(embedByDescription(map[string][]float64{
		"nil pointer in handler":           {1, 0, 0},
		"nil pointer in handler (variant)": {1, 0.1, 0},
	}, nil), drq.DefaultSimilarityThreshold)
	m.snap.Store(snapshotOf(m, first.Node))
	nrv.SetNearMatchHook(m.match)

	res := submitPublic(t, nrv, "nil pointer in handler (variant)")
	if res.Outcome != locator.ErrorOutcomeCreated {
		t.Fatalf("outcome = %q, want created (flag only, never merged)", res.Outcome)
	}
	if res.Node.Id == idA {
		t.Fatal("the near duplicate was merged into the earlier node")
	}
	if res.SuspectedDuplicateOf != idA || res.SuspectedScore < drq.DefaultSimilarityThreshold {
		t.Fatalf("flag = (%q, %v), want (%q, >= %v)", res.SuspectedDuplicateOf, res.SuspectedScore, idA, drq.DefaultSimilarityThreshold)
	}
	if res.Node.GetClusterId() != "" {
		t.Fatalf("cluster id = %q, want none (DRQ clusters depend on private nodes)", res.Node.GetClusterId())
	}
	if n := errorNodeByID(nrv, idA); n == nil || n.FailureCount != 1 {
		t.Fatalf("earlier node changed: %+v", n)
	}
	if got := len(nrv.GetAllErrorNodes()); got != 2 {
		t.Fatalf("nodes = %d, want 2", got)
	}
	view, ok, err := nrv.ErrorNodeDedup(res.Node.Id)
	if err != nil || !ok || view.SuspectedDuplicateOf != idA {
		t.Fatalf("dedup view = %+v ok=%v err=%v", view, ok, err)
	}
}

// Hard line (c): below the threshold nothing is flagged, and the threshold is
// the matcher's configured value, not a constant.
func TestNearMatchRespectsThreshold(t *testing.T) {
	vectors := map[string][]float64{"pub": {1, 0}, "probe": {1, 1}} // cos = 0.7071
	sub := locator.ErrorSubmission{ErrorType: "runtime", Description: "probe"}

	m := newNearMatcher(embedByDescription(vectors, nil), 0.85)
	m.snap.Store(snapshotOf(m, errNode("pub-id", "pub")))
	if _, ok := m.match("", sub); ok {
		t.Fatal("0.71 must not match at threshold 0.85")
	}
	low := newNearMatcher(embedByDescription(vectors, nil), 0.70)
	low.snap.Store(snapshotOf(low, errNode("pub-id", "pub")))
	got, ok := low.match("", sub)
	if !ok || got.NodeID != "pub-id" || got.ClusterID != "" {
		t.Fatalf("0.71 must match at threshold 0.70, got %+v ok=%v", got, ok)
	}
}

// Hard line (c): the runtime takes the threshold from KNIRV_DRQ_SIMILARITY_THRESHOLD,
// default 0.85.
func TestNearMatchThresholdFromConfig(t *testing.T) {
	rt, err := newDRQRuntime(locator.NewLocatorSystem("p", nil), nil, nil, zap.NewNop())
	if err != nil {
		t.Fatalf("newDRQRuntime: %v", err)
	}
	if rt.nearMatch == nil || rt.nearMatch.threshold != drq.DefaultSimilarityThreshold {
		t.Fatalf("default threshold = %+v, want %v", rt.nearMatch, drq.DefaultSimilarityThreshold)
	}
	if rt.publicSource == nil {
		t.Fatal("publicSource not wired")
	}
	t.Setenv(drqSimilarityThresholdEnv, "0.93")
	rt2, err := newDRQRuntime(locator.NewLocatorSystem("p", nil), nil, nil, zap.NewNop())
	if err != nil {
		t.Fatalf("newDRQRuntime: %v", err)
	}
	if rt2.nearMatch.threshold != 0.93 {
		t.Fatalf("configured threshold = %v, want 0.93", rt2.nearMatch.threshold)
	}
}

// Hard line (b), V R1: the flag outcome must not depend on whether a private
// node exists. A private node P is filed FIRST, close to public Q, so DRQ puts
// Q into P's cluster; a later public R close to Q must still be flagged
// exactly as it is when P does not exist (same node, same score, no cluster),
// end to end through the real locator, DRQ ingest and refresh.
func TestNearMatchOutcomeIndependentOfPrivateNodes(t *testing.T) {
	const (
		textP = "connection reset by peer while streaming chunk 41 to replica set alpha"
		textQ = "connection reset by peer while streaming chunk 42 to replica set alpha"
		textR = "connection reset by peer while streaming chunk 43 to replica set alpha"
	)
	run := func(withPrivate bool) (locator.ErrorSubmitResult, string, *nearMatchSnapshot) {
		nrv := locator.NewLocatorSystem("p", nil)
		rt := newLiveRuntime(t, nrv)
		privateID := ""
		if withPrivate {
			res, err := nrv.SubmitErrorNode(locator.ErrorSubmission{ErrorType: "runtime", Description: textP, Owner: "cortex-1", Severity: 2})
			if err != nil {
				t.Fatalf("private submit: %v", err)
			}
			privateID = res.Node.Id
			rt.step(context.Background()) // P is ingested and founds the DRQ cluster first
		}
		submitPublic(t, nrv, textQ)
		rt.step(context.Background())
		nrv.SetNearMatchHook(rt.nearMatch.match)
		return submitPublic(t, nrv, textR), privateID, rt.nearMatch.snap.Load()
	}

	without, _, snapWithout := run(false)
	with, privateID, snapWith := run(true)

	if without.SuspectedDuplicateOf == "" {
		t.Fatalf("control: R must be flagged as a near duplicate of Q without P: %+v", without)
	}
	if with.SuspectedDuplicateOf != without.SuspectedDuplicateOf ||
		with.SuspectedScore != without.SuspectedScore ||
		with.Node.GetClusterId() != without.Node.GetClusterId() ||
		with.Node.Id != without.Node.Id {
		t.Fatalf("a private node changed the flag outcome:\n with P: %+v\n w/o P: %+v", with, without)
	}
	if with.SuspectedDuplicateOf == privateID {
		t.Fatal("the private node was named")
	}
	if !reflect.DeepEqual(snapWith, snapWithout) {
		t.Fatal("a private node changed the snapshot")
	}
	for _, e := range snapWith.entries {
		if e.nodeID == privateID {
			t.Fatal("the private node is in the snapshot")
		}
	}
}

// Hard line (b): with only a private node, the snapshot is empty and a public
// submission with the same text is not flagged.
func TestNearMatchRefreshNeverNamesPrivateNode(t *testing.T) {
	nrv := locator.NewLocatorSystem("p", nil)
	if _, err := nrv.SubmitErrorNode(locator.ErrorSubmission{ErrorType: "runtime", Description: "secret failure in vault adapter", Owner: "cortex-1", Severity: 2}); err != nil {
		t.Fatalf("private submit: %v", err)
	}
	rt := newLiveRuntime(t, nrv)
	rt.step(context.Background())
	if len(rt.ingested) != 1 {
		t.Fatalf("DRQ ingested %d nodes, want the private one", len(rt.ingested))
	}
	if snap := rt.nearMatch.snap.Load(); snap == nil || len(snap.entries) != 0 {
		t.Fatalf("snapshot = %+v, want empty: the only node is private", snap)
	}
	nrv.SetNearMatchHook(rt.nearMatch.match)
	res := submitPublic(t, nrv, "secret failure in vault adapter")
	if res.SuspectedDuplicateOf != "" || res.SuspectedScore != 0 {
		t.Fatalf("a private node leaked into a public reply: %+v", res)
	}
}

// Hard line (d): the snapshot is bounded: at most nearMatchMaxEntries nodes,
// in node-id order.
func TestNearMatchSnapshotIsBounded(t *testing.T) {
	vectors := map[string][]float64{}
	var nodes []*locator.ErrorNode
	for i := 0; i < nearMatchMaxEntries+300; i++ {
		desc := fmt.Sprintf("d%05d", i)
		vectors[desc] = []float64{1, 0}
		nodes = append(nodes, errNode(fmt.Sprintf("n%05d", i), desc))
	}
	m := newNearMatcher(embedByDescription(vectors, nil), 0.85)
	snap := snapshotOf(m, nodes...)
	if len(snap.entries) != nearMatchMaxEntries {
		t.Fatalf("entries = %d, want the cap %d", len(snap.entries), nearMatchMaxEntries)
	}
	if snap.entries[0].nodeID != "n00000" || snap.entries[nearMatchMaxEntries-1].nodeID != fmt.Sprintf("n%05d", nearMatchMaxEntries-1) {
		t.Fatal("snapshot is not taken in node-id order")
	}
}

// Hard line (e): with no hook, and with the hook installed on an empty
// snapshot, every submission result and dedup view is identical to today.
func TestNearMatchEmptyOrNilHookIsTodaysBehaviour(t *testing.T) {
	var calls atomic.Int64
	run := func(install bool) []string {
		nrv := locator.NewLocatorSystem("p", nil)
		if install {
			m := newNearMatcher(embedByDescription(map[string][]float64{}, &calls), drq.DefaultSimilarityThreshold)
			nrv.SetNearMatchHook(m.match)
		}
		subs := []locator.ErrorSubmission{
			{ErrorType: "runtime", Description: "alpha", SubmitterDVEID: "dve-1"},
			{ErrorType: "runtime", Description: "alpha", SubmitterDVEID: "dve-2"},
			{ErrorType: "runtime", Description: "beta"},
			{ErrorType: "runtime", Description: "gamma", Owner: "cortex-1"},
		}
		var out []string
		for _, sub := range subs {
			res, err := nrv.SubmitErrorNode(sub)
			if err != nil {
				t.Fatalf("submit: %v", err)
			}
			view, ok, verr := nrv.ErrorNodeDedup(res.Node.Id)
			out = append(out, fmt.Sprintf("%s|%s|%s|%v|%d|%q|%v|%s|%d|%+v|%v|%v",
				res.Node.Id, res.Outcome, res.OriginatorDVEID, res.CountIncremented, res.DistinctDVECount,
				res.SuspectedDuplicateOf, res.SuspectedScore, res.Node.GetClusterId(), res.Node.FailureCount, view, ok, verr))
		}
		return out
	}
	want := run(false)
	got := run(true)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("hook on an empty snapshot changed behaviour:\n got %v\nwant %v", got, want)
	}
	if calls.Load() != 0 {
		t.Fatalf("embed calls = %d on an empty snapshot, want 0", calls.Load())
	}
}

// Hard line (f): one embedding call per submission, whatever the snapshot
// size; the hook compares only against the snapshot.
func TestNearMatchCostIsOneEmbedPerSubmission(t *testing.T) {
	var calls atomic.Int64
	vectors := map[string][]float64{"probe": {1, 0}}
	var nodes []*locator.ErrorNode
	for i := 0; i < 200; i++ {
		desc := fmt.Sprintf("d%03d", i)
		vectors[desc] = []float64{0, 1}
		nodes = append(nodes, errNode(fmt.Sprintf("n%03d", i), desc))
	}
	m := newNearMatcher(embedByDescription(vectors, &calls), 0.85)
	m.snap.Store(snapshotOf(m, nodes...))
	calls.Store(0)
	for i := 0; i < 5; i++ {
		m.match("", locator.ErrorSubmission{ErrorType: "runtime", Description: "probe"})
	}
	if calls.Load() != 5 {
		t.Fatalf("embed calls = %d for 5 submissions over 200 entries, want 5", calls.Load())
	}
}

// The embedding runs under the locator's errorsMutex: an error or a slow
// service reports no match within the timeout and the submission goes on.
func TestNearMatchEmbedFailureOrTimeoutIsNoMatch(t *testing.T) {
	snap := &nearMatchSnapshot{entries: []nearMatchEntry{{nodeID: "pub", vec: []float64{1, 0}}}}
	sub := locator.ErrorSubmission{ErrorType: "runtime", Description: "probe"}

	failing := newNearMatcher(func(context.Context, []byte) ([]float64, error) { return nil, errors.New("service down") }, 0.85)
	failing.snap.Store(snap)
	if _, ok := failing.match("", sub); ok {
		t.Fatal("an embedding error must be no match")
	}

	slow := newNearMatcher(func(ctx context.Context, _ []byte) ([]float64, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	}, 0.85)
	slow.timeout = 50 * time.Millisecond
	slow.snap.Store(snap)
	done := make(chan bool, 1)
	go func() {
		_, ok := slow.match("", sub)
		done <- ok
	}()
	select {
	case ok := <-done:
		if ok {
			t.Fatal("a timed-out embedding must be no match")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("the hook did not honour its embedding timeout")
	}

	nrv := locator.NewLocatorSystem("p", nil)
	nrv.SetNearMatchHook(slow.match)
	if res := submitPublic(t, nrv, "probe"); res.Outcome != locator.ErrorOutcomeCreated || res.SuspectedDuplicateOf != "" {
		t.Fatalf("submission under a slow embedding = %+v", res)
	}
}

// growingErrorSource hands the loop a growing set of nodes, as a live locator does.
type growingErrorSource struct {
	mu    sync.Mutex
	nodes []*locator.ErrorNode
}

func (g *growingErrorSource) add(n *locator.ErrorNode) {
	g.mu.Lock()
	g.nodes = append(g.nodes, n)
	g.mu.Unlock()
}

func (g *growingErrorSource) GetAllErrorNodes() []*locator.ErrorNode {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]*locator.ErrorNode(nil), g.nodes...)
}

func (g *growingErrorSource) VisibleErrorNodes(locator.ReadGrant) []*locator.ErrorNode {
	return g.GetAllErrorNodes()
}

// Hard line (d): DRQ ticks (ingest + refresh) run concurrently with hook calls
// without a data race (run with -race).
func TestNearMatchRefreshConcurrentWithSubmissions(t *testing.T) {
	src := &growingErrorSource{}
	model := drq.NewEmbeddingModelWithService(drq.BERT_BASE, nil)
	clustering, err := drq.NewDRQClusterManager(model, drq.DefaultSimilarityThreshold, drq.DefaultMaxClusterSize)
	if err != nil {
		t.Fatal(err)
	}
	rt := &drqRuntime{
		clustering:     clustering,
		clusterManager: drq.NewClusterManager(drq.ClusterDeps{}),
		logger:         zap.NewNop(),
		errorSource:    src,
		ingested:       make(map[string]string),
		lastError:      make(map[string]string),
		nearMatch:      newNearMatcher(model.EncodeContext, drq.DefaultSimilarityThreshold),
		publicSource:   src,
	}
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		for i := 0; i < 40; i++ {
			src.add(&locator.ErrorNode{Id: fmt.Sprintf("e%d", i), ErrorType: "runtime", Description: fmt.Sprintf("failure number %d", i%5)})
			rt.step(context.Background())
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < 200; i++ {
			rt.nearMatch.match("", locator.ErrorSubmission{ErrorType: "runtime", Description: fmt.Sprintf("failure number %d", i%5)})
		}
	}()
	wg.Wait()
	if snap := rt.nearMatch.snap.Load(); snap == nil || len(snap.entries) == 0 {
		t.Fatal("the snapshot was never refreshed")
	}
}

// initDRQ installs the hook on the app's locator.
func TestInitDRQWiresNearMatch(t *testing.T) {
	app, err := NewApp(t.TempDir(), 18117, false)
	if err != nil {
		t.Fatalf("NewApp: %v", err)
	}
	if app.drq == nil {
		t.Skipf("DRQ disabled: %s", app.drqDisabledReason)
	}
	if app.drq.nearMatch == nil || app.drq.publicSource == nil {
		t.Fatal("near-match not wired into the DRQ runtime")
	}
	// The hook is installed on the app's own locator: a snapshot naming the
	// first public node makes the second, similar one flagged.
	first := submitPublic(t, app.nrvSystem, "disk full in writer")
	app.drq.nearMatch.embed = embedByDescription(map[string][]float64{
		"disk full in writer":         {1, 0},
		"disk full in writer (retry)": {1, 0},
	}, nil)
	app.drq.nearMatch.snap.Store(snapshotOf(app.drq.nearMatch, first.Node))
	if res := submitPublic(t, app.nrvSystem, "disk full in writer (retry)"); res.SuspectedDuplicateOf != first.Node.Id {
		t.Fatalf("hook not installed on the app locator: %+v", res)
	}
}

// N1: one node whose embed always fails must be skipped, not freeze the
// snapshot; only a run of failures (a dead embedder) aborts the build.
func TestNearMatchOneBadNodeDoesNotFreezeSnapshot(t *testing.T) {
	vectors := map[string][]float64{
		"aaa good":  {1, 0},
		"zzz later": {1, 0},
	}
	nodes := []*locator.ErrorNode{
		errNode("n-a", "aaa good"),
		errNode("n-b", "aaa bad"), // no vector: always fails
		errNode("n-c", "zzz later"),
	}
	m := newNearMatcher(embedByDescription(vectors, nil), 0.85)
	snap := snapshotOf(m, nodes...)
	if snap == nil {
		t.Fatal("snapshot = nil after one bad node; want a snapshot with the bad node skipped")
	}
	if len(snap.entries) != 2 || snap.entries[0].nodeID != "n-a" || snap.entries[1].nodeID != "n-c" {
		t.Fatalf("entries = %+v, want n-a and n-c only", snap.entries)
	}
	// A later near-duplicate of a node sorted before the bad one is still
	// flagged, which is what the first-error abort lost.
	m.snap.Store(snap)
	vectors["aaa good copy"] = []float64{1, 0}
	nm, ok := m.match("", locator.ErrorSubmission{ErrorType: "runtime", Description: "aaa good copy"})
	if !ok || nm.NodeID != "n-a" {
		t.Fatalf("match = %+v, %v; want a flag naming n-a", nm, ok)
	}

	// Three failures in a row mean the embedder is down: abort and keep the
	// previous snapshot.
	down := []*locator.ErrorNode{
		errNode("n-x", "bad 1"), errNode("n-y", "bad 2"), errNode("n-z", "bad 3"),
	}
	if got := snapshotOf(m, down...); got != nil {
		t.Fatalf("snapshot = %+v after %d consecutive failures, want nil", got, nearMatchMaxConsecutiveEmbedErrors)
	}
	if m.snap.Load() != snap {
		t.Fatal("an aborted build replaced the previous snapshot")
	}
}

// Liveness: a hung embedder must not block Status(), which takes rt.mu.
func TestNearMatchRefreshDoesNotBlockStatus(t *testing.T) {
	nrv := locator.NewLocatorSystem("p", nil)
	submitPublic(t, nrv, "boom")
	rt := newLiveRuntime(t, nrv)
	started := make(chan struct{})
	release := make(chan struct{})
	var startedOnce sync.Once
	rt.nearMatch = newNearMatcher(func(context.Context, []byte) ([]float64, error) {
		startedOnce.Do(func() { close(started) })
		<-release
		return nil, errors.New("embedding service down")
	}, drq.DefaultSimilarityThreshold)
	t.Cleanup(func() { close(release) })
	go rt.refreshNearMatch()
	<-started
	done := make(chan struct{})
	go func() { _ = rt.Status(); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Status blocked while the embedder was hung")
	}
}
