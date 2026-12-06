package oracle

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"os"
	"sort"
	"time"

	"github.com/guiperry/knirv-sdk-go/authority"
	knirvsigning "github.com/guiperry/knirv-sdk-go/signing"
	"github.com/knirvcorp/knirvoracle/internal/oracle/consensus"
	"github.com/knirvcorp/knirvoracle/internal/oracle/mmr"
	"github.com/knirvcorp/knirvoracle/internal/oracle/registry"
	"github.com/knirvcorp/knirvoracle/internal/oracle/types"
	"go.uber.org/zap"
)

// VerifierQuorumNumer/Denom define the attestation threshold: ≥ Numer/Denom of
// registered verifier nodes must approve. Defaults to 2/3 (merkle-math.md §3.3f).
const (
	DefaultVerifierQuorumNumer  = 2
	DefaultVerifierQuorumDenom  = 3
	DefaultCheckpointSlashNumer = 1
	DefaultCheckpointSlashDenom = 10
)

// loadVerifiers reads the persisted verifier registry from disk.
func (o *Oracle) loadVerifiers() error {
	if o.verifiersPath == "" {
		return nil
	}
	data, err := os.ReadFile(o.verifiersPath)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	var keys map[string][]byte
	if err := json.Unmarshal(data, &keys); err != nil {
		var ids []string
		if legacyErr := json.Unmarshal(data, &ids); legacyErr != nil {
			return fmt.Errorf("decode verifiers: %w", err)
		}
		keys = make(map[string][]byte, len(ids))
		for _, id := range ids {
			keys[id] = nil
		}
	}
	for id, key := range keys {
		if len(key) != 33 {
			return fmt.Errorf("verifier %q uses a legacy/non-secp256k1 key; re-register it with a canonical KNIRV service key", id)
		}
		address, err := knirvsigning.Address(key, knirvsigning.DefaultAddressPrefix)
		if err != nil || address != id {
			return fmt.Errorf("verifier %q public key does not match its canonical KNIRV address", id)
		}
		o.verifiers[id] = append([]byte(nil), key...)
	}
	return nil
}

// persistVerifiersLocked writes the verifier registry; caller holds verifiersMu.
func (o *Oracle) persistVerifiersLocked() error {
	if o.verifiersPath == "" {
		return nil
	}
	payload, err := json.MarshalIndent(o.verifiers, "", "  ")
	if err != nil {
		return err
	}
	tmp := o.verifiersPath + ".tmp"
	if err := os.WriteFile(tmp, payload, 0644); err != nil {
		return err
	}
	return os.Rename(tmp, o.verifiersPath)
}

// RegisterVerifier adds a validation-chain node to the attestation quorum set.
func (o *Oracle) RegisterVerifier(id string, publicKey ...[]byte) error {
	if id == "" {
		return fmt.Errorf("verifier id required")
	}
	var key []byte
	if len(publicKey) > 0 {
		key = publicKey[0]
	}
	if len(key) != 33 {
		return fmt.Errorf("verifier secp256k1 public key must be 33 compressed bytes")
	}
	address, err := knirvsigning.Address(key, knirvsigning.DefaultAddressPrefix)
	if err != nil {
		return fmt.Errorf("derive verifier address: %w", err)
	}
	if id != address {
		return fmt.Errorf("verifier_id must be the canonical service-key address %s", address)
	}
	o.verifiersMu.Lock()
	defer o.verifiersMu.Unlock()
	o.verifiers[id] = append([]byte(nil), key...)
	return o.persistVerifiersLocked()
}

func (o *Oracle) verifyAttestations(cp *types.CheckpointRecord, attestations []types.VerifierAttestation) (int, error) {
	return o.verifyAttestationsFor(cp, attestations, nil)
}

// verifyAttestationsFor verifies attestations for a checkpoint. An attestation
// that carries a ProofHash is verified over AttestationMessage || ProofHash and,
// when proofHash is non-nil, must name exactly that proof (FINDINGS H1). Legacy
// attestations without a ProofHash are verified as before.
func (o *Oracle) verifyAttestationsFor(cp *types.CheckpointRecord, attestations []types.VerifierAttestation, proofHash []byte) (int, error) {
	o.verifiersMu.RLock()
	defer o.verifiersMu.RUnlock()
	if len(o.verifiers) == 0 {
		return 0, fmt.Errorf("no verifier nodes registered")
	}
	seen := make(map[string]bool)
	approved := 0
	for _, att := range attestations {
		if seen[att.VerifierID] {
			continue
		}
		key, ok := o.verifiers[att.VerifierID]
		if !ok {
			return 0, fmt.Errorf("unregistered verifier %q", att.VerifierID)
		}
		if att.LeafIndex != cp.MMRPosition {
			return 0, fmt.Errorf("attestation leaf mismatch")
		}
		message := types.AttestationMessage(att.LeafIndex, cp.LeafHash, att.Approved)
		if len(att.ProofHash) > 0 {
			if len(att.ProofHash) != 32 {
				return 0, fmt.Errorf("attestation proof_hash from %q must be 32 bytes", att.VerifierID)
			}
			if proofHash != nil && !bytes.Equal(att.ProofHash, proofHash) {
				return 0, fmt.Errorf("attestation from %q signs a different transition proof", att.VerifierID)
			}
			message = types.AttestationMessageWithProof(att.LeafIndex, cp.LeafHash, att.Approved, att.ProofHash)
		}
		signed := knirvsigning.SignedMessage{Envelope: att.Envelope, Signature: att.Signature, PublicKey: key, Address: att.VerifierID}
		if err := knirvsigning.VerifyMessagePayload(signed, "knirv.oracle", "verifier-attestation", cp.Checkpoint.ChainID, message, time.Now()); err != nil {
			return 0, fmt.Errorf("invalid attestation signature from %q", att.VerifierID)
		}
		seen[att.VerifierID] = true
		if att.Approved {
			approved++
		}
	}
	return approved, nil
}

// VerifierCount returns the number of registered verifier nodes.
func (o *Oracle) VerifierCount() int {
	o.verifiersMu.RLock()
	defer o.verifiersMu.RUnlock()
	return len(o.verifiers)
}

// attestationQuorum reports whether `approvals` distinct approvals satisfy the
// ≥2/3-of-registered-verifiers threshold. When no verifiers are registered
// (single-node / optimistic bootstrap) any single attestation is accepted.
func (o *Oracle) attestationQuorum(approvals int) bool {
	o.verifiersMu.RLock()
	defer o.verifiersMu.RUnlock()
	total := len(o.verifiers)
	if total == 0 {
		return approvals >= 1
	}
	need := (total*DefaultVerifierQuorumNumer + DefaultVerifierQuorumDenom - 1) / DefaultVerifierQuorumDenom
	return approvals >= need
}

// recordByPosition returns the checkpoint record carrying the given MMR leaf
// position, or nil. Caller holds o.checkpoint.mu (read or write).
func (o *Oracle) recordByPosition(pos uint64) *types.CheckpointRecord {
	for _, rec := range o.checkpoint.records {
		if rec != nil && rec.MMRPosition == pos {
			return rec
		}
	}
	return nil
}

// verifyTransitionProof is the Oracle-side cheap verifier (merkle-math.md,
// §3.3f step 4). The full SNARK pairing check and hashchain-v0 re-execution are
// delegated to the verifier chains; the Oracle enforces (a) the proof's public
// inputs bind to the anchored checkpoint (PostRoot == checkpoint.Root, PreRoot ==
// checkpoint.PrevCheckHash when present) and (b) SNARK systems require an enrolled
// verification key for the chain. A tampered or unbound proof is rejected here, so
// SubmitFinality never appends a LeafFinality for it.
func (o *Oracle) verifyTransitionProof(rec *types.FinalityRecord, cp *types.CheckpointRecord) error {
	sys := rec.ProofSystem
	if sys == "" {
		sys = "hashchain-v0"
	}

	bind := func(tp types.TransitionProof) error {
		if tp.SchemaVersion != "knirv.transition-proof.v1" || tp.ChainID != cp.Checkpoint.ChainID {
			return fmt.Errorf("transition proof schema/chain mismatch")
		}
		if tp.StartHeight != cp.Checkpoint.StartHeight || tp.EndHeight != cp.Checkpoint.EndHeight {
			return fmt.Errorf("transition proof height range does not match checkpoint")
		}
		if tp.PostRoot != cp.Checkpoint.Root {
			return fmt.Errorf("post_root %x != checkpoint root %x", tp.PostRoot, cp.Checkpoint.Root)
		}
		expectedPreRoot := [32]byte{}
		if cp.Checkpoint.StartHeight > 1 {
			if pred := o.predecessorLocked(cp); pred != nil {
				expectedPreRoot = pred.Checkpoint.Root
			}
		}
		if tp.PreRoot != expectedPreRoot {
			return fmt.Errorf("pre_root %x != preceding accumulator %x", tp.PreRoot, expectedPreRoot)
		}
		return nil
	}

	switch sys {
	case "hashchain-v0":
		if len(rec.TransitionProof) == 0 {
			if reg, ok := o.checkpoint.registry.Get(cp.Checkpoint.ChainID); ok && reg.PreferredProofSystem == "plonk" {
				return fmt.Errorf("plonk-enabled chain requires an attested hashchain-v0 fallback proof")
			}
			// No proof supplied: rely on the attestation quorum (optimistic).
			o.logger.Warn("finality submitted without transition proof (hashchain-v0 optimistic)")
			return nil
		}
		var tp types.TransitionProof
		if err := json.Unmarshal(rec.TransitionProof, &tp); err != nil {
			return fmt.Errorf("decode transition proof: %w", err)
		}
		return bind(tp)

	case "groth16", "plonk":
		// SNARK verification is delegated to the verifier chains. The Oracle
		// enforces key enrollment + public-input binding so a proof cannot be
		// accepted without a registered verifier key for the chain.
		reg, ok := o.checkpoint.registry.Get(cp.Checkpoint.ChainID)
		if !ok || len(reg.VerificationKey) == 0 {
			return fmt.Errorf("no verification key registered for chain %s; cannot accept %s proof", cp.Checkpoint.ChainID, sys)
		}
		if reg.PreferredProofSystem != "" && reg.PreferredProofSystem != sys {
			return fmt.Errorf("proof system %q does not match registered %q", sys, reg.PreferredProofSystem)
		}
		if len(rec.TransitionProof) == 0 {
			return fmt.Errorf("snark proof required but transition_proof is empty")
		}
		var tp types.TransitionProof
		if err := json.Unmarshal(rec.TransitionProof, &tp); err != nil {
			return fmt.Errorf("decode transition proof: %w", err)
		}
		if tp.ProofSystem != sys || len(tp.Proof) == 0 || len(tp.PublicInputs) == 0 {
			return fmt.Errorf("incomplete %s proof artifacts", sys)
		}
		return bind(tp)

	default:
		return fmt.Errorf("unsupported proof system %q", sys)
	}
}

// SubmitFinality admits a finality record: the checkpoint leaf must exist and be
// provisional, be within its proof window, and carry an attestation quorum
// (merkle-math.md §3.3f). On success it appends a LeafFinality MMR leaf and
// flips the indexed record to final. The transition proof is delegated to the
// verifier chains (a later version adds Oracle-side SNARK verification); here we trust
// the attestation quorum, which is exactly the optimistic split.
//
// Phase-2 fixes (tla/FINDINGS.md):
//   - H1: a transition proof that fails verification is refused WITHOUT
//     rejecting or slashing the checkpoint. The route is unauthenticated and the
//     attestations are public, so anyone can pair them with a bad proof; the
//     chain did not sign that proof. The window sweeper remains the only path
//     that rejects (and slashes) an unproven checkpoint.
//   - H3: only OPEN (unresolved) authority violations block finality.
//   - M2: a checkpoint finalizes only after its predecessor is final; when it
//     does, a successor already holding an attestation quorum is promoted.
func (o *Oracle) SubmitFinality(rec *types.FinalityRecord) (*types.CheckpointRecord, error) {
	if rec == nil {
		return nil, fmt.Errorf("finality record required")
	}
	o.checkpoint.mu.Lock()
	defer o.checkpoint.mu.Unlock()
	return o.submitFinalityLocked(rec)
}

// errPredecessorNotFinal marks a finality attempt deferred by the ordering rule.
var errPredecessorNotFinal = errors.New("predecessor checkpoint is not final")

// predecessorLocked returns the signed checkpoint record that immediately
// precedes cp on its chain (EndHeight+1 == cp.StartHeight), ignoring rollup
// projections and rejected records, or nil. Caller holds checkpoint.mu.
func (o *Oracle) predecessorLocked(cp *types.CheckpointRecord) *types.CheckpointRecord {
	pred := o.adjacentPredecessorLocked(cp)
	if pred != nil && pred.Status == types.CheckpointRejected {
		return nil
	}
	return pred
}

// adjacentPredecessorLocked is predecessorLocked including rejected records; a
// non-rejected record is preferred when several match. Caller holds
// checkpoint.mu.
func (o *Oracle) adjacentPredecessorLocked(cp *types.CheckpointRecord) *types.CheckpointRecord {
	if cp.Checkpoint.StartHeight <= 1 {
		return nil
	}
	var found *types.CheckpointRecord
	for _, candidate := range o.checkpoint.records {
		if candidate == nil || candidate.Source != "" || candidate == cp ||
			candidate.Checkpoint.ChainID != cp.Checkpoint.ChainID ||
			candidate.Checkpoint.EndHeight+1 != cp.Checkpoint.StartHeight {
			continue
		}
		if found == nil || (found.Status == types.CheckpointRejected && candidate.Status != types.CheckpointRejected) {
			found = candidate
		}
	}
	return found
}

// successorLocked returns the provisional signed checkpoint that immediately
// follows cp on its chain, or nil. Caller holds checkpoint.mu.
func (o *Oracle) successorLocked(cp *types.CheckpointRecord) *types.CheckpointRecord {
	next, ok := o.checkpoint.records[recordKey(cp.Checkpoint.ChainID, cp.Checkpoint.EndHeight+1)]
	if ok && next != nil && next.Source == "" && next.Status == types.CheckpointProvisional {
		return next
	}
	return nil
}

func (o *Oracle) submitFinalityLocked(rec *types.FinalityRecord) (*types.CheckpointRecord, error) {
	cp := o.recordByPosition(rec.CheckpointLeaf)
	if cp == nil {
		return nil, fmt.Errorf("no checkpoint at MMR position %d", rec.CheckpointLeaf)
	}
	if cp.Source != "" {
		return nil, fmt.Errorf("projected checkpoint %d from %q cannot be finalized", rec.CheckpointLeaf, cp.Source)
	}
	// Tolerate a client omitting the hash: default it from the anchored record.
	if rec.CheckpointHash == ([32]byte{}) {
		rec.CheckpointHash = cp.LeafHash
	}
	if cp.Status != types.CheckpointProvisional {
		return nil, fmt.Errorf("checkpoint %d is %s, not provisional", rec.CheckpointLeaf, cp.Status)
	}
	// Authority chains: approval requires that no record committed to by the chain
	// has been proven to exceed its grant (AUTHORITY_SPEC section 10, D14).
	if open := o.checkpoint.registry.OpenViolations(cp.Checkpoint.ChainID); len(open) > 0 {
		return nil, fmt.Errorf("checkpoint %d not approved: chain %s has %d unresolved authority violation(s), first: %s",
			rec.CheckpointLeaf, cp.Checkpoint.ChainID, len(open), open[0].Kind)
	}
	// Window check: the wall clock must still be within the proof window —
	// this no longer depends on the Oracle's own (heartbeat-only) block
	// height, so it is correct even while that ticker is disabled.
	if now := time.Now(); now.After(cp.FinalBy) {
		return nil, fmt.Errorf("checkpoint %d missed its proof window (now %s > %s)", rec.CheckpointLeaf, now.Format(time.RFC3339), cp.FinalBy.Format(time.RFC3339))
	}
	// M2: finality is ordered. A checkpoint whose predecessor is still
	// provisional waits; it is promoted when the predecessor finalizes.
	if pred := o.adjacentPredecessorLocked(cp); pred != nil && pred.Status != types.CheckpointFinal {
		return nil, fmt.Errorf("checkpoint %d: %w (predecessor at MMR position %d is %s)", rec.CheckpointLeaf, errPredecessorNotFinal, pred.MMRPosition, pred.Status)
	}

	approved, err := o.verifyAttestationsFor(cp, rec.Attestations, types.TransitionProofHash(rec.ProofSystem, rec.TransitionProof))
	if err != nil {
		return nil, err
	}
	if !o.attestationQuorum(approved) {
		return nil, fmt.Errorf("attestation quorum not met: %d approved", approved)
	}

	// The Oracle runs the cheap verifier itself (merkle-math.md §3.3f
	// step 4). hashchain-v0 → bind proof roots to the anchored checkpoint; SNARK
	// systems → require an enrolled verification key + binding, with the actual
	// pairing check delegated to the verifier chains.
	// H1: a failing proof is refused and the checkpoint stays provisional. No
	// rejection leaf and no slash: the submitter is unauthenticated and the
	// chain never signed this proof.
	if err := o.verifyTransitionProof(rec, cp); err != nil {
		return nil, fmt.Errorf("transition proof rejected: %w", err)
	}

	// Build + append the LeafFinality payload.
	leafData, err := json.Marshal(types.FinalityLeaf{
		Kind:           byte(mmr.LeafFinality),
		CheckpointLeaf: rec.CheckpointLeaf,
		CheckpointHash: fmt.Sprintf("%x", rec.CheckpointHash),
		ProofSystem:    rec.ProofSystem,
		Attestations:   rec.Attestations,
	})
	if err != nil {
		return nil, fmt.Errorf("marshal finality leaf: %w", err)
	}
	pos, _ := o.appendAuditLeafLocked(leafData)

	cp.Status = types.CheckpointFinal
	fpos := pos
	cp.FinalityLeaf = &fpos
	cp.PendingAttestations = rec.Attestations

	if err := o.persistCheckpointLocked(); err != nil {
		return nil, err
	}
	if err := o.commitAuditMMR(); err != nil {
		return nil, err
	}
	o.logger.Info("checkpoint finalized",
		zap.Uint64("checkpoint_leaf", rec.CheckpointLeaf),
		zap.Uint64("finality_leaf", pos),
		zap.String("proof_system", rec.ProofSystem),
	)
	o.promoteSuccessorLocked(cp)
	return cp, nil
}

// promoteSuccessorLocked finalizes the successor of a just-finalized checkpoint
// when that successor already holds an attestation quorum (it was deferred by
// the ordering rule). Failures are logged; the successor stays provisional and
// can still be finalized by a later submission. Caller holds checkpoint.mu.
func (o *Oracle) promoteSuccessorLocked(cp *types.CheckpointRecord) {
	next := o.successorLocked(cp)
	if next == nil || len(next.PendingAttestations) == 0 {
		return
	}
	approved, err := o.verifyAttestationsFor(next, next.PendingAttestations, types.TransitionProofHash(next.PendingProofSystem, next.PendingTransitionProof))
	if err != nil || !o.attestationQuorum(approved) {
		return
	}
	if _, err := o.submitFinalityLocked(pendingFinalityRecord(next)); err != nil {
		o.logger.Warn("deferred successor not promoted", zap.Uint64("checkpoint_leaf", next.MMRPosition), zap.Error(err))
	}
}

// pendingFinalityRecord builds the finality record for a checkpoint's
// accumulated attestations and pinned proof.
func pendingFinalityRecord(rec *types.CheckpointRecord) *types.FinalityRecord {
	fin := &types.FinalityRecord{
		SchemaVersion:   "knirv.finality.v1",
		CheckpointLeaf:  rec.MMRPosition,
		CheckpointHash:  rec.LeafHash,
		TransitionProof: rec.PendingTransitionProof,
		ProofSystem:     rec.PendingProofSystem,
		Attestations:    rec.PendingAttestations,
	}
	if fin.ProofSystem == "" {
		fin.ProofSystem = "hashchain-v0"
	}
	return fin
}

// SubmitAttestation records a single validation-chain attestation for a
// provisional checkpoint. Once the attestation quorum is reached the record is
// finalized automatically (merkle-math.md §3.3f step 3).
func (o *Oracle) SubmitAttestation(chainID string, startHeight uint64, att types.VerifierAttestation) (*types.CheckpointRecord, error) {
	return o.SubmitProofAttestation(chainID, startHeight, nil, "", att)
}

// SubmitProofAttestation accumulates independently signed verifier approvals
// for one exact transition proof. A different proof cannot reuse earlier
// attestations; quorum promotes the checkpoint through SubmitFinality.
func (o *Oracle) SubmitProofAttestation(chainID string, startHeight uint64, transitionProof []byte, proofSystem string, att types.VerifierAttestation) (*types.CheckpointRecord, error) {
	o.checkpoint.mu.Lock()
	defer o.checkpoint.mu.Unlock()

	rec, ok := o.checkpoint.records[recordKey(chainID, startHeight)]
	if !ok {
		return nil, fmt.Errorf("no checkpoint for %s/%d", chainID, startHeight)
	}
	if rec.Source != "" {
		return nil, fmt.Errorf("projected checkpoint %s/%d from %q cannot be finalized", chainID, startHeight, rec.Source)
	}
	if rec.Status != types.CheckpointProvisional {
		return nil, fmt.Errorf("checkpoint %s/%d is %s", chainID, startHeight, rec.Status)
	}
	// H1 order: the proof this attestation refers to is the caller's proof if
	// one is supplied, otherwise the already pinned proof. The attestation
	// signature (and its proof binding, when present) is checked first, then
	// the duplicate check, and only then may a proof be pinned, and only after
	// it passes the Oracle-side verifier. A duplicate or invalid attestation can
	// never pin or replace a proof.
	candidateProof, candidateSystem := rec.PendingTransitionProof, rec.PendingProofSystem
	if len(transitionProof) > 0 {
		candidateProof, candidateSystem = transitionProof, proofSystem
	}
	var proofHash []byte
	if len(candidateProof) > 0 {
		proofHash = types.TransitionProofHash(candidateSystem, candidateProof)
	}
	if _, err := o.verifyAttestationsFor(rec, []types.VerifierAttestation{att}, proofHash); err != nil {
		return nil, err
	}
	// De-duplicate by verifier id.
	for _, a := range rec.PendingAttestations {
		if a.VerifierID == att.VerifierID {
			return rec, nil
		}
	}
	if len(transitionProof) > 0 {
		if len(rec.PendingTransitionProof) > 0 && !bytes.Equal(rec.PendingTransitionProof, transitionProof) {
			return nil, fmt.Errorf("attestation targets a different transition proof")
		}
		if rec.PendingProofSystem != "" && rec.PendingProofSystem != proofSystem {
			return nil, fmt.Errorf("attestation proof system mismatch")
		}
		if len(rec.PendingTransitionProof) == 0 {
			probe := &types.FinalityRecord{TransitionProof: transitionProof, ProofSystem: proofSystem}
			if err := o.verifyTransitionProof(probe, rec); err != nil {
				return nil, fmt.Errorf("transition proof refused: %w", err)
			}
			rec.PendingTransitionProof = append([]byte(nil), transitionProof...)
			rec.PendingProofSystem = proofSystem
		}
	}
	rec.PendingAttestations = append(rec.PendingAttestations, att)

	approved, err := o.verifyAttestationsFor(rec, rec.PendingAttestations, proofHash)
	if err != nil {
		return nil, err
	}
	if err := o.persistCheckpointLocked(); err != nil {
		return nil, err
	}
	if !o.attestationQuorum(approved) {
		return rec, nil
	}

	// Quorum reached → finalize via the same path as a one-shot SubmitFinality.
	out, err := o.submitFinalityLocked(pendingFinalityRecord(rec))
	if errors.Is(err, errPredecessorNotFinal) {
		// M2: the quorum is recorded; the checkpoint is promoted when its
		// predecessor finalizes (promoteSuccessorLocked).
		return rec, nil
	}
	return out, err
}

// sweepExpired finalizes the window-miss policy: any provisional record whose
// proof window has elapsed (wall-clock, see CheckpointRecord.FinalBy) without
// a finality leaf is tombstoned with a LeafRejection (merkle-math.md §3.3e).
// This runs on its own wall-clock ticker (see sweepLoop) and no longer
// depends on the Oracle's consensus height at all, so it works correctly
// whether or not that heartbeat is enabled. Caller holds o.checkpoint.mu.
// Returns the number of records rejected.
//
// Phase-2 fixes (tla/FINDINGS.md):
//   - H2: projected rollups (Source != "") are never swept or slashed.
//   - H3: a chain with an open authority violation is skipped: the Oracle
//     itself refuses its finality, so its window clock is paused (and extended
//     when the last violation is resolved).
//   - M2: a window miss rejects (and slashes) only the missed checkpoint. Its
//     provisional descendants are rejected WITHOUT a slash
//     ("predecessor-rejected") and the chain's continuity cursor is rewound to
//     the missed checkpoint's predecessor, so the chain can re-post the range.
func (o *Oracle) sweepExpired() (int, error) {
	now := time.Now()
	rejected := 0
	// Oldest first so a cascade sees its descendants.
	expired := make([]*types.CheckpointRecord, 0)
	for _, rec := range o.checkpoint.records {
		if rec == nil || rec.Status != types.CheckpointProvisional || rec.Source != "" {
			continue
		}
		if now.After(rec.FinalBy) {
			expired = append(expired, rec)
		}
	}
	sort.Slice(expired, func(i, j int) bool {
		if expired[i].Checkpoint.ChainID != expired[j].Checkpoint.ChainID {
			return expired[i].Checkpoint.ChainID < expired[j].Checkpoint.ChainID
		}
		return expired[i].Checkpoint.StartHeight < expired[j].Checkpoint.StartHeight
	})
	blocked := make(map[string]bool)
	for _, rec := range expired {
		chainID := rec.Checkpoint.ChainID
		if rec.Status != types.CheckpointProvisional {
			continue // already cascaded
		}
		if b, seen := blocked[chainID]; b || (!seen && len(o.checkpoint.registry.OpenViolations(chainID)) > 0) {
			blocked[chainID] = true
			continue
		}
		blocked[chainID] = false
		if err := o.rejectCheckpointLocked(rec, "window-miss"); err != nil {
			return rejected, err
		}
		rejected++
		o.logger.Warn("checkpoint rejected (window miss)",
			zap.Uint64("checkpoint_leaf", rec.MMRPosition),
			zap.Time("now", now),
			zap.Time("final_by", rec.FinalBy),
		)
		n, err := o.cascadeRejectLocked(rec)
		rejected += n
		if err != nil {
			return rejected, err
		}
	}
	if rejected > 0 {
		if err := o.persistCheckpointLocked(); err != nil {
			return rejected, err
		}
	}
	return rejected, nil
}

// cascadeRejectLocked rejects, without slashing, every provisional signed
// checkpoint of the same chain that starts after the rejected one, then rewinds
// the chain's continuity cursor to the rejected checkpoint's predecessor
// (FINDINGS M2). Caller holds checkpoint.mu.
func (o *Oracle) cascadeRejectLocked(missed *types.CheckpointRecord) (int, error) {
	chainID := missed.Checkpoint.ChainID
	descendants := make([]*types.CheckpointRecord, 0)
	for _, rec := range o.checkpoint.records {
		if rec != nil && rec.Source == "" && rec.Status == types.CheckpointProvisional &&
			rec.Checkpoint.ChainID == chainID && rec.Checkpoint.StartHeight > missed.Checkpoint.StartHeight {
			descendants = append(descendants, rec)
		}
	}
	sort.Slice(descendants, func(i, j int) bool {
		return descendants[i].Checkpoint.StartHeight < descendants[j].Checkpoint.StartHeight
	})
	n := 0
	for _, rec := range descendants {
		if err := o.rejectCheckpointWithPolicyLocked(rec, "predecessor-rejected", false); err != nil {
			return n, err
		}
		n++
	}
	if missed.Checkpoint.StartHeight > 0 {
		if reg, ok := o.checkpoint.registry.Get(chainID); ok && reg.LastHeight >= missed.Checkpoint.StartHeight-1 {
			if err := o.checkpoint.registry.Rewind(chainID, missed.Checkpoint.StartHeight-1, missed.Checkpoint.PrevCheckHash); err != nil {
				return n, err
			}
			if err := o.persistRegistry(); err != nil {
				return n, err
			}
		}
	}
	return n, nil
}

// rejectCheckpointLocked applies the economics policy, appends the resulting
// evidence-bearing tombstone, and queues consensus evidence. Caller holds
// checkpoint.mu.
func (o *Oracle) rejectCheckpointLocked(rec *types.CheckpointRecord, reason string) error {
	return o.rejectCheckpointWithPolicyLocked(rec, reason, true)
}

// rejectCheckpointWithPolicyLocked rejects a provisional signed checkpoint,
// slashing the chain bond only when slash is true. Projected rollups are never
// rejected (FINDINGS H2).
func (o *Oracle) rejectCheckpointWithPolicyLocked(rec *types.CheckpointRecord, reason string, slash bool) error {
	if rec == nil || rec.Status != types.CheckpointProvisional {
		return fmt.Errorf("checkpoint is not provisional")
	}
	if rec.Source != "" {
		return fmt.Errorf("projected checkpoint from %q is never rejected or slashed", rec.Source)
	}
	height := uint64(0)
	if o.consensusEngine != nil {
		height = uint64(o.consensusEngine.GetHeight())
	}
	var slashEvidence *types.SlashingEvidence
	if reg, ok := o.checkpoint.registry.Get(rec.Checkpoint.ChainID); slash && ok && reg.BondRemaining > 0 && o.economicsEngine != nil {
		requested := (reg.BondRemaining*DefaultCheckpointSlashNumer + DefaultCheckpointSlashDenom - 1) / DefaultCheckpointSlashDenom
		bond, actual, err := o.economicsEngine.SlashChainBond(rec.Checkpoint.ChainID, reason, new(big.Int).SetUint64(requested))
		if err != nil {
			return fmt.Errorf("slash chain bond: %w", err)
		}
		amount := actual.Uint64()
		if err := o.checkpoint.registry.ApplySlash(rec.Checkpoint.ChainID, amount); err != nil {
			return err
		}
		slashEvidence = &types.SlashingEvidence{
			SchemaVersion: "knirv.slashing-evidence.v1", ChainID: rec.Checkpoint.ChainID,
			BondOwner: bond.Owner.String(), CheckpointLeaf: rec.MMRPosition,
			Reason: reason, Amount: amount, OracleHeight: height, OccurredAt: time.Now().UTC(),
		}
	}

	leafData, err := json.Marshal(types.RejectionLeaf{
		Kind: byte(mmr.LeafRejection), CheckpointLeaf: rec.MMRPosition,
		Reason: reason, SlashingEvidence: slashEvidence,
	})
	if err != nil {
		return err
	}
	pos, _ := o.appendAuditLeafLocked(leafData)
	if o.consensusEngine != nil {
		if slashEvidence != nil {
			_ = o.consensusEngine.AddEvidence(consensus.CheckpointSlashingEvidence{
				SchemaVersion: slashEvidence.SchemaVersion, ChainID: slashEvidence.ChainID,
				BondOwner: slashEvidence.BondOwner, CheckpointLeaf: slashEvidence.CheckpointLeaf,
				Reason: slashEvidence.Reason, Amount: slashEvidence.Amount,
				OracleHeight: slashEvidence.OracleHeight, OccurredAt: slashEvidence.OccurredAt,
			})
		}
	}
	rec.Status = types.CheckpointRejected
	leafIndex := uint64(pos)
	rec.RejectionLeaf = &leafIndex
	if err := o.persistRegistry(); err != nil {
		return err
	}
	return o.persistCheckpointLocked()
}

// sweepOnce runs the window-miss sweeper and anchors any rejection leaves. It
// is safe to call from a background goroutine (it takes checkpoint.mu only for
// the sweep duration); it must NOT be called while holding checkpoint.mu.
func (o *Oracle) sweepOnce() {
	o.checkpoint.mu.Lock()
	n, err := o.sweepExpired()
	o.checkpoint.mu.Unlock()
	if err != nil {
		o.logger.Warn("sweeper failed", zap.Error(err))
		return
	}
	if n > 0 {
		// Anchor the rejection leaves into the AppHash.
		if err := o.commitAuditMMR(); err != nil {
			o.logger.Warn("failed to anchor rejection leaves", zap.Error(err))
			return
		}
		o.logger.Info("sweeper rejected expired checkpoints", zap.Int("count", n))
	}
}

// sweepLoop runs sweepOnce on a fixed interval until the Oracle context is
// cancelled. The Oracle runs non-validator, so there is no block-production
// loop to drive the sweeper; this goroutine is its driver (merkle-math.md §3.3e).
func (o *Oracle) sweepLoop() {
	ticker := time.NewTicker(15 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-o.ctx.Done():
			return
		case <-ticker.C:
			o.sweepOnce()
		}
	}
}

// SetAuthorityMinBond sets the bond a new `authority/*` chain must post. The
// default is 10,000 NRN; an explicit 0 restores observe mode (no requirement).
func (o *Oracle) SetAuthorityMinBond(min uint64) error {
	return o.checkpoint.registry.SetMinAuthorityBond(min)
}

// SetAuthorityOperator records an operator's kind, long-term key and scopes. It is
// a local, trusted call; no network route reaches it.
func (o *Oracle) SetAuthorityOperator(e registry.OperatorEntry) error {
	return o.checkpoint.registry.SetOperator(e)
}

// ResolveAuthorityViolation marks a recorded authority violation resolved
// (FINDINGS H3). It is a local, trusted call reached only through the
// token-gated internal route. When the chain has no open violation left, the
// proof window of each of its provisional checkpoints is restarted from now
// (the clock was paused while the Oracle refused finality).
func (o *Oracle) ResolveAuthorityViolation(key, by, reason string) (*registry.Violation, error) {
	o.checkpoint.mu.Lock()
	defer o.checkpoint.mu.Unlock()
	chainID, err := o.checkpoint.registry.ResolveViolation(key, by, reason)
	if err != nil {
		return nil, err
	}
	if len(o.checkpoint.registry.OpenViolations(chainID)) == 0 {
		deadline := time.Now().UTC().Add(proofWindowFor(o, chainID))
		changed := false
		for _, rec := range o.checkpoint.records {
			if rec != nil && rec.Source == "" && rec.Status == types.CheckpointProvisional &&
				rec.Checkpoint.ChainID == chainID && rec.FinalBy.Before(deadline) {
				rec.FinalBy = deadline
				changed = true
			}
		}
		if changed {
			if err := o.persistCheckpointLocked(); err != nil {
				return nil, err
			}
		}
	}
	for _, v := range o.checkpoint.registry.Violations(chainID) {
		if v.Key == key {
			out := v
			return &out, nil
		}
	}
	return nil, fmt.Errorf("violation %q vanished after resolution", key)
}

// AuthorityViolations lists the proven violations recorded against a chain.
func (o *Oracle) AuthorityViolations(chainID string) []registry.Violation {
	return o.checkpoint.registry.Violations(chainID)
}

// AuthorityFinding is the result of checking one reported record.
type AuthorityFinding struct {
	Verified  bool
	Violation *registry.Violation // set when the record proved misuse
	Err       error               // why the record did not verify (nil when Verified)
}

// ReportAuthorityRecord is the verifier predicate "the record verifies and its scope
// is covered". A verifier (or the operator's own chain) hands the Oracle a record
// from `authority/<operator>`. The Oracle verifies it at `asOf` against the
// operator's entry and:
//
//   - a record that verifies is remembered; a second, different verifying record
//     that chains onto the same predecessor is equivocation;
//   - a record whose signature, certificate and witness are valid but whose tier or
//     scope the operator was never granted (ErrScope, ErrTier) is a scope violation.
//     Those two checks run last in Verify, so reaching them proves the operator
//     itself signed the record;
//   - any other failure (bad signature, expired certificate, weak witness) is
//     returned in Err and is NOT slashed: a third party could have forged it.
//
// A violation burns part of the chain's bond (same policy as a missed proof window),
// queues consensus evidence and holds approval of the chain's checkpoints.
//
// reportedPub is used only when the Oracle has no stored key for the operator and
// none of the chain's registered authors has the operator's address; it must hash
// to the operator address. Trust-on-first-use binding, then fixed (D12, D14).
func (o *Oracle) ReportAuthorityRecord(chainID string, rec *authority.Record, reportedPub []byte, asOf time.Time) (*AuthorityFinding, error) {
	operator, ok := registry.AuthorityOperator(chainID)
	if !ok {
		return nil, fmt.Errorf("%q is not an authority chain", chainID)
	}
	if rec == nil || rec.Operator != operator {
		return nil, fmt.Errorf("record operator does not match chain %s", chainID)
	}
	o.checkpoint.mu.Lock()
	defer o.checkpoint.mu.Unlock()
	reg, ok := o.checkpoint.registry.Get(chainID)
	if !ok {
		return nil, fmt.Errorf("authority chain %s is not registered", chainID)
	}
	entry, err := o.resolveOperatorLocked(operator, reg, reportedPub)
	if err != nil {
		return nil, err
	}
	verifyErr := authority.Verify(rec, authority.Registry{Operators: map[string]authority.Operator{operator: {
		Address: entry.Address, Kind: authority.OperatorKind(entry.Kind), LongTermPub: entry.LongTermPub,
		Scopes: entry.Scopes, RetiredSessions: entry.RetiredSessions,
	}}}, asOf)
	recordHash := fmt.Sprintf("%x", rec.Hash)
	switch {
	case verifyErr == nil:
		other, conflict, err := o.checkpoint.registry.ObserveAuthorityRecord(operator, fmt.Sprintf("%x", rec.PrevRecordHash), recordHash)
		if err != nil {
			return nil, err
		}
		if conflict {
			v, err := o.recordAuthorityViolationLocked(chainID, registry.ViolationEquivocation, recordHash, other,
				"two verifying records chain onto one predecessor")
			if err != nil {
				return nil, err
			}
			return &AuthorityFinding{Verified: true, Violation: v}, nil
		}
		return &AuthorityFinding{Verified: true}, nil
	case errors.Is(verifyErr, authority.ErrScope) || errors.Is(verifyErr, authority.ErrTier):
		v, err := o.recordAuthorityViolationLocked(chainID, registry.ViolationScope, recordHash, "", verifyErr.Error())
		if err != nil {
			return nil, err
		}
		return &AuthorityFinding{Violation: v, Err: verifyErr}, nil
	default:
		return &AuthorityFinding{Err: verifyErr}, nil
	}
}

// resolveOperatorLocked finds the operator's entry, binding a key on first use.
func (o *Oracle) resolveOperatorLocked(operator string, reg *types.ChainRegistration, reportedPub []byte) (registry.OperatorEntry, error) {
	if e, ok := o.checkpoint.registry.Operator(operator); ok {
		return e, nil
	}
	var pub []byte
	for _, a := range reg.Authors {
		if a.Address == operator {
			pub = a.PubKey
		}
	}
	if pub == nil {
		pub = reportedPub
	}
	if len(pub) != 33 {
		return registry.OperatorEntry{}, fmt.Errorf("no long-term key known for operator %s", operator)
	}
	if addr, err := knirvsigning.Address(pub, knirvsigning.DefaultAddressPrefix); err != nil || addr != operator {
		return registry.OperatorEntry{}, fmt.Errorf("long-term key does not hash to operator address %s", operator)
	}
	// Conservative defaults: a boot node, granted only its own address.
	e := registry.OperatorEntry{Address: operator, Kind: "boot", LongTermPub: append([]byte(nil), pub...), Scopes: []string{operator}}
	if err := o.checkpoint.registry.SetOperator(e); err != nil {
		return registry.OperatorEntry{}, err
	}
	return e, nil
}

// recordAuthorityViolationLocked burns bond, queues evidence and stores the
// violation, once per (kind, record). Caller holds checkpoint.mu.
func (o *Oracle) recordAuthorityViolationLocked(chainID, kind, recordHash, other, reason string) (*registry.Violation, error) {
	operator, _ := registry.AuthorityOperator(chainID)
	height := uint64(0)
	if o.consensusEngine != nil {
		height = uint64(o.consensusEngine.GetHeight())
	}
	v := registry.Violation{Key: kind + "|" + operator + "|" + recordHash, Kind: kind, Operator: operator, ChainID: chainID,
		RecordHash: recordHash, OtherHash: other, Reason: reason, OccurredAt: time.Now().UTC()}
	for _, have := range o.checkpoint.registry.Violations(chainID) {
		if have.Key == v.Key {
			return &have, nil
		}
	}
	bondOwner := ""
	if reg, ok := o.checkpoint.registry.Get(chainID); ok && reg.BondRemaining > 0 && o.economicsEngine != nil {
		requested := (reg.BondRemaining*DefaultCheckpointSlashNumer + DefaultCheckpointSlashDenom - 1) / DefaultCheckpointSlashDenom
		bond, actual, err := o.economicsEngine.SlashChainBond(chainID, kind+": "+reason, new(big.Int).SetUint64(requested))
		if err != nil {
			return nil, fmt.Errorf("slash chain bond: %w", err)
		}
		v.Amount = actual.Uint64()
		bondOwner = bond.Owner.String()
		if err := o.checkpoint.registry.ApplySlash(chainID, v.Amount); err != nil {
			return nil, err
		}
		if err := o.persistRegistry(); err != nil {
			return nil, err
		}
	}
	if _, err := o.checkpoint.registry.AddViolation(v); err != nil {
		return nil, err
	}
	if o.consensusEngine != nil {
		_ = o.consensusEngine.AddEvidence(consensus.AuthorityViolationEvidence{
			SchemaVersion: consensus.AuthorityViolationSchema, Kind: kind, Operator: operator, ChainID: chainID,
			RecordHash: recordHash, OtherHash: other, Reason: reason, BondOwner: bondOwner, Amount: v.Amount,
			OracleHeight: height, OccurredAt: v.OccurredAt,
		})
	}
	o.logger.Warn("authority violation", zap.String("chain", chainID), zap.String("kind", kind), zap.String("record", recordHash), zap.Uint64("slashed", v.Amount))
	return &v, nil
}
