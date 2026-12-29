package nrvtrainer

import (
	"errors"
	"math"
	"os"
	"path/filepath"
	"testing"
)

// T-1021 failure-path tests (test-only patch, author t2h). Gate and store
// failure modes not covered by the step-1 tests.

func TestGateEvalErrorKeepsActive(t *testing.T) {
	r := NewRegistry()
	_ = r.Register("d1", "a1")
	_ = r.Register("d1", "a2")
	activateOn(t, r, "a1", map[string]float64{"a1": 0.75})
	_, ho := SplitHeldOut(mkRecords(100, "d1"), 0.2)
	// a2 has no score, so the evaluator errors on the candidate.
	_, err := r.Gate("d1", "a2", ho, scoreMap(map[string]float64{"a1": 0.75}))
	if err == nil || errors.Is(err, ErrGateRejected) {
		t.Fatalf("candidate eval error must surface as a non-rejection error, got %v", err)
	}
	if got := r.Active("d1"); got != "a1" {
		t.Fatalf("eval error changed active: %q", got)
	}
}

func TestGateActiveEvalErrorKeepsActive(t *testing.T) {
	r := NewRegistry()
	_ = r.Register("d1", "a1")
	_ = r.Register("d1", "a2")
	activateOn(t, r, "a1", map[string]float64{"a1": 0.75})
	_, ho := SplitHeldOut(mkRecords(100, "d1"), 0.2)
	// Candidate scores fine, active has no score: the active eval must fail closed.
	_, err := r.Gate("d1", "a2", ho, scoreMap(map[string]float64{"a2": 0.95}))
	if err == nil {
		t.Fatalf("active eval error must fail the gate")
	}
	if got := r.Active("d1"); got != "a1" {
		t.Fatalf("active eval error changed active: %q", got)
	}
}

func TestGateRejectsNaNScore(t *testing.T) {
	_, ho := SplitHeldOut(mkRecords(100, "d1"), 0.2)

	r := NewRegistry()
	_ = r.Register("d1", "a1")
	nan := math.NaN()
	if _, err := r.Gate("d1", "a1", ho, scoreMap(map[string]float64{"a1": nan})); !errors.Is(err, ErrGateRejected) {
		t.Fatalf("NaN candidate with no active must be rejected, got %v", err)
	}

	_ = r.Register("d1", "a2")
	activateOn(t, r, "a1", map[string]float64{"a1": 0.8})
	if _, err := r.Gate("d1", "a2", ho, scoreMap(map[string]float64{"a1": 0.8, "a2": nan})); !errors.Is(err, ErrGateRejected) {
		t.Fatalf("NaN candidate over active must be rejected, got %v", err)
	}
	if got := r.Active("d1"); got != "a1" {
		t.Fatalf("NaN candidate changed active: %q", got)
	}
}

func TestRollbackAfterDeleteDatasetRefused(t *testing.T) {
	r := NewRegistry()
	_ = r.Register("d1", "a1")
	_ = r.Register("d1", "a2")
	activateOn(t, r, "a1", map[string]float64{"a1": 0.75})
	activateOn(t, r, "a2", map[string]float64{"a1": 0.75, "a2": 0.85})
	if _, err := r.DeleteDataset("d1"); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if _, err := r.Rollback("d1"); !errors.Is(err, ErrNoPreviousActive) {
		t.Fatalf("rollback after dataset delete must refuse, got %v", err)
	}
	if got := r.Active("d1"); got != "" {
		t.Fatalf("deleted dataset has active %q", got)
	}
}

func TestGatePersistFailureKeepsPriorActive(t *testing.T) {
	dir := t.TempDir()
	r, err := NewPersistentRegistry(dir)
	if err != nil {
		t.Fatal(err)
	}
	_ = r.Register("d1", "a1")
	_ = r.Register("d1", "a2")
	activateOn(t, r, "a1", map[string]float64{"a1": 0.75})

	// Block the atomic rename with a directory at the state path (works for root).
	statePath := filepath.Join(dir, registryFileName)
	orig, err := os.ReadFile(statePath)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(statePath); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(statePath, 0o700); err != nil {
		t.Fatal(err)
	}
	_, ho := SplitHeldOut(mkRecords(100, "d1"), 0.2)
	_, gerr := r.Gate("d1", "a2", ho, scoreMap(map[string]float64{"a1": 0.75, "a2": 0.85}))
	if gerr == nil || errors.Is(gerr, ErrGateRejected) || errors.Is(gerr, ErrActiveChanged) {
		t.Fatalf("persist failure must surface as persist error, got %v", gerr)
	}
	if got := r.Active("d1"); got != "a1" {
		t.Fatalf("failed activation changed memory: active %q", got)
	}

	// Restore the committed file; disk must still say a1 and history must be empty.
	if err := os.Remove(statePath); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(statePath, orig, 0o600); err != nil {
		t.Fatal(err)
	}
	reopened, err := NewPersistentRegistry(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got := reopened.Active("d1"); got != "a1" {
		t.Fatalf("disk active changed by failed activation: %q", got)
	}
	if _, err := reopened.Rollback("d1"); !errors.Is(err, ErrNoPreviousActive) {
		t.Fatalf("failed activation leaked history: %v", err)
	}
}
