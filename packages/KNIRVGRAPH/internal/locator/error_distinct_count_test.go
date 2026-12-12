package locator

import (
	"testing"
	"time"
)

// submitPrivate files the standard failure as a private node of owner.
func submitPrivate(t *testing.T, sys *LocatorSystem, owner, dve string) ErrorSubmitResult {
	t.Helper()
	res, err := sys.SubmitErrorNode(ErrorSubmission{
		ErrorType: "crash", Description: dedupDesc, Severity: 2,
		SubmitterDVEID: dve, Owner: owner, Visibility: VisibilityPrivate,
	})
	if err != nil {
		t.Fatalf("private submit by %q for %q: %v", dve, owner, err)
	}
	return res
}

// E1b: two DVEs on one node report two distinct DVEs and failure_count 2.
func TestDistinctDVECountTwoForTwoDVEs(t *testing.T) {
	setClock(t, time.Unix(1_700_000_000, 0))
	sys := NewLocatorSystem("peer", nil)

	first := submit(t, sys, "dve-a")
	if first.DistinctDVECount != 1 || first.Node.FailureCount != 1 {
		t.Fatalf("originator alone: distinct=%d failure_count=%d, want 1, 1", first.DistinctDVECount, first.Node.FailureCount)
	}
	second := submit(t, sys, "dve-b")
	if second.DistinctDVECount != 2 || second.Node.FailureCount != 2 {
		t.Fatalf("with one witness: distinct=%d failure_count=%d, want 2, 2", second.DistinctDVECount, second.Node.FailureCount)
	}
}

// A repeat by the same DVE does not raise the distinct count, inside the window
// or after it (after the window failure_count rises, distinct does not).
func TestSameDVEWithinWindowDoesNotIncreaseDistinctCount(t *testing.T) {
	clock := setClock(t, time.Unix(1_700_000_000, 0))
	sys := NewLocatorSystem("peer", nil)
	submit(t, sys, "dve-a")

	*clock = clock.Add(time.Hour)
	again := submit(t, sys, "dve-a")
	if again.CountIncremented || again.DistinctDVECount != 1 {
		t.Fatalf("repeat inside window: incremented=%v distinct=%d, want false, 1", again.CountIncremented, again.DistinctDVECount)
	}
	*clock = clock.Add(24 * time.Hour)
	later := submit(t, sys, "dve-a")
	if !later.CountIncremented || later.Node.FailureCount != 2 || later.DistinctDVECount != 1 {
		t.Fatalf("repeat after window: incremented=%v failure_count=%d distinct=%d, want true, 2, 1",
			later.CountIncremented, later.Node.FailureCount, later.DistinctDVECount)
	}
	// A witness who already counted and repeats keeps the stored count.
	submit(t, sys, "dve-b")
	third := submit(t, sys, "dve-b")
	if third.DistinctDVECount != 2 {
		t.Fatalf("after b twice: distinct=%d, want 2", third.DistinctDVECount)
	}
}

// An anonymous submission records no sighting, so it never raises the count.
func TestAnonymousSubmissionNeverRaisesDistinctCount(t *testing.T) {
	setClock(t, time.Unix(1_700_000_000, 0))
	sys := NewLocatorSystem("peer", nil)
	if first := submit(t, sys, ""); first.DistinctDVECount != 0 {
		t.Fatalf("anonymous creator: distinct=%d, want 0", first.DistinctDVECount)
	}
	if again := submit(t, sys, ""); again.DistinctDVECount != 0 {
		t.Fatalf("anonymous repeat: distinct=%d, want 0", again.DistinctDVECount)
	}
	if named := submit(t, sys, "dve-a"); named.DistinctDVECount != 1 {
		t.Fatalf("first named DVE after anonymous ones: distinct=%d, want 1", named.DistinctDVECount)
	}
}

// The count is rebuilt from the stored dedup record after a restart.
func TestDistinctDVECountSurvivesRestart(t *testing.T) {
	clock := setClock(t, time.Unix(1_700_000_000, 0))
	kv := newDedupKV()
	sys := NewLocatorSystem("peer", nil)
	if err := sys.SetErrorNodeStore(kv); err != nil {
		t.Fatal(err)
	}
	submit(t, sys, "dve-a")
	if b := submit(t, sys, "dve-b"); b.DistinctDVECount != 2 {
		t.Fatalf("before restart: distinct=%d, want 2", b.DistinctDVECount)
	}

	reloaded := NewLocatorSystem("peer", nil)
	if err := reloaded.SetErrorNodeStore(kv); err != nil {
		t.Fatal(err)
	}
	*clock = clock.Add(time.Hour)
	again := submit(t, reloaded, "dve-b")
	if again.CountIncremented || again.DistinctDVECount != 2 {
		t.Fatalf("repeat after reload: incremented=%v distinct=%d, want false, 2", again.CountIncremented, again.DistinctDVECount)
	}
	third := submit(t, reloaded, "dve-c")
	if third.DistinctDVECount != 3 {
		t.Fatalf("new DVE after reload: distinct=%d, want 3", third.DistinctDVECount)
	}
}

// Privacy: a private submission's reply carries only the count of its own
// owner's node. DVEs that filed the same failure publicly, or privately for
// another owner, are not in it, and the private DVEs are not in theirs.
func TestPrivateSubmissionDistinctCountIsOwnOnly(t *testing.T) {
	setClock(t, time.Unix(1_700_000_000, 0))
	sys := NewLocatorSystem("peer", nil)

	pubA := submit(t, sys, "dve-pub-1")
	pubB := submit(t, sys, "dve-pub-2")
	if pubB.DistinctDVECount != 2 {
		t.Fatalf("public node: distinct=%d, want 2", pubB.DistinctDVECount)
	}

	own1 := submitPrivate(t, sys, "cortex-a", "dve-priv-1")
	if own1.DistinctDVECount != 1 || own1.Node.Id == pubA.Node.Id {
		t.Fatalf("first private submission: distinct=%d node=%s (public node %s), want 1 on its own node",
			own1.DistinctDVECount, own1.Node.Id, pubA.Node.Id)
	}
	other := submitPrivate(t, sys, "cortex-b", "dve-priv-9")
	if other.DistinctDVECount != 1 || other.Node.Id == own1.Node.Id {
		t.Fatalf("other owner's private submission: distinct=%d node=%s, want 1 on its own node", other.DistinctDVECount, other.Node.Id)
	}
	own2 := submitPrivate(t, sys, "cortex-a", "dve-priv-2")
	if own2.DistinctDVECount != 2 {
		t.Fatalf("second DVE of the same owner: distinct=%d, want 2 (own DVEs only, not 4 or 5)", own2.DistinctDVECount)
	}
	// And a later public sighting does not see the private DVEs.
	pubC := submit(t, sys, "dve-pub-3")
	if pubC.DistinctDVECount != 3 {
		t.Fatalf("public node after private ones: distinct=%d, want 3", pubC.DistinctDVECount)
	}
}

// Q494: a private submission is never near-matched (E2). Even when its text is
// near-identical to an existing PUBLIC node and a hook that always reports that
// node as a match is installed, the private submission (a) never calls the hook
// and is not flagged or clustered, (b) gets a reply with only its own node and
// counts, and (c) leaves the public node's count and dedup view as they were.
//
// Mutation check (run by the V / gate, not by the author): in a scratch copy
// remove "&& vis == VisibilityPublic" from the near-match guard in
// submitErrorLocked. The hook is then called for the private submission,
// namableLocked(public) is true, and assertions (a) (hook calls, SuspectedDuplicateOf,
// ClusterId) and (b) (SuspectedScore) fail.
func TestPrivateSubmissionNeverNearMatched(t *testing.T) {
	setClock(t, time.Unix(1_700_000_000, 0))
	sys := NewLocatorSystem("peer", nil)

	public := submit(t, sys, "dve-pub-1")
	publicID := public.Node.Id
	viewBefore, ok, err := sys.ErrorNodeDedup(publicID)
	if err != nil || !ok {
		t.Fatalf("public dedup view before: ok=%v err=%v", ok, err)
	}
	countBefore := public.Node.FailureCount

	calls := 0
	sys.SetNearMatchHook(func(sig string, sub ErrorSubmission) (NearMatch, bool) {
		calls++
		return NearMatch{NodeID: publicID, ClusterID: "cluster-public", Score: 0.99}, true
	})

	// Control: a PUBLIC near-identical submission does reach the hook and is
	// flagged, so zero calls for the private one below means the skip, not a dead hook.
	ctl, err := sys.SubmitErrorNode(ErrorSubmission{ErrorType: "crash", Description: dedupDesc + " (variant a)", SubmitterDVEID: "dve-pub-2"})
	if err != nil {
		t.Fatal(err)
	}
	if calls != 1 || ctl.SuspectedDuplicateOf != publicID {
		t.Fatalf("control public submission: hook calls=%d suspect=%q, want 1, %s", calls, ctl.SuspectedDuplicateOf, publicID)
	}
	calls = 0

	res, err := sys.SubmitErrorNode(ErrorSubmission{
		ErrorType: "crash", Description: dedupDesc + " (variant b)", Severity: 2,
		SubmitterDVEID: "dve-priv-1", Owner: "cortex-a", Visibility: VisibilityPrivate,
	})
	if err != nil {
		t.Fatal(err)
	}

	// (a) no near match.
	if calls != 0 {
		t.Fatalf("near-match hook was called %d times for a private submission", calls)
	}
	if res.SuspectedDuplicateOf != "" || res.SuspectedScore != 0 || res.Node.ClusterId != "" {
		t.Fatalf("private submission was near-matched: suspect=%q score=%v cluster=%q", res.SuspectedDuplicateOf, res.SuspectedScore, res.Node.ClusterId)
	}
	// (b) the reply is about its own node only.
	if res.Outcome != ErrorOutcomeCreated || res.Node.Id == publicID || res.Node.FailureCount != 1 || res.DistinctDVECount != 1 {
		t.Fatalf("private reply: outcome=%s node=%s (public %s) failure_count=%d distinct=%d, want created, own node, 1, 1",
			res.Outcome, res.Node.Id, publicID, res.Node.FailureCount, res.DistinctDVECount)
	}
	if res.OriginatorDVEID != "dve-priv-1" {
		t.Fatalf("private reply originator = %q, want its own DVE", res.OriginatorDVEID)
	}
	// (c) the public node is untouched.
	viewAfter, ok, err := sys.ErrorNodeDedup(publicID)
	if err != nil || !ok {
		t.Fatalf("public dedup view after: ok=%v err=%v", ok, err)
	}
	if viewAfter != viewBefore {
		t.Fatalf("public dedup view changed by a private submission: before %+v after %+v", viewBefore, viewAfter)
	}
	for _, n := range sys.GetAllErrorNodes() {
		if n.Id == publicID && n.FailureCount != countBefore {
			t.Fatalf("public node failure_count changed from %d to %d", countBefore, n.FailureCount)
		}
	}
}
