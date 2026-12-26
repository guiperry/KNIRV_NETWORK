package locator

// T-241 U2: per-owner dedup salt and node ID v2 (DESIGN_T241_VISIBILITY §3).

import (
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/KNIRV/KNIRV_NETWORK/KNIRVGRAPH/internal/storage"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// saltKV fails reads or writes of owner salts only, or stores a bad salt.
type saltKV struct {
	*dedupKV
	failGet bool
	failPut bool
}

func (k *saltKV) Get(key []byte) ([]byte, error) {
	if k.failGet && strings.HasPrefix(string(key), errorOwnerSaltKeyPrefix) {
		return nil, errors.New("injected salt read failure")
	}
	return k.dedupKV.Get(key)
}

func (k *saltKV) Put(key, value []byte) error {
	if k.failPut && strings.HasPrefix(string(key), errorOwnerSaltKeyPrefix) {
		return errors.New("injected salt write failure")
	}
	return k.dedupKV.Put(key, value)
}

func saltSystem(t *testing.T, kv ErrorNodeKV) *LocatorSystem {
	t.Helper()
	sys := NewLocatorSystem("peer", nil)
	if kv != nil {
		if err := sys.SetErrorNodeStore(kv); err != nil {
			t.Fatal(err)
		}
	}
	return sys
}

func saltRowCount(kv *dedupKV) int {
	kv.mu.Lock()
	defer kv.mu.Unlock()
	n := 0
	for k := range kv.rows {
		if strings.HasPrefix(k, errorOwnerSaltKeyPrefix) {
			n++
		}
	}
	return n
}

// The private ID is the salted v2 ID: not the v1 owner ID and not the public
// ID, so knowing owner + failure text does not give the node ID.
func TestOwnerSaltIDNotComputableFromOwner(t *testing.T) {
	setClock(t, time.Unix(1_700_000_000, 0))
	sys := saltSystem(t, newDedupKV())
	res, err := sys.SubmitErrorNode(subOwner("cortex-a", dedupDesc, ""))
	if err != nil {
		t.Fatal(err)
	}
	sig := res.Node.ErrorSignature
	if res.Node.Id == errorNodeIDForOwner("cortex-a", sig) {
		t.Fatal("private ID is still the predictable v1 owner ID")
	}
	if res.Node.Id == errorNodeIDForSignature(sig) {
		t.Fatal("private ID is the public ID")
	}
	salt, err := sys.ownerSaltFor("cortex-a")
	if err != nil {
		t.Fatal(err)
	}
	if len(salt) != errorOwnerSaltBytes {
		t.Fatalf("salt has %d bytes, want %d", len(salt), errorOwnerSaltBytes)
	}
	if want := errorNodeIDForOwnerV2(salt, sig, ""); res.Node.Id != want {
		t.Fatalf("private ID = %s, want the salted v2 ID %s", res.Node.Id, want)
	}
}

// The same owner dedupes into one node, also after a restart (the salt is
// read back from the store); the salt row is keyed by sha256(owner) only.
func TestOwnerSaltSameOwnerDedupesAcrossRestart(t *testing.T) {
	setClock(t, time.Unix(1_700_000_000, 0))
	kv := newDedupKV()
	sys := saltSystem(t, kv)
	first, err := sys.SubmitErrorNode(subOwner("cortex-a", dedupDesc, ""))
	if err != nil {
		t.Fatal(err)
	}
	again, err := sys.SubmitErrorNode(subOwner("cortex-a", dedupDesc, ""))
	if err != nil || again.Outcome != ErrorOutcomeDuplicate || again.Node.Id != first.Node.Id {
		t.Fatalf("same owner did not dedupe: outcome=%s err=%v", again.Outcome, err)
	}
	row, err := kv.Get([]byte(errorOwnerSaltKeyPrefix + ownerDigest("cortex-a")))
	if err != nil || len(row) != errorOwnerSaltBytes {
		t.Fatalf("salt row not stored under the owner digest: %d bytes, err=%v", len(row), err)
	}
	for k := range kv.rows {
		if strings.HasPrefix(k, errorOwnerSaltKeyPrefix) && strings.Contains(k, "cortex-a") {
			t.Fatalf("salt key carries the raw owner: %s", k)
		}
	}
	reloaded := saltSystem(t, kv)
	after, err := reloaded.SubmitErrorNode(subOwner("cortex-a", dedupDesc, ""))
	if err != nil || after.Outcome != ErrorOutcomeDuplicate || after.Node.Id != first.Node.Id {
		t.Fatalf("restart split dedup: outcome=%s id=%s want %s err=%v", after.Outcome, after.Node.Id, first.Node.Id, err)
	}
	if n := saltRowCount(kv); n != 1 {
		t.Fatalf("restart wrote a new salt: %d salt rows, want 1", n)
	}
}

// Another owner gets its own salt and its own node.
func TestOwnerSaltCrossOwnerSeparate(t *testing.T) {
	setClock(t, time.Unix(1_700_000_000, 0))
	sys := saltSystem(t, newDedupKV())
	a, err := sys.SubmitErrorNode(subOwner("cortex-a", dedupDesc, ""))
	if err != nil {
		t.Fatal(err)
	}
	b, err := sys.SubmitErrorNode(subOwner("cortex-b", dedupDesc, ""))
	if err != nil {
		t.Fatal(err)
	}
	if b.Outcome != ErrorOutcomeCreated || b.Node.Id == a.Node.Id {
		t.Fatalf("cross-owner dedup hit: outcome=%s", b.Outcome)
	}
	sa, _ := sys.ownerSaltFor("cortex-a")
	sb, _ := sys.ownerSaltFor("cortex-b")
	if string(sa) == string(sb) {
		t.Fatal("two owners share one salt")
	}
}

// Any salt failure refuses the private submission: nothing is written and the
// predictable v1 ID is never created.
func TestOwnerSaltFailureRefusesPrivateSubmission(t *testing.T) {
	setClock(t, time.Unix(1_700_000_000, 0))
	cases := map[string]func(kv *dedupKV) ErrorNodeKV{
		"salt read failure":  func(kv *dedupKV) ErrorNodeKV { return &saltKV{dedupKV: kv, failGet: true} },
		"salt write failure": func(kv *dedupKV) ErrorNodeKV { return &saltKV{dedupKV: kv, failPut: true} },
		"stored salt wrong length": func(kv *dedupKV) ErrorNodeKV {
			kv.rows[errorOwnerSaltKeyPrefix+ownerDigest("cortex-a")] = make([]byte, errorOwnerSaltBytes-1)
			return kv
		},
	}
	for name, mk := range cases {
		t.Run(name, func(t *testing.T) {
			kv := newDedupKV()
			sys := saltSystem(t, mk(kv))
			_, err := sys.SubmitErrorNode(subOwner("cortex-a", dedupDesc, ""))
			if !errors.Is(err, ErrOwnerSaltUnavailable) {
				t.Fatalf("%s: err=%v, want ErrOwnerSaltUnavailable", name, err)
			}
			if n := len(sys.GetAllErrorNodes()); n != 0 {
				t.Fatalf("%s: %d nodes stored after a salt failure", name, n)
			}
			v1 := errorNodeIDForOwner("cortex-a", ErrorSignature("crash", dedupDesc))
			if _, err := kv.Get([]byte(errorNodeKeyPrefix + v1)); err == nil {
				t.Fatalf("%s: fell back to the v1 ID", name)
			}
		})
	}
	// A public submission needs no salt and is unaffected.
	sys := saltSystem(t, &saltKV{dedupKV: newDedupKV(), failGet: true, failPut: true})
	if _, err := sys.SubmitErrorNode(ErrorSubmission{ErrorType: "crash", Description: dedupDesc, Severity: 2}); err != nil {
		t.Fatalf("public submission refused by the salt path: %v", err)
	}
}

// A failed salt write caches nothing: the next attempt makes and stores a salt.
func TestOwnerSaltFailureCachesNothing(t *testing.T) {
	setClock(t, time.Unix(1_700_000_000, 0))
	kv := &saltKV{dedupKV: newDedupKV(), failPut: true}
	sys := saltSystem(t, kv)
	if _, err := sys.SubmitErrorNode(subOwner("cortex-a", dedupDesc, "")); !errors.Is(err, ErrOwnerSaltUnavailable) {
		t.Fatalf("err=%v, want ErrOwnerSaltUnavailable", err)
	}
	kv.failPut = false
	res, err := sys.SubmitErrorNode(subOwner("cortex-a", dedupDesc, ""))
	if err != nil || res.Outcome != ErrorOutcomeCreated {
		t.Fatalf("retry after the store recovered: outcome=%s err=%v", res.Outcome, err)
	}
	stored, err := kv.dedupKV.Get([]byte(errorOwnerSaltKeyPrefix + ownerDigest("cortex-a")))
	if err != nil {
		t.Fatalf("salt not stored after recovery: %v", err)
	}
	if want := errorNodeIDForOwnerV2(stored, res.Node.ErrorSignature, ""); res.Node.Id != want {
		t.Fatal("node ID is not keyed by the stored salt (an unstored salt was cached)")
	}
}

type shortReader struct{}

func (shortReader) Read(p []byte) (int, error) { return 0, errors.New("injected entropy failure") }

// No entropy, no salt, no private node (memory-only locator too).
func TestOwnerSaltEntropyFailureRefuses(t *testing.T) {
	setClock(t, time.Unix(1_700_000_000, 0))
	orig := ownerSaltRand
	ownerSaltRand = shortReader{}
	t.Cleanup(func() { ownerSaltRand = orig })
	sys := saltSystem(t, nil)
	if _, err := sys.SubmitErrorNode(subOwner("cortex-a", dedupDesc, "")); !errors.Is(err, ErrOwnerSaltUnavailable) {
		t.Fatalf("err=%v, want ErrOwnerSaltUnavailable", err)
	}
	if n := len(sys.GetAllErrorNodes()); n != 0 {
		t.Fatalf("%d nodes stored without a salt", n)
	}
}

// The dedup record of a v2 node carries owner_digest and id_scheme, never the
// raw owner.
func TestDedupRecordV2HasDigestNotOwner(t *testing.T) {
	setClock(t, time.Unix(1_700_000_000, 0))
	kv := newDedupKV()
	sys := saltSystem(t, kv)
	res, err := sys.SubmitErrorNode(subOwner("cortex-a", dedupDesc, ""))
	if err != nil {
		t.Fatal(err)
	}
	raw, err := kv.Get([]byte(errorDedupKeyPrefix + res.Node.Id))
	if err != nil {
		t.Fatal(err)
	}
	var rec errorDedupRecord
	if err := json.Unmarshal(raw, &rec); err != nil {
		t.Fatal(err)
	}
	if rec.OwnerDigest != ownerDigest("cortex-a") || rec.IDScheme != ErrorIDSchemeV2 {
		t.Fatalf("dedup record owner_digest=%q id_scheme=%q", rec.OwnerDigest, rec.IDScheme)
	}
	if strings.Contains(string(raw), "cortex-a") {
		t.Fatalf("dedup record carries the raw owner: %s", raw)
	}
}

// legacyPrivateNode stores a node the way the v1 code did: at id, with a
// visibility record naming owner.
func legacyPrivateNode(t *testing.T, sys *LocatorSystem, id, owner string) {
	t.Helper()
	sub := subOwner(owner, dedupDesc, "")
	cand := &ErrorNode{
		Id: id, ErrorType: sub.ErrorType, ErrorSignature: ErrorSignature(sub.ErrorType, sub.Description),
		Description: sub.Description, Severity: 2, FailureCount: 1, Timestamp: timestamppb.New(time.Unix(1_700_000_000, 0)),
	}
	if _, created, err := sys.submitErrorLocked(sub, cand, errorSightingNow(), VisibilityPrivate, ""); err != nil || !created {
		t.Fatalf("seed legacy node: created=%v err=%v", created, err)
	}
}

// Transition (§3.5): an existing v1 node of the SAME owner is reused.
func TestLegacyV1NodeSameOwnerDedupes(t *testing.T) {
	setClock(t, time.Unix(1_700_000_000, 0))
	sys := saltSystem(t, newDedupKV())
	v1 := errorNodeIDForOwner("cortex-a", ErrorSignature("crash", dedupDesc))
	legacyPrivateNode(t, sys, v1, "cortex-a")
	res, err := sys.SubmitErrorNode(subOwner("cortex-a", dedupDesc, ""))
	if err != nil {
		t.Fatal(err)
	}
	if res.Outcome != ErrorOutcomeDuplicate || res.Node.Id != v1 {
		t.Fatalf("same-owner v1 node not reused: outcome=%s id=%s want %s", res.Outcome, res.Node.Id, v1)
	}
	if n := len(sys.GetAllErrorNodes()); n != 1 {
		t.Fatalf("%d nodes, want the one legacy node", n)
	}
}

// A node at the submitter's v1 ID whose record names ANOTHER owner is never
// used: the submitter gets its own v2 node.
func TestLegacyV1NodeOtherOwnerNotUsed(t *testing.T) {
	setClock(t, time.Unix(1_700_000_000, 0))
	sys := saltSystem(t, newDedupKV())
	v1b := errorNodeIDForOwner("cortex-b", ErrorSignature("crash", dedupDesc))
	legacyPrivateNode(t, sys, v1b, "cortex-a") // a squat at cortex-b's v1 ID
	res, err := sys.SubmitErrorNode(subOwner("cortex-b", dedupDesc, ""))
	if err != nil {
		t.Fatal(err)
	}
	if res.Outcome != ErrorOutcomeCreated || res.Node.Id == v1b {
		t.Fatalf("another owner's v1 node was used: outcome=%s id=%s", res.Outcome, res.Node.Id)
	}
}

// An unreadable record on the legacy node fails the submission closed.
func TestLegacyV1LookupUnreadableFailsClosed(t *testing.T) {
	setClock(t, time.Unix(1_700_000_000, 0))
	kv := newDedupKV()
	sys := saltSystem(t, kv)
	v1 := errorNodeIDForOwner("cortex-a", ErrorSignature("crash", dedupDesc))
	legacyPrivateNode(t, sys, v1, "cortex-a")
	reloaded := saltSystem(t, visGetFailKV{kv})
	if _, err := reloaded.SubmitErrorNode(subOwner("cortex-a", dedupDesc, "")); err == nil {
		t.Fatal("legacy lookup with an unreadable visibility record did not fail closed")
	}
	if n := len(reloaded.GetAllErrorNodes()); n != 1 {
		t.Fatalf("%d nodes after a refused submission, want the one legacy node", n)
	}
}

// barrierKV makes the first-use race deterministic under a 2 s arrival bound,
// without touching production code. Each owner-salt read first performs the real
// read (which finds no salt), then waits until a second reader has also read, or
// 2 s pass. The 16 goroutines arrive in microseconds, so the bound is only a
// backstop. Without the salt lock two readers both see "no salt" before either
// writes, so they make two salts. With the lock the second reader only runs after
// the first has written, so it finds the salt and the wait just times out once.
type barrierKV struct {
	*dedupKV
	mu      sync.Mutex
	reads   int
	ready   chan struct{}
	readyOK sync.Once
}

func newBarrierKV() *barrierKV {
	return &barrierKV{dedupKV: newDedupKV(), ready: make(chan struct{})}
}

func (k *barrierKV) Get(key []byte) ([]byte, error) {
	v, err := k.dedupKV.Get(key)
	if strings.HasPrefix(string(key), errorOwnerSaltKeyPrefix) && errors.Is(err, storage.ErrNotFound) {
		k.mu.Lock()
		k.reads++
		if k.reads == 2 {
			k.readyOK.Do(func() { close(k.ready) })
		}
		k.mu.Unlock()
		select {
		case <-k.ready:
		case <-time.After(2 * time.Second):
		}
	}
	return v, err
}

// Concurrent first submissions of one owner make exactly one salt and one node.
func TestOwnerSaltConcurrentFirstUse(t *testing.T) {
	setClock(t, time.Unix(1_700_000_000, 0))
	kv := newBarrierKV()
	sys := saltSystem(t, kv)
	var wg sync.WaitGroup
	ids := make([]string, 16)
	errs := make([]error, 16)
	for i := range ids {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			res, err := sys.SubmitErrorNode(subOwner("cortex-a", dedupDesc, ""))
			errs[i] = err
			if err == nil {
				ids[i] = res.Node.Id
			}
		}(i)
	}
	wg.Wait()
	for i := range ids {
		if errs[i] != nil || ids[i] != ids[0] {
			t.Fatalf("concurrent first use split the owner: id[%d]=%s id[0]=%s err=%v", i, ids[i], ids[0], errs[i])
		}
	}
	if n := saltRowCount(kv.dedupKV); n != 1 {
		t.Fatalf("%d salt rows after concurrent first use, want 1", n)
	}
}
