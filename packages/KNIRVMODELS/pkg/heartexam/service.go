package heartexam

import "fmt"

// Service is the heartexam entry point for its callers (§7b "heart.exam.*",
// CLI "knirv heart gpt {status,pause,resume,exam}", "gpt.status"). It wires the
// GPU-free halves together: authoring, deterministic grading, the promotion
// state machine, sealed-exam/attempt persistence, the ~10% spot-check queue,
// and the promotion audit trail.
//
// The GPU/owner-gated pieces are NOT run here: Qwen item generation
// (ExamAuthor.Build), the owner gold anchor, self-consistency, Qwen free-text
// grading, the human spot-check review and the live controller/CLI wiring all
// stay gated (see interfaces.go and gates.go). Callers supply pre-authored or
// synthetic items and measured evidence; a Qwen-only pass still cannot promote.
type Service struct {
	Author   *ExamAuthor
	Store    ExamStore
	Audit    AuditTrail
	Fraction float64
	Reviewer SpotCheckReviewer
	machines map[Stage]*StateMachine
}

// NewService builds the GPU-free entry point. author must be non-nil;
// store/audit default to in-memory implementations when nil.
func NewService(author *ExamAuthor, store ExamStore, audit AuditTrail) *Service {
	if store == nil {
		store = NewMemStore()
	}
	if audit == nil {
		audit = NewMemoryAuditTrail()
	}
	return &Service{
		Author:   author,
		Store:    store,
		Audit:    audit,
		Fraction: DefaultSpotCheckFraction,
		machines: make(map[Stage]*StateMachine),
	}
}

func (s *Service) machine(stage Stage) *StateMachine {
	m, ok := s.machines[stage]
	if !ok {
		m = NewStateMachine(stage)
		s.machines[stage] = m
	}
	return m
}

// Prescribe authors a sealed exam from an explicit candidate pool (GPU-free
// path), registers it in the store, records the audit event, and returns the
// deterministic ~10% human spot-check queue for the owner CLI. The human review
// is NOT performed here (owner-gated; see SubmitSpotCheckReview).
func (s *Service) Prescribe(stage Stage, candidates []Item) (*Exam, []SpotCheckRecord, error) {
	if s.Author == nil {
		return nil, nil, fmt.Errorf("heartexam: service has no ExamAuthor")
	}
	exam, err := s.Author.BuildFromItems(stage, candidates)
	if err != nil {
		return nil, nil, err
	}
	if err := s.Store.SaveExam(exam); err != nil {
		return nil, nil, err
	}
	queue, err := SelectSpotCheck(exam, s.Fraction)
	if err != nil {
		return nil, nil, err
	}
	if err := s.Audit.Append(AuditEvent{
		Stage:       stage,
		Kind:        "exam_prescribed",
		ExamVersion: exam.Version,
		Reason:      fmt.Sprintf("sealed %d items; spot-check queue %d", len(exam.Items), len(queue)),
	}); err != nil {
		return nil, nil, err
	}
	return exam, queue, nil
}

// GradeExam deterministically grades a sealed exam and persists the attempt
// result plus an audit event. It never calls Qwen or the owner gold anchor;
// the GradeReport is necessary but not sufficient evidence for a pass (the
// state machine still enforces the gold-anchor gate).
func (s *Service) GradeExam(exam *Exam, responses []Response) (AttemptRecord, error) {
	rep, err := Grade(exam, responses)
	if err != nil {
		return AttemptRecord{}, err
	}
	rec := AttemptRecord{
		ExamVersion: exam.Version,
		Stage:       exam.Stage,
		Attempt:     exam.Attempt,
		Report:      rep,
		Canonical:   CanonicalReport(rep),
		Passed:      rep.Passed == rep.Total && rep.Total > 0,
		ToState:     StateExam,
	}
	if err := s.Store.SaveAttempt(rec); err != nil {
		return AttemptRecord{}, err
	}
	if err := s.Audit.Append(AuditEvent{
		Stage:       exam.Stage,
		Kind:        "attempt_recorded",
		ExamVersion: exam.Version,
		Evidence:    rec.Canonical,
		Reason:      fmt.Sprintf("passed %d/%d", rep.Passed, rep.Total),
	}); err != nil {
		return AttemptRecord{}, err
	}
	return rec, nil
}

// SpotCheckQueue returns the deterministic ~10% queue for a sealed exam.
func (s *Service) SpotCheckQueue(exam *Exam) ([]SpotCheckRecord, error) {
	return SelectSpotCheck(exam, s.Fraction)
}

// SubmitSpotCheckReview hands the owner's ~10% human spot-check verdicts to
// the owner-gated reviewer. It fails closed: with no reviewer (or the gated
// stub) it returns ErrOwnerGated, so the human review is never simulated.
func (s *Service) SubmitSpotCheckReview(records []SpotCheckRecord) ([]SpotCheckRecord, error) {
	if s.Reviewer == nil {
		return nil, ErrOwnerGated
	}
	return s.Reviewer.Review(records)
}

// Advance advances one stage's ladder with caller-supplied measured evidence.
// Every transition (and refusal) is recorded in the audit trail.
func (s *Service) Advance(stage Stage, ev PromotionEvidence) (State, error) {
	m := s.machine(stage)
	from := m.State()
	to, err := m.Advance(ev)
	if err != nil {
		_ = s.Audit.Append(AuditEvent{
			Stage:       stage,
			Kind:        "advance_refused",
			FromState:   from,
			ToState:     to,
			ExamVersion: ev.ExamVersion,
			Reason:      err.Error(),
		})
		return to, err
	}
	if err := s.Audit.Append(AuditEvent{
		Stage:       stage,
		Kind:        "state_advanced",
		FromState:   from,
		ToState:     to,
		ExamVersion: ev.ExamVersion,
	}); err != nil {
		return to, err
	}
	return to, nil
}

// Demote applies a §3.6.7 trigger and logs it. The runtime "automatic" firing
// of triggers (from live telemetry) is GATED (controller/owner); this method
// is the package-level seam callers invoke.
func (s *Service) Demote(stage Stage, trigger DemotionTrigger) (State, error) {
	m := s.machine(stage)
	from := m.State()
	to := m.Demote(trigger)
	if err := s.Audit.Append(AuditEvent{
		Stage:     stage,
		Kind:      "demoted",
		FromState: from,
		ToState:   to,
		Trigger:   trigger,
	}); err != nil {
		return to, err
	}
	return to, nil
}

// Status exposes the current state for one stage (the "gpt.status" /
// GET /models/manifest read path is GATED live integration; this is the
// package-level read).
func (s *Service) Status(stage Stage) State {
	return s.machine(stage).State()
}

// StatusReport is a deterministic, JSON-serialisable snapshot for callers.
type StatusReport struct {
	Stage        Stage        `json:"stage"`
	State        State        `json:"state"`
	ExamVersions []string     `json:"exam_versions"`
	AuditEvents  []AuditEvent `json:"audit_events"`
}

// Report assembles a deterministic status snapshot from the store/audit trail.
func (s *Service) Report(stage Stage) (StatusReport, error) {
	versions, err := s.Store.ListExamVersions()
	if err != nil {
		return StatusReport{}, err
	}
	events, err := s.Audit.Events()
	if err != nil {
		return StatusReport{}, err
	}
	return StatusReport{
		Stage:        stage,
		State:        s.Status(stage),
		ExamVersions: versions,
		AuditEvents:  events,
	}, nil
}
