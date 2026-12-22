package stempatch

import (
	"fmt"
	"strings"
	"time"

	"github.com/guiperry/knirv-inference-go/stemrelease"
)

// PatchStore holds patches by id and keeps List in the order they were Put.
type PatchStore interface {
	Put(p Patch) error
	Get(id string) (Patch, bool)
	Delete(id string) error
	List() []Patch
}

// PatchWriter writes approved fields to the Cortex. It must be idempotent by PatchID:
// Flush can retry a patch whose queue entry could not be removed after a write.
type PatchWriter interface {
	WritePatch(p Patch) error
}

// Engine decides what happens to a Stem's patch.
//
//   - VerifyPatch checks the Stem's signature over Patch.Digest() (SDK canonical signing).
//   - VerifyOwner checks an owner approval over the same digest.
//   - Log is the owner log; every decision is appended before it changes state.
//   - Pending holds patches waiting for an owner approval.
//   - Queued holds approved patches waiting for the Cortex to unlock.
//   - Unlocked reports whether the Cortex is unlocked now.
type Engine struct {
	VerifyPatch func(digest [32]byte, sig []byte) error
	VerifyOwner func(digest [32]byte, approval []byte) error
	Log         stemrelease.ReleaseLog
	Pending     PatchStore
	Queued      PatchStore
	Writer      PatchWriter
	Unlocked    func() bool
	Now         func() time.Time
}

func (e *Engine) configured() bool {
	return e != nil && e.VerifyPatch != nil && e.VerifyOwner != nil && e.Log != nil &&
		e.Pending != nil && e.Queued != nil && e.Writer != nil && e.Unlocked != nil
}

func (e *Engine) now() time.Time {
	if e.Now != nil {
		return e.Now()
	}
	return time.Now()
}

// record appends one owner-log entry. A failed append is ErrLogFailed.
func (e *Engine) record(p Patch, outcome, reason string) error {
	err := e.Log.Append(stemrelease.LogEntry{
		At:        e.now(),
		GrantID:   "patch:" + p.PatchID,
		StemID:    p.StemID,
		CortexID:  p.CortexID,
		ValueName: strings.Join(p.fieldNames(), ","),
		Outcome:   outcome,
		Reason:    reason,
	})
	if err != nil {
		return fmt.Errorf("%w: %v", ErrLogFailed, err)
	}
	return nil
}

// refuse logs a refusal and returns cause. If the log write fails, that error wins.
func (e *Engine) refuse(p Patch, cause error) error {
	if lerr := e.record(p, OutcomeRefused, cause.Error()); lerr != nil {
		return lerr
	}
	return cause
}

// Propose takes a Stem's patch. Auto-approvable patches are placed at once (applied if
// unlocked, else queued). Any other patch waits for the owner.
func (e *Engine) Propose(p Patch, who stemrelease.Principal) (string, error) {
	if !e.configured() {
		return "", ErrNotConfigured
	}
	if err := checkPatch(p, who); err != nil {
		return "", e.refuse(p, err)
	}
	if err := e.VerifyPatch(p.Digest(), p.Signature); err != nil {
		return "", e.refuse(p, fmt.Errorf("%w: %v", ErrPatchSignature, err))
	}
	if AutoApprovable(p.Fields) {
		return e.place(p)
	}
	return e.hold(p)
}

// hold parks a patch for the owner.
func (e *Engine) hold(p Patch) (string, error) {
	if err := e.record(p, OutcomePendingOwner, ""); err != nil {
		return "", err
	}
	if err := e.Pending.Put(p); err != nil {
		return "", fmt.Errorf("%w: %v", ErrStore, err)
	}
	return DecisionPendingOwner, nil
}

// place puts an approved patch where it belongs: applied if unlocked, else queued.
func (e *Engine) place(p Patch) (string, error) {
	if !e.Unlocked() {
		if err := e.record(p, OutcomeQueued, ""); err != nil {
			return "", err
		}
		if err := e.Queued.Put(p); err != nil {
			return "", fmt.Errorf("%w: %v", ErrStore, err)
		}
		return DecisionQueued, nil
	}
	if err := e.apply(p); err != nil {
		return "", err
	}
	return DecisionApplied, nil
}

// apply logs the write first, then writes. A failed write is logged as refused, so the
// log's last entry for a patch that failed is "refused".
func (e *Engine) apply(p Patch) error {
	if err := e.record(p, OutcomeApplied, ""); err != nil {
		return err
	}
	if err := e.Writer.WritePatch(p); err != nil {
		werr := fmt.Errorf("%w: %v", ErrWriteFailed, err)
		if lerr := e.record(p, OutcomeRefused, werr.Error()); lerr != nil {
			return lerr
		}
		return werr
	}
	return nil
}

// ApproveOwner applies an owner approval to a pending patch. A bad or missing approval
// is refused and the patch stays pending. On a good approval the patch is placed as
// Propose would place it. If placing fails the patch goes back to pending.
func (e *Engine) ApproveOwner(patchID string, approval []byte) (string, error) {
	if !e.configured() {
		return "", ErrNotConfigured
	}
	p, ok := e.Pending.Get(patchID)
	if !ok {
		return "", ErrNotPending
	}
	if len(approval) == 0 {
		return "", e.refuse(p, ErrOwnerApproval)
	}
	if err := e.VerifyOwner(p.Digest(), approval); err != nil {
		return "", e.refuse(p, fmt.Errorf("%w: %v", ErrOwnerApproval, err))
	}
	if err := e.record(p, OutcomeOwnerApproved, ""); err != nil {
		return "", err
	}
	if err := e.Pending.Delete(patchID); err != nil {
		return "", fmt.Errorf("%w: %v", ErrStore, err)
	}
	decision, err := e.place(p)
	if err != nil {
		// Put the patch back so the owner can retry. The log already has owner_approved.
		if perr := e.Pending.Put(p); perr != nil {
			return "", fmt.Errorf("%w: %v (after %v)", ErrStore, perr, err)
		}
		return "", err
	}
	return decision, nil
}

// Flush applies queued patches in order while the Cortex is unlocked. It stops at the
// first failure and leaves that patch and the rest queued. It returns how many it applied.
func (e *Engine) Flush() (int, error) {
	if !e.configured() {
		return 0, ErrNotConfigured
	}
	if !e.Unlocked() {
		return 0, nil
	}
	n := 0
	for _, p := range e.Queued.List() {
		if err := e.apply(p); err != nil {
			return n, err
		}
		if err := e.Queued.Delete(p.PatchID); err != nil {
			return n, fmt.Errorf("%w: %v", ErrStore, err)
		}
		n++
	}
	return n, nil
}
