package observer

import (
	"testing"
	"time"
)

// Nil-Probe fail-safe (T-1028 rev4): a tier with no self-probe evidence must not
// pass, however long the clean run, so the soak can never reach ReadyForOwner silently.
func TestTierWithoutProbeEvidenceDoesNotPass(t *testing.T) {
	dir := t.TempDir()
	w, _ := Open(dir, "root", t0)
	w.St.Tiers["T1"] = &TierRun{CleanDays: 14}
	sum := w.Summary(t0.Add(time.Hour), nil, nil)
	if sum.Tiers["T1"].Pass {
		t.Fatalf("T1 passed with zero probe events (nil Probe would be a silent pass)")
	}
	if a := AssessTier("T1", sum.Tiers["T1"], Conditions{}, true, true, true); a == ReadyForOwner {
		t.Fatalf("T1 reached ReadyForOwner with no probe evidence")
	}
}

func TestTierWithProbeEvidencePasses(t *testing.T) {
	dir := t.TempDir()
	w, _ := Open(dir, "root", t0)
	w.St.Tiers["T1"] = &TierRun{CleanDays: 14, ProbeEvents: 1}
	sum := w.Summary(t0.Add(time.Hour), nil, nil)
	if !sum.Tiers["T1"].Pass {
		t.Fatalf("T1 with 14 clean days and probe evidence should pass")
	}
}

func TestProbeEvidenceCountsAcceptedAndRefusedProbes(t *testing.T) {
	ev := []Event{
		{Tier: "T1", Code: "", CallerClass: SoakProbeCaller},
		{Tier: "T2", Code: "refused_scope", CallerClass: SoakProbeCaller},
		{Tier: "T2", Code: "refused_scope", CallerClass: "caller"},
		{Tier: "unknown", CallerClass: SoakProbeCaller},
	}
	got := ProbeEvidence(ev)
	if got["T1"] != 1 || got["T2"] != 1 || got["unknown"] != 0 {
		t.Fatalf("probe evidence = %v", got)
	}
}
