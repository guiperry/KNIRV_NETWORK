package locator

import (
	"testing"
	"time"
)

// Y3 regression (scratch r3). An owned private node whose visibility sidecar
// row is missing must fail closed to private on the hook path and on the read
// paths. A legacy public node with no sidecar must stay public.

// Y3 probe case: the near-match hook must not name an owned node whose sidecar is gone.
func TestY3OwnedNodeMissingSidecarNotNamed(t *testing.T) {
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
	delete(kv.rows, errorVisibilityKeyPrefix+priv.Node.Id)

	reloaded := NewLocatorSystem("peer", nil)
	if err := reloaded.SetErrorNodeStore(kv); err != nil {
		t.Fatal(err)
	}
	reloaded.SetNearMatchHook(func(string, ErrorSubmission) (NearMatch, bool) {
		return NearMatch{NodeID: priv.Node.Id, ClusterID: "cluster-secret", Score: 0.99}, true
	})
	probe, err := reloaded.SubmitErrorNode(ErrorSubmission{ErrorType: "crash", Description: hookDescProbe, Severity: 2})
	if err != nil {
		t.Fatal(err)
	}
	if probe.SuspectedDuplicateOf != "" || probe.SuspectedScore != 0 {
		t.Fatalf("owned node with missing sidecar was named: %q", probe.SuspectedDuplicateOf)
	}
	if probe.Node.ClusterId != "" {
		t.Fatalf("cluster of owned node with missing sidecar leaked: %q", probe.Node.ClusterId)
	}
}

// Y3 read path: a grant-less listing must not show an owned node whose sidecar is gone.
func TestY3OwnedNodeMissingSidecarNotListed(t *testing.T) {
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
	delete(kv.rows, errorVisibilityKeyPrefix+priv.Node.Id)

	reloaded := NewLocatorSystem("peer", nil)
	if err := reloaded.SetErrorNodeStore(kv); err != nil {
		t.Fatal(err)
	}
	for _, n := range reloaded.VisibleErrorNodes(ReadGrant{}) {
		if n.Id == priv.Node.Id {
			t.Fatalf("owned node with missing sidecar listed to a grant-less reader")
		}
	}
	vis, owner, ok, err := reloaded.ErrorNodeVisibility(priv.Node.Id)
	if err != nil || !ok {
		t.Fatalf("visibility read: ok=%v err=%v", ok, err)
	}
	if vis != VisibilityPrivate {
		t.Fatalf("owned node with missing sidecar reads as %q, want private", vis)
	}
	if owner != "" {
		t.Fatalf("owner invented for node with missing sidecar: %q", owner)
	}
}

// Y3 vector path: the vector filter must drop a vector for an owned node whose sidecar is gone.
func TestY3OwnedNodeMissingSidecarVectorDropped(t *testing.T) {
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
	delete(kv.rows, errorVisibilityKeyPrefix+priv.Node.Id)

	reloaded := NewLocatorSystem("peer", nil)
	if err := reloaded.SetErrorNodeStore(kv); err != nil {
		t.Fatal(err)
	}
	vec := &ResolutionLocator{ID: "v-y3", Metadata: map[string]interface{}{"node_type": "error", "error_id": priv.Node.Id}}
	if got := reloaded.VisibleVectors([]*ResolutionLocator{vec}, ReadGrant{}); len(got) != 0 {
		t.Fatalf("vector of owned node with missing sidecar passed the filter to a grant-less reader")
	}
	if got := reloaded.VisibleVectors([]*ResolutionLocator{vec}, ReadGrant{NodeIDs: []string{priv.Node.Id}}); len(got) != 1 {
		t.Fatalf("grant naming the node did not pass its vector: got %d", len(got))
	}
}

// Y3 positive control: a grant naming the owned node still lists it, so the
// fail-closed rule does not hide a node from its granted reader.
func TestY3OwnedNodeMissingSidecarVisibleToNodeGrant(t *testing.T) {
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
	delete(kv.rows, errorVisibilityKeyPrefix+priv.Node.Id)

	reloaded := NewLocatorSystem("peer", nil)
	if err := reloaded.SetErrorNodeStore(kv); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, n := range reloaded.VisibleErrorNodes(ReadGrant{NodeIDs: []string{priv.Node.Id}}) {
		if n.Id == priv.Node.Id {
			found = true
		}
	}
	if !found {
		t.Fatalf("node grant did not list owned node with missing sidecar")
	}
}

// Q413 flip (scratch r4): a legacy public node whose sidecar row is missing is
// now PRIVATE on every read path. It is not listed to a grant-less reader, not
// named by the hook, and reads as private.
func TestLegacyPublicNodeMissingSidecarIsPrivate(t *testing.T) {
	setClock(t, time.Unix(1_700_000_000, 0))
	kv := newDedupKV()
	sys := NewLocatorSystem("peer", nil)
	if err := sys.SetErrorNodeStore(kv); err != nil {
		t.Fatal(err)
	}
	pub, err := sys.SubmitErrorNode(ErrorSubmission{ErrorType: "crash", Description: hookDescPublic, Severity: 2})
	if err != nil {
		t.Fatal(err)
	}
	delete(kv.rows, errorVisibilityKeyPrefix+pub.Node.Id)

	reloaded := NewLocatorSystem("peer", nil)
	if err := reloaded.SetErrorNodeStore(kv); err != nil {
		t.Fatal(err)
	}
	for _, n := range reloaded.VisibleErrorNodes(ReadGrant{}) {
		if n.Id == pub.Node.Id {
			t.Fatalf("legacy node with missing sidecar listed to a grant-less reader")
		}
	}
	vis, _, ok, err := reloaded.ErrorNodeVisibility(pub.Node.Id)
	if err != nil || !ok || vis != VisibilityPrivate {
		t.Fatalf("legacy node with missing sidecar reads as %q ok=%v err=%v, want private", vis, ok, err)
	}
	vec := &ResolutionLocator{ID: "v-legacy", Metadata: map[string]interface{}{"node_type": "error", "error_id": pub.Node.Id}}
	if got := reloaded.VisibleVectors([]*ResolutionLocator{vec}, ReadGrant{}); len(got) != 0 {
		t.Fatalf("vector of legacy node with missing sidecar passed the filter to a grant-less reader")
	}
	reloaded.SetNearMatchHook(func(string, ErrorSubmission) (NearMatch, bool) {
		return NearMatch{NodeID: pub.Node.Id, ClusterID: "cluster-legacy", Score: 0.8}, true
	})
	probe, err := reloaded.SubmitErrorNode(ErrorSubmission{ErrorType: "crash", Description: hookDescProbe, Severity: 2})
	if err != nil {
		t.Fatal(err)
	}
	if probe.SuspectedDuplicateOf != "" || probe.Node.ClusterId != "" {
		t.Fatalf("legacy node with missing sidecar was named: suspected=%q cluster=%q", probe.SuspectedDuplicateOf, probe.Node.ClusterId)
	}
}
