package teacher

// T-236 G1: the teacher's label filter (Episode.Verified, which mirrors the
// trainer's converter, pipeline/5_HEAD_TRAINER/src/episodes.rs) runs on gold,
// i.e. on episodes the admission rule already admitted. It must never drop an
// admitted episode for its outcome: every admitted outcome passes the filter.

import (
	"encoding/json"
	"fmt"
	"testing"

	"knirvmodels/pkg/hashing/supervision/admission"
)

func TestTeacherKeepsEveryAdmittedOutcome(t *testing.T) {
	for _, c := range admission.GoldenCases {
		if !c.Admit {
			continue
		}
		o, _ := json.Marshal(c.Outcome())
		line := fmt.Sprintf(`{"episode_id":"g1-%s","task":{"request":"r"},"decision":{"recommended_action":"go","next_phase":"verify"},"outcome":%s}`, c.Name, o)
		var e Episode
		if err := json.Unmarshal([]byte(line), &e); err != nil {
			t.Fatal(err)
		}
		if !e.Verified() {
			t.Fatalf("teacher label filter drops an admitted outcome (%s); the downstream filter must accept every admitted outcome", c.Name)
		}
	}
}
