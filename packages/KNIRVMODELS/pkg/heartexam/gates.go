package heartexam

// This file holds the GPU/owner-gated seams that PREP12-01b introduces. The
// GPU-free halves (selection, persistence, audit, entry point) are in the
// other files; every piece that needs Qwen, a GPU or the owner stays a clean
// interface with a stub that FAILS CLOSED, so no GPU/owner work is implied.
// It reuses the 01a r2 sentinel errors ErrOwnerGated / ErrGPUGated.

// SpotCheckReviewer submits the owner's ~10% human spot-check verdicts
// (§3.6.5, owner-gated via the CLI). Production is owner-gated.
type SpotCheckReviewer interface {
	Review(records []SpotCheckRecord) ([]SpotCheckRecord, error)
}

// OwnerSpotCheckReviewer is the owner-gated production reviewer. It is a stub:
// it fails closed so the human review is never silently simulated.
type OwnerSpotCheckReviewer struct{}

func (OwnerSpotCheckReviewer) Review(records []SpotCheckRecord) ([]SpotCheckRecord, error) {
	return nil, ErrOwnerGated
}

// RubricGrader grades rubric-checkable free text (§3.6.5 "Qwen may grade only
// rubric-checkable free text"). Qwen can never be the only evidence for a pass;
// that is enforced by the state machine (gold-anchor gate). Production is
// GPU/owner-gated.
type RubricGrader interface {
	GradeFreeText(examVersion string, itemID ItemID, answer string) (float64, error)
}

// QwenRubricGrader is the GPU/owner-gated production free-text grader. It is a
// stub: it fails closed so no Qwen call is implied by deterministic grading.
type QwenRubricGrader struct{}

func (QwenRubricGrader) GradeFreeText(examVersion string, itemID ItemID, answer string) (float64, error) {
	return 0, ErrGPUGated
}
