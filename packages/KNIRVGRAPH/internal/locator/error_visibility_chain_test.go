package locator

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

// T-241 U1: the v2 visibility chain (design DESIGN_T241_VISIBILITY_t20.md §2, v2.2, v2.4).

// publishReqFor is a well-formed private-to-public request for node id, signed
// "good" by cortex-a, naming the node's current chain tip.
func publishReqFor(t *testing.T, sys *LocatorSystem, id string) VisibilityChangeRequest {
	t.Helper()
	sys.errorsMutex.Lock()
	rec, err := sys.errorVisibilityLocked(id)
	sys.errorsMutex.Unlock()
	if err != nil || rec == nil {
		t.Fatalf("visibility record for %s: rec=%v err=%v", id, rec, err)
	}
	return VisibilityChangeRequest{
		Seq: rec.nextSeq(), From: VisibilityPrivate, To: VisibilityPublic, Signer: "cortex-a",
		PrevHash: rec.tipHash(), Ack: PublishAck, Signature: "good",
	}
}

// chainLog records visibilityChainLogf lines for one test.
func chainLog(t *testing.T) *[]string {
	t.Helper()
	var lines []string
	old := visibilityChainLogf
	visibilityChainLogf = func(format string, args ...any) { lines = append(lines, fmt.Sprintf(format, args...)) }
	t.Cleanup(func() { visibilityChainLogf = old })
	return &lines
}

func logHas(lines *[]string, sub string) bool {
	for _, l := range *lines {
		if strings.Contains(l, sub) {
			return true
		}
	}
	return false
}

// storedSys is a locator backed by kv with the cortex-a test verifier.
func storedSys(t *testing.T, kv ErrorNodeKV) *LocatorSystem {
	t.Helper()
	sys := NewLocatorSystem("peer", nil)
	sys.SetVisibilityVerifier(visVerifier("cortex-a", nil))
	if err := sys.SetErrorNodeStore(kv); err != nil {
		t.Fatal(err)
	}
	return sys
}

// putEntry writes e for node id at rest with a correct hash (as a store writer could).
func putEntry(t *testing.T, kv *dedupKV, id string, e visibilityEntryV2) {
	t.Helper()
	h, err := e.entryHash(id)
	if err != nil {
		t.Fatal(err)
	}
	e.EntryHash = h
	raw, _ := json.Marshal(e)
	kv.rows[visibilityEntryKey(id, e.Seq)] = raw
}

// baseHashAtRest is the base-row hash computed from the stored row.
func baseHashAtRest(t *testing.T, kv *dedupKV, id string) string {
	t.Helper()
	var rec ErrorVisibilityRecord
	if err := json.Unmarshal(kv.rows[errorVisibilityKeyPrefix+id], &rec); err != nil {
		t.Fatal(err)
	}
	return rec.baseHash()
}

// v2.4: a well-signed public-to-private change is refused; nothing changes.
func TestPublicToPrivateRefusedPermanent(t *testing.T) {
	setClock(t, time.Unix(1_700_000_000, 0))
	kv := newDedupKV()
	sys := storedSys(t, kv)
	priv, _ := sys.SubmitErrorNode(subOwner("cortex-a", dedupDesc, ""))
	id := priv.Node.Id
	if _, err := sys.ChangeErrorNodeVisibility(id, publishReqFor(t, sys, id), time.Unix(1_700_000_100, 0)); err != nil {
		t.Fatalf("publish: %v", err)
	}
	before := map[string]string{}
	for k, v := range kv.rows {
		before[k] = string(v)
	}
	sys.errorsMutex.Lock()
	rec, _ := sys.errorVisibilityLocked(id)
	sys.errorsMutex.Unlock()
	narrow := VisibilityChangeRequest{Seq: rec.nextSeq(), From: VisibilityPublic, To: VisibilityPrivate, Signer: "cortex-a", PrevHash: rec.tipHash(), Signature: "good"}
	if _, err := sys.ChangeErrorNodeVisibility(id, narrow, time.Unix(1_700_000_200, 0)); !errors.Is(err, ErrVisibilityPublicPermanent) {
		t.Fatalf("public-to-private: err=%v, want ErrVisibilityPublicPermanent", err)
	}
	if len(kv.rows) != len(before) {
		t.Fatalf("store rows %d -> %d after a refused change", len(before), len(kv.rows))
	}
	for k, v := range kv.rows {
		if before[k] != string(v) {
			t.Fatalf("row %s changed by a refused change", k)
		}
	}
	if vis, _, _, _ := sys.ErrorNodeVisibility(id); vis != VisibilityPublic {
		t.Fatalf("visibility after refusal = %s, want public", vis)
	}
}

// v2.4: the rule does not depend on the signature.
func TestPublicToPrivateRefusedBeforeSignature(t *testing.T) {
	setClock(t, time.Unix(1_700_000_000, 0))
	sys := NewLocatorSystem("peer", nil)
	pub, _ := sys.SubmitErrorNode(subOwner("cortex-a", dedupDesc, VisibilityPublic))
	sys.SetVisibilityVerifier(func(string, []byte, string) error { return errors.New("every signature fails") })
	narrow := VisibilityChangeRequest{Seq: 1, From: VisibilityPublic, To: VisibilityPrivate, Signer: "cortex-a", Signature: "good"}
	if _, err := sys.ChangeErrorNodeVisibility(pub.Node.Id, narrow, time.Unix(1, 0)); !errors.Is(err, ErrVisibilityPublicPermanent) {
		t.Fatalf("public-to-private with a failing verifier: err=%v, want ErrVisibilityPublicPermanent (not ErrVisibilityUnsigned)", err)
	}
}

// v2.4: a non-owner gets ErrVisibilityNotOwner, never the rule.
func TestPublicToPrivateNonOwnerGetsNotOwner(t *testing.T) {
	setClock(t, time.Unix(1_700_000_000, 0))
	sys := NewLocatorSystem("peer", nil)
	sys.SetVisibilityVerifier(visVerifier("cortex-a", nil))
	pub, _ := sys.SubmitErrorNode(subOwner("cortex-a", dedupDesc, VisibilityPublic))
	narrow := VisibilityChangeRequest{Seq: 1, From: VisibilityPublic, To: VisibilityPrivate, Signer: "cortex-b", Signature: "good"}
	if _, err := sys.ChangeErrorNodeVisibility(pub.Node.Id, narrow, time.Unix(1, 0)); !errors.Is(err, ErrVisibilityNotOwner) {
		t.Fatalf("non-owner public-to-private: err=%v, want ErrVisibilityNotOwner", err)
	}
}

// v2.4: a validly signed public-to-private entry injected at rest makes the node read private, with a log line.
func TestChainWithPublicToPrivateEntryFailsClosed(t *testing.T) {
	setClock(t, time.Unix(1_700_000_000, 0))
	lines := chainLog(t)
	kv := newDedupKV()
	sys := storedSys(t, kv)
	pub, _ := sys.SubmitErrorNode(subOwner("cortex-a", dedupDesc, VisibilityPublic))
	id := pub.Node.Id
	putEntry(t, kv, id, visibilityEntryV2{Seq: 1, From: VisibilityPublic, To: VisibilityPrivate, Signer: "cortex-a",
		PrevHash: baseHashAtRest(t, kv, id), At: 1_700_000_100, Signature: "good"})
	re := storedSys(t, kv)
	vis, _, ok, _ := re.ErrorNodeVisibility(id)
	if !ok || vis != VisibilityPrivate {
		t.Fatalf("injected public->private chain: vis=%s ok=%v, want private (fail closed)", vis, ok)
	}
	if visIDs(re.VisibleErrorNodes(ReadGrant{}))[id] {
		t.Fatal("node with a broken chain served to a caller with no grant")
	}
	if !logHas(lines, "public→private entry at seq 1") {
		t.Fatalf("no fail-closed log line: %q", *lines)
	}
}

// T-353: an entry whose signed issue time is before the entry it follows is a
// backdated append and is refused even when it is an otherwise valid publish;
// an entry at the floor (equal, so non-decreasing) is kept.
func TestChainBackdatedEntryRefused(t *testing.T) {
	setClock(t, time.Unix(1_700_000_000, 0))
	lines := chainLog(t)
	kv := newDedupKV()
	sys := storedSys(t, kv)
	priv, _ := sys.SubmitErrorNode(subOwner("cortex-a", dedupDesc, ""))
	id := priv.Node.Id
	putEntry(t, kv, id, visibilityEntryV2{Seq: 1, From: VisibilityPrivate, To: VisibilityPublic, Signer: "cortex-a",
		PrevHash: baseHashAtRest(t, kv, id), Ack: PublishAck, At: 1_700_000_050, Signature: "good"})

	// The creation row is dated 1_700_000_000; a signature dated a second
	// before it was appended after it: backdated.
	re := storedSys(t, kv)
	re.SetVisibilityVerifiers(visVerifier("cortex-a", nil), func(string, []byte, string) (int64, error) {
		return 1_699_999_999, nil
	})
	if vis, _, ok, _ := re.ErrorNodeVisibility(id); !ok || vis != VisibilityPrivate {
		t.Fatalf("backdated entry: vis=%s ok=%v, want private (fail closed)", vis, ok)
	}
	if visIDs(re.VisibleErrorNodes(ReadGrant{}))[id] {
		t.Fatal("node with a backdated entry served to a caller with no grant")
	}
	if !logHas(lines, "dated before the entry it follows") {
		t.Fatalf("no backdating log line: %q", *lines)
	}

	// The same entry at exactly the floor is not backdated.
	re = storedSys(t, kv)
	re.SetVisibilityVerifiers(visVerifier("cortex-a", nil), func(string, []byte, string) (int64, error) {
		return 1_700_000_000, nil
	})
	if vis, _, _, err := re.ErrorNodeVisibility(id); vis != VisibilityPublic || err != nil {
		t.Fatalf("entry at the floor: vis=%s err=%v, want public", vis, err)
	}
}

// v2.4: a publish needs the exact ack.
func TestPublishRequiresAck(t *testing.T) {
	setClock(t, time.Unix(1_700_000_000, 0))
	sys := NewLocatorSystem("peer", nil)
	sys.SetVisibilityVerifier(visVerifier("cortex-a", nil))
	priv, _ := sys.SubmitErrorNode(subOwner("cortex-a", dedupDesc, ""))
	id := priv.Node.Id
	for _, ack := range []string{"", "public", "copies-persist", PublishAck + " "} {
		req := publishReqFor(t, sys, id)
		req.Ack = ack
		if _, err := sys.ChangeErrorNodeVisibility(id, req, time.Unix(1, 0)); !errors.Is(err, ErrVisibilityPublishNoAck) {
			t.Fatalf("ack %q: err=%v, want ErrVisibilityPublishNoAck", ack, err)
		}
	}
	if vis, _, _, _ := sys.ErrorNodeVisibility(id); vis != VisibilityPrivate {
		t.Fatalf("refused publish changed visibility to %s", vis)
	}
	if vis, err := sys.ChangeErrorNodeVisibility(id, publishReqFor(t, sys, id), time.Unix(2, 0)); err != nil || vis != VisibilityPublic {
		t.Fatalf("exact ack: vis=%s err=%v, want public", vis, err)
	}
}

// hashSigVerifier accepts a signature equal to sha256(payload) hex: a stand-in
// for a real signature over exactly these bytes.
func hashSigVerifier(signer string, payload []byte, sig string) error {
	sum := sha256.Sum256(payload)
	if signer != "cortex-a" || sig != hex.EncodeToString(sum[:]) {
		return errors.New("signature does not cover these bytes")
	}
	return nil
}

// v2.4: the ack is inside the signed bytes.
func TestPublishAckIsSigned(t *testing.T) {
	withAck, _ := VisibilityChangePayload("n1", 1, VisibilityPrivate, VisibilityPublic, "cortex-a", "h0", PublishAck)
	noAck, _ := VisibilityChangePayload("n1", 1, VisibilityPrivate, VisibilityPublic, "cortex-a", "h0", "")
	if !strings.Contains(string(withAck), `"ack":"`+PublishAck+`"`) {
		t.Fatalf("payload does not carry the ack: %s", withAck)
	}
	sum := sha256.Sum256(noAck)
	if hashSigVerifier("cortex-a", withAck, hex.EncodeToString(sum[:])) == nil {
		t.Fatal("a signature over the payload without the ack verifies for the payload with it")
	}

	setClock(t, time.Unix(1_700_000_000, 0))
	sys := NewLocatorSystem("peer", nil)
	sys.SetVisibilityVerifier(hashSigVerifier)
	priv, _ := sys.SubmitErrorNode(subOwner("cortex-a", dedupDesc, ""))
	req := publishReqFor(t, sys, priv.Node.Id)
	bare, _ := VisibilityChangePayload(priv.Node.Id, req.Seq, req.From, req.To, req.Signer, req.PrevHash, "")
	s := sha256.Sum256(bare)
	req.Signature = hex.EncodeToString(s[:])
	if _, err := sys.ChangeErrorNodeVisibility(priv.Node.Id, req, time.Unix(1, 0)); !errors.Is(err, ErrVisibilityUnsigned) {
		t.Fatalf("ack added after signing: err=%v, want ErrVisibilityUnsigned", err)
	}
}

// A publish survives a restart: the entry and the head are stored, the chain verifies.
func TestChainPublishSurvivesRestart(t *testing.T) {
	setClock(t, time.Unix(1_700_000_000, 0))
	lines := chainLog(t)
	kv := newDedupKV()
	sys := storedSys(t, kv)
	priv, _ := sys.SubmitErrorNode(subOwner("cortex-a", dedupDesc, ""))
	id := priv.Node.Id
	if _, err := sys.ChangeErrorNodeVisibility(id, publishReqFor(t, sys, id), time.Unix(1_700_000_100, 0)); err != nil {
		t.Fatal(err)
	}
	if _, ok := kv.rows[visibilityEntryKey(id, 1)]; !ok {
		t.Fatal("chain entry not stored")
	}
	if _, ok := kv.rows[errorVisibilityHeadKeyPrefix+id]; !ok {
		t.Fatal("head not stored")
	}
	var base ErrorVisibilityRecord
	_ = json.Unmarshal(kv.rows[errorVisibilityKeyPrefix+id], &base)
	if len(base.Changes) != 1 || base.Changes[0].To != VisibilityPrivate {
		t.Fatalf("base row rewritten: %+v", base)
	}
	re := storedSys(t, kv)
	if vis, _, _, err := re.ErrorNodeVisibility(id); vis != VisibilityPublic || err != nil {
		t.Fatalf("after restart: vis=%s err=%v, want public", vis, err)
	}
	if len(*lines) != 0 {
		t.Fatalf("clean chain logged: %q", *lines)
	}
}

// A store writer cannot publish: an entry with a correct hash but no owner signature reads private.
func TestChainForgedEntryFailsClosed(t *testing.T) {
	setClock(t, time.Unix(1_700_000_000, 0))
	lines := chainLog(t)
	kv := newDedupKV()
	sys := storedSys(t, kv)
	priv, _ := sys.SubmitErrorNode(subOwner("cortex-a", dedupDesc, ""))
	id := priv.Node.Id
	putEntry(t, kv, id, visibilityEntryV2{Seq: 1, From: VisibilityPrivate, To: VisibilityPublic, Signer: "cortex-a",
		PrevHash: baseHashAtRest(t, kv, id), Ack: PublishAck, At: 1_700_000_100, Signature: "forged"})
	re := storedSys(t, kv)
	if vis, _, _, _ := re.ErrorNodeVisibility(id); vis != VisibilityPrivate {
		t.Fatalf("forged publish entry: vis=%s, want private", vis)
	}
	if !logHas(lines, "signature does not verify") {
		t.Fatalf("no log line for the forged entry: %q", *lines)
	}
	if _, err := re.ChangeErrorNodeVisibility(id, VisibilityChangeRequest{Seq: 1, From: VisibilityPrivate, To: VisibilityPublic, Signer: "cortex-a", Ack: PublishAck, Signature: "good"}, time.Unix(2, 0)); !errors.Is(err, ErrVisibilityChainBroken) {
		t.Fatalf("change on a broken chain: err=%v, want ErrVisibilityChainBroken", err)
	}
}

// Tampering with any stored field, or rewriting the base row, breaks the chain.
func TestChainTamperFailsClosed(t *testing.T) {
	cases := map[string]func(kv *dedupKV, id string){
		"entry field": func(kv *dedupKV, id string) {
			var e visibilityEntryV2
			_ = json.Unmarshal(kv.rows[visibilityEntryKey(id, 1)], &e)
			e.At++
			raw, _ := json.Marshal(e)
			kv.rows[visibilityEntryKey(id, 1)] = raw
		},
		"base row": func(kv *dedupKV, id string) {
			var rec ErrorVisibilityRecord
			_ = json.Unmarshal(kv.rows[errorVisibilityKeyPrefix+id], &rec)
			rec.Changes[0].At++
			raw, _ := json.Marshal(rec)
			kv.rows[errorVisibilityKeyPrefix+id] = raw
		},
		"gap before the entry": func(kv *dedupKV, id string) {
			kv.rows[visibilityEntryKey(id, 2)] = kv.rows[visibilityEntryKey(id, 1)]
			delete(kv.rows, visibilityEntryKey(id, 1))
		},
		"unknown field": func(kv *dedupKV, id string) {
			raw := kv.rows[visibilityEntryKey(id, 1)]
			kv.rows[visibilityEntryKey(id, 1)] = append(raw[:len(raw)-1], []byte(`,"extra":1}`)...)
		},
	}
	for name, tamper := range cases {
		t.Run(name, func(t *testing.T) {
			setClock(t, time.Unix(1_700_000_000, 0))
			chainLog(t)
			kv := newDedupKV()
			sys := storedSys(t, kv)
			priv, _ := sys.SubmitErrorNode(subOwner("cortex-a", dedupDesc, ""))
			id := priv.Node.Id
			if _, err := sys.ChangeErrorNodeVisibility(id, publishReqFor(t, sys, id), time.Unix(1_700_000_100, 0)); err != nil {
				t.Fatal(err)
			}
			tamper(kv, id)
			re := storedSys(t, kv)
			if vis, _, _, _ := re.ErrorNodeVisibility(id); vis != VisibilityPrivate {
				t.Fatalf("%s tampered: vis=%s, want private", name, vis)
			}
		})
	}
}

// With no history verifier (or an unreachable signer source) a published node
// reads private for that read only: the result is not cached.
func TestChainUnverifiableNowIsNotCached(t *testing.T) {
	setClock(t, time.Unix(1_700_000_000, 0))
	chainLog(t)
	kv := newDedupKV()
	sys := storedSys(t, kv)
	priv, _ := sys.SubmitErrorNode(subOwner("cortex-a", dedupDesc, ""))
	id := priv.Node.Id
	if _, err := sys.ChangeErrorNodeVisibility(id, publishReqFor(t, sys, id), time.Unix(1_700_000_100, 0)); err != nil {
		t.Fatal(err)
	}
	re := NewLocatorSystem("peer", nil)
	if err := re.SetErrorNodeStore(kv); err != nil {
		t.Fatal(err)
	}
	if visIDs(re.VisibleErrorNodes(ReadGrant{}))[id] {
		t.Fatal("published node served while its entry could not be verified")
	}
	re.SetVisibilityVerifiers(visVerifier("cortex-a", nil), func(string, []byte, string) (int64, error) {
		return 0, fmt.Errorf("%w: source down", ErrVisibilityVerifyUnavailable)
	})
	if vis, _, _, _ := re.ErrorNodeVisibility(id); vis != VisibilityPrivate {
		t.Fatalf("source down: vis=%s, want private", vis)
	}
	re.SetVisibilityVerifier(visVerifier("cortex-a", nil))
	if vis, _, _, err := re.ErrorNodeVisibility(id); vis != VisibilityPublic || err != nil {
		t.Fatalf("after the verifier is back: vis=%s err=%v, want public (not cached as broken)", vis, err)
	}
}

// kvPutFailPrefix fails writes of keys with prefix.
type kvPutFailPrefix struct {
	*dedupKV
	prefix string
}

func (k kvPutFailPrefix) Put(key, value []byte) error {
	if strings.HasPrefix(string(key), k.prefix) {
		return errors.New("injected write failure")
	}
	return k.dedupKV.Put(key, value)
}

// A failed entry write changes nothing; a failed head write after the entry is
// stored still counts the change (the chain is authoritative).
func TestChainWriteOrder(t *testing.T) {
	setClock(t, time.Unix(1_700_000_000, 0))
	lines := chainLog(t)
	kv := newDedupKV()
	sys := storedSys(t, kv)
	priv, _ := sys.SubmitErrorNode(subOwner("cortex-a", dedupDesc, ""))
	id := priv.Node.Id

	entryFail := storedSys(t, kvPutFailPrefix{kv, errorVisibilityKeyPrefix + id + ":"})
	if _, err := entryFail.ChangeErrorNodeVisibility(id, publishReqFor(t, entryFail, id), time.Unix(1_700_000_100, 0)); err == nil {
		t.Fatal("change succeeded though its entry could not be written")
	}
	if vis, _, _, _ := entryFail.ErrorNodeVisibility(id); vis != VisibilityPrivate {
		t.Fatalf("failed entry write changed visibility to %s", vis)
	}

	headFail := storedSys(t, kvPutFailPrefix{kv, errorVisibilityHeadKeyPrefix})
	if vis, err := headFail.ChangeErrorNodeVisibility(id, publishReqFor(t, headFail, id), time.Unix(1_700_000_200, 0)); err != nil || vis != VisibilityPublic {
		t.Fatalf("head write failed after the entry: vis=%s err=%v, want public", vis, err)
	}
	if !logHas(lines, "head for "+id+" not written") {
		t.Fatalf("no head-failure log line: %q", *lines)
	}
	re := storedSys(t, kv)
	if vis, _, _, _ := re.ErrorNodeVisibility(id); vis != VisibilityPublic {
		t.Fatalf("orphan entry after restart: vis=%s, want public (chain authoritative)", vis)
	}
	if !logHas(lines, "head for "+id+" is missing") {
		t.Fatalf("no head-missing log line on reload: %q", *lines)
	}
}

// An unsigned caller learns nothing about the chain position: a bad signature
// is refused as unsigned before the seq, from and prev_hash are compared.
func TestStaleNotRevealedBeforeSignature(t *testing.T) {
	setClock(t, time.Unix(1_700_000_000, 0))
	sys := NewLocatorSystem("peer", nil)
	sys.SetVisibilityVerifier(visVerifier("cortex-a", nil))
	priv, _ := sys.SubmitErrorNode(subOwner("cortex-a", dedupDesc, ""))
	req := publishReqFor(t, sys, priv.Node.Id)
	req.Seq = 9
	req.PrevHash = "x"
	req.Signature = "forged"
	if _, err := sys.ChangeErrorNodeVisibility(priv.Node.Id, req, time.Unix(1, 0)); !errors.Is(err, ErrVisibilityUnsigned) || errors.Is(err, ErrVisibilityStale) {
		t.Fatalf("unsigned stale request: err=%v, want ErrVisibilityUnsigned only", err)
	}
}

// The owner gets the history and the next position; anyone else gets not-found.
func TestVisibilityHistoryOwnerOnly(t *testing.T) {
	setClock(t, time.Unix(1_700_000_000, 0))
	sys := NewLocatorSystem("peer", nil)
	sys.SetVisibilityVerifier(visVerifier("cortex-a", nil))
	priv, _ := sys.SubmitErrorNode(subOwner("cortex-a", dedupDesc, ""))
	id := priv.Node.Id
	h, err := sys.ErrorNodeVisibilityHistory(id, "cortex-a")
	if err != nil || h.NextSeq != 1 || h.Visibility != VisibilityPrivate || len(h.Changes) != 1 {
		t.Fatalf("owner history: %+v err=%v", h, err)
	}
	if _, err := sys.ChangeErrorNodeVisibility(id, VisibilityChangeRequest{
		Seq: h.NextSeq, From: VisibilityPrivate, To: VisibilityPublic, Signer: "cortex-a", PrevHash: h.TipHash, Ack: PublishAck, Signature: "good",
	}, time.Unix(2, 0)); err != nil {
		t.Fatalf("publish from the served history: %v", err)
	}
	h2, _ := sys.ErrorNodeVisibilityHistory(id, "cortex-a")
	if h2.NextSeq != 2 || h2.Visibility != VisibilityPublic || len(h2.Changes) != 2 || h2.TipHash != h2.Changes[1].EntryHash {
		t.Fatalf("history after publish: %+v", h2)
	}
	for _, who := range []string{"cortex-b", ""} {
		if _, err := sys.ErrorNodeVisibilityHistory(id, who); !errors.Is(err, ErrErrorNodeNotFound) {
			t.Fatalf("history for %q: err=%v, want ErrErrorNodeNotFound", who, err)
		}
	}
	if _, err := sys.ErrorNodeVisibilityHistory("no-such-node", "cortex-a"); !errors.Is(err, ErrErrorNodeNotFound) {
		t.Fatalf("missing node: err=%v, want ErrErrorNodeNotFound", err)
	}
}

// T304 V R1: an owner key that is not registered now (revoked, not yet
// registered, or a signer source answering 404 for every id) hides the node for
// that read only. It is not tampering: nothing is cached as broken, the log
// says "not registered", and the node reads public again once the key is back.
func TestChainOwnerNotRegisteredIsNotCached(t *testing.T) {
	setClock(t, time.Unix(1_700_000_000, 0))
	lines := chainLog(t)
	kv := newDedupKV()
	sys := storedSys(t, kv)
	priv, _ := sys.SubmitErrorNode(subOwner("cortex-a", dedupDesc, ""))
	id := priv.Node.Id
	if _, err := sys.ChangeErrorNodeVisibility(id, publishReqFor(t, sys, id), time.Unix(1_700_000_100, 0)); err != nil {
		t.Fatal(err)
	}
	re := storedSys(t, kv)
	re.SetVisibilityVerifiers(visVerifier("cortex-a", nil), func(string, []byte, string) (int64, error) {
		return 0, fmt.Errorf("%w: backend answered 404", ErrVisibilitySignerNotRegistered)
	})
	vis, _, _, err := re.ErrorNodeVisibility(id)
	if vis == VisibilityPublic {
		t.Fatal("not registered: node served public while its owner key is not registered")
	}
	if !errors.Is(err, ErrVisibilitySignerNotRegistered) {
		t.Fatalf("not registered: err=%v, want ErrVisibilitySignerNotRegistered (not cached as broken)", err)
	}
	re.errorsMutex.Lock()
	_, cached := re.errorVisibility[id]
	re.errorsMutex.Unlock()
	if cached {
		t.Fatal("not registered: cached as broken")
	}
	if logHas(lines, "signature does not verify") || !logHas(lines, "not registered") {
		t.Fatalf("not registered: logged as tampering: %q", *lines)
	}
	re.SetVisibilityVerifier(visVerifier("cortex-a", nil))
	if vis, _, _, err := re.ErrorNodeVisibility(id); vis != VisibilityPublic || err != nil {
		t.Fatalf("not registered: after the key is back vis=%s err=%v, want public", vis, err)
	}
	if _, err := re.ChangeErrorNodeVisibility(id, VisibilityChangeRequest{
		Seq: 2, From: VisibilityPublic, To: VisibilityPrivate, Signer: "cortex-a", PrevHash: "x", Signature: "good",
	}, time.Unix(1_700_000_200, 0)); !errors.Is(err, ErrVisibilityPublicPermanent) {
		t.Fatalf("not registered: later change err=%v, want the normal public-permanent rule (not ChainBroken)", err)
	}
}
