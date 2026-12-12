package pipeline

// T-236 G1 (D4): de-duplication never lets an unverified twin hide a verified one.

import (
	"testing"

	"knirvmodels/pkg/hashing/schema"
)

func dedupTwin(id string, o schema.OutcomeLabel) SilverEvent {
	return SilverEvent{EventID: id, Task: schema.TaskInfo{Request: "same task"}, PolicyBundleHash: "p", Outcome: o}
}

func TestDedupSilverPrefersAdmissibleTwin(t *testing.T) {
	ok := schema.OutcomeLabel{Verified: true, TestsPassed: true}
	bad := schema.OutcomeLabel{Verified: true}
	other := SilverEvent{EventID: "other", Task: schema.TaskInfo{Request: "different task"}, PolicyBundleHash: "p"}

	out, r := DedupSilver([]SilverEvent{dedupTwin("first-unverified", bad), other, dedupTwin("second-verified", ok)})
	if len(out) != 2 || r.Deduplicated != 1 {
		t.Fatalf("dedup kept %d events (dedup %d), want 2 and 1", len(out), r.Deduplicated)
	}
	if out[0].EventID != "second-verified" || out[1].EventID != "other" {
		t.Fatalf("verified twin lost to its unverified duplicate, or order changed: %s, %s", out[0].EventID, out[1].EventID)
	}

	out, _ = DedupSilver([]SilverEvent{dedupTwin("first-verified", ok), dedupTwin("second-unverified", bad)})
	if len(out) != 1 || out[0].EventID != "first-verified" {
		t.Fatalf("unverified twin replaced a verified one: %+v", out)
	}

	out, _ = DedupSilver([]SilverEvent{dedupTwin("first-ok", ok), dedupTwin("second-ok", ok)})
	if len(out) != 1 || out[0].EventID != "first-ok" {
		t.Fatalf("equal twins must keep the first seen: %+v", out)
	}
}
