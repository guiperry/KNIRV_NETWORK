package nrvtrainer

import (
	"context"
	"errors"
	"testing"
)

func fixedTrainer(id string) CandidateTrainer {
	return func(_ context.Context, _ []Record) (string, error) { return id, nil }
}

func TestTrainGatedActivatesFirstCandidateAboveFloor(t *testing.T) {
	r := NewRegistry()
	recs := mkRecords(200, "ds")
	var seenTrain []Record
	train := func(_ context.Context, tr []Record) (string, error) {
		seenTrain = tr
		return "a1", nil
	}
	d, err := r.TrainGated(context.Background(), "ds", recs, train, scoreMap(map[string]float64{"a1": 0.8}))
	if err != nil || !d.Accepted {
		t.Fatalf("want accepted, got d=%+v err=%v", d, err)
	}
	if r.Active("ds") != "a1" {
		t.Fatalf("active = %q, want a1", r.Active("ds"))
	}
	_, held := SplitHeldOut(recs, DefaultHeldOutFraction)
	heldIDs := map[string]bool{}
	for _, h := range held {
		heldIDs[h.ID] = true
	}
	for _, tr := range seenTrain {
		if heldIDs[tr.ID] {
			t.Fatalf("held-out record %s leaked into training split", tr.ID)
		}
	}
	if len(seenTrain)+len(held) != len(recs) {
		t.Fatalf("split does not cover records: train=%d held=%d total=%d", len(seenTrain), len(held), len(recs))
	}
}

func TestTrainGatedRejectsWorseCandidateKeepsActive(t *testing.T) {
	r := NewRegistry()
	recs := mkRecords(200, "ds")
	ev := scoreMap(map[string]float64{"a1": 0.8, "a2": 0.75})
	if _, err := r.TrainGated(context.Background(), "ds", recs, fixedTrainer("a1"), ev); err != nil {
		t.Fatal(err)
	}
	d, err := r.TrainGated(context.Background(), "ds", recs, fixedTrainer("a2"), ev)
	if !errors.Is(err, ErrGateRejected) || d.Accepted {
		t.Fatalf("want ErrGateRejected, got d=%+v err=%v", d, err)
	}
	if r.Active("ds") != "a1" {
		t.Fatalf("active = %q, want a1 kept", r.Active("ds"))
	}
}

func TestTrainGatedRejectsBelowFloorWhenNoActive(t *testing.T) {
	r := NewRegistry()
	d, err := r.TrainGated(context.Background(), "ds", mkRecords(200, "ds"), fixedTrainer("a1"),
		scoreMap(map[string]float64{"a1": 0.65}))
	if !errors.Is(err, ErrGateRejected) || d.Accepted || r.Active("ds") != "" {
		t.Fatalf("want rejected with no active, got d=%+v err=%v active=%q", d, err, r.Active("ds"))
	}
}

func TestTrainGatedRollbackRestoresPrevious(t *testing.T) {
	r := NewRegistry()
	recs := mkRecords(200, "ds")
	ev := scoreMap(map[string]float64{"a1": 0.8, "a2": 0.9})
	if _, err := r.TrainGated(context.Background(), "ds", recs, fixedTrainer("a1"), ev); err != nil {
		t.Fatal(err)
	}
	if _, err := r.TrainGated(context.Background(), "ds", recs, fixedTrainer("a2"), ev); err != nil {
		t.Fatal(err)
	}
	if r.Active("ds") != "a2" {
		t.Fatalf("active = %q, want a2", r.Active("ds"))
	}
	prev, err := r.Rollback("ds")
	if err != nil || prev != "a1" || r.Active("ds") != "a1" {
		t.Fatalf("rollback: prev=%q err=%v active=%q", prev, err, r.Active("ds"))
	}
}

func TestTrainGatedTrainerErrorChangesNothing(t *testing.T) {
	r := NewRegistry()
	boom := errors.New("trainer exploded")
	train := func(context.Context, []Record) (string, error) { return "", boom }
	_, err := r.TrainGated(context.Background(), "ds", mkRecords(200, "ds"), train, scoreMap(nil))
	if !errors.Is(err, boom) {
		t.Fatalf("want trainer error, got %v", err)
	}
	if r.Active("ds") != "" {
		t.Fatalf("active set despite trainer error: %q", r.Active("ds"))
	}
}

func TestTrainGatedDuplicateIDRefused(t *testing.T) {
	r := NewRegistry()
	recs := mkRecords(200, "ds")
	ev := scoreMap(map[string]float64{"a1": 0.8})
	if _, err := r.TrainGated(context.Background(), "ds", recs, fixedTrainer("a1"), ev); err != nil {
		t.Fatal(err)
	}
	if _, err := r.TrainGated(context.Background(), "ds", recs, fixedTrainer("a1"), ev); err == nil {
		t.Fatal("want error for already-registered id")
	}
	if r.Active("ds") != "a1" {
		t.Fatalf("active = %q, want a1", r.Active("ds"))
	}
}

func TestTrainGatedEmptyInputsRefused(t *testing.T) {
	r := NewRegistry()
	ev := scoreMap(map[string]float64{"a1": 0.9})
	if _, err := r.TrainGated(context.Background(), "ds", nil, fixedTrainer("a1"), ev); !errors.Is(err, ErrNoHeldOut) {
		t.Fatalf("nil records: want ErrNoHeldOut, got %v", err)
	}
	if _, err := r.TrainGated(context.Background(), "", mkRecords(200, "ds"), fixedTrainer("a1"), ev); err == nil {
		t.Fatal("empty dataset must be refused")
	}
	if _, err := r.TrainGated(context.Background(), "ds", mkRecords(200, "ds"), nil, ev); err == nil {
		t.Fatal("nil trainer must be refused")
	}
}

func TestRegisterNewConcurrentSingleWinner(t *testing.T) {
	r := NewRegistry()
	const n = 64
	errs := make(chan error, n)
	start := make(chan struct{})
	for i := 0; i < n; i++ {
		go func() {
			<-start
			errs <- r.registerNew("ds", "same", "v")
		}()
	}
	close(start)
	wins := 0
	for i := 0; i < n; i++ {
		if err := <-errs; err == nil {
			wins++
		}
	}
	if wins != 1 {
		t.Fatalf("registerNew winners = %d, want exactly 1", wins)
	}
}

func TestTrainGatedDiscardRejectedCandidateIsForgottenAndDeleted(t *testing.T) {
	r := NewRegistry()
	recs := mkRecords(200, "ds")
	ev := scoreMap(map[string]float64{"a1": 0.8, "a2": 0.75})
	if _, err := r.TrainGatedDiscard(context.Background(), "ds", recs, fixedTrainer("a1"), ev, nil); err != nil {
		t.Fatal(err)
	}
	var discarded []string
	discard := func(id string) error { discarded = append(discarded, id); return nil }
	d, err := r.TrainGatedDiscard(context.Background(), "ds", recs, fixedTrainer("a2"), ev, discard)
	if !errors.Is(err, ErrGateRejected) || d.Accepted {
		t.Fatalf("want ErrGateRejected, got d=%+v err=%v", d, err)
	}
	if len(discarded) != 1 || discarded[0] != "a2" {
		t.Fatalf("discarded = %v, want [a2]", discarded)
	}
	if _, ok := r.state.Datasets["a2"]; ok {
		t.Fatal("rejected candidate still registered")
	}
	if r.Active("ds") != "a1" {
		t.Fatalf("active = %q, want a1 kept", r.Active("ds"))
	}
	if prev, err := r.Rollback("ds"); err == nil {
		t.Fatalf("rollback reached %q after a rejected candidate", prev)
	}
}

func TestTrainGatedDiscardNotCalledOnAccept(t *testing.T) {
	r := NewRegistry()
	discard := func(id string) error { t.Fatalf("accepted candidate %s must not be discarded", id); return nil }
	if _, err := r.TrainGatedDiscard(context.Background(), "ds", mkRecords(200, "ds"), fixedTrainer("a1"),
		scoreMap(map[string]float64{"a1": 0.9}), discard); err != nil {
		t.Fatal(err)
	}
	if r.Active("ds") != "a1" {
		t.Fatalf("active = %q, want a1", r.Active("ds"))
	}
}

func TestTrainGatedDiscardBelowFloorDeletesWeights(t *testing.T) {
	r := NewRegistry()
	var discarded []string
	discard := func(id string) error { discarded = append(discarded, id); return nil }
	_, err := r.TrainGatedDiscard(context.Background(), "ds", mkRecords(200, "ds"), fixedTrainer("a1"),
		scoreMap(map[string]float64{"a1": 0.65}), discard)
	if !errors.Is(err, ErrGateRejected) || len(discarded) != 1 || r.Active("ds") != "" {
		t.Fatalf("want rejected+discarded, err=%v discarded=%v active=%q", err, discarded, r.Active("ds"))
	}
	if _, ok := r.state.Datasets["a1"]; ok {
		t.Fatal("below-floor candidate still registered")
	}
}

func TestTrainGatedDiscardFailureIsReported(t *testing.T) {
	r := NewRegistry()
	discardErr := errors.New("disk busy")
	discard := func(string) error { return discardErr }
	_, err := r.TrainGatedDiscard(context.Background(), "ds", mkRecords(200, "ds"), fixedTrainer("a1"),
		scoreMap(map[string]float64{"a1": 0.65}), discard)
	if !errors.Is(err, ErrGateRejected) || !errors.Is(err, discardErr) {
		t.Fatalf("want both gate and discard errors, got %v", err)
	}
}
