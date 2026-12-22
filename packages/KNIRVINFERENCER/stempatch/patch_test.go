package stempatch

import (
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/guiperry/knirv-inference-go/stemrelease"
)

var t0 = time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)

var stem = stemrelease.Principal{StemID: "stem-a", Level: stemrelease.Known}

// rec is a test owner log. fail makes every Append fail.
type rec struct {
	entries []stemrelease.LogEntry
	fail    bool
}

func (r *rec) Append(e stemrelease.LogEntry) error {
	if r.fail {
		return errors.New("log down")
	}
	r.entries = append(r.entries, e)
	return nil
}

func (r *rec) outcomes() []string {
	var out []string
	for _, e := range r.entries {
		out = append(out, e.Outcome)
	}
	return out
}

type fx struct {
	e         *Engine
	log       *rec
	pending   *MemoryStore
	queued    *MemoryStore
	writer    *MemoryWriter
	unlocked  bool
	verifyErr error
	ownerErr  error
}

func newFx(t *testing.T) *fx {
	t.Helper()
	f := &fx{log: &rec{}, pending: NewMemoryStore(), queued: NewMemoryStore(), writer: &MemoryWriter{}}
	f.e = &Engine{
		VerifyPatch: func(_ [32]byte, _ []byte) error { return f.verifyErr },
		VerifyOwner: func(_ [32]byte, _ []byte) error { return f.ownerErr },
		Log:         f.log,
		Pending:     f.pending,
		Queued:      f.queued,
		Writer:      f.writer,
		Unlocked:    func() bool { return f.unlocked },
		Now:         func() time.Time { return t0 },
	}
	return f
}

func autoFields() map[string][]byte {
	return map[string][]byte{"theme": []byte("dark")}
}

func mkPatch(id string, fields map[string][]byte) Patch {
	return Patch{
		PatchID:    id,
		StemID:     "stem-a",
		CortexID:   "cortex-1",
		ProposedAt: t0,
		Fields:     fields,
		Signature:  []byte("sig"),
	}
}

func TestAutoApproveListIsExact(t *testing.T) {
	want := []string{"display_name", "avatar", "theme", "locale", "timezone", "notification_preferences"}
	if !reflect.DeepEqual(AutoApproveFields, want) {
		t.Fatalf("auto-approve list changed: got %v", AutoApproveFields)
	}
}

func TestEveryOtherFieldNeedsOwner(t *testing.T) {
	sensitive := []string{
		"grants", "trust_level", "device_keys", "identity_id", "stem_id", "cortex_id",
		"payment_address", "capabilities", "owner_id", "policy_preferences_json", "unknown_field",
	}
	for _, name := range sensitive {
		if AutoApprovable(map[string][]byte{name: []byte("x")}) {
			t.Errorf("field %q must need owner approval", name)
		}
		if AutoApprovable(map[string][]byte{"theme": []byte("x"), name: []byte("x")}) {
			t.Errorf("mixed patch with %q must need owner approval", name)
		}
	}
	if AutoApprovable(map[string][]byte{}) {
		t.Error("empty patch must not be auto-approvable")
	}
}

func TestAutoApprovedAppliesWhenUnlocked(t *testing.T) {
	f := newFx(t)
	f.unlocked = true
	dec, err := f.e.Propose(mkPatch("p1", autoFields()), stem)
	if err != nil || dec != DecisionApplied {
		t.Fatalf("got (%q, %v), want applied", dec, err)
	}
	if n := len(f.writer.Written()); n != 1 {
		t.Fatalf("writes = %d, want 1", n)
	}
	if len(f.queued.List()) != 0 || len(f.pending.List()) != 0 {
		t.Fatal("applied patch must not stay queued or pending")
	}
}

func TestAutoApprovedQueuesWhileLockedThenFlushesOnce(t *testing.T) {
	f := newFx(t)
	if dec, err := f.e.Propose(mkPatch("p1", autoFields()), stem); err != nil || dec != DecisionQueued {
		t.Fatalf("got (%q, %v), want queued", dec, err)
	}
	if _, err := f.e.Propose(mkPatch("p2", autoFields()), stem); err != nil {
		t.Fatal(err)
	}
	if n, err := f.e.Flush(); err != nil || n != 0 {
		t.Fatalf("flush while locked = (%d, %v), want (0, nil)", n, err)
	}
	if len(f.writer.Written()) != 0 {
		t.Fatal("no write while locked")
	}
	f.unlocked = true
	if n, err := f.e.Flush(); err != nil || n != 2 {
		t.Fatalf("flush = (%d, %v), want (2, nil)", n, err)
	}
	if n, _ := f.e.Flush(); n != 0 {
		t.Fatalf("second flush applied %d, want 0", n)
	}
	w := f.writer.Written()
	if len(w) != 2 || w[0].PatchID != "p1" || w[1].PatchID != "p2" {
		t.Fatalf("writes out of order or wrong: %v", w)
	}
}

func TestNonAutoFieldWaitsForOwner(t *testing.T) {
	f := newFx(t)
	f.unlocked = true
	dec, err := f.e.Propose(mkPatch("p1", map[string][]byte{"grants": []byte("x")}), stem)
	if err != nil || dec != DecisionPendingOwner {
		t.Fatalf("got (%q, %v), want pending_owner", dec, err)
	}
	if _, ok := f.pending.Get("p1"); !ok {
		t.Fatal("patch must be pending")
	}
	if len(f.writer.Written()) != 0 {
		t.Fatal("no write before owner approval")
	}
}

func TestOwnerApprovalGatesApply(t *testing.T) {
	f := newFx(t)
	f.unlocked = true
	if _, err := f.e.Propose(mkPatch("p1", map[string][]byte{"grants": []byte("x")}), stem); err != nil {
		t.Fatal(err)
	}
	f.ownerErr = errors.New("bad approval")
	if _, err := f.e.ApproveOwner("p1", []byte("x")); !errors.Is(err, ErrOwnerApproval) {
		t.Fatalf("bad approval: got %v, want ErrOwnerApproval", err)
	}
	if _, ok := f.pending.Get("p1"); !ok {
		t.Fatal("refused approval must keep the patch pending")
	}
	if _, err := f.e.ApproveOwner("p1", nil); !errors.Is(err, ErrOwnerApproval) {
		t.Fatalf("missing approval: got %v, want ErrOwnerApproval", err)
	}
	f.ownerErr = nil
	if dec, err := f.e.ApproveOwner("p1", []byte("ok")); err != nil || dec != DecisionApplied {
		t.Fatalf("good approval: got (%q, %v), want applied", dec, err)
	}
	if len(f.writer.Written()) != 1 || len(f.pending.List()) != 0 {
		t.Fatal("approved patch must be written once and leave pending")
	}
}

func TestOwnerApprovalWhileLockedQueues(t *testing.T) {
	f := newFx(t)
	if _, err := f.e.Propose(mkPatch("p1", map[string][]byte{"grants": []byte("x")}), stem); err != nil {
		t.Fatal(err)
	}
	if dec, err := f.e.ApproveOwner("p1", []byte("ok")); err != nil || dec != DecisionQueued {
		t.Fatalf("got (%q, %v), want queued", dec, err)
	}
	if len(f.queued.List()) != 1 || len(f.writer.Written()) != 0 {
		t.Fatal("approved while locked must queue, not write")
	}
}

func TestBadSignatureRefused(t *testing.T) {
	f := newFx(t)
	f.verifyErr = errors.New("bad sig")
	f.unlocked = true
	_, err := f.e.Propose(mkPatch("p1", autoFields()), stem)
	if !errors.Is(err, ErrPatchSignature) {
		t.Fatalf("got %v, want ErrPatchSignature", err)
	}
	if len(f.writer.Written()) != 0 || len(f.queued.List()) != 0 || len(f.pending.List()) != 0 {
		t.Fatal("refused patch must change nothing")
	}
	if got := f.log.outcomes(); len(got) != 1 || got[0] != OutcomeRefused {
		t.Fatalf("log = %v, want one refused entry", got)
	}
}

func TestEmptySignatureRefused(t *testing.T) {
	f := newFx(t)
	p := mkPatch("p1", autoFields())
	p.Signature = nil
	if _, err := f.e.Propose(p, stem); !errors.Is(err, ErrPatchSignature) {
		t.Fatalf("got %v, want ErrPatchSignature", err)
	}
}

func TestStemAndLevelChecks(t *testing.T) {
	f := newFx(t)
	other := mkPatch("p1", autoFields())
	other.StemID = "stem-b"
	if _, err := f.e.Propose(other, stem); !errors.Is(err, ErrPatchStem) {
		t.Fatalf("other stem: got %v, want ErrPatchStem", err)
	}
	low := stemrelease.Principal{StemID: "stem-a", Level: stemrelease.Untrusted}
	if _, err := f.e.Propose(mkPatch("p2", autoFields()), low); !errors.Is(err, ErrPatchLevel) {
		t.Fatalf("untrusted: got %v, want ErrPatchLevel", err)
	}
	noCortex := mkPatch("p3", autoFields())
	noCortex.CortexID = ""
	if _, err := f.e.Propose(noCortex, stem); !errors.Is(err, ErrPatchCortex) {
		t.Fatalf("no cortex: got %v, want ErrPatchCortex", err)
	}
	if _, err := f.e.Propose(mkPatch("p4", map[string][]byte{"": []byte("x")}), stem); !errors.Is(err, ErrPatchEmpty) {
		t.Fatalf("unnamed field: got %v, want ErrPatchEmpty", err)
	}
}

func TestLogFailureBlocksEverything(t *testing.T) {
	f := newFx(t)
	f.unlocked = true
	f.log.fail = true
	if _, err := f.e.Propose(mkPatch("p1", autoFields()), stem); !errors.Is(err, ErrLogFailed) {
		t.Fatalf("got %v, want ErrLogFailed", err)
	}
	f.verifyErr = errors.New("bad sig")
	if _, err := f.e.Propose(mkPatch("p2", autoFields()), stem); !errors.Is(err, ErrLogFailed) {
		t.Fatalf("refusal with log down: got %v, want ErrLogFailed", err)
	}
	if len(f.writer.Written()) != 0 || len(f.queued.List()) != 0 || len(f.pending.List()) != 0 {
		t.Fatal("log failure must change nothing")
	}
}

func TestWriteFailureLoggedRefusedAndNotStored(t *testing.T) {
	f := newFx(t)
	f.unlocked = true
	f.writer.FailNext = true
	if _, err := f.e.Propose(mkPatch("p1", autoFields()), stem); !errors.Is(err, ErrWriteFailed) {
		t.Fatalf("got %v, want ErrWriteFailed", err)
	}
	if len(f.writer.Written()) != 0 || len(f.queued.List()) != 0 {
		t.Fatal("failed write must not be stored as done or queued")
	}
	got := f.log.outcomes()
	if len(got) != 2 || got[0] != OutcomeApplied || got[1] != OutcomeRefused {
		t.Fatalf("log = %v, want [applied refused]", got)
	}
}

func TestFlushStopsAtFirstFailureKeepsOrder(t *testing.T) {
	f := newFx(t)
	if _, err := f.e.Propose(mkPatch("p1", autoFields()), stem); err != nil {
		t.Fatal(err)
	}
	if _, err := f.e.Propose(mkPatch("p2", autoFields()), stem); err != nil {
		t.Fatal(err)
	}
	f.unlocked = true
	f.writer.FailNext = true
	if n, err := f.e.Flush(); !errors.Is(err, ErrWriteFailed) || n != 0 {
		t.Fatalf("flush = (%d, %v), want (0, ErrWriteFailed)", n, err)
	}
	if got := f.queued.List(); len(got) != 2 || got[0].PatchID != "p1" {
		t.Fatalf("queue after failure = %v, want p1,p2 kept in order", got)
	}
	if n, err := f.e.Flush(); err != nil || n != 2 {
		t.Fatalf("retry flush = (%d, %v), want (2, nil)", n, err)
	}
}

func TestDuplicateQueuedIDRefused(t *testing.T) {
	f := newFx(t)
	if _, err := f.e.Propose(mkPatch("p1", autoFields()), stem); err != nil {
		t.Fatal(err)
	}
	if _, err := f.e.Propose(mkPatch("p1", autoFields()), stem); !errors.Is(err, ErrStore) {
		t.Fatalf("duplicate: got %v, want ErrStore", err)
	}
}

func TestNotPendingAndNotConfigured(t *testing.T) {
	f := newFx(t)
	if _, err := f.e.ApproveOwner("nope", []byte("ok")); !errors.Is(err, ErrNotPending) {
		t.Fatalf("got %v, want ErrNotPending", err)
	}
	var none *Engine
	if _, err := none.Propose(mkPatch("p1", autoFields()), stem); !errors.Is(err, ErrNotConfigured) {
		t.Fatalf("nil engine: got %v, want ErrNotConfigured", err)
	}
	if _, err := (&Engine{}).Flush(); !errors.Is(err, ErrNotConfigured) {
		t.Fatalf("empty engine: got %v, want ErrNotConfigured", err)
	}
}

func TestDigestIsStableAndCoversContent(t *testing.T) {
	a := mkPatch("p1", map[string][]byte{"theme": []byte("dark"), "locale": []byte("en")})
	b := mkPatch("p1", map[string][]byte{"locale": []byte("en"), "theme": []byte("dark")})
	if a.Digest() != b.Digest() {
		t.Fatal("same content must give the same digest")
	}
	changed := mkPatch("p1", map[string][]byte{"theme": []byte("light"), "locale": []byte("en")})
	if a.Digest() == changed.Digest() {
		t.Fatal("changed value must change the digest")
	}
	other := mkPatch("p1", map[string][]byte{"theme": []byte("dark"), "locale": []byte("en")})
	other.CortexID = "cortex-2"
	if a.Digest() == other.Digest() {
		t.Fatal("changed cortex must change the digest")
	}
	x := mkPatch("p1", map[string][]byte{"ab": []byte("c")})
	y := mkPatch("p1", map[string][]byte{"a": []byte("bc")})
	if x.Digest() == y.Digest() {
		t.Fatal("length prefix must separate field boundaries")
	}
}
