package pipeline

import (
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"knirvmodels/pkg/hashing/schema"
)

func goldenEpisodeAt(t *testing.T, at time.Time) schema.SupervisionEpisode {
	t.Helper()
	data, err := os.ReadFile("../../schema/testdata/golden_episode.json")
	if err != nil {
		t.Fatal(err)
	}
	var ep schema.SupervisionEpisode
	if err := json.Unmarshal(data, &ep); err != nil {
		t.Fatal(err)
	}
	ep.Provenance.CreatedAt = at
	ep.EpisodeID = ep.ComputeEpisodeID()
	return ep
}

func splitGen() *SplitGenerator {
	cut := time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)
	return &SplitGenerator{Splits: []SplitSpec{
		{Name: "train", To: cut.Add(-time.Second)},
		{Name: "validation", From: cut},
	}}
}

func overrideFor(anchor string) schema.OwnerOverride {
	o := schema.OwnerOverride{
		SchemaVersion:      schema.SupervisionSchemaVersion,
		AnchorEpisodeID:    anchor,
		Rejected:           schema.OverrideDecision{Action: "request_review", NextPhase: schema.PhaseDevelopReview},
		Chosen:             schema.OverrideDecision{Action: "run_tests", NextPhase: schema.PhaseDevelop},
		LabelSource:        schema.LabelSourceHumanReview,
		Review:             schema.ReviewInfo{Status: schema.ReviewStatusApproved, Reviewer: "cortex-1", RubricVersion: schema.OwnerConfirmationRubricV1},
		ConfirmationDigest: "sha256:conf1",
		StemID:             "stem-1",
		CortexID:           "cortex-1",
	}
	o.OverrideID = o.ComputeOwnerOverrideID()
	return o
}

func twoSplitEpisodes(t *testing.T) []schema.SupervisionEpisode {
	return []schema.SupervisionEpisode{
		goldenEpisodeAt(t, time.Date(2026, 9, 20, 12, 0, 0, 0, time.UTC)),  // train
		goldenEpisodeAt(t, time.Date(2026, 10, 20, 12, 0, 0, 0, time.UTC)), // validation
	}
}

// x15: an override is locked into its anchor episode's split.
func TestBuildManifestOverrideFollowsAnchorSplit(t *testing.T) {
	eps := twoSplitEpisodes(t)
	o := overrideFor(eps[1].EpisodeID)
	m, err := splitGen().BuildManifestWithOverrides(eps, nil, []schema.OwnerOverride{o}, "embed", "1", "tok", 8)
	if err != nil {
		t.Fatal(err)
	}
	if got := m.SplitAssignments[o.OverrideID]; got != schema.SplitValidation {
		t.Fatalf("override split %q, want its anchor's %q", got, schema.SplitValidation)
	}
	if m.OverrideCount != 1 || len(m.OverrideIDs) != 1 || m.OverrideIDs[0] != o.OverrideID {
		t.Fatalf("override not listed: count=%d ids=%v", m.OverrideCount, m.OverrideIDs)
	}
	lock := schema.NewSplitLock(m)
	if err := lock.VerifyAgainstManifest(m); err != nil {
		t.Fatal(err)
	}
	if lock.SplitAssignments[o.OverrideID] != schema.SplitValidation {
		t.Fatal("split lock lost the override")
	}
}

func TestBuildManifestOverrideUnknownAnchor(t *testing.T) {
	eps := twoSplitEpisodes(t)
	o := overrideFor("sha256:not-in-snapshot")
	_, err := splitGen().BuildManifestWithOverrides(eps, nil, []schema.OwnerOverride{o}, "embed", "1", "tok", 8)
	if !errors.Is(err, schema.ErrSplitLeakage) {
		t.Fatalf("got %v, want ErrSplitLeakage", err)
	}
}

func TestBuildManifestRejectsUnapprovedOverride(t *testing.T) {
	eps := twoSplitEpisodes(t)
	o := overrideFor(eps[0].EpisodeID)
	o.Review.Status = schema.ReviewStatusPending
	o.OverrideID = o.ComputeOwnerOverrideID()
	_, err := splitGen().BuildManifestWithOverrides(eps, nil, []schema.OwnerOverride{o}, "embed", "1", "tok", 8)
	if !errors.Is(err, schema.ErrOverrideNotApproved) {
		t.Fatalf("got %v, want ErrOverrideNotApproved", err)
	}
}

func TestBuildManifestOverrideTamperedID(t *testing.T) {
	eps := twoSplitEpisodes(t)
	o := overrideFor(eps[0].EpisodeID)
	o.Chosen.Action = "write" // id no longer matches
	_, err := splitGen().BuildManifestWithOverrides(eps, nil, []schema.OwnerOverride{o}, "embed", "1", "tok", 8)
	if !errors.Is(err, schema.ErrHashMismatch) {
		t.Fatalf("got %v, want ErrHashMismatch", err)
	}
}

func TestBuildManifestDuplicateOverride(t *testing.T) {
	eps := twoSplitEpisodes(t)
	o := overrideFor(eps[0].EpisodeID)
	_, err := splitGen().BuildManifestWithOverrides(eps, nil, []schema.OwnerOverride{o, o}, "embed", "1", "tok", 8)
	if err == nil || !strings.Contains(err.Error(), "duplicate id") {
		t.Fatalf("got %v, want duplicate id error", err)
	}
}

// Without overrides the old entry point and the new one agree.
func TestBuildManifestWithoutOverridesHasNone(t *testing.T) {
	eps := twoSplitEpisodes(t)
	m, err := splitGen().BuildManifest(eps, nil, "embed", "1", "tok", 8)
	if err != nil {
		t.Fatal(err)
	}
	if m.OverrideCount != 0 || m.OverrideIDs != nil || len(m.SplitAssignments) != 2 {
		t.Fatalf("manifest without overrides carries override state: %+v", m)
	}
	raw, _ := json.Marshal(m)
	if strings.Contains(string(raw), "override") {
		t.Fatalf("manifest JSON without overrides mentions override: %s", raw)
	}
}
