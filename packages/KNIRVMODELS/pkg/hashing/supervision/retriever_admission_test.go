package supervision

// T-236 G1: a retrieval precedent counts as verified exactly when the one
// admission rule admits its outcome.

import (
	"testing"

	"knirvmodels/pkg/hashing/supervision/admission"
)

func TestIndexOutcomeVerifiedFollowsGoldenTable(t *testing.T) {
	for _, c := range admission.GoldenCases {
		e := episode()
		e.Outcome = c.Outcome()
		e.EpisodeID = e.ComputeEpisodeID()
		idx := NewIndex("test", 2)
		if err := idx.Add(&e, func(string) []float32 { return []float32{1, 0} }); err != nil {
			t.Fatalf("%s: %v", c.Name, err)
		}
		if got := idx.Entries[0].OutcomeVerified; got != c.Admit {
			t.Fatalf("retriever disagrees with the golden table for %s: outcome_verified=%v, golden admit=%v", c.Name, got, c.Admit)
		}
	}
}
