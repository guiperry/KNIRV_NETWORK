package heartexam

import (
	"errors"
	"testing"
)

func newTestService() *Service {
	return NewService(NewExamAuthor(nil, emptyChecker()), NewMemStore(), NewMemoryAuditTrail())
}

func TestServicePrescribeRegistersAndAudits(t *testing.T) {
	stage := Stage("heart.wasm.rule")
	s := newTestService()
	exam, queue, err := s.Prescribe(stage, synthItems(stage, 210))
	if err != nil {
		t.Fatal(err)
	}
	if !exam.Sealed || exam.Version == "" {
		t.Fatal("prescribed exam must be sealed and versioned")
	}
	if len(queue) == 0 {
		t.Fatal("prescribe must build the ~10% spot-check queue")
	}
	stored, err := s.Store.LoadExam(exam.Version)
	if err != nil {
		t.Fatal(err)
	}
	if stored.Version != exam.Version {
		t.Fatal("exam not registered in store")
	}
	evs, err := s.Audit.Events()
	if err != nil {
		t.Fatal(err)
	}
	if len(evs) != 1 || evs[0].Kind != "exam_prescribed" {
		t.Fatalf("prescribe must audit one event, got %+v", evs)
	}
}

func TestServicePrescribeInsufficientItemsFailsClosed(t *testing.T) {
	stage := Stage("heart.wasm.rule")
	s := newTestService()
	if _, _, err := s.Prescribe(stage, synthItems(stage, 5)); !errors.Is(err, ErrInsufficientItems) {
		t.Fatalf("want ErrInsufficientItems, got %v", err)
	}
	evs, _ := s.Audit.Events()
	if len(evs) != 0 {
		t.Fatal("a failed prescribe must not write an audit event")
	}
}

func TestServiceGradeAndReportDeterministic(t *testing.T) {
	stage := Stage("heart.wasm.rule")
	s := newTestService()
	exam, _, err := s.Prescribe(stage, synthItems(stage, 210))
	if err != nil {
		t.Fatal(err)
	}
	responses := perfectResponses(exam)
	rec1, err := s.GradeExam(exam, responses)
	if err != nil {
		t.Fatal(err)
	}
	rec2, err := s.GradeExam(exam, responses)
	if err != nil {
		t.Fatal(err)
	}
	if rec1.Canonical != rec2.Canonical {
		t.Fatal("grading must be deterministic")
	}
	if !rec1.Passed {
		t.Fatal("perfect responses must pass")
	}
	attempts, err := s.Store.LoadAttempts(exam.Version)
	if err != nil {
		t.Fatal(err)
	}
	if len(attempts) != 2 {
		t.Fatalf("each grade persists an attempt, got %d", len(attempts))
	}
	rep, err := s.Report(stage)
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.ExamVersions) != 1 || len(rep.AuditEvents) != 3 {
		t.Fatalf("report: versions=%d events=%d", len(rep.ExamVersions), len(rep.AuditEvents))
	}
	if rep.State != StateUntrained {
		t.Fatalf("fresh stage must be untrained, got %s", rep.State)
	}
}

func TestServicePromotionStillRequiresGoldAnchor(t *testing.T) {
	stage := Stage("heart.wasm.rule")
	s := newTestService()
	if _, err := s.Advance(stage, PromotionEvidence{TrainingStarted: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Advance(stage, PromotionEvidence{Eligible: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Advance(stage, PromotionEvidence{ExamPrescribed: true, ExamVersion: "v1"}); err != nil {
		t.Fatal(err)
	}
	ev := fullEvidence("v1")
	ev.GoldAnchorPassed = false
	state, err := s.Advance(stage, ev)
	if err == nil {
		t.Fatal("promotion must fail without the owner gold anchor")
	}
	if state != StateExam {
		t.Fatalf("state must stay exam, got %s", state)
	}
	evs, err := s.Audit.Events()
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, e := range evs {
		if e.Kind == "advance_refused" {
			found = true
		}
	}
	if !found {
		t.Fatal("refused advance must be logged in the audit trail")
	}
}

func TestServiceDemoteIsAudited(t *testing.T) {
	stage := Stage("heart.wasm.rule")
	s := newTestService()
	if _, err := s.Advance(stage, PromotionEvidence{TrainingStarted: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Advance(stage, PromotionEvidence{Eligible: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Advance(stage, PromotionEvidence{ExamPrescribed: true, ExamVersion: "v1"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Advance(stage, fullEvidence("v1")); err != nil {
		t.Fatal(err)
	}
	state, err := s.Demote(stage, TriggerHardConstraint)
	if err != nil {
		t.Fatal(err)
	}
	if state != StateDemoted {
		t.Fatalf("want demoted, got %s", state)
	}
	evs, _ := s.Audit.Events()
	last := evs[len(evs)-1]
	if last.Kind != "demoted" || last.Trigger != TriggerHardConstraint {
		t.Fatalf("demotion must be audited with its trigger, got %+v", last)
	}
}

func TestSubmitSpotCheckReviewFailsClosed(t *testing.T) {
	s := newTestService()
	if _, err := s.SubmitSpotCheckReview([]SpotCheckRecord{{ItemID: "x"}}); !errors.Is(err, ErrOwnerGated) {
		t.Fatalf("want ErrOwnerGated with no reviewer, got %v", err)
	}
	s.Reviewer = OwnerSpotCheckReviewer{}
	if _, err := s.SubmitSpotCheckReview([]SpotCheckRecord{{ItemID: "x"}}); !errors.Is(err, ErrOwnerGated) {
		t.Fatalf("want ErrOwnerGated from the gated stub, got %v", err)
	}
}

func TestQwenRubricGraderFailsClosed(t *testing.T) {
	g := QwenRubricGrader{}
	if _, err := g.GradeFreeText("v1", "item-0000", "some free text"); !errors.Is(err, ErrGPUGated) {
		t.Fatalf("want ErrGPUGated, got %v", err)
	}
}
