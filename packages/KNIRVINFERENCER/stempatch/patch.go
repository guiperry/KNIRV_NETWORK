// Package stempatch is the Stem-side signed-patch path (Scope 4.2-D, T-703).
//
// A Stem proposes a patch: new values for named Cortex fields, signed by the Stem.
// The signature check is a caller-supplied seam (SDK canonical signing; this package
// holds no keys and does no crypto beyond SHA-256 for the digest). Only the fields in
// AutoApproveFields may apply without the owner. Every other patch waits for an owner
// approval, checked by a second seam. Approved patches apply when the Cortex is
// unlocked; while it is locked they queue, in order.
//
// Every decision is logged before it changes state, and a failed log write blocks it
// (fail closed), the same rule as stemrelease. Trust levels are stemrelease's
// (OQ-492 A); the level is set by the caller from the KNIRV-run registry.
package stempatch

import (
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"sort"
	"time"

	"github.com/guiperry/knirv-inference-go/stemrelease"
)

var (
	ErrNotConfigured  = errors.New("stempatch: engine is missing a verifier, log, store, writer or lock state")
	ErrPatchID        = errors.New("stempatch: patch has no id")
	ErrPatchEmpty     = errors.New("stempatch: patch has no fields, or a field has no name")
	ErrPatchStem      = errors.New("stempatch: patch is for another Stem")
	ErrPatchCortex    = errors.New("stempatch: patch names no Cortex")
	ErrPatchLevel     = errors.New("stempatch: proposing Stem is below the known trust level")
	ErrPatchSignature = errors.New("stempatch: patch signature missing or invalid")
	ErrOwnerApproval  = errors.New("stempatch: owner approval missing or invalid")
	ErrNotPending     = errors.New("stempatch: no pending patch with that id")
	ErrWriteFailed    = errors.New("stempatch: the Cortex write failed")
	ErrLogFailed      = errors.New("stempatch: owner log write failed; nothing changed")
	ErrStore          = errors.New("stempatch: patch store failed")
)

// Log outcomes. Each is one owner-log entry; they are written before the change they name.
const (
	OutcomePendingOwner  = "patch_pending_owner"
	OutcomeQueued        = "patch_queued"
	OutcomeOwnerApproved = "patch_owner_approved"
	OutcomeApplied       = "patch_applied"
	OutcomeRefused       = "patch_refused"
)

// Decisions returned by Propose and ApproveOwner.
const (
	DecisionPendingOwner = "pending_owner"
	DecisionQueued       = "queued"
	DecisionApplied      = "applied"
)

// AutoApproveFields is the one named list that may apply without the owner: low-risk
// display and preference fields only (SUP ruling on OQ-459, flagged as a SUP assumption
// for owner confirmation). Every other field, including grants, trust levels, keys,
// identity ids, payment and capabilities, needs an owner approval.
var AutoApproveFields = []string{
	"display_name",
	"avatar",
	"theme",
	"locale",
	"timezone",
	"notification_preferences",
}

var autoSet = func() map[string]bool {
	m := make(map[string]bool, len(AutoApproveFields))
	for _, f := range AutoApproveFields {
		m[f] = true
	}
	return m
}()

// AutoApprovable reports whether every field in fields is on the auto-approve list.
// An empty patch is never auto-approvable.
func AutoApprovable(fields map[string][]byte) bool {
	if len(fields) == 0 {
		return false
	}
	for name := range fields {
		if !autoSet[name] {
			return false
		}
	}
	return true
}

// Patch is one Stem proposal: new values for named fields of one Cortex.
type Patch struct {
	PatchID    string
	StemID     string
	CortexID   string
	ProposedAt time.Time
	Fields     map[string][]byte
	Signature  []byte // the Stem's signature over Digest(), checked by Engine.VerifyPatch
}

// fieldNames returns the field names in sorted order.
func (p Patch) fieldNames() []string {
	names := make([]string, 0, len(p.Fields))
	for name := range p.Fields {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// Digest is the canonical SHA-256 over the patch content. Each item is length-prefixed,
// so no two different patches share an encoding. Fields are sorted by name.
func (p Patch) Digest() [32]byte {
	h := sha256.New()
	put := func(s string) {
		var n [8]byte
		binary.BigEndian.PutUint64(n[:], uint64(len(s)))
		h.Write(n[:])
		h.Write([]byte(s))
	}
	put("knirv.stem.patch.v1")
	put(p.PatchID)
	put(p.StemID)
	put(p.CortexID)
	put(p.ProposedAt.UTC().Format(time.RFC3339Nano))
	names := p.fieldNames()
	put(fmt.Sprint(len(names)))
	for _, name := range names {
		put(name)
		put(string(p.Fields[name]))
	}
	var out [32]byte
	copy(out[:], h.Sum(nil))
	return out
}

// checkPatch validates the proposal's shape and who proposes it. It does no crypto.
func checkPatch(p Patch, who stemrelease.Principal) error {
	if p.PatchID == "" {
		return ErrPatchID
	}
	if len(p.Fields) == 0 {
		return ErrPatchEmpty
	}
	for name := range p.Fields {
		if name == "" {
			return ErrPatchEmpty
		}
	}
	if p.StemID == "" || p.StemID != who.StemID {
		return ErrPatchStem
	}
	if p.CortexID == "" {
		return ErrPatchCortex
	}
	if !who.Level.Meets(stemrelease.Known) {
		return ErrPatchLevel
	}
	if len(p.Signature) == 0 {
		return ErrPatchSignature
	}
	return nil
}
