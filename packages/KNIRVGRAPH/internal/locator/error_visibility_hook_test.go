package locator

import (
	"testing"
	"time"
)

// Round 2 regression tests for F1: the near-match hook must never name a
// private node to a submitter who holds no grant. The hook is a test stub here;
// production leaves it nil.

const hookDescA = "a private error node text"
const hookDescProbe = "a different probe text"
const hookDescPublic = "a public error node text"

// F1 regression: the hook names a private node; a public submission must not learn it.
func TestNearMatchHookNeverNamesPrivateNodeToPublicSubmitter(t *testing.T) {
	setClock(t, time.Unix(1_700_000_000, 0))
	sys := NewLocatorSystem("peer", nil)
	priv, err := sys.SubmitErrorNode(subOwner("cortex-a", hookDescA, ""))
	if err != nil {
		t.Fatal(err)
	}
	if vis, _, _, _ := sys.ErrorNodeVisibility(priv.Node.Id); vis != VisibilityPrivate {
		t.Fatalf("setup: node is %s, want private", vis)
	}
	sys.SetNearMatchHook(func(sig string, sub ErrorSubmission) (NearMatch, bool) {
		return NearMatch{NodeID: priv.Node.Id, ClusterID: "cluster-secret", Score: 0.99}, true
	})

	probe, err := sys.SubmitErrorNode(ErrorSubmission{ErrorType: "crash", Description: hookDescProbe, Severity: 2})
	if err != nil {
		t.Fatal(err)
	}
	if probe.SuspectedDuplicateOf != "" || probe.SuspectedScore != 0 {
		t.Fatalf("public submitter was named a private node: SuspectedDuplicateOf=%q score=%v", probe.SuspectedDuplicateOf, probe.SuspectedScore)
	}
	if probe.Node.ClusterId != "" {
		t.Fatalf("private node's cluster leaked to public submitter: ClusterId=%q", probe.Node.ClusterId)
	}
	view, ok, err := sys.ErrorNodeDedup(probe.Node.Id)
	if err != nil || !ok {
		t.Fatalf("dedup read: ok=%v err=%v", ok, err)
	}
	if view.SuspectedDuplicateOf != "" {
		t.Fatalf("stored dedup record names private node %q", view.SuspectedDuplicateOf)
	}
}

// Positive control: the same hook may still name a public node, so the fix is not over-broad.
func TestNearMatchHookStillNamesPublicNode(t *testing.T) {
	setClock(t, time.Unix(1_700_000_000, 0))
	sys := NewLocatorSystem("peer", nil)
	pub, err := sys.SubmitErrorNode(ErrorSubmission{ErrorType: "crash", Description: hookDescPublic, Severity: 2})
	if err != nil {
		t.Fatal(err)
	}
	sys.SetNearMatchHook(func(sig string, sub ErrorSubmission) (NearMatch, bool) {
		return NearMatch{NodeID: pub.Node.Id, ClusterID: "cluster-public", Score: 0.8}, true
	})
	probe, err := sys.SubmitErrorNode(ErrorSubmission{ErrorType: "crash", Description: hookDescProbe, Severity: 2})
	if err != nil {
		t.Fatal(err)
	}
	if probe.SuspectedDuplicateOf != pub.Node.Id || probe.Node.ClusterId != "cluster-public" {
		t.Fatalf("public near match dropped: suspected=%q cluster=%q", probe.SuspectedDuplicateOf, probe.Node.ClusterId)
	}
}

// Fail closed: a private node whose visibility record cannot be read is not named.
func TestNearMatchHookFailsClosedOnVisibilityReadFailure(t *testing.T) {
	setClock(t, time.Unix(1_700_000_000, 0))
	kv := newDedupKV()
	sys := NewLocatorSystem("peer", nil)
	if err := sys.SetErrorNodeStore(kv); err != nil {
		t.Fatal(err)
	}
	priv, err := sys.SubmitErrorNode(subOwner("cortex-a", hookDescA, ""))
	if err != nil {
		t.Fatal(err)
	}

	reloaded := NewLocatorSystem("peer", nil)
	if err := reloaded.SetErrorNodeStore(visGetFailKV{kv}); err != nil {
		t.Fatal(err)
	}
	reloaded.SetNearMatchHook(func(sig string, sub ErrorSubmission) (NearMatch, bool) {
		return NearMatch{NodeID: priv.Node.Id, ClusterID: "cluster-secret", Score: 0.99}, true
	})
	probe, err := reloaded.SubmitErrorNode(ErrorSubmission{ErrorType: "crash", Description: hookDescProbe, Severity: 2})
	if err != nil {
		t.Fatal(err)
	}
	if probe.SuspectedDuplicateOf != "" || probe.Node.ClusterId != "" {
		t.Fatalf("node with unreadable visibility was named: suspected=%q cluster=%q", probe.SuspectedDuplicateOf, probe.Node.ClusterId)
	}
}
