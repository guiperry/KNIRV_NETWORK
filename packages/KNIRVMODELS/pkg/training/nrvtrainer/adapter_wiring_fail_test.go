package nrvtrainer

import (
	"context"
	"errors"
	"testing"
)

// T-1032 failure-path tests for TrainGatedDiscard (test-only patch, co-author t35).
// Written against rev2 (sha 5f12aa3a...). Each test states the rule it guards.

// Rule: discard deletes weights of a candidate that is never activated. It must
// never run for an id that another, already-active adapter owns.
func TestDiscardNeverCalledForExistingActiveID(t *testing.T) {
	r := NewRegistry()
	recs := mkRecords(200, "ds")
	ev := scoreMap(map[string]float64{"a1": 0.8})
	if _, err := r.TrainGated(context.Background(), "ds", recs, fixedTrainer("a1"), ev); err != nil {
		t.Fatal(err)
	}
	var discarded []string
	discard := func(id string) error { discarded = append(discarded, id); return nil }
	_, err := r.TrainGatedDiscard(context.Background(), "ds", recs, fixedTrainer("a1"), ev, discard)
	if err == nil {
		t.Fatal("want error for already-registered id")
	}
	for _, id := range discarded {
		if id == "a1" {
			t.Fatalf("discard ran on live active adapter a1 (discarded=%v): weights of the active adapter deleted", discarded)
		}
	}
	if r.Active("ds") != "a1" {
		t.Fatalf("active = %q, want a1 kept", r.Active("ds"))
	}
}

// Rule: a trainer that fails after producing an id still has weights on disk;
// they must be discarded, and the trainer error must be preserved.
func TestTrainerErrorWithIDDiscardsWeights(t *testing.T) {
	r := NewRegistry()
	boom := errors.New("trainer exploded")
	var discarded []string
	discard := func(id string) error { discarded = append(discarded, id); return nil }
	train := func(context.Context, []Record) (string, error) { return "c1", boom }
	_, err := r.TrainGatedDiscard(context.Background(), "ds", mkRecords(200, "ds"), train, scoreMap(nil), discard)
	if !errors.Is(err, boom) {
		t.Fatalf("want trainer error preserved, got %v", err)
	}
	if len(discarded) != 1 || discarded[0] != "c1" {
		t.Fatalf("discarded = %v, want [c1]", discarded)
	}
	if _, ok := r.state.Datasets["c1"]; ok {
		t.Fatal("failed trainer candidate registered")
	}
}

// Rule: context cancelled after training means the candidate is not registered
// and its weights are discarded.
func TestCancelAfterTrainDiscardsCandidate(t *testing.T) {
	r := NewRegistry()
	ctx, cancel := context.WithCancel(context.Background())
	var discarded []string
	discard := func(id string) error { discarded = append(discarded, id); return nil }
	train := func(context.Context, []Record) (string, error) {
		cancel()
		return "c1", nil
	}
	_, err := r.TrainGatedDiscard(ctx, "ds", mkRecords(200, "ds"), train, scoreMap(map[string]float64{"c1": 0.9}), discard)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("want context.Canceled, got %v", err)
	}
	if len(discarded) != 1 || discarded[0] != "c1" {
		t.Fatalf("discarded = %v, want [c1]", discarded)
	}
	if _, ok := r.state.Datasets["c1"]; ok {
		t.Fatal("cancelled candidate registered")
	}
	if r.Active("ds") != "" {
		t.Fatalf("cancelled run set active %q", r.Active("ds"))
	}
}

// Rule: an evaluator error on the candidate fails closed: active kept, candidate
// forgotten, weights discarded, and the error is not reported as a rejection.
func TestEvalErrorDiscardsCandidateKeepsActive(t *testing.T) {
	r := NewRegistry()
	recs := mkRecords(200, "ds")
	if _, err := r.TrainGated(context.Background(), "ds", recs, fixedTrainer("a1"),
		scoreMap(map[string]float64{"a1": 0.8})); err != nil {
		t.Fatal(err)
	}
	var discarded []string
	discard := func(id string) error { discarded = append(discarded, id); return nil }
	// a2 has no score, so the evaluator errors on the candidate.
	_, err := r.TrainGatedDiscard(context.Background(), "ds", recs, fixedTrainer("a2"),
		scoreMap(map[string]float64{"a1": 0.8}), discard)
	if err == nil || errors.Is(err, ErrGateRejected) {
		t.Fatalf("eval error must surface as non-rejection error, got %v", err)
	}
	if len(discarded) != 1 || discarded[0] != "a2" {
		t.Fatalf("discarded = %v, want [a2]", discarded)
	}
	if _, ok := r.state.Datasets["a2"]; ok {
		t.Fatal("eval-failed candidate still registered")
	}
	if r.Active("ds") != "a1" {
		t.Fatalf("active = %q, want a1 kept", r.Active("ds"))
	}
}

// Rule: with nil discard, failures must not panic and must not leave the
// candidate registered.
func TestNilDiscardRejectionStillForgets(t *testing.T) {
	r := NewRegistry()
	_, err := r.TrainGatedDiscard(context.Background(), "ds", mkRecords(200, "ds"), fixedTrainer("a1"),
		scoreMap(map[string]float64{"a1": 0.65}), nil)
	if !errors.Is(err, ErrGateRejected) {
		t.Fatalf("want ErrGateRejected, got %v", err)
	}
	if _, ok := r.state.Datasets["a1"]; ok {
		t.Fatal("below-floor candidate still registered with nil discard")
	}
}

// Rule: an empty candidate id from the trainer is refused before any registry
// write, and nothing is discarded for an empty id.
func TestEmptyCandidateIDRefused(t *testing.T) {
	r := NewRegistry()
	var discarded []string
	discard := func(id string) error { discarded = append(discarded, id); return nil }
	_, err := r.TrainGatedDiscard(context.Background(), "ds", mkRecords(200, "ds"), fixedTrainer(""),
		scoreMap(map[string]float64{"": 0.9}), discard)
	if err == nil {
		t.Fatal("empty candidate id must be refused")
	}
	if len(discarded) != 0 {
		t.Fatalf("discard called for empty id: %v", discarded)
	}
	if len(r.state.Datasets) != 0 {
		t.Fatalf("empty id registered: %v", r.state.Datasets)
	}
}
