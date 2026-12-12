package supervision

// T-266 K1 (OQ-10 A): warn and step back. A contrast entry never votes; a confirmed override of the voted
// action in a similar context turns the advice into an abstain that carries the owner's precedent.

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"knirvmodels/pkg/hashing/schema"
	"knirvmodels/pkg/hashing/supervision/admission"
)

var k1Embed = func(string) []float32 { return []float32{1, 0} }

func k1Ctx() SuperviseContext {
	e := episode()
	return SuperviseContext{CurrentPhase: "develop", PolicyBundleHash: "policy", PolicyRefs: []schema.PolicyRef{{ID: "p"}}, TaskSummary: e.Task}
}

func k1Idx(entries ...IndexEntry) *Index {
	idx := NewIndex("test", 2)
	idx.DatasetManifestID = "manifest"
	idx.PolicyBundleHash = "policy"
	idx.Entries = entries
	return idx
}

func k1Gold(id string) IndexEntry {
	return IndexEntry{EpisodeID: id, Embedding: []float32{1, 0}, RecommendedAction: "request_review", NextPhase: "develop_review", OutcomeVerified: true, Class: "gold"}
}

func k1Contrast(id, rejected, human string, at int64) IndexEntry {
	return IndexEntry{EpisodeID: id, Embedding: []float32{1, 0}, RecommendedAction: rejected, NextPhase: "develop_review",
		Class: string(admission.ClassContrast), HumanAction: human, HumanNextPhase: "plan", CreatedAt: time.Unix(at, 0).UTC()}
}

func k1Advise(t *testing.T, idx *Index) SupervisorAdvice {
	t.Helper()
	a, err := NewRetriever(idx, k1Embed, "model").Advise(k1Ctx())
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func TestAdviceCarriesOwnerPrecedent(t *testing.T) {
	a := k1Advise(t, k1Idx(k1Gold("g1"), k1Gold("g2"), k1Gold("g3"), k1Contrast("c1", "request_review", "revise", 5)))
	if !a.Abstain || a.AbstainReason != OwnerOverrodeReason || a.SuppressedAction != "request_review" {
		t.Fatalf("a similar owner override of the voted action did not step the advice back: %+v", a)
	}
	p := a.OwnerPrecedent
	if p == nil || p.HumanAction != "revise" || p.HumanNextPhase != "plan" || p.EpisodeID != "c1" || p.Similarity < .99 {
		t.Fatalf("owner precedent = %+v", p)
	}
	if a.RecommendedAction != "" {
		t.Fatalf("a stepped-back advice still recommends %q", a.RecommendedAction)
	}
}

// A contrast entry never votes: with no gold precedent there is no advice, and the human's action is not adopted.
func TestAdviceNeverVotesForRejectedAction(t *testing.T) {
	a := k1Advise(t, k1Idx(k1Contrast("c1", "request_review", "revise", 5), k1Contrast("c2", "request_review", "revise", 6)))
	if !a.Abstain || a.RecommendedAction != "" || a.OwnerPrecedent != nil {
		t.Fatalf("contrast entries produced advice: %+v", a)
	}
	// And a gold vote for another action is not changed by a contrast entry for a different rejected action.
	gold := k1Gold("g1")
	gold.RecommendedAction = "approve"
	a = k1Advise(t, k1Idx(gold, k1Contrast("c1", "request_review", "revise", 5)))
	if a.Abstain || a.RecommendedAction != "approve" {
		t.Fatalf("a contrast entry voted or changed the gold vote: %+v", a)
	}
}

func TestPrecedentOnlyWhenRejectedActionMatchesVote(t *testing.T) {
	a := k1Advise(t, k1Idx(k1Gold("g1"), k1Gold("g2"), k1Contrast("c1", "deploy", "revise", 5)))
	if a.Abstain || a.RecommendedAction != "request_review" || a.OwnerPrecedent != nil {
		t.Fatalf("a precedent that rejected another action stepped the advice back: %+v", a)
	}
}

func TestPrecedentNeedsSimilarityThreshold(t *testing.T) {
	far := k1Contrast("c1", "request_review", "revise", 5)
	far.Embedding = []float32{0, 1} // orthogonal to the query: similarity 0, below the threshold
	a := k1Advise(t, k1Idx(k1Gold("g1"), k1Gold("g2"), far))
	if a.Abstain || a.OwnerPrecedent != nil {
		t.Fatalf("a dissimilar override stepped the advice back: %+v", a)
	}
}

// Only a confirmed contrast steers advice: an override without a confirmation has no class and is invisible.
func TestUnconfirmedOverrideDoesNotSteerAdvice(t *testing.T) {
	over := episode()
	over.Outcome = schema.OutcomeLabel{Verified: true, TestsPassed: true, HumanOverride: true,
		Override: &schema.OverrideInfo{HumanAction: "revise", HumanNextPhase: "plan", VTScope: schema.OverrideVTScopeHumanPath, Note: "private reason", RedactionVersion: "r1"}}
	over.EpisodeID = over.ComputeEpisodeID()

	unconfirmed := NewIndex("test", 2)
	unconfirmed.DatasetManifestID, unconfirmed.PolicyBundleHash = "manifest", "policy"
	if err := unconfirmed.Add(&over, k1Embed); err != nil {
		t.Fatal(err)
	}
	if got := unconfirmed.Entries[0]; got.Class != "" || got.OutcomeVerified || got.HumanAction != "" {
		t.Fatalf("an unconfirmed override entered the index with a class: %+v", got)
	}
	unconfirmed.Entries = append(unconfirmed.Entries, k1Gold("g1"), k1Gold("g2"))
	if a := k1Advise(t, unconfirmed); a.Abstain || a.OwnerPrecedent != nil {
		t.Fatalf("an unconfirmed override steered the advice: %+v", a)
	}

	confirmed := NewIndex("test", 2)
	confirmed.DatasetManifestID, confirmed.PolicyBundleHash = "manifest", "policy"
	if err := confirmed.AddWith(&over, k1Embed, AddOptions{Confirmation: &admission.Confirmation{Valid: true, Class: admission.ClassContrast}}); err != nil {
		t.Fatal(err)
	}
	got := confirmed.Entries[0]
	if got.Class != "contrast" || got.OutcomeVerified || got.HumanAction != "revise" || got.HumanNextPhase != "plan" {
		t.Fatalf("a confirmed override entered the index as %+v", got)
	}
	// An invalid or wrong-class confirmation leaves no class.
	for _, cf := range []*admission.Confirmation{{Valid: false, Class: admission.ClassContrast}, {Valid: true, Class: admission.ClassGold}} {
		bad := NewIndex("test", 2)
		bad.DatasetManifestID, bad.PolicyBundleHash = "manifest", "policy"
		if err := bad.AddWith(&over, k1Embed, AddOptions{Confirmation: cf}); err != nil {
			t.Fatal(err)
		}
		if bad.Entries[0].Class != "" {
			t.Fatalf("confirmation %+v gave the entry class %q", cf, bad.Entries[0].Class)
		}
	}
}

// The owner's note never reaches the index or the advice.
func TestAdviceOmitsOverrideNote(t *testing.T) {
	const note = "owner-private-reason-9f3a"
	over := episode()
	over.Outcome = schema.OutcomeLabel{Verified: true, TestsPassed: true, HumanOverride: true,
		Override: &schema.OverrideInfo{HumanAction: "revise", HumanNextPhase: "plan", VTScope: schema.OverrideVTScopeHumanPath, Note: note, RedactionVersion: "r1"}}
	over.EpisodeID = over.ComputeEpisodeID()
	idx := NewIndex("test", 2)
	idx.DatasetManifestID, idx.PolicyBundleHash = "manifest", "policy"
	if err := idx.AddWith(&over, k1Embed, AddOptions{Confirmation: &admission.Confirmation{Valid: true, Class: admission.ClassContrast}}); err != nil {
		t.Fatal(err)
	}
	idx.Entries = append(idx.Entries, k1Gold("g1"), k1Gold("g2"))
	a := k1Advise(t, idx)
	if a.OwnerPrecedent == nil {
		t.Fatalf("setup: no precedent: %+v", a)
	}
	ab, _ := json.Marshal(a)
	ib, _ := json.Marshal(idx)
	if strings.Contains(string(ab), note) || strings.Contains(string(ib), note) {
		t.Fatal("the owner's note leaked into the advice or the index")
	}
}

func TestPrecedentPartitionScoped(t *testing.T) {
	other := k1Contrast("c1", "request_review", "revise", 5)
	other.Partition = "stem-b/cortex-b"
	idx := k1Idx(k1Gold("g1"), k1Gold("g2"), other)
	r := NewRetriever(idx, k1Embed, "model")
	r.config.Partition = "stem-a/cortex-a"
	a, _ := r.Advise(k1Ctx())
	if a.Abstain || a.OwnerPrecedent != nil {
		t.Fatalf("another partition's override stepped the advice back without opt-in: %+v", a)
	}
	idx.Entries[2].SharedOptIn = true
	a, _ = r.Advise(k1Ctx())
	if !a.Abstain || a.OwnerPrecedent == nil || a.OwnerPrecedent.EpisodeID != "c1" {
		t.Fatalf("an opted-in override of another partition was ignored: %+v", a)
	}
	own := k1Contrast("c2", "request_review", "rework", 6)
	own.Partition = "stem-a/cortex-a"
	idx = k1Idx(k1Gold("g1"), k1Gold("g2"), own)
	r = NewRetriever(idx, k1Embed, "model")
	r.config.Partition = "stem-a/cortex-a"
	if a, _ = r.Advise(k1Ctx()); !a.Abstain || a.OwnerPrecedent == nil {
		t.Fatalf("this partition's own override was ignored: %+v", a)
	}
}

func TestPrecedentPicksMostSimilarThenNewest(t *testing.T) {
	near := k1Contrast("near", "request_review", "revise", 1)
	far := k1Contrast("far", "request_review", "rework", 9)
	far.Embedding = []float32{1, 1} // cosine ~0.707: less similar than near
	a := k1Advise(t, k1Idx(k1Gold("g1"), k1Gold("g2"), far, near))
	if a.OwnerPrecedent == nil || a.OwnerPrecedent.EpisodeID != "near" {
		t.Fatalf("the most similar precedent was not shown: %+v", a.OwnerPrecedent)
	}
	old := k1Contrast("old", "request_review", "revise", 1)
	newer := k1Contrast("newer", "request_review", "rework", 9)
	a = k1Advise(t, k1Idx(k1Gold("g1"), k1Gold("g2"), old, newer))
	if a.OwnerPrecedent == nil || a.OwnerPrecedent.EpisodeID != "newer" {
		t.Fatalf("on equal similarity the newest precedent was not shown: %+v", a.OwnerPrecedent)
	}
}

// An index written before K1 has no class fields and is read as before.
func TestIndexBeforeK1ReadsAsBefore(t *testing.T) {
	old := `{"version":2,"embedder_id":"test","dimensions":2,"dataset_manifest_id":"m","policy_bundle_hash":"policy","entries":[` +
		`{"episode_id":"g1","embedding":[1,0],"recommended_action":"request_review","next_phase":"develop_review","risk":"low","policy_ids":null,"required_evidence":null,"intent":"review","outcome_verified":true,"created_at":"0001-01-01T00:00:00Z"},` +
		`{"episode_id":"g2","embedding":[1,0],"recommended_action":"request_review","next_phase":"develop_review","risk":"low","policy_ids":null,"required_evidence":null,"intent":"review","outcome_verified":true,"created_at":"0001-01-01T00:00:00Z"}]}`
	var idx Index
	if err := json.Unmarshal([]byte(old), &idx); err != nil {
		t.Fatal(err)
	}
	if err := idx.Validate(); err != nil {
		t.Fatal(err)
	}
	if a := k1Advise(t, &idx); a.Abstain || a.RecommendedAction != "request_review" || a.OwnerPrecedent != nil {
		t.Fatalf("an index written before K1 changed behaviour: %+v", a)
	}
	b, _ := json.Marshal(idx.Entries[0])
	if strings.Contains(string(b), "class") || strings.Contains(string(b), "partition") {
		t.Fatalf("a legacy entry marshals the new fields: %s", b)
	}
}
