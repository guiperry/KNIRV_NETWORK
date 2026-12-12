package admission

// T-266 K1: admission v3. One predicate that returns a CLASS (design DESIGN_T266_OQ3_CONTRAST v3):
//
//   - gold:     V and T and not H, and a valid owner confirmation bound to class gold;
//   - contrast: H, and V and T of the HUMAN's path, and a complete Override block
//     (vt_scope "human_path", an action that is not stop or abort, a next phase), and a valid
//     owner confirmation bound to class contrast;
//   - none:     everything else. An absent, invalid, wrong-class, wrong-key or replayed
//     confirmation is always none, never a fallback to "unconfirmed" (the caller turns those
//     into Confirmation{Valid: false} or nil).
//
// A contrast is NEVER gold: an override is the rejected side of the supervisor's decision and
// must not teach the model the action the human refused. The owner's signature never overrides
// V and T.
//
// The v2 rule above (Decide, Admissible, Prefer, GoldenCases, Gate) is KEPT as it is: the HEAD cycle,
// the ledger and the CLI still call it until K2 and K5 re-point them, and their tests pin its
// 8-row table. Nothing here changes what those sites do.

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"

	"knirvmodels/pkg/hashing/schema"
)

// GateV3 names the v3 rule in admission records (K2 writes it).
const GateV3 = "verified-outcome-v3"

// Class is what the rule decided an outcome is.
type Class string

const (
	// ClassNone: not admitted; the event stays in Bronze.
	ClassNone Class = ""
	// ClassGold: a positive example (the supervisor was right).
	ClassGold Class = "gold"
	// ClassContrast: the owner went against the supervisor (the supervisor's side is the rejected one).
	ClassContrast Class = "contrast"
)

// ReasonOwnerOverride: contrast admitted (an owner-confirmed human override that was verified and tested).
const ReasonOwnerOverride Reason = "owner_override"

// Confirmation is the outcome of verifying the owner's signed confirmation for ONE episode. The
// verification itself (signature, key, partition, replay) is K3's; the rule only needs its result.
type Confirmation struct {
	// Valid is true only when the confirmation verified in full for this episode.
	Valid bool
	// Class is the class the owner signed for; it must equal the class the outcome qualifies for.
	Class Class
}

// Input is what Classify decides on.
type Input struct {
	Outcome schema.OutcomeLabel
	// Confirmation is nil when there is none.
	Confirmation *Confirmation
}

// stopActions are human actions that end the run instead of choosing a path: they are never a contrast.
var stopActions = map[string]bool{"stop": true, "abort": true}

// CandidateClass is the class the outcome WOULD have with a valid confirmation: the confirmation-free
// half of the rule. It is what Silver de-duplication needs, before any signature exists.
func CandidateClass(o schema.OutcomeLabel) Class {
	if o.HumanOverride {
		ov := o.Override
		if o.Verified && o.TestsPassed && ov != nil &&
			ov.VTScope == schema.OverrideVTScopeHumanPath &&
			ov.HumanAction != "" && ov.HumanNextPhase != "" && !stopActions[ov.HumanAction] {
			return ClassContrast
		}
		return ClassNone
	}
	if o.Verified && o.TestsPassed {
		return ClassGold
	}
	return ClassNone
}

// Classify is THE v3 rule.
func Classify(in Input) (Class, Reason) {
	c := CandidateClass(in.Outcome)
	if c == ClassNone {
		return ClassNone, ReasonNone
	}
	cf := in.Confirmation
	if cf == nil || !cf.Valid || cf.Class != c {
		return ClassNone, ReasonNone
	}
	if c == ClassGold {
		return ClassGold, ReasonTestPassed
	}
	return ClassContrast, ReasonOwnerOverride
}

// Rank orders classes for a tie-break: gold above contrast above none.
func Rank(c Class) int {
	switch c {
	case ClassGold:
		return 2
	case ClassContrast:
		return 1
	}
	return 0
}

// PreferClass reports whether a candidate of class cand replaces a kept one of class kept: only a
// strictly higher class does; equal classes keep the first seen.
func PreferClass(kept, cand Class) bool { return Rank(cand) > Rank(kept) }

// OverrideKey identifies the human's choice of a contrast outcome: sha256 of action and next phase
// (the note is excluded, so different wording of one choice is one choice). It is empty for any
// outcome that is not a contrast candidate.
func OverrideKey(o schema.OutcomeLabel) string {
	if CandidateClass(o) != ClassContrast {
		return ""
	}
	h := sha256.Sum256([]byte(o.Override.HumanAction + "\x00" + o.Override.HumanNextPhase))
	return hex.EncodeToString(h[:])
}

// ConfirmationState names the confirmation of a golden row.
const (
	ConfNone    = "none"
	ConfValid   = "valid"
	ConfInvalid = "invalid"
)

// CaseV3 is one row of the v3 golden table: three outcome flags and the confirmation state.
type CaseV3 struct {
	Name          string `json:"name"`
	Verified      bool   `json:"verified"`
	TestsPassed   bool   `json:"tests_passed"`
	HumanOverride bool   `json:"human_override"`
	Confirmation  string `json:"confirmation"`
	Class         Class  `json:"class"`
	Reason        Reason `json:"reason"`
	Admit         bool   `json:"admit"`
}

// goldenOverrideBlock is the complete Override block every H row of the table carries, so that the
// table pins the flag x confirmation logic; the block's own conditions have their own named cases.
func goldenOverrideBlock() *schema.OverrideInfo {
	return &schema.OverrideInfo{HumanAction: "revise", HumanNextPhase: "plan", VTScope: schema.OverrideVTScopeHumanPath}
}

// Outcome returns the row's outcome (an H row carries the standard complete block).
func (c CaseV3) Outcome() schema.OutcomeLabel {
	o := schema.OutcomeLabel{Verified: c.Verified, TestsPassed: c.TestsPassed, HumanOverride: c.HumanOverride}
	if c.HumanOverride {
		o.Override = goldenOverrideBlock()
	}
	return o
}

// Input returns the row's rule input: "valid" is a confirmation for the class the outcome qualifies
// for, "invalid" a confirmation that did not verify, "none" no confirmation.
func (c CaseV3) Input() Input {
	in := Input{Outcome: c.Outcome()}
	switch c.Confirmation {
	case ConfValid:
		in.Confirmation = &Confirmation{Valid: true, Class: CandidateClass(in.Outcome)}
	case ConfInvalid:
		in.Confirmation = &Confirmation{Valid: false, Class: CandidateClass(in.Outcome)}
	}
	return in
}

func flagName(v, t, h bool) string {
	n := ""
	add := func(on bool, s string) {
		if !on {
			return
		}
		if n != "" {
			n += "+"
		}
		n += s
	}
	add(v, "verified")
	add(t, "tests")
	add(h, "override")
	if n == "" {
		return "none"
	}
	return n
}

// GoldenCasesV3 is every combination of V, T, H and the three confirmation states (24 rows) with the
// agreed verdict. Exactly two rows admit: V,T,not H + valid (gold) and V,T,H + valid (contrast).
// Its canonical JSON (CanonicalGoldenV3) is pinned and shared with the CLI by K5.
var GoldenCasesV3 = buildGoldenV3()

func buildGoldenV3() []CaseV3 {
	var out []CaseV3
	for _, v := range []bool{false, true} {
		for _, t := range []bool{false, true} {
			for _, h := range []bool{false, true} {
				for _, conf := range []string{ConfNone, ConfValid, ConfInvalid} {
					c := CaseV3{Name: flagName(v, t, h) + "|" + conf, Verified: v, TestsPassed: t, HumanOverride: h, Confirmation: conf}
					cl, why := Classify(c.Input())
					c.Class, c.Reason, c.Admit = cl, why, cl != ClassNone
					out = append(out, c)
				}
			}
		}
	}
	return out
}

// CanonicalGoldenV3 is the canonical JSON of GoldenCasesV3: encoding/json compact, struct field order, one
// trailing LF. The goldengen command writes it; the tests compare the checked-in file with it byte for byte.
func CanonicalGoldenV3() ([]byte, error) {
	b, err := json.Marshal(GoldenCasesV3)
	if err != nil {
		return nil, fmt.Errorf("admission: golden v3: %w", err)
	}
	return append(b, '\n'), nil
}
