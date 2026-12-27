package oracle

import (
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/guiperry/knirv-sdk-go/signing"
	"github.com/knirvcorp/knirvoracle/internal/oracle/promotion"
)

// T-222 E3a: the promotion entry point inside the Oracle child (design §3.3,
// §3.8, §10.1; OQ-38 = D). It is the only writer of promotion.json, and it
// applies the E1 resume rule when the Oracle starts.
//
// Held, named, not built here:
//   - quorum signature verification against the head-committed validator set
//     (E1b; its SDK purpose label still needs a board question). Until a
//     QuorumVerifier is injected, every submit is refused no_validator_set
//     (design §10.2: fail closed until the enrolment unit lands);
//   - the owner veto route (POST /oracle/v3/failover/veto), its durable
//     promotion_veto.json and the production wiring of the genesis veto key
//     (OQ-44, OQ-46). The verify-and-abort step (SubmitVeto) is built;
//   - the gateway floor and T3b (E4, OQ-40);
//   - adoption of the verified replica snapshot by the promoted active (see
//     ErrPromotionAdoptionMissing). Until it exists, an active Oracle refuses
//     to start on a record that asks it to sign the first new-epoch head.

var (
	// ErrNoValidatorSet: no quorum verifier is configured, so no promotion
	// can be authorised (design §10.2 no_validator_set).
	ErrNoValidatorSet = errors.New("promotion: no_validator_set (no quorum verifier configured)")
	// ErrPromotionNotStandby: promotion records are submitted and cancelled
	// only on a standby, before its swap.
	ErrPromotionNotStandby = errors.New("promotion: only a standby Oracle accepts or cancels a promotion")
	// ErrPromotionDiverged: a diverged or empty mirror cannot be promoted
	// (design §3.3 precondition).
	ErrPromotionDiverged = errors.New("promotion: the standby mirror is diverged or has no verified head")
	// ErrPromotionNothingPending: cancel needs a pending record.
	ErrPromotionNothingPending = errors.New("promotion: no pending promotion to cancel")
	// ErrPromotionAdoptionMissing: the active role was granted on a record
	// that asks this node to sign the first new-epoch head, but the step that
	// adopts the verified replica snapshot into the active ledger and head
	// chain does not exist yet (E3 design gap). Refusing the start is the
	// fail-closed answer: an active that signed from its local genesis ledger
	// would fork the chain.
	ErrPromotionAdoptionMissing = errors.New("promotion: promotion_adoption_missing (the active cannot sign the first new-epoch head until the replica snapshot is adopted)")
	// ErrPromotionVetoWindowActive: the node holds the active role while the
	// record is still inside its veto window. The swap must never happen
	// before the deadline (design §10.1), so the start is refused.
	ErrPromotionVetoWindowActive = errors.New("promotion: active role inside the veto window")
	// ErrPromotionInconsistent: an aborted record, yet the persisted head is
	// already at its to_epoch (E1 V N2). An abort happens only before the
	// swap, so the files disagree; the start is refused for the operator.
	ErrPromotionInconsistent = errors.New("promotion: promotion_inconsistent (aborted record but a head at its to_epoch exists)")
)

// QuorumVerifier checks a record's quorum signatures against the validator set
// committed at the record's base head (E1b). Production injects none yet.
type QuorumVerifier interface {
	VerifyPromotionQuorum(rec promotion.Record, base promotion.HeadRef) error
}

// PromotionStatus is the read-only view served on the status route and read by
// the launcher before the AppRole swap. It carries no key material.
type PromotionStatus struct {
	// State is "none", "pending", "promoted" or "aborted".
	State string `json:"state"`
	// Action is the resume decision for this node now (continue, veto_window,
	// promotion_pending, sign_first), or empty when there is no record.
	Action           string `json:"action,omitempty"`
	FromEpoch        uint64 `json:"from_epoch,omitempty"`
	ToEpoch          uint64 `json:"to_epoch,omitempty"`
	Epoch            uint64 `json:"epoch"`
	VetoDeadlineUnix int64  `json:"veto_deadline_unix,omitempty"`
	AbortReason      string `json:"abort_reason,omitempty"`
	// ReadyToSwap is true only on a standby whose pending record is past its
	// veto deadline: the one state in which the launcher may swap the role.
	ReadyToSwap bool `json:"ready_to_swap"`
	// Error is the reason the node refuses to resume, when it does.
	Error string `json:"error,omitempty"`
}

// activeAdoptionAvailable says whether a promoted active can adopt the verified
// replica snapshot and sign the first new-epoch head (T-222 E3 V t2f R1). The
// adoption step is not built: an active refuses sign_first with
// ErrPromotionAdoptionMissing. While this is false a standby never reports
// ready_to_swap, so the launcher never swaps the AppRole into a start that is
// known to be refused. Only the adoption unit (and tests) may change it.
var activeAdoptionAvailable = false

// promotionDeps are the Oracle facts the runtime needs. They are functions so
// the runtime is testable without a whole Oracle.
type promotionDeps struct {
	dir       string
	networkID string
	chainID   string
	mode      string
	// persistedEpoch is the epoch of the last persisted head (0 when none).
	persistedEpoch func() uint64
	// verifiedHead returns the standby's last verified head, or an error when
	// the mirror is diverged or empty.
	verifiedHead func() (promotion.HeadRef, error)
	now          func() time.Time
}

type promotionRuntime struct {
	mu     sync.Mutex
	deps   promotionDeps
	quorum QuorumVerifier
	rec    *promotion.Record

	// vetoKey is the chained owner veto key (zero = none held) and rootKey the
	// Oracle root public key it must never equal (design §11.2, OQ-46 = A).
	vetoKey promotion.VetoKey
	rootKey string
	vetoes  *promotion.VetoLedger
}

// newPromotionRuntime reads promotion.json and applies the resume rule for the
// node's role. An error refuses the Oracle start (fail closed, S6).
func newPromotionRuntime(d promotionDeps) (*promotionRuntime, error) {
	if d.now == nil {
		d.now = time.Now
	}
	// The veto nonce ledger is read first. An unreadable ledger refuses the
	// start (fail closed): it must never read as "no vetoes used".
	vetoes, err := promotion.ReadVetoLedger(d.dir)
	if err != nil {
		return nil, err
	}
	p := &promotionRuntime{deps: d, vetoes: vetoes}
	rec, err := promotion.ReadRecord(d.dir)
	if err != nil {
		return nil, err
	}
	p.rec = rec
	if rec == nil {
		return p, nil
	}
	dec, err := p.resumeLocked()
	if d.mode != ModeActive {
		// A standby never signs: it starts, and its status reports the
		// decision or the reason it refuses to resume (the operator can
		// cancel a pending record; Submit stays refused while one is pending).
		return p, nil
	}
	if err != nil {
		return nil, err
	}
	switch dec.Action {
	case promotion.ActionSignFirst:
		return nil, ErrPromotionAdoptionMissing
	case promotion.ActionVetoWindow, promotion.ActionPending:
		return nil, ErrPromotionVetoWindowActive
	}
	return p, nil
}

func (p *promotionRuntime) role() promotion.Role {
	if p.deps.mode == ModeActive {
		return promotion.RoleActive
	}
	return promotion.RoleStandby
}

// resumeLocked is the E1 rule plus the E3 refusal of an aborted record whose
// to_epoch already has a head (E1 V N2).
func (p *promotionRuntime) resumeLocked() (promotion.Decision, error) {
	persisted := p.deps.persistedEpoch()
	if p.rec != nil && p.rec.State() == promotion.StateAborted && persisted >= p.rec.ToEpoch {
		return promotion.Decision{}, ErrPromotionInconsistent
	}
	return promotion.Resume(p.rec, persisted, p.deps.networkID, p.deps.chainID, p.role(), p.deps.now())
}

// SetQuorumVerifier injects the E1b verifier. nil keeps every submit refused.
func (p *promotionRuntime) SetQuorumVerifier(v QuorumVerifier) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.quorum = v
}

// SetVetoKey injects the chained owner veto key and the root public key. A zero
// key means no veto exists on this network (OQ-46 = A).
func (p *promotionRuntime) SetVetoKey(vk promotion.VetoKey, rootKey string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.vetoKey = vk
	p.rootKey = rootKey
}

// SubmitVeto verifies an owner veto against the pending record and, when it
// holds, aborts the promotion before the swap (design §10.1: the veto is
// re-read immediately before the swap, and it can only stop a swap, never undo
// one). Standby only, pending only. The abort is written durably, so a restart
// or a pre-swap status read sees the record as aborted and never ready.
func (p *promotionRuntime) SubmitVeto(msg signing.SignedMessage) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.deps.mode != ModeStandby {
		return ErrPromotionNotStandby
	}
	if p.rec == nil || p.rec.State() != promotion.StatePending {
		return ErrPromotionNothingPending
	}
	now := p.deps.now()
	if err := promotion.VerifyVeto(*p.rec, msg, p.vetoKey, p.rootKey, now, p.vetoes); err != nil {
		return err
	}
	// VerifyVeto has recorded the nonce in memory. It parsed the same payload
	// just now, so VetoNonce cannot fail here. If the abort cannot be written,
	// the veto did not take effect: release the nonce so the owner can resend
	// the same veto.
	nonce, err := promotion.VetoNonce(msg)
	if err != nil {
		return err
	}
	next := *p.rec
	next.AbortedAtUnix = now.Unix()
	next.AbortReason = "owner veto"
	if err := promotion.WriteRecord(p.deps.dir, next); err != nil {
		p.vetoes.Release(nonce)
		return err
	}
	p.rec = &next
	// The abort is durable first. If the nonce ledger cannot be written, the
	// record is still aborted and never ready, and a replay finds no pending
	// record, so this error only reports that the replay store is not durable.
	if err := p.vetoes.Persist(p.deps.dir); err != nil {
		return fmt.Errorf("promotion: veto applied, nonce ledger not persisted: %w", err)
	}
	return nil
}

// Status reports the record and the resume decision now.
func (p *promotionRuntime) Status() PromotionStatus {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.rec == nil {
		return PromotionStatus{State: "none", Epoch: p.baseEpochLocked()}
	}
	st := PromotionStatus{
		State:            string(p.rec.State()),
		FromEpoch:        p.rec.FromEpoch,
		ToEpoch:          p.rec.ToEpoch,
		VetoDeadlineUnix: p.rec.VetoDeadlineUnix,
		AbortReason:      p.rec.AbortReason,
	}
	dec, err := p.resumeLocked()
	if err != nil {
		st.Error = err.Error()
		return st
	}
	st.Action = string(dec.Action)
	st.Epoch = dec.Epoch
	ready := p.deps.mode == ModeStandby && p.rec.State() == promotion.StatePending &&
		dec.Action == promotion.ActionPending
	if ready && !activeAdoptionAvailable {
		// R1: the far side of the swap would refuse its start; never ready.
		st.Error = ErrPromotionAdoptionMissing.Error()
		ready = false
	}
	st.ReadyToSwap = ready
	return st
}

func (p *promotionRuntime) baseEpochLocked() uint64 {
	if e := p.deps.persistedEpoch(); e > 0 {
		return e
	}
	return 1
}

// Submit admits and durably stores a new pending record (design §3.3
// PROMOTING): standby only, mirror not diverged, the record extends exactly the
// verified head (E1 Admit), and the quorum verifier accepts it. The write is
// serialized under the runtime mutex (E1 V N3).
func (p *promotionRuntime) Submit(rec promotion.Record) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.deps.mode != ModeStandby {
		return ErrPromotionNotStandby
	}
	head, err := p.deps.verifiedHead()
	if err != nil {
		return fmt.Errorf("%w: %v", ErrPromotionDiverged, err)
	}
	if err := promotion.Admit(rec, p.rec, head); err != nil {
		return err
	}
	if err := p.verifyQuorumLocked(rec, head); err != nil {
		return err
	}
	if err := promotion.WriteRecord(p.deps.dir, rec); err != nil {
		return err
	}
	stored := rec
	p.rec = &stored
	return nil
}

// verifyQuorumLocked refuses without a verifier (no_validator_set) and
// otherwise asks the verifier about the record and its base head.
func (p *promotionRuntime) verifyQuorumLocked(rec promotion.Record, head promotion.HeadRef) error {
	if p.quorum == nil {
		return ErrNoValidatorSet
	}
	if err := p.quorum.VerifyPromotionQuorum(rec, head); err != nil {
		return fmt.Errorf("promotion: quorum refused: %w", err)
	}
	return nil
}

// Cancel is the operator cancel before the swap (design §10.1): standby only,
// pending only. The record is kept with the abort marker, so a replay of the
// same decision is refused later (E1 admitAfter).
func (p *promotionRuntime) Cancel(reason string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.deps.mode != ModeStandby {
		return ErrPromotionNotStandby
	}
	if p.rec == nil || p.rec.State() != promotion.StatePending {
		return ErrPromotionNothingPending
	}
	reason = strings.TrimSpace(reason)
	if reason == "" {
		reason = "operator cancel"
	}
	next := *p.rec
	next.AbortedAtUnix = p.deps.now().Unix()
	next.AbortReason = reason
	if err := promotion.WriteRecord(p.deps.dir, next); err != nil {
		return err
	}
	p.rec = &next
	return nil
}

// headRefFromSnapshot turns the follower's verified head into the E1 HeadRef.
func headRefFromSnapshot(networkID, chainID string, h headFacts) (promotion.HeadRef, error) {
	if h.seq == 0 {
		return promotion.HeadRef{}, errors.New("no verified head")
	}
	return promotion.HeadRef{
		NetworkID:     networkID,
		OracleChainID: chainID,
		Epoch:         h.epoch,
		Seq:           h.seq,
		Hash:          h.hash,
		StateRoot:     h.stateRoot,
	}, nil
}

type headFacts struct {
	epoch     uint64
	seq       uint64
	hash      string
	stateRoot string
}

// initPromotion wires the runtime to this Oracle. It runs after the ledger,
// the replication source and the follower are up.
func (o *Oracle) initPromotion() error {
	p, err := newPromotionRuntime(promotionDeps{
		dir:            o.config.DataDir,
		networkID:      o.config.NetworkID,
		chainID:        o.config.ChainID,
		mode:           o.Mode(),
		persistedEpoch: o.promotionPersistedEpoch,
		verifiedHead:   o.promotionVerifiedHead,
	})
	if err != nil {
		return err
	}
	o.promotion = p
	return nil
}

// promotionPersistedEpoch is the highest epoch this node holds a head for: its
// own head chain, and on a standby the verified mirror head.
func (o *Oracle) promotionPersistedEpoch() uint64 {
	var epoch uint64
	if s := o.replication; s != nil {
		s.mu.Lock()
		if n := len(s.heads); n > 0 {
			epoch = s.heads[n-1].Head.Epoch
		}
		s.mu.Unlock()
	}
	if o.follower != nil {
		if e := o.follower.Snapshot().Head.Head.Epoch; e > epoch {
			epoch = e
		}
	}
	return epoch
}

// promotionVerifiedHead is the standby's last verified head; a diverged mirror
// or one with no head refuses.
func (o *Oracle) promotionVerifiedHead() (promotion.HeadRef, error) {
	if o.follower == nil {
		return promotion.HeadRef{}, errors.New("no standby mirror")
	}
	if o.follower.Status().Diverged {
		return promotion.HeadRef{}, errors.New("mirror is diverged")
	}
	h := o.follower.Snapshot().Head.Head
	hash, err := h.Hash()
	if err != nil {
		return promotion.HeadRef{}, err
	}
	return headRefFromSnapshot(o.config.NetworkID, o.config.ChainID, headFacts{epoch: h.Epoch, seq: h.Seq, hash: hash, stateRoot: h.StateRoot})
}

// PromotionStatus is the read-only promotion view (none when the runtime is
// not wired, e.g. in tests that build a bare Oracle).
func (o *Oracle) PromotionStatus() PromotionStatus {
	if o.promotion == nil {
		return PromotionStatus{State: "none"}
	}
	return o.promotion.Status()
}

// SubmitPromotion stores a new pending promotion record on a standby.
func (o *Oracle) SubmitPromotion(rec promotion.Record) error {
	if o.promotion == nil {
		return ErrNoValidatorSet
	}
	return o.promotion.Submit(rec)
}

// CancelPromotion aborts the pending promotion on a standby before its swap.
func (o *Oracle) CancelPromotion(reason string) error {
	if o.promotion == nil {
		return ErrPromotionNothingPending
	}
	return o.promotion.Cancel(reason)
}

// SetPromotionVetoKey injects the owner veto key and the root public key.
func (o *Oracle) SetPromotionVetoKey(vk promotion.VetoKey, rootKey string) {
	if o.promotion != nil {
		o.promotion.SetVetoKey(vk, rootKey)
	}
}

// SubmitPromotionVeto verifies a signed owner veto and aborts the pending
// promotion on a standby before its swap.
func (o *Oracle) SubmitPromotionVeto(msg signing.SignedMessage) error {
	if o.promotion == nil {
		return ErrPromotionNothingPending
	}
	return o.promotion.SubmitVeto(msg)
}

// SetPromotionQuorumVerifier injects the E1b quorum verifier.
func (o *Oracle) SetPromotionQuorumVerifier(v QuorumVerifier) {
	if o.promotion != nil {
		o.promotion.SetQuorumVerifier(v)
	}
}
