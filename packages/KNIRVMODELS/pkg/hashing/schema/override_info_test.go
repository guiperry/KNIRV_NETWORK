package schema

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func k1Episode() SupervisionEpisode {
	e := SupervisionEpisode{SchemaVersion: 1, TenantScope: TenantScopeLocal, Workspace: WorkspaceInfo{Fingerprint: "workspace"},
		Task: TaskInfo{Request: "review", Intent: IntentReview, Risk: RiskLow}, StateBefore: StateBefore{Phase: PhaseDevelop, Budget: map[string]int{"loop": 1}},
		PolicyContext: []PolicyRef{{ID: "p", ContentHash: "hash", Applicability: "required"}}, Trace: TraceInfo{Agent: "agent"},
		Decision:   DecisionLabel{RecommendedAction: "request_review", NextPhase: PhaseDevelopReview, Confidence: .8},
		Outcome:    OutcomeLabel{Verified: true, TestsPassed: true},
		Provenance: ProvenanceInfo{Source: "cli", PolicyBundleHash: "policy", RedactionVersion: "v1", License: "operator-generated", CreatedAt: time.Unix(1, 0).UTC()}}
	e.EpisodeID = e.ComputeEpisodeID()
	return e
}

// An episode without an Override block keeps the bytes (and so the id) it had before K1.
func TestOverrideAbsentKeepsEpisodeID(t *testing.T) {
	e := k1Episode()
	b, err := json.Marshal(e.Outcome)
	if err != nil {
		t.Fatal(err)
	}
	if string(b) != `{"verified":true,"tests_passed":true,"human_override":false}` {
		t.Fatalf("an outcome with no override block marshals as %s", b)
	}
	if strings.Contains(e.canonicalPayload(), "\"override\":") {
		t.Fatal("the canonical payload of an episode without a block names an override field")
	}
}

func TestOverrideBlockChangesEpisodeID(t *testing.T) {
	a := k1Episode()
	b := k1Episode()
	b.Outcome = OutcomeLabel{Verified: true, TestsPassed: true, HumanOverride: true,
		Override: &OverrideInfo{HumanAction: "revise", HumanNextPhase: "plan", VTScope: OverrideVTScopeHumanPath}}
	if a.ComputeEpisodeID() == b.ComputeEpisodeID() {
		t.Fatal("an episode with an override block has the id of one without")
	}
	c := b
	c.Outcome.Override = &OverrideInfo{HumanAction: "rework", HumanNextPhase: "plan", VTScope: OverrideVTScopeHumanPath}
	if b.ComputeEpisodeID() == c.ComputeEpisodeID() {
		t.Fatal("two different human choices have the same episode id")
	}
}

func TestOverrideNoteCapRejects(t *testing.T) {
	ok := &OverrideInfo{HumanAction: "revise", HumanNextPhase: "plan", VTScope: OverrideVTScopeHumanPath,
		Note: strings.Repeat("n", MaxOverrideNoteBytes), RedactionVersion: "r1"}
	if err := ok.Validate(); err != nil {
		t.Fatalf("a note of exactly the cap was refused: %v", err)
	}
	over := *ok
	over.Note += "n"
	if err := over.Validate(); err == nil {
		t.Fatal("a note over the cap was accepted")
	}
	e := k1Episode()
	e.Outcome = OutcomeLabel{HumanOverride: true, Override: &over}
	if err := e.Validate(); err == nil {
		t.Fatal("an episode with an over-long note validated")
	}
}

func TestOverrideNoteMustBeRedacted(t *testing.T) {
	o := &OverrideInfo{HumanAction: "revise", HumanNextPhase: "plan", VTScope: OverrideVTScopeHumanPath, Note: "keep it short"}
	if err := o.Validate(); err == nil {
		t.Fatal("a note without a redaction version was accepted")
	}
	o.RedactionVersion = "  "
	if err := o.Validate(); err == nil {
		t.Fatal("a blank redaction version was accepted")
	}
	o.RedactionVersion = "r1"
	if err := o.Validate(); err != nil {
		t.Fatalf("a redacted note was refused: %v", err)
	}
}

func TestOverrideShapeRefused(t *testing.T) {
	for name, o := range map[string]OverrideInfo{
		"unknown scope":    {HumanAction: "a", HumanNextPhase: "p", VTScope: "supervisor_path"},
		"long action":      {HumanAction: strings.Repeat("a", 129), HumanNextPhase: "p", VTScope: OverrideVTScopeHumanPath},
		"control in phase": {HumanAction: "a", HumanNextPhase: "p\nq", VTScope: OverrideVTScopeHumanPath},
	} {
		if err := o.Validate(); err == nil {
			t.Fatalf("%s was accepted", name)
		}
	}
	var none *OverrideInfo
	if err := none.Validate(); err != nil {
		t.Fatalf("a nil block must validate: %v", err)
	}
}
