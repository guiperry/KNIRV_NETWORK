package nrvtrainer

import (
	"context"
	"errors"
	"fmt"
	"testing"
)

// fakeWorkflowRecords stands in for one repeated user workflow: each round
// captures its own records, so each round's dataset version differs.
func fakeWorkflowRecords(round, n int) []Record {
	out := make([]Record, 0, n)
	for i := 0; i < n; i++ {
		out = append(out, Record{
			ID:      fmt.Sprintf("round%02d-rec%03d", round, i),
			Dataset: "ds",
			Payload: []byte(fmt.Sprintf("workflow step %d.%d", round, i)),
		})
	}
	return out
}

// End to end (T-1032 step 5): the same workflow runs N times through the
// scheduler. Each round trains a candidate, gates it, and activates or refuses
// it. Also covers a pause mid-run, a refused worse candidate, dataset versions,
// rollback, and delete.
func TestEndToEndRepeatedWorkflow(t *testing.T) {
	reg, err := NewPersistentRegistry(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	idle := true
	s := NewScheduler(reg, func() bool { return idle })
	s.Enable()

	// Candidate scores per round. Round 3 is worse than the active adapter and
	// must be refused; the others beat the active one (and round 1 clears the floor).
	scores := map[string]float64{
		"a1": 0.75, "a2": 0.80, "a3": 0.78, "a4": 0.90, "a5": 0.95,
	}
	const rounds = 5
	recsByRound := make([][]Record, rounds)
	for i := range recsByRound {
		recsByRound[i] = fakeWorkflowRecords(i+1, 200)
		id := fmt.Sprintf("a%d", i+1)
		if err := s.Submit(TrainJob{
			Dataset: "ds",
			Records: recsByRound[i],
			Train:   fixedTrainer(id),
			Eval:    scoreMap(scores),
		}); err != nil {
			t.Fatalf("round %d submit: %v", i+1, err)
		}
	}

	// Idle gate flips off for one tick: nothing runs while the user is active.
	idle = false
	if _, ran, _ := s.Tick(context.Background()); ran {
		t.Fatal("ran while the user was active")
	}
	idle = true

	var accepted []string
	for round := 1; round <= rounds; round++ {
		d, ran, err := s.Tick(context.Background())
		if !ran {
			t.Fatalf("round %d did not run", round)
		}
		candidate := fmt.Sprintf("a%d", round)
		if round == 3 {
			if !errors.Is(err, ErrGateRejected) || d.Accepted {
				t.Fatalf("round 3 worse candidate: want refusal, got accepted=%v err=%v", d.Accepted, err)
			}
			if reg.Active("ds") != "a2" {
				t.Fatalf("round 3 changed active to %q", reg.Active("ds"))
			}
			continue
		}
		if err != nil || !d.Accepted {
			t.Fatalf("round %d: want accepted, got accepted=%v err=%v", round, d.Accepted, err)
		}
		if reg.Active("ds") != candidate {
			t.Fatalf("round %d active = %q, want %q", round, reg.Active("ds"), candidate)
		}
		accepted = append(accepted, candidate)
		if got, want := reg.DatasetVersionOf(candidate), DatasetVersion(recsByRound[round-1]); got != want {
			t.Fatalf("round %d version %q, want %q", round, got, want)
		}
	}
	if s.Pending() != 0 {
		t.Fatalf("queue not drained: %d", s.Pending())
	}

	// Rollback from a5 goes to the previous accepted adapter, a4, skipping the
	// refused a3 (never in history).
	prev, err := reg.Rollback("ds")
	if err != nil || prev != "a4" || reg.Active("ds") != "a4" {
		t.Fatalf("rollback: prev=%q err=%v active=%q", prev, err, reg.Active("ds"))
	}

	// Rejected candidate a3 is not reachable by rollback at any depth.
	for {
		p, err := reg.Rollback("ds")
		if errors.Is(err, ErrNoPreviousActive) {
			break
		}
		if err != nil {
			t.Fatalf("rollback walk: %v", err)
		}
		if p == "a3" {
			t.Fatal("rollback reached the refused candidate a3")
		}
	}

	// Delete removes the dataset's adapters and their versions.
	removed, err := reg.DeleteDataset("ds")
	if err != nil {
		t.Fatal(err)
	}
	// The refused a3 was already forgotten at its refusal, so delete removes
	// exactly the accepted adapters.
	if len(removed) != len(accepted) {
		t.Fatalf("removed %v, want accepted %v", removed, accepted)
	}
	for _, id := range removed {
		if id == "a3" {
			t.Fatal("delete reported the refused candidate a3")
		}
	}
	if reg.Active("ds") != "" || reg.DatasetVersionOf("a5") != "" {
		t.Fatal("delete left active or version state behind")
	}
}
