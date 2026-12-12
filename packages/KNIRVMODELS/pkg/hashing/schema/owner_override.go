package schema

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// OwnerOverride v1 (T-266 unit K6; owner answers OQ-8 B, OQ-9 A, OQ-13 D).
//
// An OwnerOverride records one confirmed human override: the supervisor's
// decision that the owner rejected, and the owner's chosen action and next
// phase, for the same context (the anchor episode). It is a sibling of
// ContrastSet v1 inside the contrastive framework: it is listed in the
// DatasetManifest and locked into the anchor episode's split.
//
// It is inert in K6: nothing writes or trains on it yet. The cycle writes it
// in K2, together with the admission ledger line; training is a later unit.
const (
	OwnerOverrideKind = "owner_override"

	// OwnerConfirmationRubricV1 is the review rubric of an owner-confirmed
	// override. The owner's signed SupervisionConfirmation (K3) is the review.
	OwnerConfirmationRubricV1 = "owner-confirmation-v1"

	// MaxOwnerOverrideReasonBytes caps the redacted owner note (OQ-9 A).
	MaxOwnerOverrideReasonBytes = 512
)

var (
	ErrOverrideNotApproved      = errors.New("owner override: review is not approved")
	ErrOverrideNoChange         = errors.New("owner override: chosen decision equals rejected decision")
	ErrOverrideStopOrAbort      = errors.New("owner override: chosen action is stop or abort")
	ErrOverrideReasonTooLong    = errors.New("owner override: reason exceeds 512 bytes")
	ErrOverrideReviewerMismatch = errors.New("owner override: reviewer is not the Cortex")
)

// OverrideDecision is one side of an override: an action and the next phase.
type OverrideDecision struct {
	Action    string    `json:"action"`
	NextPhase PhaseName `json:"next_phase"`
}

type OwnerOverride struct {
	SchemaVersion      int              `json:"schema_version"`
	OverrideID         string           `json:"override_id"`
	AnchorEpisodeID    string           `json:"anchor_episode_id"`
	Rejected           OverrideDecision `json:"rejected"`
	Chosen             OverrideDecision `json:"chosen"`
	Reason             string           `json:"reason"`
	LabelSource        LabelSource      `json:"label_source"`
	Review             ReviewInfo       `json:"review"`
	ConfirmationDigest string           `json:"confirmation_digest"`
	StemID             string           `json:"stem_id"`
	CortexID           string           `json:"cortex_id"`
}

// stopOrAbort reports whether an action ends the run instead of choosing a
// different path. OQ-8 B: stops and aborts are never admitted as contrast.
func stopOrAbort(action string) bool {
	switch strings.ToLower(strings.TrimSpace(action)) {
	case "stop", "abort":
		return true
	}
	return false
}

func (o *OwnerOverride) Validate() error {
	if o.SchemaVersion != SupervisionSchemaVersion {
		return fmt.Errorf("%w: got %d, want %d", ErrInvalidSchemaVersion, o.SchemaVersion, SupervisionSchemaVersion)
	}
	required := []struct{ name, v string }{
		{"override_id", o.OverrideID},
		{"anchor_episode_id", o.AnchorEpisodeID},
		{"rejected.action", o.Rejected.Action},
		{"chosen.action", o.Chosen.Action},
		{"chosen.next_phase", string(o.Chosen.NextPhase)},
		{"confirmation_digest", o.ConfirmationDigest},
		{"stem_id", o.StemID},
		{"cortex_id", o.CortexID},
	}
	for _, r := range required {
		if strings.TrimSpace(r.v) == "" {
			return fmt.Errorf("%w: %s", ErrMissingRequiredField, r.name)
		}
	}
	if o.Chosen == o.Rejected {
		return ErrOverrideNoChange
	}
	if stopOrAbort(o.Chosen.Action) {
		return ErrOverrideStopOrAbort
	}
	if len(o.Reason) > MaxOwnerOverrideReasonBytes {
		return ErrOverrideReasonTooLong
	}
	if o.LabelSource != LabelSourceHumanReview {
		return fmt.Errorf("invalid label_source for owner override: %s", o.LabelSource)
	}
	if o.Review.Status != ReviewStatusApproved {
		return ErrOverrideNotApproved
	}
	if o.Review.RubricVersion != OwnerConfirmationRubricV1 {
		return fmt.Errorf("invalid rubric_version for owner override: %s", o.Review.RubricVersion)
	}
	if o.Review.Reviewer != o.CortexID {
		return ErrOverrideReviewerMismatch
	}
	return nil
}

// ComputeOwnerOverrideID hashes every field except override_id, in the same
// style as ComputeContrastSetID.
func (o *OwnerOverride) ComputeOwnerOverrideID() string {
	type canonicalOverride struct {
		SchemaVersion      int              `json:"schema_version"`
		Kind               string           `json:"kind"`
		AnchorEpisodeID    string           `json:"anchor_episode_id"`
		Rejected           OverrideDecision `json:"rejected"`
		Chosen             OverrideDecision `json:"chosen"`
		Reason             string           `json:"reason"`
		LabelSource        LabelSource      `json:"label_source"`
		Review             ReviewInfo       `json:"review"`
		ConfirmationDigest string           `json:"confirmation_digest"`
		StemID             string           `json:"stem_id"`
		CortexID           string           `json:"cortex_id"`
	}
	co := canonicalOverride{
		SchemaVersion:      o.SchemaVersion,
		Kind:               OwnerOverrideKind,
		AnchorEpisodeID:    o.AnchorEpisodeID,
		Rejected:           o.Rejected,
		Chosen:             o.Chosen,
		Reason:             o.Reason,
		LabelSource:        o.LabelSource,
		Review:             o.Review,
		ConfirmationDigest: o.ConfirmationDigest,
		StemID:             o.StemID,
		CortexID:           o.CortexID,
	}
	data, _ := json.Marshal(co)
	hash := sha256.Sum256(data)
	return "sha256:" + hex.EncodeToString(hash[:])
}

func (o *OwnerOverride) VerifyOwnerOverrideID() error {
	expected := o.ComputeOwnerOverrideID()
	if o.OverrideID != expected {
		return fmt.Errorf("%w: override_id %s != computed %s", ErrHashMismatch, o.OverrideID, expected)
	}
	return nil
}
