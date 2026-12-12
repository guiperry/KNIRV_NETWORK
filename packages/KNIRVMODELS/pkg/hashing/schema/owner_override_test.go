package schema

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"sort"
	"strings"
	"testing"
	"time"
)

func validOverride() OwnerOverride {
	o := OwnerOverride{
		SchemaVersion:      SupervisionSchemaVersion,
		AnchorEpisodeID:    "sha256:ep1",
		Rejected:           OverrideDecision{Action: "request_review", NextPhase: PhaseDevelopReview},
		Chosen:             OverrideDecision{Action: "run_tests", NextPhase: PhaseDevelop},
		Reason:             "tests first",
		LabelSource:        LabelSourceHumanReview,
		Review:             ReviewInfo{Status: ReviewStatusApproved, Reviewer: "cortex-1", RubricVersion: OwnerConfirmationRubricV1},
		ConfirmationDigest: "sha256:conf1",
		StemID:             "stem-1",
		CortexID:           "cortex-1",
	}
	o.OverrideID = o.ComputeOwnerOverrideID()
	return o
}

func TestOwnerOverrideValid(t *testing.T) {
	o := validOverride()
	if err := o.Validate(); err != nil {
		t.Fatalf("valid override rejected: %v", err)
	}
	if err := o.VerifyOwnerOverrideID(); err != nil {
		t.Fatalf("valid override id rejected: %v", err)
	}
}

// x16: an override without an approved review is never a valid record.
func TestOwnerOverrideNeedsApprovedReview(t *testing.T) {
	for _, st := range []ReviewStatus{ReviewStatusPending, ReviewStatusRejected, ""} {
		o := validOverride()
		o.Review.Status = st
		if err := o.Validate(); !errors.Is(err, ErrOverrideNotApproved) {
			t.Fatalf("review status %q: got %v, want ErrOverrideNotApproved", st, err)
		}
	}
	o := validOverride()
	o.Review.RubricVersion = "some-other-rubric"
	if err := o.Validate(); err == nil {
		t.Fatal("override with a foreign rubric accepted")
	}
	o = validOverride()
	o.LabelSource = LabelSourceDeterministicGate
	if err := o.Validate(); err == nil {
		t.Fatal("override with deterministic_gate label source accepted")
	}
}

func TestOwnerOverrideReviewerIsCortex(t *testing.T) {
	o := validOverride()
	o.Review.Reviewer = "cortex-2"
	if err := o.Validate(); !errors.Is(err, ErrOverrideReviewerMismatch) {
		t.Fatalf("got %v, want ErrOverrideReviewerMismatch", err)
	}
}

func TestOwnerOverrideMustDiffer(t *testing.T) {
	o := validOverride()
	o.Chosen = o.Rejected
	if err := o.Validate(); !errors.Is(err, ErrOverrideNoChange) {
		t.Fatalf("got %v, want ErrOverrideNoChange", err)
	}
	// Same action, different next phase is a real override.
	o = validOverride()
	o.Chosen = OverrideDecision{Action: o.Rejected.Action, NextPhase: PhaseDevelop}
	if err := o.Validate(); err != nil {
		t.Fatalf("same action with a different next phase rejected: %v", err)
	}
}

// OQ-8 B: stops and aborts are not admitted as contrast.
func TestOwnerOverrideChosenNotStopAbort(t *testing.T) {
	for _, a := range []string{"stop", "abort", "Abort", " STOP "} {
		o := validOverride()
		o.Chosen.Action = a
		if err := o.Validate(); !errors.Is(err, ErrOverrideStopOrAbort) {
			t.Fatalf("chosen action %q: got %v, want ErrOverrideStopOrAbort", a, err)
		}
	}
}

// OQ-9 A: the note is capped at 512 bytes; no silent truncation.
func TestOwnerOverrideReasonCap(t *testing.T) {
	o := validOverride()
	o.Reason = strings.Repeat("a", MaxOwnerOverrideReasonBytes)
	if err := o.Validate(); err != nil {
		t.Fatalf("512-byte reason rejected: %v", err)
	}
	o.Reason = strings.Repeat("a", MaxOwnerOverrideReasonBytes+1)
	if err := o.Validate(); !errors.Is(err, ErrOverrideReasonTooLong) {
		t.Fatalf("513-byte reason: got %v, want ErrOverrideReasonTooLong", err)
	}
	o = validOverride()
	o.Reason = ""
	if err := o.Validate(); err != nil {
		t.Fatalf("empty (optional) reason rejected: %v", err)
	}
}

func TestOwnerOverrideRequiredFields(t *testing.T) {
	blank := map[string]func(*OwnerOverride){
		"override_id":         func(o *OwnerOverride) { o.OverrideID = " " },
		"anchor_episode_id":   func(o *OwnerOverride) { o.AnchorEpisodeID = "" },
		"rejected.action":     func(o *OwnerOverride) { o.Rejected.Action = "" },
		"chosen.action":       func(o *OwnerOverride) { o.Chosen.Action = "" },
		"chosen.next_phase":   func(o *OwnerOverride) { o.Chosen.NextPhase = "" },
		"confirmation_digest": func(o *OwnerOverride) { o.ConfirmationDigest = "" },
		"stem_id":             func(o *OwnerOverride) { o.StemID = "" },
		"cortex_id":           func(o *OwnerOverride) { o.CortexID = ""; o.Review.Reviewer = "" },
	}
	for name, f := range blank {
		o := validOverride()
		f(&o)
		err := o.Validate()
		if !errors.Is(err, ErrMissingRequiredField) || !strings.Contains(err.Error(), name) {
			t.Fatalf("blank %s: got %v, want ErrMissingRequiredField naming it", name, err)
		}
	}
	o := validOverride()
	o.SchemaVersion = 2
	if err := o.Validate(); !errors.Is(err, ErrInvalidSchemaVersion) {
		t.Fatalf("schema version 2: got %v", err)
	}
}

func TestOwnerOverrideIDCoversEveryField(t *testing.T) {
	base := validOverride()
	change := map[string]func(*OwnerOverride){
		"anchor":       func(o *OwnerOverride) { o.AnchorEpisodeID = "sha256:ep2" },
		"rejected":     func(o *OwnerOverride) { o.Rejected.Action = "deploy" },
		"chosen":       func(o *OwnerOverride) { o.Chosen.Action = "write" },
		"chosen_phase": func(o *OwnerOverride) { o.Chosen.NextPhase = PhaseCommit },
		"reason":       func(o *OwnerOverride) { o.Reason = "other" },
		"review":       func(o *OwnerOverride) { o.Review.Status = ReviewStatusPending },
		"confirmation": func(o *OwnerOverride) { o.ConfirmationDigest = "sha256:conf2" },
		"stem":         func(o *OwnerOverride) { o.StemID = "stem-2" },
		"cortex":       func(o *OwnerOverride) { o.CortexID = "cortex-2" },
	}
	for name, f := range change {
		o := base
		f(&o)
		if o.ComputeOwnerOverrideID() == base.OverrideID {
			t.Fatalf("changing %s did not change override_id", name)
		}
		if err := o.VerifyOwnerOverrideID(); !errors.Is(err, ErrHashMismatch) {
			t.Fatalf("changing %s: verify got %v, want ErrHashMismatch", name, err)
		}
	}
	o := base
	o.OverrideID = "sha256:other"
	if o.ComputeOwnerOverrideID() != base.OverrideID {
		t.Fatal("override_id must not feed its own hash")
	}
}

func baseManifest() DatasetManifest {
	m := DatasetManifest{
		SchemaVersion:    SupervisionSchemaVersion,
		CreatedAt:        time.Date(2026, 12, 11, 0, 0, 0, 0, time.UTC),
		PolicyBundleHash: "sha256:policy",
		RedactionVersion: "v1.0.0",
		EmbeddingModel:   "embed",
		EmbeddingVersion: "1",
		EmbeddingDims:    8,
		TokenizerVersion: "tok1",
		EpisodeCount:     2,
		EpisodeIDs:       []string{"sha256:ep1", "sha256:ep2"},
		ContrastSetIDs:   []string{},
		SplitAssignments: map[string]SplitName{"sha256:ep1": SplitTrain, "sha256:ep2": SplitValidation},
		SourceHashes:     []string{"sha256:ep1", "sha256:ep2"},
		License:          "operator-generated",
	}
	m.ManifestID = m.ComputeManifestID()
	return m
}

// legacyManifestID is the pre-K6 canonical manifest hash, copied from
// ComputeManifestID before OwnerOverride existed.
func legacyManifestID(m *DatasetManifest) string {
	type canonicalManifest struct {
		SchemaVersion    int                  `json:"schema_version"`
		CreatedAt        time.Time            `json:"created_at"`
		PolicyBundleHash string               `json:"policy_bundle_hash"`
		RedactionVersion string               `json:"redaction_version"`
		EmbeddingModel   string               `json:"embedding_model"`
		EmbeddingVersion string               `json:"embedding_version"`
		EmbeddingDims    int                  `json:"embedding_dims"`
		TokenizerVersion string               `json:"tokenizer_version"`
		EpisodeCount     int                  `json:"episode_count"`
		ContrastSetCount int                  `json:"contrast_set_count"`
		EpisodeIDs       []string             `json:"episode_ids"`
		ContrastSetIDs   []string             `json:"contrast_set_ids"`
		SplitAssignments map[string]SplitName `json:"split_assignments"`
		SourceHashes     []string             `json:"source_hashes"`
		License          string               `json:"license"`
	}
	sorted := func(in []string) []string {
		out := make([]string, len(in))
		copy(out, in)
		sort.Strings(out)
		return out
	}
	data, _ := json.Marshal(canonicalManifest{
		SchemaVersion: m.SchemaVersion, CreatedAt: m.CreatedAt, PolicyBundleHash: m.PolicyBundleHash,
		RedactionVersion: m.RedactionVersion, EmbeddingModel: m.EmbeddingModel, EmbeddingVersion: m.EmbeddingVersion,
		EmbeddingDims: m.EmbeddingDims, TokenizerVersion: m.TokenizerVersion, EpisodeCount: m.EpisodeCount,
		ContrastSetCount: m.ContrastSetCount, EpisodeIDs: sorted(m.EpisodeIDs), ContrastSetIDs: sorted(m.ContrastSetIDs),
		SplitAssignments: m.SplitAssignments, SourceHashes: sorted(m.SourceHashes), License: m.License,
	})
	h := sha256.Sum256(data)
	return "sha256:" + hex.EncodeToString(h[:])
}

// Existing manifests (no overrides) keep their manifest_id byte for byte.
func TestManifestIDUnchangedWithoutOverrides(t *testing.T) {
	m := baseManifest()
	if got, want := m.ComputeManifestID(), legacyManifestID(&m); got != want {
		t.Fatalf("manifest id without overrides changed: got %s, legacy %s", got, want)
	}
	m.OverrideIDs = []string{}
	if got, want := m.ComputeManifestID(), legacyManifestID(&m); got != want {
		t.Fatalf("empty (non-nil) override list changed the manifest id: got %s, legacy %s", got, want)
	}
}

func withOverride(m DatasetManifest, id string, split SplitName) DatasetManifest {
	assign := make(map[string]SplitName, len(m.SplitAssignments)+1)
	for k, v := range m.SplitAssignments {
		assign[k] = v
	}
	assign[id] = split
	m.SplitAssignments = assign
	m.OverrideIDs = append(append([]string{}, m.OverrideIDs...), id)
	m.OverrideCount = len(m.OverrideIDs)
	m.ManifestID = m.ComputeManifestID()
	return m
}

func TestManifestIDCoversOverrides(t *testing.T) {
	m := baseManifest()
	with := withOverride(m, "sha256:ov1", SplitTrain)
	if with.ManifestID == m.ManifestID {
		t.Fatal("adding an override did not change manifest_id")
	}
	if err := with.Validate(); err != nil {
		t.Fatalf("manifest with one override invalid: %v", err)
	}
	if err := with.VerifyManifestID(); err != nil {
		t.Fatal(err)
	}
	other := withOverride(m, "sha256:ov2", SplitTrain)
	if other.ManifestID == with.ManifestID {
		t.Fatal("override_ids do not feed manifest_id")
	}
}

func TestManifestOverrideCountMismatch(t *testing.T) {
	m := withOverride(baseManifest(), "sha256:ov1", SplitTrain)
	m.OverrideCount = 2
	if err := m.Validate(); err == nil || !strings.Contains(err.Error(), "override_ids length") {
		t.Fatalf("override count mismatch: got %v", err)
	}
	m = withOverride(baseManifest(), "sha256:ov1", SplitTrain)
	m.OverrideCount = -1
	m.OverrideIDs = nil
	if err := m.Validate(); err == nil {
		t.Fatal("negative override_count accepted")
	}
}

func TestManifestSplitCountIncludesOverrides(t *testing.T) {
	m := withOverride(baseManifest(), "sha256:ov1", SplitTrain)
	delete(m.SplitAssignments, "sha256:ov1")
	if err := m.Validate(); err == nil || !strings.Contains(err.Error(), "split_assignments length") {
		t.Fatalf("override without a split assignment: got %v", err)
	}
}

func TestManifestDuplicateOverrideID(t *testing.T) {
	m := withOverride(baseManifest(), "sha256:ov1", SplitTrain)
	m.OverrideIDs = []string{"sha256:ov1", "sha256:ov1"}
	m.OverrideCount = 2
	m.SplitAssignments["sha256:ovX"] = SplitTrain
	if err := m.Validate(); err == nil || !strings.Contains(err.Error(), "duplicate override_id") {
		t.Fatalf("duplicate override id: got %v", err)
	}
	m = withOverride(baseManifest(), "sha256:ep1", SplitTrain)
	if err := m.Validate(); err == nil {
		t.Fatal("override id equal to an episode id accepted")
	}
}

// x15: an override is always in its anchor episode's split.
func TestOverrideSplitLock(t *testing.T) {
	o := validOverride() // anchor sha256:ep1, train
	ok := withOverride(baseManifest(), o.OverrideID, SplitTrain)
	if err := ok.VerifyOverrideSplits([]OwnerOverride{o}); err != nil {
		t.Fatalf("override in its anchor's split rejected: %v", err)
	}
	lock := NewSplitLock(&ok)
	if lock.SplitAssignments[o.OverrideID] != SplitTrain {
		t.Fatal("split lock does not carry the override assignment")
	}
	if err := lock.VerifyAgainstManifest(&ok); err != nil {
		t.Fatal(err)
	}

	cross := withOverride(baseManifest(), o.OverrideID, SplitValidation)
	if err := cross.VerifyOverrideSplits([]OwnerOverride{o}); !errors.Is(err, ErrSplitLeakage) {
		t.Fatalf("override crossing splits: got %v, want ErrSplitLeakage", err)
	}

	orphan := o
	orphan.AnchorEpisodeID = "sha256:missing"
	orphan.OverrideID = orphan.ComputeOwnerOverrideID()
	m := withOverride(baseManifest(), orphan.OverrideID, SplitTrain)
	if err := m.VerifyOverrideSplits([]OwnerOverride{orphan}); !errors.Is(err, ErrSplitLeakage) {
		t.Fatalf("override with an anchor outside the manifest: got %v, want ErrSplitLeakage", err)
	}

	unlisted := baseManifest()
	if err := unlisted.VerifyOverrideSplits([]OwnerOverride{o}); err == nil {
		t.Fatal("override missing from override_ids accepted")
	}
}
