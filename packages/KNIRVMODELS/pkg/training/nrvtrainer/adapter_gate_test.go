package nrvtrainer

import (
	"errors"
	"fmt"
	"testing"
)

func mkRecords(n int, dataset string) []Record {
	out := make([]Record, 0, n)
	for i := 0; i < n; i++ {
		out = append(out, Record{ID: fmt.Sprintf("rec-%03d", i), Dataset: dataset})
	}
	return out
}

func scoreMap(m map[string]float64) Evaluator {
	return func(id string, _ []Record) (float64, error) {
		s, ok := m[id]
		if !ok {
			return 0, fmt.Errorf("no score for %s", id)
		}
		return s, nil
	}
}

func TestSplitHeldOutDeterministicAndDisjoint(t *testing.T) {
	recs := mkRecords(200, "d1")
	tr1, ho1 := SplitHeldOut(recs, 0.2)
	tr2, ho2 := SplitHeldOut(recs, 0.2)
	if len(tr1)+len(ho1) != len(recs) {
		t.Fatalf("split lost records: %d+%d != %d", len(tr1), len(ho1), len(recs))
	}
	if len(ho1) != len(ho2) || len(tr1) != len(tr2) {
		t.Fatalf("split not deterministic")
	}
	seen := map[string]bool{}
	for _, r := range ho1 {
		seen[r.ID] = true
	}
	for _, r := range tr1 {
		if seen[r.ID] {
			t.Fatalf("record %s on both sides", r.ID)
		}
	}
	if len(ho1) == 0 {
		t.Fatalf("expected non-empty held-out for 200 records")
	}
}

func TestGateActivatesBetterCandidate(t *testing.T) {
	r := NewRegistry()
	_ = r.Register("d1", "a1")
	_ = r.Register("d1", "a2")
	ev := scoreMap(map[string]float64{"a1": 0.75, "a2": 0.85})
	_, ho := SplitHeldOut(mkRecords(100, "d1"), 0.2)

	if _, err := r.Gate("d1", "a1", ho, ev); err != nil {
		t.Fatalf("first adapter should activate: %v", err)
	}
	d, err := r.Gate("d1", "a2", ho, ev)
	if err != nil || !d.Accepted {
		t.Fatalf("better candidate should activate: %v", err)
	}
	if got := r.Active("d1"); got != "a2" {
		t.Fatalf("active = %s, want a2", got)
	}
}

func TestGateRejectsWorseCandidateAndKeepsActive(t *testing.T) {
	r := NewRegistry()
	_ = r.Register("d1", "a1")
	_ = r.Register("d1", "a2")
	ev := scoreMap(map[string]float64{"a1": 0.9, "a2": 0.8})
	_, ho := SplitHeldOut(mkRecords(100, "d1"), 0.2)
	_, _ = r.Gate("d1", "a1", ho, ev)

	_, err := r.Gate("d1", "a2", ho, ev)
	if !errors.Is(err, ErrGateRejected) {
		t.Fatalf("want ErrGateRejected, got %v", err)
	}
	if got := r.Active("d1"); got != "a1" {
		t.Fatalf("active changed to %s after rejection", got)
	}
}

func TestGateRejectsEqualToActive(t *testing.T) {
	// Margin is 0.00 (OQ-1371 A): a tie with the active adapter must not activate.
	r := NewRegistry()
	_ = r.Register("d1", "a1")
	_ = r.Register("d1", "a2")
	ev := scoreMap(map[string]float64{"a1": 0.8, "a2": 0.8})
	_, ho := SplitHeldOut(mkRecords(100, "d1"), 0.2)
	_, _ = r.Gate("d1", "a1", ho, ev)

	if _, err := r.Gate("d1", "a2", ho, ev); !errors.Is(err, ErrGateRejected) {
		t.Fatalf("tie should reject, got %v", err)
	}
	if got := r.Active("d1"); got != "a1" {
		t.Fatalf("active = %s, want a1", got)
	}
}

func TestGateRejectsBelowMinScoreWhenNoActive(t *testing.T) {
	r := NewRegistry()
	_ = r.Register("d1", "a1")
	ev := scoreMap(map[string]float64{"a1": 0.69})
	_, ho := SplitHeldOut(mkRecords(100, "d1"), 0.2)
	if _, err := r.Gate("d1", "a1", ho, ev); !errors.Is(err, ErrGateRejected) {
		t.Fatalf("want ErrGateRejected below 0.70, got %v", err)
	}
	if r.Active("d1") != "" {
		t.Fatalf("rejected adapter must not activate")
	}
}

func TestGateAcceptsAtMinScoreBoundary(t *testing.T) {
	r := NewRegistry()
	_ = r.Register("d1", "a1")
	ev := scoreMap(map[string]float64{"a1": MinHeldOutScore})
	_, ho := SplitHeldOut(mkRecords(100, "d1"), 0.2)
	d, err := r.Gate("d1", "a1", ho, ev)
	if err != nil || !d.Accepted {
		t.Fatalf("score == 0.70 should activate with no active adapter: %v", err)
	}
}

func TestGateAcceptsExactMinWhenBeatingActive(t *testing.T) {
	// Boundary: 0.70 is inclusive, and it must still beat the active adapter.
	r := NewRegistry()
	_ = r.Register("d1", "a1")
	_ = r.Register("d1", "a2")
	ev := scoreMap(map[string]float64{"a1": 0.5, "a2": MinHeldOutScore})
	_, ho := SplitHeldOut(mkRecords(100, "d1"), 0.2)
	_, _ = r.Gate("d1", "a1", ho, ev)

	d, err := r.Gate("d1", "a2", ho, ev)
	if err != nil || !d.Accepted || r.Active("d1") != "a2" {
		t.Fatalf("0.70 beating 0.50 should activate: err=%v active=%s", err, r.Active("d1"))
	}
}

func TestGateRejectsBelowMinEvenWhenBeatingActive(t *testing.T) {
	// The minimum applies to the candidate on its own: a candidate below
	// MinHeldOutScore is refused even if it is better than a weaker active
	// adapter. The active adapter must itself have cleared the minimum to be
	// active, so the active one scores 0.75 here.
	r := NewRegistry()
	_ = r.Register("d1", "a1")
	_ = r.Register("d1", "a2")
	ev := scoreMap(map[string]float64{"a1": 0.75, "a2": 0.69})
	_, ho := SplitHeldOut(mkRecords(100, "d1"), 0.2)
	_, _ = r.Gate("d1", "a1", ho, ev)

	if _, err := r.Gate("d1", "a2", ho, ev); !errors.Is(err, ErrGateRejected) {
		t.Fatalf("0.69 must be refused even above active, got %v", err)
	}
	if r.Active("d1") != "a1" {
		t.Fatalf("active = %s, want a1", r.Active("d1"))
	}
}

func TestGateAcceptsTinyImprovementOverActive(t *testing.T) {
	// Margin is 0.00: any strict improvement, however small, activates.
	r := NewRegistry()
	_ = r.Register("d1", "a1")
	_ = r.Register("d1", "a2")
	ev := scoreMap(map[string]float64{"a1": 0.8, "a2": 0.8 + 1e-9})
	_, ho := SplitHeldOut(mkRecords(100, "d1"), 0.2)
	_, _ = r.Gate("d1", "a1", ho, ev)

	if d, err := r.Gate("d1", "a2", ho, ev); err != nil || !d.Accepted {
		t.Fatalf("strictly better by epsilon should activate: %v", err)
	}
	if r.Active("d1") != "a2" {
		t.Fatalf("active = %s, want a2", r.Active("d1"))
	}
}

func TestGateEmptyHeldOutRefuses(t *testing.T) {
	r := NewRegistry()
	_ = r.Register("d1", "a1")
	_, err := r.Gate("d1", "a1", nil, scoreMap(nil))
	if !errors.Is(err, ErrNoHeldOut) {
		t.Fatalf("want ErrNoHeldOut, got %v", err)
	}
}

func TestGateUnregisteredCandidateRefuses(t *testing.T) {
	r := NewRegistry()
	_ = r.Register("d1", "a1")
	_, err := r.Gate("d2", "a1", mkRecords(10, "d2"), scoreMap(nil))
	if !errors.Is(err, ErrUnknownAdapter) {
		t.Fatalf("want ErrUnknownAdapter, got %v", err)
	}
}

func TestRollbackRestoresPrevious(t *testing.T) {
	r := NewRegistry()
	for _, id := range []string{"a1", "a2"} {
		_ = r.Register("d1", id)
	}
	ev := scoreMap(map[string]float64{"a1": 0.75, "a2": 0.85})
	_, ho := SplitHeldOut(mkRecords(100, "d1"), 0.2)
	_, _ = r.Gate("d1", "a1", ho, ev)
	_, _ = r.Gate("d1", "a2", ho, ev)

	prev, err := r.Rollback("d1")
	if err != nil || prev != "a1" || r.Active("d1") != "a1" {
		t.Fatalf("rollback got %q err=%v active=%s", prev, err, r.Active("d1"))
	}
	if _, err := r.Rollback("d1"); !errors.Is(err, ErrNoPreviousActive) {
		t.Fatalf("second rollback want ErrNoPreviousActive, got %v", err)
	}
}

func TestDeleteDatasetRemovesAdapters(t *testing.T) {
	r := NewRegistry()
	_ = r.Register("d1", "a1")
	_ = r.Register("d1", "a2")
	_ = r.Register("d2", "b1")
	ev := scoreMap(map[string]float64{"a1": 0.9})
	_, ho := SplitHeldOut(mkRecords(100, "d1"), 0.2)
	_, _ = r.Gate("d1", "a1", ho, ev)

	removed, err := r.DeleteDataset("d1")
	if err != nil {
		t.Fatalf("delete: %v", err)
	}
	if len(removed) != 2 || removed[0] != "a1" || removed[1] != "a2" {
		t.Fatalf("removed = %v", removed)
	}
	if r.Active("d1") != "" {
		t.Fatalf("active survived dataset delete")
	}
	if _, err := r.Gate("d1", "a1", ho, ev); !errors.Is(err, ErrUnknownAdapter) {
		t.Fatalf("deleted adapter still gates: %v", err)
	}
	got, err := r.DeleteDataset("d2")
	if err != nil || len(got) != 1 || got[0] != "b1" {
		t.Fatalf("d2 unaffected expected, got %v (err %v)", got, err)
	}
}
