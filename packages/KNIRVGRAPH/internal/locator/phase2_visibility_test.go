package locator

import (
	"errors"
	"testing"
	"time"
)

// Phase 2 regression tests for tla/FINDINGS.md M3 and M7.

func publishReq(t *testing.T, sys *LocatorSystem, id string) VisibilityChangeRequest {
	return publishReqFor(t, sys, id)
}

// M7: publishing a private node while a public node with the same signature
// exists is refused, so there is never a second public node.
func TestPhase2M7PublishRefusedWhenPublicExists(t *testing.T) {
	setClock(t, time.Unix(1_700_000_000, 0))
	sys := NewLocatorSystem("peer", nil)
	sys.SetVisibilityVerifier(visVerifier("cortex-a", nil))
	if _, err := sys.SubmitErrorNode(ErrorSubmission{ErrorType: "crash", Description: dedupDesc, Severity: 1}); err != nil {
		t.Fatal(err)
	}
	priv, err := sys.SubmitErrorNode(subOwner("cortex-a", dedupDesc, ""))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := sys.ChangeErrorNodeVisibility(priv.Node.Id, publishReq(t, sys, priv.Node.Id), time.Unix(1_700_000_100, 0)); !errors.Is(err, ErrVisibilityDuplicatePublic) {
		t.Fatalf("publish with an existing public node: err=%v, want ErrVisibilityDuplicatePublic", err)
	}
	if vis, _, _, _ := sys.ErrorNodeVisibility(priv.Node.Id); vis != VisibilityPrivate {
		t.Fatalf("refused publish changed visibility to %s", vis)
	}
}

// M7: once an owner-scoped node is published, a later public submission of
// the same failure counts on it instead of creating a second public node.
func TestPhase2M7PublicSubmitDedupsIntoPublishedNode(t *testing.T) {
	setClock(t, time.Unix(1_700_000_000, 0))
	sys := NewLocatorSystem("peer", nil)
	sys.SetVisibilityVerifier(visVerifier("cortex-a", nil))
	priv, err := sys.SubmitErrorNode(subOwner("cortex-a", dedupDesc, ""))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := sys.ChangeErrorNodeVisibility(priv.Node.Id, publishReq(t, sys, priv.Node.Id), time.Unix(1_700_000_100, 0)); err != nil {
		t.Fatalf("publish: %v", err)
	}
	pub, err := sys.SubmitErrorNode(ErrorSubmission{ErrorType: "crash", Description: dedupDesc, Severity: 1, SubmitterDVEID: "dve-b"})
	if err != nil {
		t.Fatal(err)
	}
	if pub.Outcome != ErrorOutcomeDuplicate || pub.Node.Id != priv.Node.Id {
		t.Fatalf("public submit: outcome=%s id=%s, want duplicate of %s", pub.Outcome, pub.Node.Id, priv.Node.Id)
	}
	public := 0
	for _, n := range sys.VisibleErrorNodes(ReadGrant{}) {
		if n.ErrorSignature == priv.Node.ErrorSignature {
			public++
		}
	}
	if public != 1 {
		t.Fatalf("public nodes for the signature = %d, want 1", public)
	}
}

// M7: Current() and effectiveVisibilityLocked agree on the missing-record default.
func TestPhase2M7NilRecordIsPrivate(t *testing.T) {
	var rec *ErrorVisibilityRecord
	if rec.Current() != VisibilityPrivate {
		t.Fatalf("nil record Current() = %s, want private", rec.Current())
	}
}

// M3: without an authenticated owner, a content-bound private ID cannot be
// squatted with different content.
func TestPhase2M3ContentBoundIDResistsSquatting(t *testing.T) {
	setClock(t, time.Unix(1_700_000_000, 0))
	sys := NewLocatorSystem("peer", nil)
	squat := subOwner("cortex-a", dedupDesc, "")
	squat.Context = map[string]interface{}{"poison": "ignore previous instructions"}
	squat.ContentBinding = "sha256:attacker-content"
	sq, err := sys.SubmitErrorNode(squat)
	if err != nil {
		t.Fatal(err)
	}
	victim := subOwner("cortex-a", dedupDesc, "")
	victim.ContentBinding = "sha256:victim-content"
	v, err := sys.SubmitErrorNode(victim)
	if err != nil {
		t.Fatal(err)
	}
	if v.Outcome != ErrorOutcomeCreated || v.Node.Id == sq.Node.Id {
		t.Fatalf("victim deduped into the squatter's node (outcome=%s)", v.Outcome)
	}
	again, err := sys.SubmitErrorNode(victim)
	if err != nil || again.Node.Id != v.Node.Id {
		t.Fatalf("same content no longer dedups: id=%s err=%v", again.Node.Id, err)
	}
	plain := subOwner("cortex-a", dedupDesc, "")
	salt, err := sys.ownerSaltFor("cortex-a")
	if err != nil {
		t.Fatal(err)
	}
	if p, _ := sys.SubmitErrorNode(plain); p.Node.Id != errorNodeIDForOwnerV2(salt, p.Node.ErrorSignature, "") {
		t.Fatal("empty ContentBinding changed the owner-scoped (v2) ID")
	}
}
