package oracle

// Regression tests for the phase-2 fixes of tla/FINDINGS.md (H1, H2, H3, M2).
// Each test reproduces the audited bug; it fails on the pre-fix code and
// passes after the fix.

import (
	"crypto/ecdsa"
	"fmt"
	"strings"
	"testing"
	"time"

	ethcrypto "github.com/ethereum/go-ethereum/crypto"
	knirvsigning "github.com/guiperry/knirv-sdk-go/signing"
	"github.com/knirvcorp/knirvoracle/internal/oracle/registry"
	"github.com/knirvcorp/knirvoracle/internal/oracle/types"
)

// phase4AttestationWithProof signs an attestation bound to one transition
// proof (VerifierAttestation.ProofHash).
func phase4AttestationWithProof(t *testing.T, o *Oracle, id string, rec *types.CheckpointRecord, proofSystem string, proof []byte) types.VerifierAttestation {
	t.Helper()
	idMap, _ := phase4VerifierIDs.Load(o)
	address := idMap.(map[string]string)[id]
	keys, _ := phase4VerifierKeys.Load(o)
	key := keys.(map[string]*ecdsa.PrivateKey)[address]
	ph := types.TransitionProofHash(proofSystem, proof)
	now := time.Now().Unix()
	signed, err := knirvsigning.SignMessage(ethcrypto.FromECDSA(key), knirvsigning.MessageEnvelope{
		Domain: "knirv.oracle", Purpose: "verifier-attestation", ChainID: rec.Checkpoint.ChainID,
		Nonce: fmt.Sprintf("%d-p", rec.MMRPosition), IssuedAtUnix: now, ExpiresAtUnix: now + 300,
		Payload: types.AttestationMessageWithProof(rec.MMRPosition, rec.LeafHash, true, ph),
	})
	if err != nil {
		t.Fatalf("sign attestation: %v", err)
	}
	return types.VerifierAttestation{VerifierID: address, LeafIndex: rec.MMRPosition, Approved: true,
		Envelope: signed.Envelope, Signature: signed.Signature, ProofHash: ph}
}

// admitChainWindows registers chainID and admits n contiguous signed
// checkpoints of 10 blocks each, chained by PrevCheckHash.
func admitChainWindows(t *testing.T, o *Oracle, chainID string, n int) ([]*types.CheckpointRecord, []*types.Checkpoint, *ecdsa.PrivateKey) {
	t.Helper()
	reg, key := newTestChain(t, chainID)
	if err := types.SignRegistration(&reg, key); err != nil {
		t.Fatal(err)
	}
	if err := o.RegisterChain(&reg); err != nil {
		t.Fatalf("RegisterChain: %v", err)
	}
	var recs []*types.CheckpointRecord
	var cps []*types.Checkpoint
	prev := [32]byte{}
	for i := 0; i < n; i++ {
		var root [32]byte
		root[0], root[31] = byte(i+1), 0x5a
		cp := &types.Checkpoint{SchemaVersion: "knirv.checkpoint.v1", ChainID: chainID,
			StartHeight: uint64(10*i + 1), EndHeight: uint64(10*i + 10), Root: root,
			PrevCheckHash: prev, Proposer: reg.Authors[0].Address}
		if err := types.SignCheckpoint(cp, key); err != nil {
			t.Fatal(err)
		}
		rec, err := o.SubmitCheckpoint(cp)
		if err != nil {
			t.Fatalf("SubmitCheckpoint %d: %v", i, err)
		}
		recs, cps = append(recs, rec), append(cps, cp)
		prev = cp.Digest()
	}
	return recs, cps, key
}

func validProof(t *testing.T, rec *types.CheckpointRecord, preRoot [32]byte) []byte {
	return marshalTransitionProof(t, types.TransitionProof{
		SchemaVersion: "knirv.transition-proof.v1", ChainID: rec.Checkpoint.ChainID,
		StartHeight: rec.Checkpoint.StartHeight, EndHeight: rec.Checkpoint.EndHeight,
		PreRoot: preRoot, PostRoot: rec.Checkpoint.Root, ProofSystem: "hashchain-v0", Proof: []byte("trace"),
	})
}

func garbageProof(t *testing.T, rec *types.CheckpointRecord) []byte {
	return marshalTransitionProof(t, types.TransitionProof{
		SchemaVersion: "knirv.transition-proof.v1", ChainID: rec.Checkpoint.ChainID,
		StartHeight: rec.Checkpoint.StartHeight, EndHeight: rec.Checkpoint.EndHeight,
		PostRoot: [32]byte{0xde, 0xad}, ProofSystem: "hashchain-v0",
	})
}

// H1 (NoGriefSlash, one-shot path): replaying public attestations with a bad
// proof must not reject or slash the checkpoint.
func TestPhase2H1BadProofDoesNotRejectCheckpoint(t *testing.T) {
	o := newPhase4Oracle(t)
	rec := admitTestCheckpoint(t, o, "p2-h1-oneshot")
	registerPhase4Verifier(t, o, "v1")
	att := phase4Attestation(t, o, "v1", rec)
	rootBefore := o.MMRRoot()
	_, err := o.SubmitFinality(&types.FinalityRecord{CheckpointLeaf: rec.MMRPosition, ProofSystem: "hashchain-v0",
		TransitionProof: garbageProof(t, rec), Attestations: []types.VerifierAttestation{att}})
	if err == nil {
		t.Fatal("bad proof accepted")
	}
	if rec.Status != types.CheckpointProvisional || rec.RejectionLeaf != nil {
		t.Fatalf("bad proof changed the checkpoint: status=%s rejection=%v", rec.Status, rec.RejectionLeaf)
	}
	if o.MMRRoot() != rootBefore {
		t.Fatal("bad proof appended an audit leaf")
	}
	// The honest proof still finalizes it.
	if _, err := o.SubmitFinality(&types.FinalityRecord{CheckpointLeaf: rec.MMRPosition, ProofSystem: "hashchain-v0",
		TransitionProof: validProof(t, rec, [32]byte{}), Attestations: []types.VerifierAttestation{att}}); err != nil {
		t.Fatalf("honest finality after griefing attempt: %v", err)
	}
	if rec.Status != types.CheckpointFinal {
		t.Fatalf("status = %s, want final", rec.Status)
	}
}

// H1 (NoGriefSlash, attestation path): a replayed (duplicate) attestation must
// not pin a proof, and a fresh attestation with a proof that fails the cheap
// verifier must not pin it either.
func TestPhase2H1DuplicateAttestationCannotPinProof(t *testing.T) {
	o := newPhase4Oracle(t)
	rec := admitTestCheckpoint(t, o, "p2-h1-pin")
	registerPhase4Verifier(t, o, "v1")
	registerPhase4Verifier(t, o, "v2")
	att1 := phase4Attestation(t, o, "v1", rec)
	if _, err := o.SubmitProofAttestation(rec.Checkpoint.ChainID, 1, nil, "", att1); err != nil {
		t.Fatalf("v1 attestation: %v", err)
	}
	// Attacker replays v1's public attestation with a garbage proof.
	if _, err := o.SubmitProofAttestation(rec.Checkpoint.ChainID, 1, garbageProof(t, rec), "hashchain-v0", att1); err != nil {
		t.Fatalf("replayed attestation: %v", err)
	}
	if len(rec.PendingTransitionProof) != 0 {
		t.Fatal("a duplicate attestation pinned a transition proof")
	}
	// A fresh attestation carrying a proof that fails verification is refused.
	att2 := phase4Attestation(t, o, "v2", rec)
	if _, err := o.SubmitProofAttestation(rec.Checkpoint.ChainID, 1, garbageProof(t, rec), "hashchain-v0", att2); err == nil {
		t.Fatal("unverifiable proof was pinned")
	}
	if len(rec.PendingTransitionProof) != 0 || len(rec.PendingAttestations) != 1 {
		t.Fatalf("refused attestation changed state: proof=%d atts=%d", len(rec.PendingTransitionProof), len(rec.PendingAttestations))
	}
	// v2's honest attestation reaches quorum and finalizes; no slash path.
	out, err := o.SubmitProofAttestation(rec.Checkpoint.ChainID, 1, nil, "", att2)
	if err != nil {
		t.Fatalf("v2 attestation: %v", err)
	}
	if out.Status != types.CheckpointFinal {
		t.Fatalf("status = %s, want final", out.Status)
	}
}

// H1 fix part 1: an attestation bound to proof A cannot be used with proof B.
func TestPhase2H1ProofBoundAttestation(t *testing.T) {
	o := newPhase4Oracle(t)
	rec := admitTestCheckpoint(t, o, "p2-h1-bound")
	registerPhase4Verifier(t, o, "v1")
	good := validProof(t, rec, [32]byte{})
	att := phase4AttestationWithProof(t, o, "v1", rec, "hashchain-v0", good)
	other := marshalTransitionProof(t, types.TransitionProof{
		SchemaVersion: "knirv.transition-proof.v1", ChainID: rec.Checkpoint.ChainID,
		StartHeight: rec.Checkpoint.StartHeight, EndHeight: rec.Checkpoint.EndHeight,
		PostRoot: rec.Checkpoint.Root, ProofSystem: "hashchain-v0", Proof: []byte("other"),
	})
	_, err := o.SubmitFinality(&types.FinalityRecord{CheckpointLeaf: rec.MMRPosition, ProofSystem: "hashchain-v0",
		TransitionProof: other, Attestations: []types.VerifierAttestation{att}})
	if err == nil || !strings.Contains(err.Error(), "different transition proof") {
		t.Fatalf("attestation reused for another proof: err=%v", err)
	}
	if _, err := o.SubmitProofAttestation(rec.Checkpoint.ChainID, 1, other, "hashchain-v0", att); err == nil {
		t.Fatal("bound attestation pinned a different proof")
	}
	if _, err := o.SubmitFinality(&types.FinalityRecord{CheckpointLeaf: rec.MMRPosition, ProofSystem: "hashchain-v0",
		TransitionProof: good, Attestations: []types.VerifierAttestation{att}}); err != nil {
		t.Fatalf("bound attestation with its own proof: %v", err)
	}
	if rec.Status != types.CheckpointFinal {
		t.Fatalf("status = %s, want final", rec.Status)
	}
}

// H2 (FinalStable): a rollup projection never overwrites a signed record.
func TestPhase2H2RollupProjectionDoesNotOverwriteFinal(t *testing.T) {
	o := newPhase4Oracle(t)
	rec := admitTestCheckpoint(t, o, "p2-h2")
	registerPhase4Verifier(t, o, "v1")
	if _, err := o.SubmitFinality(&types.FinalityRecord{CheckpointLeaf: rec.MMRPosition, ProofSystem: "hashchain-v0",
		TransitionProof: validProof(t, rec, [32]byte{}), Attestations: []types.VerifierAttestation{phase4Attestation(t, o, "v1", rec)}}); err != nil {
		t.Fatalf("finalize: %v", err)
	}
	proj, err := o.ProjectRollup(&types.RollupRecord{ID: "r1", ChainID: "p2-h2", StartHeight: 1, EndHeight: 10, BatchRoot: testBatchRoot})
	if err != nil {
		t.Fatalf("ProjectRollup: %v", err)
	}
	if got := o.checkpoint.records[recordKey("p2-h2", 1)]; got != rec || got.Status != types.CheckpointFinal {
		t.Fatalf("signed record replaced or changed: %+v", got)
	}
	if len(o.GetCheckpointRecords("p2-h2")) != 2 {
		t.Fatalf("want signed record and projection side by side")
	}
	again, err := o.ProjectRollup(&types.RollupRecord{ID: "r1", ChainID: "p2-h2", StartHeight: 1, EndHeight: 10, BatchRoot: testBatchRoot})
	if err != nil || again != proj {
		t.Fatalf("re-projection not idempotent: %v", err)
	}
	if _, err := o.ProjectRollup(&types.RollupRecord{ID: "r2", ChainID: "p2-h2", StartHeight: 1, EndHeight: 10, BatchRoot: testBatchRoot}); err == nil {
		t.Fatal("a different rollup overwrote an existing projection")
	}
}

// H2 (NoRollupSlash): an expired projection is never swept or slashed.
func TestPhase2H2ExpiredProjectionNotSwept(t *testing.T) {
	o := newPhase4Oracle(t)
	proj, err := o.ProjectRollup(&types.RollupRecord{ID: "r1", ChainID: "p2-h2-sweep", StartHeight: 1, EndHeight: 10, BatchRoot: testBatchRoot})
	if err != nil {
		t.Fatal(err)
	}
	proj.FinalBy = time.Now().Add(-time.Second)
	before := o.MMRRoot()
	o.sweepOnce()
	if proj.Status != types.CheckpointProvisional || o.MMRRoot() != before {
		t.Fatalf("projection was swept: status=%s", proj.Status)
	}
	if err := o.rejectCheckpointLocked(proj, "test"); err == nil {
		t.Fatal("projection can be rejected")
	}
}

// H3 (NoSlashWhileBlocked): an open violation pauses the window clock; after
// resolution the window restarts and finality proceeds.
func TestPhase2H3ViolationPausesWindowAndCanBeResolved(t *testing.T) {
	o := newPhase4Oracle(t)
	rec := admitTestCheckpoint(t, o, "p2-h3")
	registerPhase4Verifier(t, o, "v1")
	if _, err := o.checkpoint.registry.AddViolation(registry.Violation{Key: "viol-1", Kind: registry.ViolationScope,
		ChainID: "p2-h3", Reason: "test", OccurredAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	rec.FinalBy = time.Now().Add(-time.Second)
	o.sweepOnce()
	if rec.Status != types.CheckpointProvisional {
		t.Fatalf("checkpoint expired while the Oracle itself refused finality: %s", rec.Status)
	}
	fin := func() error {
		_, err := o.SubmitFinality(&types.FinalityRecord{CheckpointLeaf: rec.MMRPosition, ProofSystem: "hashchain-v0",
			TransitionProof: validProof(t, rec, [32]byte{}), Attestations: []types.VerifierAttestation{phase4Attestation(t, o, "v1", rec)}})
		return err
	}
	if err := fin(); err == nil {
		t.Fatal("finality accepted with an open violation")
	}
	if _, err := o.ResolveAuthorityViolation("viol-1", "", "x"); err == nil {
		t.Fatal("resolution without a resolver accepted")
	}
	v, err := o.ResolveAuthorityViolation("viol-1", "operator", "reviewed: false positive")
	if err != nil || v.Open() {
		t.Fatalf("resolve: %v %+v", err, v)
	}
	if _, err := o.ResolveAuthorityViolation("viol-1", "operator", "again"); err == nil {
		t.Fatal("double resolution accepted")
	}
	if !rec.FinalBy.After(time.Now()) {
		t.Fatalf("window not restarted after resolution: %s", rec.FinalBy)
	}
	if len(o.AuthorityViolations("p2-h3")) != 1 {
		t.Fatal("resolved violation should stay recorded as evidence")
	}
	if err := fin(); err != nil {
		t.Fatalf("finality after resolution: %v", err)
	}
}

// M2 (FinalPredecessorNotRejected): finality is ordered.
func TestPhase2M2SuccessorWaitsForPredecessor(t *testing.T) {
	o := newPhase4Oracle(t)
	recs, _, _ := admitChainWindows(t, o, "p2-m2-order", 2)
	w1, w2 := recs[0], recs[1]
	registerPhase4Verifier(t, o, "v1")
	_, err := o.SubmitFinality(&types.FinalityRecord{CheckpointLeaf: w2.MMRPosition, ProofSystem: "hashchain-v0",
		TransitionProof: validProof(t, w2, w1.Checkpoint.Root), Attestations: []types.VerifierAttestation{phase4Attestation(t, o, "v1", w2)}})
	if err == nil {
		t.Fatal("successor finalized before its predecessor")
	}
	// Quorum on w2 through the attestation path is recorded and deferred.
	out, err := o.SubmitProofAttestation("p2-m2-order", w2.Checkpoint.StartHeight, validProof(t, w2, w1.Checkpoint.Root), "hashchain-v0", phase4Attestation(t, o, "v1", w2))
	if err != nil || out.Status != types.CheckpointProvisional {
		t.Fatalf("deferred quorum: err=%v status=%v", err, out)
	}
	// Finalizing w1 promotes w2.
	if _, err := o.SubmitFinality(&types.FinalityRecord{CheckpointLeaf: w1.MMRPosition, ProofSystem: "hashchain-v0",
		TransitionProof: validProof(t, w1, [32]byte{}), Attestations: []types.VerifierAttestation{phase4Attestation(t, o, "v1", w1)}}); err != nil {
		t.Fatalf("finalize w1: %v", err)
	}
	if w1.Status != types.CheckpointFinal || w2.Status != types.CheckpointFinal {
		t.Fatalf("statuses w1=%s w2=%s, want both final", w1.Status, w2.Status)
	}
}

// M2: a window miss cascades to provisional descendants (no slash) and rewinds
// the continuity cursor so the chain can re-post the range.
func TestPhase2M2WindowMissCascadesAndRewinds(t *testing.T) {
	o := newPhase4Oracle(t)
	recs, cps, key := admitChainWindows(t, o, "p2-m2-cascade", 2)
	w1, w2 := recs[0], recs[1]
	w1.FinalBy = time.Now().Add(-time.Second)
	o.sweepOnce()
	if w1.Status != types.CheckpointRejected || w2.Status != types.CheckpointRejected {
		t.Fatalf("statuses w1=%s w2=%s, want both rejected", w1.Status, w2.Status)
	}
	reg, _ := o.GetChainRegistration("p2-m2-cascade")
	if reg.LastHeight != 0 || reg.LastCheckHash != ([32]byte{}) {
		t.Fatalf("cursor not rewound: %d %x", reg.LastHeight, reg.LastCheckHash)
	}
	// The chain re-posts w1; the rejected record is replaced.
	again := *cps[0]
	again.Signatures = nil
	if err := types.SignCheckpoint(&again, key); err != nil {
		t.Fatal(err)
	}
	rec, err := o.SubmitCheckpoint(&again)
	if err != nil {
		t.Fatalf("re-post after rewind: %v", err)
	}
	if rec.Status != types.CheckpointProvisional || o.checkpoint.records[recordKey("p2-m2-cascade", 1)] != rec {
		t.Fatal("re-posted checkpoint did not replace the rejected record")
	}
}

// M2/H2: SubmitCheckpoint never overwrites a provisional or final record.
func TestPhase2SubmitCheckpointRefusesOverwrite(t *testing.T) {
	o := newPhase4Oracle(t)
	recs, cps, key := admitChainWindows(t, o, "p2-overwrite", 1)
	if err := o.checkpoint.registry.Rewind("p2-overwrite", 0, [32]byte{}); err != nil {
		t.Fatal(err)
	}
	again := *cps[0]
	again.Signatures = nil
	if err := types.SignCheckpoint(&again, key); err != nil {
		t.Fatal(err)
	}
	if _, err := o.SubmitCheckpoint(&again); err == nil {
		t.Fatal("provisional record overwritten")
	}
	if o.checkpoint.records[recordKey("p2-overwrite", 1)] != recs[0] {
		t.Fatal("record replaced")
	}
}

// admitTestCheckpointAs admits a signed 1..10 checkpoint for a chain the
// caller already registered.
func admitTestCheckpointAs(t *testing.T, o *Oracle, chainID, proposer string, key *ecdsa.PrivateKey) *types.CheckpointRecord {
	t.Helper()
	var root [32]byte
	root[0] = 0x42
	cp := &types.Checkpoint{SchemaVersion: "knirv.checkpoint.v1", ChainID: chainID, StartHeight: 1, EndHeight: 10, Root: root, Proposer: proposer}
	if err := types.SignCheckpoint(cp, key); err != nil {
		t.Fatal(err)
	}
	rec, err := o.SubmitCheckpoint(cp)
	if err != nil {
		t.Fatalf("SubmitCheckpoint: %v", err)
	}
	return rec
}
