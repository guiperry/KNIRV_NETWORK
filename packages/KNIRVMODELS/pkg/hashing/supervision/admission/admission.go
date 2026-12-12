// Package admission is the one rule that decides whether a supervision outcome is
// verified enough to become gold (M6, T-236 G1).
//
// Every site that admits an outcome calls this package: the HEAD cycle's gold
// gate (pkg/heart/decision/cycle), the retrieval index's "verified precedent"
// flag (pkg/hashing/supervision) and the Silver de-duplication tie-break
// (pkg/hashing/supervision/pipeline). There is no second copy of the rule.
//
// The rule: an outcome is admitted only when it was verified, its tests passed,
// and no human overrode the supervisor. A human override means a person went
// against the supervisor's decision; it is not an owner confirmation and never
// admits an outcome by itself. (An owner confirmation is a separate, signed
// record, added by a later unit.) GoldenCases pins every combination of the
// three flags; changing the rule means changing that table and its pinned hash.
package admission

import "knirvmodels/pkg/hashing/schema"

// Gate names the rule in admission records. It changes whenever the rule does.
const Gate = "verified-outcome-v2"

// Reason says why an outcome was admitted. The empty Reason means "not admitted".
type Reason string

const (
	// ReasonNone: the outcome is not admitted.
	ReasonNone Reason = ""
	// ReasonTestPassed: verified, tests passed, no human override.
	ReasonTestPassed Reason = "test_passed"
)

// Decide applies the admission rule to one outcome.
func Decide(o schema.OutcomeLabel) (Reason, bool) {
	if o.Verified && o.TestsPassed && !o.HumanOverride {
		return ReasonTestPassed, true
	}
	return ReasonNone, false
}

// Admissible reports whether the outcome may become gold.
func Admissible(o schema.OutcomeLabel) bool {
	_, ok := Decide(o)
	return ok
}

// Prefer is the de-duplication tie-break for two events with the same content:
// it reports whether candidate should replace kept. An admissible outcome
// replaces a non-admissible one; otherwise the first event seen stays. This stops
// an unverified twin from hiding a verified one.
func Prefer(kept, candidate schema.OutcomeLabel) bool {
	return !Admissible(kept) && Admissible(candidate)
}

// Case is one row of the golden table.
type Case struct {
	Name          string `json:"name"`
	Verified      bool   `json:"verified"`
	TestsPassed   bool   `json:"tests_passed"`
	HumanOverride bool   `json:"human_override"`
	Admit         bool   `json:"admit"`
	Reason        Reason `json:"reason"`
}

// Outcome returns the row's outcome flags.
func (c Case) Outcome() schema.OutcomeLabel {
	return schema.OutcomeLabel{Verified: c.Verified, TestsPassed: c.TestsPassed, HumanOverride: c.HumanOverride}
}

// GoldenCases is every combination of the three outcome flags with the agreed
// verdict. Callers' tests check their site against it, so all sites stay on the
// same rule. Its canonical JSON is pinned in admission_test.go.
var GoldenCases = []Case{
	{Name: "none", Admit: false},
	{Name: "override-only", HumanOverride: true, Admit: false},
	{Name: "tests-only", TestsPassed: true, Admit: false},
	{Name: "tests+override", TestsPassed: true, HumanOverride: true, Admit: false},
	{Name: "verified-only", Verified: true, Admit: false},
	{Name: "verified+override", Verified: true, HumanOverride: true, Admit: false},
	{Name: "verified+tests", Verified: true, TestsPassed: true, Admit: true, Reason: ReasonTestPassed},
	{Name: "verified+tests+override", Verified: true, TestsPassed: true, HumanOverride: true, Admit: false},
}
