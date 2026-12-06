package locator

import (
	"bytes"
	"log"
	"strings"
	"testing"
	"time"
)

// Scratch r4 tests for Q413 and the NearMatchFunc contract.

// Positive control: a node with an explicit public sidecar row stays public. It
// is listed to a grant-less reader, reads as public, and is named by the hook.
// This must pass on both r3 and r4.
func TestExplicitPublicRowStaysPublicListedAndNamed(t *testing.T) {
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
	if _, ok := kv.rows[errorVisibilityKeyPrefix+pub.Node.Id]; !ok {
		t.Fatal("setup: explicit public row was not written")
	}

	reloaded := NewLocatorSystem("peer", nil)
	if err := reloaded.SetErrorNodeStore(kv); err != nil {
		t.Fatal(err)
	}
	listed := false
	for _, n := range reloaded.VisibleErrorNodes(ReadGrant{}) {
		if n.Id == pub.Node.Id {
			listed = true
		}
	}
	if !listed {
		t.Fatalf("explicit public node is not listed to a grant-less reader")
	}
	vis, _, ok, err := reloaded.ErrorNodeVisibility(pub.Node.Id)
	if err != nil || !ok || vis != VisibilityPublic {
		t.Fatalf("explicit public node reads as %q ok=%v err=%v, want public", vis, ok, err)
	}
	reloaded.SetNearMatchHook(func(string, ErrorSubmission) (NearMatch, bool) {
		return NearMatch{NodeID: pub.Node.Id, ClusterID: "cluster-public", Score: 0.8}, true
	})
	probe, err := reloaded.SubmitErrorNode(ErrorSubmission{ErrorType: "crash", Description: hookDescProbe, Severity: 2})
	if err != nil {
		t.Fatal(err)
	}
	if probe.SuspectedDuplicateOf != pub.Node.Id {
		t.Fatalf("explicit public node was not named: got %q", probe.SuspectedDuplicateOf)
	}
}

// Q413 contract guard (scratch r4): the hook's log output must contain no
// private node data. The log is captured across a private owned node, a legacy
// node with a missing row, and a near-match probe. The hook logs what it is
// given and returns the private node. This passes on r3 too: r3 already logs no
// node data, so this is a contract guard, not a regression proof.
func TestNearMatchHookLogHasNoPrivateNodeData(t *testing.T) {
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
	legacy, err := sys.SubmitErrorNode(ErrorSubmission{ErrorType: "crash", Description: hookDescPublic, Severity: 2})
	if err != nil {
		t.Fatal(err)
	}
	delete(kv.rows, errorVisibilityKeyPrefix+legacy.Node.Id)

	reloaded := NewLocatorSystem("peer", nil)
	if err := reloaded.SetErrorNodeStore(kv); err != nil {
		t.Fatal(err)
	}

	var buf bytes.Buffer
	prev := log.Writer()
	log.SetOutput(&buf)
	defer log.SetOutput(prev)

	reloaded.SetNearMatchHook(func(sig string, sub ErrorSubmission) (NearMatch, bool) {
		log.Printf("near-match hook: probe signature=%s", sig)
		return NearMatch{NodeID: priv.Node.Id, ClusterID: "cluster-secret", Score: 0.99}, true
	})
	if _, err := reloaded.SubmitErrorNode(ErrorSubmission{ErrorType: "crash", Description: hookDescProbe, Severity: 2}); err != nil {
		t.Fatal(err)
	}
	reloaded.SetNearMatchHook(func(sig string, sub ErrorSubmission) (NearMatch, bool) {
		log.Printf("near-match hook: probe signature=%s", sig)
		return NearMatch{NodeID: legacy.Node.Id, ClusterID: "cluster-legacy", Score: 0.8}, true
	})
	if _, err := reloaded.SubmitErrorNode(ErrorSubmission{ErrorType: "crash", Description: "third probe text", Severity: 2}); err != nil {
		t.Fatal(err)
	}

	out := buf.String()
	forbidden := []string{
		priv.Node.Id, legacy.Node.Id,
		hookDescA, "cluster-secret", "cluster-legacy",
		ErrorSignature("crash", hookDescA),
		ErrorSignature("crash", hookDescPublic),
	}
	for _, f := range forbidden {
		if f != "" && strings.Contains(out, f) {
			t.Fatalf("hook log output contains private node data %q:\n%s", f, out)
		}
	}
}
