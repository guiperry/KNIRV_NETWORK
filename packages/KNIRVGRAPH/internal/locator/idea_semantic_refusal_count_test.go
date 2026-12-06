package locator

import "testing"

// Story 4A (r2) refusal counting: every candidate refused at the owner gate inside
// semanticMatchLocked is counted in the returned `refused` value, which createIdeaNodeWithID
// accumulates into IdeaCandidateRefusals. These tests pin the exact per-loop counts so the
// accounting cannot silently drift.

// First loop (idea_semantic.go:58-62): refuses same-owner-store candidates against the new
// node's description vector. A different owner's private idea is in ideaVectors and is refused
// here. With an empty RepoPath the second (project) loop is skipped entirely, isolating the
// first-loop count.
func TestRefusalCountFirstLoopCrossOwnerPrivate(t *testing.T) {
	n := newIdeaSystem(t)
	mustIdeaVis(t, n, "cortex-a", "", "retry queue for failed uploads", IdeaVisibilityPrivate)
	before := n.IdeaCandidateRefusals()
	mine := mustIdeaVis(t, n, "cortex-b", "", "retry queue for failed uploads with backoff", IdeaVisibilityPrivate)
	if len(mine.SimilarIdeaIDs) != 0 {
		t.Fatalf("cross-owner idea linked as similar: %v", mine.SimilarIdeaIDs)
	}
	if got := n.IdeaCandidateRefusals() - before; got != 1 {
		t.Fatalf("first-loop refusal count = %d, want 1", got)
	}
}

// Second loop (idea_semantic.go:73-77): refuses candidates against the new node's repo path.
// A same-owner PUBLIC idea is never stored in ideaVectors, so the first loop sees no candidate;
// the second loop still iterates it and refuses it on the "not private" gate. The count must be 1.
func TestRefusalCountSecondLoopPublicSameOwner(t *testing.T) {
	n := newIdeaSystem(t)
	pub := mustIdeaVis(t, n, "c", "/work/app", "retry backoff for the app client", IdeaVisibilityPublic)
	before := n.IdeaCandidateRefusals()
	mine := mustIdeaVis(t, n, "c", "/work/app/src", "retry backoff for the app client with backoff", IdeaVisibilityPrivate)
	for _, id := range mine.SimilarIdeaIDs {
		if id == pub.ID {
			t.Fatal("public idea linked as similar")
		}
	}
	if len(mine.ProjectLinks) != 0 {
		t.Fatalf("public idea's project linked: %+v", mine.ProjectLinks)
	}
	if got := n.IdeaCandidateRefusals() - before; got != 1 {
		t.Fatalf("second-loop refusal count = %d, want 1", got)
	}
}

// Both loops count independently and accumulate. A cross-owner private idea is refused in BOTH
// loops (it is in ideaVectors and in ideaNodes); a same-owner public idea is refused only in the
// second loop. Exactly three refusals must be counted for the new private node.
func TestRefusalCountBothLoopsMixedCandidates(t *testing.T) {
	n := newIdeaSystem(t)
	cross := mustIdeaVis(t, n, "cortex-a", "/work/app", "shared parser module", IdeaVisibilityPrivate)
	pub := mustIdeaVis(t, n, "c", "/work/app", "shared parser module public", IdeaVisibilityPublic)
	before := n.IdeaCandidateRefusals()
	mine := mustIdeaVis(t, n, "c", "/work/app/sub", "shared parser module private", IdeaVisibilityPrivate)

	for _, id := range mine.SimilarIdeaIDs {
		if id == cross.ID || id == pub.ID {
			t.Fatal("refused candidate linked as similar")
		}
	}
	for _, p := range mine.ProjectLinks {
		if p.RepoPath == "/work/app" {
			t.Fatal("refused candidate linked as project")
		}
	}
	if got := n.IdeaCandidateRefusals() - before; got != 3 {
		t.Fatalf("total refusal count = %d, want 3", got)
	}
}
