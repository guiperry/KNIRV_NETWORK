package heartexam

import "testing"

func TestMemoryAuditTrailDeterministic(t *testing.T) {
	tr := NewMemoryAuditTrail()
	for _, kind := range []string{"exam_prescribed", "attempt_recorded", "state_advanced"} {
		if err := tr.Append(AuditEvent{Kind: kind, Stage: Stage("heart.wasm.rule")}); err != nil {
			t.Fatal(err)
		}
	}
	evs, err := tr.Events()
	if err != nil {
		t.Fatal(err)
	}
	if len(evs) != 3 {
		t.Fatalf("want 3 events, got %d", len(evs))
	}
	for i, ev := range evs {
		if ev.Seq != i+1 {
			t.Fatalf("seq must be deterministic 1..3, got %d at %d", ev.Seq, i)
		}
	}
	if evs[0].Kind != "exam_prescribed" || evs[2].Kind != "state_advanced" {
		t.Fatal("append order must be preserved")
	}
}

func TestMemoryAuditTrailReturnsCopy(t *testing.T) {
	tr := NewMemoryAuditTrail()
	_ = tr.Append(AuditEvent{Kind: "one"})
	evs, _ := tr.Events()
	evs[0].Kind = "mutated"
	again, _ := tr.Events()
	if again[0].Kind == "mutated" {
		t.Fatal("Events must return a copy, not shared backing storage")
	}
}

func TestJSONLAuditTrailAppendOnly(t *testing.T) {
	path := t.TempDir() + "/audit.jsonl"
	tr := NewJSONLAuditTrail(path)
	if err := tr.Append(AuditEvent{Kind: "demoted", Trigger: TriggerHardConstraint}); err != nil {
		t.Fatal(err)
	}
	if err := tr.Append(AuditEvent{Kind: "state_advanced"}); err != nil {
		t.Fatal(err)
	}
	evs, err := tr.Events()
	if err != nil {
		t.Fatal(err)
	}
	if len(evs) != 2 || evs[0].Seq != 1 || evs[1].Seq != 2 {
		t.Fatalf("append-only seq, got %+v", evs)
	}
	if evs[0].Trigger != TriggerHardConstraint {
		t.Fatal("demotion trigger must be recorded")
	}
	empty := NewJSONLAuditTrail(t.TempDir() + "/none.jsonl")
	none, err := empty.Events()
	if err != nil || len(none) != 0 {
		t.Fatalf("missing file must read as empty, got %v %v", none, err)
	}
}
