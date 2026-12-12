package schema

import (
	"errors"
	"fmt"
	"strings"
)

// T-266 K1: the Override block of an OutcomeLabel. When a human went against the
// supervisor, the bit alone says "not this"; the block records "this instead", so
// the owner's choice can be learned as a contrast (never as gold). It is optional:
// an outcome without it is never a contrast, and an episode without it has the same
// canonical bytes, hence the same episode id, as before this type existed.

// ErrInvalidOverride wraps every Override block validation failure.
var ErrInvalidOverride = errors.New("invalid override block")

const (
	// OverrideVTScopeHumanPath says the outcome's Verified and TestsPassed flags
	// describe the path the HUMAN took (the supervisor's decision never ran).
	OverrideVTScopeHumanPath = "human_path"

	// MaxOverrideNoteBytes caps the note AFTER redaction. A longer note is refused,
	// never truncated.
	MaxOverrideNoteBytes = 512

	maxOverrideFieldBytes   = 128
	maxOverrideRedactionLen = 64
)

// OverrideInfo is what the human did instead of the supervisor's decision.
type OverrideInfo struct {
	// HumanAction is the canonical id of the action the human took (required for a contrast).
	HumanAction string `json:"human_action"`
	// HumanNextPhase is the phase the human moved to (required for a contrast).
	HumanNextPhase string `json:"human_next_phase"`
	// VTScope must be OverrideVTScopeHumanPath for a contrast (OQ-8 B).
	VTScope string `json:"vt_scope"`
	// Note is optional, already redacted at capture, at most MaxOverrideNoteBytes.
	Note string `json:"note,omitempty"`
	// RedactionVersion names the redactor that cleaned Note; required when Note is set.
	RedactionVersion string `json:"redaction_version,omitempty"`
}

func printableToken(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < 0x20 || s[i] == 0x7f {
			return false
		}
	}
	return true
}

// Validate checks the shape of the block. It does not decide contrast eligibility
// (admission.Classify does) and it cannot see secrets (the ingest step checks the
// redacted note against the secret patterns): it refuses what is malformed.
func (o *OverrideInfo) Validate() error {
	if o == nil {
		return nil
	}
	for name, v := range map[string]string{"human_action": o.HumanAction, "human_next_phase": o.HumanNextPhase, "vt_scope": o.VTScope} {
		if len(v) > maxOverrideFieldBytes || !printableToken(v) {
			return fmt.Errorf("%w: %s is too long or has control characters", ErrInvalidOverride, name)
		}
	}
	if o.VTScope != "" && o.VTScope != OverrideVTScopeHumanPath {
		return fmt.Errorf("%w: vt_scope %q", ErrInvalidOverride, o.VTScope)
	}
	if len(o.Note) > MaxOverrideNoteBytes {
		return fmt.Errorf("%w: note is %d bytes, limit %d", ErrInvalidOverride, len(o.Note), MaxOverrideNoteBytes)
	}
	if o.Note != "" && strings.TrimSpace(o.RedactionVersion) == "" {
		return fmt.Errorf("%w: a note needs its redaction_version", ErrInvalidOverride)
	}
	if len(o.RedactionVersion) > maxOverrideRedactionLen || !printableToken(o.RedactionVersion) {
		return fmt.Errorf("%w: redaction_version", ErrInvalidOverride)
	}
	return nil
}
