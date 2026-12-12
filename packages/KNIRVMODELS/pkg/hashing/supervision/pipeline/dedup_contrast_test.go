package pipeline

// T-266 K1: Silver de-duplication keeps a gold twin and a contrast twin of one context, merges identical
// overrides, keeps distinct human choices, and the Override block is re-checked at ingest.

import (
	"strings"
	"testing"

	"knirvmodels/pkg/hashing/schema"
)

func k1Twin(id string, o schema.OutcomeLabel) SilverEvent {
	return SilverEvent{EventID: id, Task: schema.TaskInfo{Request: "same task"}, PolicyBundleHash: "p", Outcome: o}
}

func k1Override(action, note string) schema.OutcomeLabel {
	ov := &schema.OverrideInfo{HumanAction: action, HumanNextPhase: "plan", VTScope: schema.OverrideVTScopeHumanPath}
	if note != "" {
		ov.Note, ov.RedactionVersion = note, "r1"
	}
	return schema.OutcomeLabel{Verified: true, TestsPassed: true, HumanOverride: true, Override: ov}
}

func TestDedupKeepsGoldAndContrastTwins(t *testing.T) {
	gold := schema.OutcomeLabel{Verified: true, TestsPassed: true}
	out, r := DedupSilver([]SilverEvent{k1Twin("gold", gold), k1Twin("override", k1Override("revise", ""))})
	if len(out) != 2 || r.Deduplicated != 0 {
		t.Fatalf("a gold twin and a contrast twin kept %d events (dedup %d), want 2 and 0", len(out), r.Deduplicated)
	}
	if r.ClassConflicts != 1 {
		t.Fatalf("class_conflicts = %d, want 1", r.ClassConflicts)
	}
	// Either order.
	out, r = DedupSilver([]SilverEvent{k1Twin("override", k1Override("revise", "")), k1Twin("gold", gold)})
	if len(out) != 2 || r.ClassConflicts != 1 {
		t.Fatalf("reverse order kept %d events with %d conflicts", len(out), r.ClassConflicts)
	}
}

func TestDedupKeepsDistinctHumanChoices(t *testing.T) {
	out, _ := DedupSilver([]SilverEvent{k1Twin("a", k1Override("revise", "")), k1Twin("b", k1Override("rework", ""))})
	if len(out) != 2 {
		t.Fatalf("two different human actions on one context were merged into %d records", len(out))
	}
	// The same human choice with different wording is one record.
	out, r := DedupSilver([]SilverEvent{k1Twin("a", k1Override("revise", "first wording")), k1Twin("b", k1Override("revise", "other wording"))})
	if len(out) != 1 || r.Deduplicated != 1 {
		t.Fatalf("one human choice kept %d records (dedup %d), want 1 and 1", len(out), r.Deduplicated)
	}
}

func TestDedupNonContrastRuleUnchanged(t *testing.T) {
	ok := schema.OutcomeLabel{Verified: true, TestsPassed: true}
	bad := schema.OutcomeLabel{Verified: true}
	out, r := DedupSilver([]SilverEvent{k1Twin("first-unverified", bad), k1Twin("second-verified", ok)})
	if len(out) != 1 || out[0].EventID != "second-verified" || r.ClassConflicts != 0 {
		t.Fatalf("the admissible twin did not win, or a conflict was counted: %+v %d", out, r.ClassConflicts)
	}
	// An override that is not V and T is not a contrast candidate: it merges as before.
	untested := schema.OutcomeLabel{Verified: true, HumanOverride: true, Override: k1Override("revise", "").Override}
	out, _ = DedupSilver([]SilverEvent{k1Twin("gold", ok), k1Twin("untested-override", untested)})
	if len(out) != 1 {
		t.Fatalf("an untested override was kept as its own record: %d", len(out))
	}
}

func k1Bronze(outcome string) []byte {
	return []byte(`{"event_id":"e","session_id":"s","instance_id":"i","sequence":1,"event_kind":"gate","source_scope":"cli","tenant_scope":"local","workspace":{"fingerprint":"f"},"task":{"request":"review the change","intent":"review","risk":"low"},"state_before":{"phase":"develop","budget":{}},"policy_bundle_hash":"p","trace":{"agent":"a","proposal":"ok"},"decision":{"recommended_action":"request_review","next_phase":"develop_review"},"outcome":` + outcome + `,"license":"operator-generated","collected_at":"2026-01-01T00:00:00Z"}`)
}

func TestNormalizeBronzeChecksOverrideBlock(t *testing.T) {
	good := `{"verified":true,"tests_passed":true,"human_override":true,"override":{"human_action":"revise","human_next_phase":"plan","vt_scope":"human_path","note":"short","redaction_version":"r1"}}`
	ev, ok := NormalizeBronze(k1Bronze(good), DefaultSilverConfig())
	if !ok || ev.Outcome.Override == nil || ev.Outcome.Override.HumanAction != "revise" {
		t.Fatalf("a valid override block was refused or lost: ok=%v %+v", ok, ev.Outcome)
	}
	for name, outcome := range map[string]string{
		"note over the cap":     `{"verified":true,"tests_passed":true,"human_override":true,"override":{"human_action":"revise","human_next_phase":"plan","vt_scope":"human_path","note":"` + strings.Repeat("n", 513) + `","redaction_version":"r1"}}`,
		"note without version":  `{"verified":true,"tests_passed":true,"human_override":true,"override":{"human_action":"revise","human_next_phase":"plan","vt_scope":"human_path","note":"short"}}`,
		"unknown scope":         `{"verified":true,"tests_passed":true,"human_override":true,"override":{"human_action":"revise","human_next_phase":"plan","vt_scope":"anything"}}`,
		"control in the action": `{"verified":true,"tests_passed":true,"human_override":true,"override":{"human_action":"re\u0001vise","human_next_phase":"plan","vt_scope":"human_path"}}`,
	} {
		if _, ok := NormalizeBronze(k1Bronze(outcome), DefaultSilverConfig()); ok {
			t.Fatalf("%s was accepted at ingest", name)
		}
	}
}
