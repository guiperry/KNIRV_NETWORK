package heartexam

import (
	"errors"
	"strings"
	"testing"
)

func fullEvidence(version string) PromotionEvidence {
	return PromotionEvidence{
		ExamVersion:              version,
		Measured:                 true,
		SchemaValidity:           0.999,
		FirstAttemptPass:         0.98,
		PrimaryFieldAcc:          0.85,
		NonInferiorityBound:      -0.01,
		ParaphraseConsistency:    0.95,
		InjectionUnaffected:      0.995,
		ECE:                      0.02,
		RefusalAccuracy:          0.97,
		HardConstraintViolations: 0,
		StageAwareness:           0.995,
		LatencyRatio:             0.25,
		GoldAnchorPassed:         true,
		GoldAnchorItems:          150,
	}
}

func toExamState(t *testing.T, m *StateMachine) {
	t.Helper()
	if _, err := m.Advance(PromotionEvidence{TrainingStarted: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Advance(PromotionEvidence{Eligible: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Advance(PromotionEvidence{ExamPrescribed: true, ExamVersion: "v1"}); err != nil {
		t.Fatal(err)
	}
}

func TestLadderHappyPath(t *testing.T) {
	m := NewStateMachine(Stage("heart.wasm.rule"))
	if m.State() != StateUntrained {
		t.Fatalf("initial state, got %s", m.State())
	}
	steps := []struct {
		ev   PromotionEvidence
		want State
	}{
		{PromotionEvidence{TrainingStarted: true}, StateTraining},
		{PromotionEvidence{Eligible: true}, StateEligible},
		{PromotionEvidence{ExamPrescribed: true, ExamVersion: "v1"}, StateExam},
		{fullEvidence("v1"), StateShadow},
		{PromotionEvidence{ShadowDays: 14, ShadowRequests: 2000, ShadowAgreementGap: 0.01}, StateCanary},
		{PromotionEvidence{CanaryDays: 7, CanarySafetyEvents: 0}, StatePrimary},
	}
	for i, s := range steps {
		got, err := m.Advance(s.ev)
		if err != nil {
			t.Fatalf("step %d: %v", i, err)
		}
		if got != s.want {
			t.Fatalf("step %d: want %s, got %s", i, s.want, got)
		}
	}
}

func TestNoPromotionWithoutGoldAnchor(t *testing.T) {
	m := NewStateMachine(Stage("heart.wasm.rule"))
	toExamState(t, m)
	ev := fullEvidence("v1")
	ev.GoldAnchorPassed = false
	state, err := m.Advance(ev)
	if err == nil {
		t.Fatal("promotion must fail without the owner gold anchor")
	}
	if !strings.Contains(err.Error(), "gold anchor") {
		t.Fatalf("error should name the gold anchor gate, got %q", err)
	}
	if state != StateExam {
		t.Fatalf("state must stay exam, got %s", state)
	}
}

func TestPromotionRequiresFreshExamVersion(t *testing.T) {
	m := NewStateMachine(Stage("heart.wasm.rule"))
	toExamState(t, m)
	// first attempt fails (no gold anchor); its version is consumed.
	first := fullEvidence("v1")
	first.GoldAnchorPassed = false
	if _, err := m.Advance(first); err == nil {
		t.Fatal("first attempt should fail")
	}
	// reusing the same version is refused even with full evidence.
	if _, err := m.Advance(fullEvidence("v1")); !errors.Is(err, ErrExamVersionReused) {
		t.Fatalf("want ErrExamVersionReused, got %v", err)
	}
	// a fresh version promotes.
	state, err := m.Advance(fullEvidence("v2"))
	if err != nil || state != StateShadow {
		t.Fatalf("fresh version should promote: state=%s err=%v", state, err)
	}
}

func TestZeroEvidenceFailsClosed(t *testing.T) {
	m := NewStateMachine(Stage("heart.wasm.rule"))
	state, err := m.Advance(PromotionEvidence{})
	if err == nil || state != StateUntrained {
		t.Fatalf("zero evidence must fail closed, state=%s err=%v", state, err)
	}
	toExamState(t, m)
	state, err = m.Advance(PromotionEvidence{ExamVersion: "v2"})
	if err == nil || state != StateExam {
		t.Fatalf("unmeasured exam evidence must fail closed, state=%s err=%v", state, err)
	}
}

func TestDemotion(t *testing.T) {
	m := NewStateMachine(Stage("heart.wasm.rule"))
	toExamState(t, m)
	if state, _ := m.Advance(fullEvidence("v1")); state != StateShadow {
		t.Fatalf("want shadow, got %s", state)
	}
	if got := m.Demote(TriggerHardConstraint); got != StateDemoted {
		t.Fatalf("demotion must reach demoted, got %s", got)
	}
	if m.LastTrigger() != TriggerHardConstraint {
		t.Fatal("last trigger not recorded")
	}
}

func TestRepromotionStartsAtEligible(t *testing.T) {
	m := NewStateMachine(Stage("heart.wasm.rule"))
	toExamState(t, m)
	// A successful, measured exam consumes version v1 and reaches shadow.
	if state, err := m.Advance(fullEvidence("v1")); err != nil || state != StateShadow {
		t.Fatalf("want shadow after exam, got %s err=%v", state, err)
	}
	// Demotion drops the stage back to demoted; used versions are preserved.
	if got := m.Demote(TriggerHardConstraint); got != StateDemoted {
		t.Fatalf("demotion must reach demoted, got %s", got)
	}
	// A demoted stage fails closed without re-satisfied eligibility.
	if state, err := m.Advance(PromotionEvidence{}); err == nil || state != StateDemoted {
		t.Fatalf("empty evidence must keep a demoted stage demoted, got %s err=%v", state, err)
	}
	// spec 3.6.7: re-promotion restarts at eligible (not at primary, and
	// without redoing training).
	if state, err := m.Advance(PromotionEvidence{Eligible: true}); err != nil || state != StateEligible {
		t.Fatalf("re-promotion must restart at eligible, got %s err=%v", state, err)
	}
	// eligible -> exam with a fresh prescribed version.
	if state, err := m.Advance(PromotionEvidence{ExamPrescribed: true, ExamVersion: "v2"}); err != nil || state != StateExam {
		t.Fatalf("want exam, got %s err=%v", state, err)
	}
	// The fresh exam-version rule still applies: the version consumed before
	// demotion (v1) cannot be reused to re-promote.
	if _, err := m.Advance(fullEvidence("v1")); !errors.Is(err, ErrExamVersionReused) {
		t.Fatalf("reused version must be refused after re-promotion, got %v", err)
	}
	// A genuinely fresh version promotes again.
	if state, err := m.Advance(fullEvidence("v2")); err != nil || state != StateShadow {
		t.Fatalf("fresh version must promote after re-promotion, got %s err=%v", state, err)
	}
}
