package locator

import (
	"errors"
	"strings"
	"testing"
	"time"
)

// visVerifier accepts only the literal signature "good" from signerOK over the payload.
// It also records the payload it was asked to check.
func visVerifier(signerOK string, seen *[]byte) VisibilityVerifier {
	return func(signer string, payload []byte, sig string) error {
		if seen != nil {
			*seen = append([]byte(nil), payload...)
		}
		if signer != signerOK || sig != "good" {
			return errors.New("bad signature")
		}
		return nil
	}
}

func subOwner(owner, desc string, vis Visibility) ErrorSubmission {
	return ErrorSubmission{ErrorType: "crash", Description: desc, Severity: 2, Owner: owner, Visibility: vis}
}

func visIDs(nodes []*ErrorNode) map[string]bool {
	out := map[string]bool{}
	for _, n := range nodes {
		out[n.Id] = true
	}
	return out
}

// Default private for Cortex-owned nodes; explicit values are honoured; bad input refused.
func TestVisibilityDefaults(t *testing.T) {
	setClock(t, time.Unix(1_700_000_000, 0))
	sys := NewLocatorSystem("peer", nil)

	owned, err := sys.SubmitErrorNode(subOwner("cortex-a", "owned failure", ""))
	if err != nil {
		t.Fatal(err)
	}
	if vis, owner, ok, err := sys.ErrorNodeVisibility(owned.Node.Id); err != nil || !ok || vis != VisibilityPrivate || owner != "cortex-a" {
		t.Fatalf("owned default: vis=%s owner=%q ok=%v err=%v, want private/cortex-a", vis, owner, ok, err)
	}

	pub, err := sys.SubmitErrorNode(subOwner("cortex-a", "explicit public", VisibilityPublic))
	if err != nil {
		t.Fatal(err)
	}
	if vis, _, _, _ := sys.ErrorNodeVisibility(pub.Node.Id); vis != VisibilityPublic {
		t.Fatalf("explicit public: vis=%s", vis)
	}

	unowned, err := sys.SubmitErrorNode(ErrorSubmission{ErrorType: "crash", Description: "no owner", Severity: 1})
	if err != nil {
		t.Fatal(err)
	}
	if vis, _, _, _ := sys.ErrorNodeVisibility(unowned.Node.Id); vis != VisibilityPublic {
		t.Fatalf("unowned default: vis=%s, want public (no owner, legacy behaviour)", vis)
	}

	if _, err := sys.SubmitErrorNode(subOwner("", "private without owner", VisibilityPrivate)); !errors.Is(err, ErrPrivateNeedsOwner) {
		t.Fatalf("private without owner: err=%v, want ErrPrivateNeedsOwner", err)
	}
	if _, err := sys.SubmitErrorNode(subOwner("cortex-a", "bad vis", Visibility("secret"))); !errors.Is(err, ErrInvalidVisibility) {
		t.Fatalf("bad visibility: err=%v, want ErrInvalidVisibility", err)
	}
	if _, err := sys.SubmitErrorNode(subOwner("bad owner!", "bad owner", "")); !errors.Is(err, ErrInvalidOwner) {
		t.Fatalf("bad owner: err=%v, want ErrInvalidOwner", err)
	}
}

// A private node is never returned without a grant; a public node is open to all.
func TestPrivateNodeNotReturnedWithoutGrant(t *testing.T) {
	setClock(t, time.Unix(1_700_000_000, 0))
	sys := NewLocatorSystem("peer", nil)
	priv, _ := sys.SubmitErrorNode(subOwner("cortex-a", "secret crash", ""))
	pub, _ := sys.SubmitErrorNode(subOwner("cortex-a", "open crash", VisibilityPublic))

	got := visIDs(sys.VisibleErrorNodes(ReadGrant{}))
	if got[priv.Node.Id] {
		t.Fatal("private node returned to a caller with no grant")
	}
	if !got[pub.Node.Id] {
		t.Fatal("public node not returned")
	}
	if !visIDs(sys.VisibleErrorNodes(ReadGrant{NodeIDs: []string{priv.Node.Id}}))[priv.Node.Id] {
		t.Fatal("private node not returned to a grant that names its ID")
	}
	if !visIDs(sys.VisibleErrorNodes(ReadGrant{Types: []string{"error"}}))[priv.Node.Id] {
		t.Fatal("private node not returned to a grant that names the error type")
	}
	if visIDs(sys.VisibleErrorNodes(ReadGrant{NodeIDs: []string{"someone-else"}, Types: []string{"skill"}}))[priv.Node.Id] {
		t.Fatal("private node returned to a grant that names neither its ID nor its type")
	}
	// The internal read path still sees everything.
	if len(sys.GetAllErrorNodes()) != 2 {
		t.Fatal("internal GetAllErrorNodes lost a node")
	}
}

// A dedup probe from another Cortex gets no hit for a private node.
func TestDedupProbeFromOtherCortexNoHitForPrivate(t *testing.T) {
	setClock(t, time.Unix(1_700_000_000, 0))
	sys := NewLocatorSystem("peer", nil)
	a, _ := sys.SubmitErrorNode(subOwner("cortex-a", dedupDesc, ""))

	b, err := sys.SubmitErrorNode(subOwner("cortex-b", dedupDesc, ""))
	if err != nil {
		t.Fatal(err)
	}
	if b.Outcome != ErrorOutcomeCreated || b.Node.Id == a.Node.Id {
		t.Fatalf("cortex-b probe: outcome=%s same-id=%v, want a fresh node", b.Outcome, b.Node.Id == a.Node.Id)
	}
	unowned, _ := sys.SubmitErrorNode(ErrorSubmission{ErrorType: "crash", Description: dedupDesc, Severity: 2})
	if unowned.Outcome != ErrorOutcomeCreated || unowned.Node.Id == a.Node.Id {
		t.Fatalf("unowned probe hit a private node: outcome=%s", unowned.Outcome)
	}
	// The owner's own repeat still dedupes to its node.
	again, _ := sys.SubmitErrorNode(subOwner("cortex-a", dedupDesc, ""))
	if again.Outcome != ErrorOutcomeDuplicate || again.Node.Id != a.Node.Id {
		t.Fatalf("owner repeat: outcome=%s, want duplicate of its own node", again.Outcome)
	}
	if n := len(sys.GetAllErrorNodes()); n != 3 {
		t.Fatalf("node count = %d, want 3 (one per scope)", n)
	}
}

// Changing visibility keeps the old record and appends a signed change.
func TestChangeVisibilityAppendsSignedRecord(t *testing.T) {
	setClock(t, time.Unix(1_700_000_000, 0))
	sys := NewLocatorSystem("peer", nil)
	var seen []byte
	sys.SetVisibilityVerifier(visVerifier("cortex-a", &seen))
	priv, _ := sys.SubmitErrorNode(subOwner("cortex-a", dedupDesc, ""))
	before := priv.Node.Description

	newVis, err := sys.ChangeErrorNodeVisibility(priv.Node.Id, publishReqFor(t, sys, priv.Node.Id), time.Unix(1_700_000_500, 0))
	if err != nil || newVis != VisibilityPublic {
		t.Fatalf("widen: vis=%s err=%v", newVis, err)
	}
	if !visIDs(sys.VisibleErrorNodes(ReadGrant{}))[priv.Node.Id] {
		t.Fatal("widened node not visible to a caller with no grant")
	}
	if priv.Node.Description != before {
		t.Fatal("node record was rewritten by a visibility change")
	}
	rec, _ := sys.errorVisibilityLocked(priv.Node.Id)
	if len(rec.Changes) != 1 || len(rec.entries) != 1 {
		t.Fatalf("history = %d base + %d chain entries, want 1 + 1 (creation kept, change appended)", len(rec.Changes), len(rec.entries))
	}
	if rec.Changes[0].To != VisibilityPrivate || rec.Changes[0].Seq != 0 {
		t.Fatalf("creation record altered: %+v", rec.Changes[0])
	}
	ch := rec.entries[0]
	if ch.Seq != 1 || ch.To != VisibilityPublic || ch.From != VisibilityPrivate || ch.Signature != "good" || ch.Signer != "cortex-a" || ch.Ack != PublishAck || ch.PrevHash != rec.baseHash() || ch.EntryHash == "" {
		t.Fatalf("change record wrong: %+v", ch)
	}
	if !strings.Contains(string(seen), `"node_id":"`+priv.Node.Id+`"`) || !strings.Contains(string(seen), errorVisibilityChangeDomain) || !strings.Contains(string(seen), `"ack":"`+PublishAck+`"`) {
		t.Fatalf("signed payload does not bind node, domain and ack: %s", seen)
	}
}

// Visibility changes are refused unless owner-signed, in sequence, and valid.
func TestChangeVisibilityRefusals(t *testing.T) {
	setClock(t, time.Unix(1_700_000_000, 0))
	sys := NewLocatorSystem("peer", nil)
	priv, _ := sys.SubmitErrorNode(subOwner("cortex-a", dedupDesc, ""))
	id := priv.Node.Id
	ok := publishReqFor(t, sys, id)

	if _, err := sys.ChangeErrorNodeVisibility(id, ok, time.Unix(1, 0)); !errors.Is(err, ErrVisibilityNoVerifier) {
		t.Fatalf("no verifier: err=%v, want ErrVisibilityNoVerifier (fail closed)", err)
	}
	sys.SetVisibilityVerifier(visVerifier("cortex-a", nil))

	wrongSigner := ok
	wrongSigner.Signer = "cortex-b"
	if _, err := sys.ChangeErrorNodeVisibility(id, wrongSigner, time.Unix(1, 0)); !errors.Is(err, ErrVisibilityNotOwner) {
		t.Fatalf("wrong signer: err=%v, want ErrVisibilityNotOwner", err)
	}
	badSig := ok
	badSig.Signature = "forged"
	if _, err := sys.ChangeErrorNodeVisibility(id, badSig, time.Unix(1, 0)); !errors.Is(err, ErrVisibilityUnsigned) {
		t.Fatalf("bad signature: err=%v, want ErrVisibilityUnsigned", err)
	}
	stale := ok
	stale.Seq = 5
	if _, err := sys.ChangeErrorNodeVisibility(id, stale, time.Unix(1, 0)); !errors.Is(err, ErrVisibilityStale) {
		t.Fatalf("bad seq: err=%v, want ErrVisibilityStale", err)
	}
	wrongPrev := ok
	wrongPrev.PrevHash = strings.Repeat("0", 64)
	if _, err := sys.ChangeErrorNodeVisibility(id, wrongPrev, time.Unix(1, 0)); !errors.Is(err, ErrVisibilityStale) {
		t.Fatalf("wrong prev_hash: err=%v, want ErrVisibilityStale", err)
	}
	noop := ok
	noop.To = VisibilityPrivate
	noop.From = VisibilityPrivate
	if _, err := sys.ChangeErrorNodeVisibility(id, noop, time.Unix(1, 0)); !errors.Is(err, ErrVisibilityNoChange) {
		t.Fatalf("no-op: err=%v, want ErrVisibilityNoChange", err)
	}
	if vis, _, _, _ := sys.ErrorNodeVisibility(id); vis != VisibilityPrivate {
		t.Fatalf("refused changes altered visibility to %s", vis)
	}

	// Widen, then try to replay the same signed change and to narrow it again.
	if _, err := sys.ChangeErrorNodeVisibility(id, ok, time.Unix(1, 0)); err != nil {
		t.Fatalf("widen: %v", err)
	}
	if _, err := sys.ChangeErrorNodeVisibility(id, ok, time.Unix(2, 0)); !errors.Is(err, ErrVisibilityStale) {
		t.Fatalf("replay of a used change: err=%v, want ErrVisibilityStale", err)
	}
	narrow := VisibilityChangeRequest{Seq: 2, From: VisibilityPublic, To: VisibilityPrivate, Signer: "cortex-a", Signature: "good"}
	if _, err := sys.ChangeErrorNodeVisibility(id, narrow, time.Unix(3, 0)); !errors.Is(err, ErrVisibilityPublicPermanent) {
		t.Fatalf("public-to-private: err=%v, want ErrVisibilityPublicPermanent (OQ-23 = A)", err)
	}
}

// A legacy node with no recorded owner cannot have its visibility changed.
func TestLegacyNodeCannotChangeVisibility(t *testing.T) {
	setClock(t, time.Unix(1_700_000_000, 0))
	sys := NewLocatorSystem("peer", nil)
	sys.SetVisibilityVerifier(visVerifier("cortex-a", nil))
	legacy, _ := sys.SubmitErrorNode(ErrorSubmission{ErrorType: "crash", Description: dedupDesc, Severity: 2})
	_, err := sys.ChangeErrorNodeVisibility(legacy.Node.Id, VisibilityChangeRequest{
		Seq: 1, From: VisibilityPublic, To: VisibilityPrivate, Signer: "cortex-a", Signature: "good",
	}, time.Unix(1, 0))
	if !errors.Is(err, ErrVisibilityNotOwner) {
		t.Fatalf("legacy change: err=%v, want ErrVisibilityNotOwner", err)
	}
}

// Visibility and the private scope survive a restart.
func TestPrivateVisibilitySurvivesRestart(t *testing.T) {
	setClock(t, time.Unix(1_700_000_000, 0))
	kv := newDedupKV()
	sys := NewLocatorSystem("peer", nil)
	if err := sys.SetErrorNodeStore(kv); err != nil {
		t.Fatal(err)
	}
	priv, _ := sys.SubmitErrorNode(subOwner("cortex-a", dedupDesc, ""))

	reloaded := NewLocatorSystem("peer", nil)
	if err := reloaded.SetErrorNodeStore(kv); err != nil {
		t.Fatal(err)
	}
	if visIDs(reloaded.VisibleErrorNodes(ReadGrant{}))[priv.Node.Id] {
		t.Fatal("private node visible after restart with no grant")
	}
	if vis, owner, _, _ := reloaded.ErrorNodeVisibility(priv.Node.Id); vis != VisibilityPrivate || owner != "cortex-a" {
		t.Fatalf("after restart: vis=%s owner=%q", vis, owner)
	}
}

// A failed visibility write creates no node: a private node never exists without its record.
func TestFailedVisibilityPersistCreatesNoNode(t *testing.T) {
	setClock(t, time.Unix(1_700_000_000, 0))
	kv := newDedupKV()
	kv.failPutAfter = 2 // the owner salt (T-241 U2) and the dedup record go through; the visibility record fails
	sys := NewLocatorSystem("peer", nil)
	if err := sys.SetErrorNodeStore(kv); err != nil {
		t.Fatal(err)
	}
	if _, err := sys.SubmitErrorNode(subOwner("cortex-a", dedupDesc, "")); err == nil {
		t.Fatal("submission succeeded though the visibility write failed")
	}
	if n := len(sys.GetAllErrorNodes()); n != 0 {
		t.Fatalf("node count = %d after failed write, want 0", n)
	}
}

// visGetFailKV fails reads of visibility records, to check the read path fails closed.
type visGetFailKV struct{ *dedupKV }

func (k visGetFailKV) Get(key []byte) ([]byte, error) {
	if strings.HasPrefix(string(key), errorVisibilityKeyPrefix) {
		return nil, errors.New("injected read failure")
	}
	return k.dedupKV.Get(key)
}

func TestVisibilityReadFailureFailsClosed(t *testing.T) {
	setClock(t, time.Unix(1_700_000_000, 0))
	kv := newDedupKV()
	sys := NewLocatorSystem("peer", nil)
	if err := sys.SetErrorNodeStore(kv); err != nil {
		t.Fatal(err)
	}
	priv, _ := sys.SubmitErrorNode(subOwner("cortex-a", dedupDesc, ""))

	reloaded := NewLocatorSystem("peer", nil)
	if err := reloaded.SetErrorNodeStore(visGetFailKV{kv}); err != nil {
		t.Fatal(err)
	}
	if visIDs(reloaded.VisibleErrorNodes(ReadGrant{}))[priv.Node.Id] {
		t.Fatal("node returned although its visibility record could not be read")
	}
}

// The vector index is filtered for non-internal readers: no vector for a private node leaks.
func TestVisibleVectorsHidePrivateNodes(t *testing.T) {
	setClock(t, time.Unix(1_700_000_000, 0))
	sys := NewLocatorSystem("peer", nil)
	priv, _ := sys.SubmitErrorNode(subOwner("cortex-a", "private vector probe", ""))
	pub, _ := sys.SubmitErrorNode(subOwner("cortex-a", "public vector probe", VisibilityPublic))

	all := sys.GetAllVectors()
	foundPriv, foundPub := false, false
	for _, v := range all {
		if v.Metadata["error_id"] == priv.Node.Id {
			foundPriv = true
		}
		if v.Metadata["error_id"] == pub.Node.Id {
			foundPub = true
		}
	}
	if !foundPriv || !foundPub {
		t.Fatalf("setup: vectors for nodes missing (priv=%v pub=%v)", foundPriv, foundPub)
	}
	for _, v := range sys.VisibleVectors(all, ReadGrant{}) {
		if v.Metadata["error_id"] == priv.Node.Id {
			t.Fatal("vector for a private node returned to a caller with no grant")
		}
	}
	kept := false
	for _, v := range sys.VisibleVectors(all, ReadGrant{}) {
		if v.Metadata["error_id"] == pub.Node.Id {
			kept = true
		}
	}
	if !kept {
		t.Fatal("vector for a public node dropped")
	}
}

// The signed payload is stable for the same change.
func TestVisibilityPayloadDeterministic(t *testing.T) {
	a, err := VisibilityChangePayload("n1", 1, VisibilityPrivate, VisibilityPublic, "cortex-a", "h0", PublishAck)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := VisibilityChangePayload("n1", 1, VisibilityPrivate, VisibilityPublic, "cortex-a", "h0", PublishAck)
	c, _ := VisibilityChangePayload("n1", 2, VisibilityPrivate, VisibilityPublic, "cortex-a", "h0", PublishAck)
	d, _ := VisibilityChangePayload("n1", 1, VisibilityPrivate, VisibilityPublic, "cortex-a", "h1", PublishAck)
	if string(a) != string(b) {
		t.Fatal("payload not deterministic")
	}
	if string(a) == string(c) {
		t.Fatal("payload does not bind the sequence number")
	}
	if string(a) == string(d) {
		t.Fatal("payload does not bind the previous entry hash")
	}
}

// visPutFailKV fails only writes of visibility records, so a node write that
// lands without its record is caught.
type visPutFailKV struct{ *dedupKV }

func (k visPutFailKV) Put(key, value []byte) error {
	if strings.HasPrefix(string(key), errorVisibilityKeyPrefix) {
		return errors.New("injected visibility write failure")
	}
	return k.dedupKV.Put(key, value)
}

// A private node is never written without its visibility record.
func TestNodeNeverStoredWithoutVisibilityRecord(t *testing.T) {
	setClock(t, time.Unix(1_700_000_000, 0))
	kv := newDedupKV()
	sys := NewLocatorSystem("peer", nil)
	if err := sys.SetErrorNodeStore(visPutFailKV{kv}); err != nil {
		t.Fatal(err)
	}
	if _, err := sys.SubmitErrorNode(subOwner("cortex-a", dedupDesc, "")); err == nil {
		t.Fatal("submission succeeded though its visibility record could not be written")
	}
	for key := range kv.rows {
		if strings.HasPrefix(key, errorNodeKeyPrefix) {
			t.Fatalf("node row %s written without its visibility record", key)
		}
	}
	if n := len(sys.GetAllErrorNodes()); n != 0 {
		t.Fatalf("node count = %d, want 0", n)
	}
}
