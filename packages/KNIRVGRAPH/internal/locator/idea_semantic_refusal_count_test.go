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
	if len(mine.GetSimilarIdeaIds()) != 0 {
		t.Fatalf("cross-owner idea linked as similar: %v", mine.GetSimilarIdeaIds())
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
	for _, id := range mine.GetSimilarIdeaIds() {
		if id == pub.GetId() {
			t.Fatal("public idea linked as similar")
		}
	}
	if len(mine.GetProjectLinks()) != 0 {
		t.Fatalf("public idea's project linked: %+v", mine.GetProjectLinks())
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

	for _, id := range mine.GetSimilarIdeaIds() {
		if id == cross.GetId() || id == pub.GetId() {
			t.Fatal("refused candidate linked as similar")
		}
	}
	for _, p := range mine.GetProjectLinks() {
		if p.RepoPath == "/work/app" {
			t.Fatal("refused candidate linked as project")
		}
	}
	if got := n.IdeaCandidateRefusals() - before; got != 3 {
		t.Fatalf("total refusal count = %d, want 3", got)
	}
}

// Gap 3 (STORY4A3_GAP3, A1): the public-node early return in semanticMatchLocked
// (idea_semantic.go:55-57) must report zero refusals even when a same-owner and a cross-owner
// candidate are both present. Creation never reaches the early return: createIdeaNodeWithID calls
// semanticMatchLocked only for private nodes (nrv_system.go:400). This test therefore calls
// semanticMatchLocked directly with a public node. If the early return is removed or moved below
// the loops, the cross-owner private idea is counted in loop 1 and this test fails.
func TestSemanticMatchPublicEarlyReturnCountsNoRefusals(t *testing.T) {
	n := newIdeaSystem(t)
	mustIdeaVis(t, n, "cortex-a", "/work/app", "shared parser module", IdeaVisibilityPrivate)
	mustIdeaVis(t, n, "c", "/work/app", "shared parser module own", IdeaVisibilityPrivate)

	node := &IdeaNode{OwnerCortexId: "c", RepoPath: "/work/app/sub", Visibility: IdeaVisibilityPublic}
	descVec, err := n.embedIdeaText(testStem, "c", "shared parser module public")
	if err != nil {
		t.Fatalf("embed description: %v", err)
	}
	pathVec, err := n.embedIdeaText(testStem, "c", node.RepoPath)
	if err != nil {
		t.Fatalf("embed path: %v", err)
	}

	n.ideaMutex.Lock()
	links, projects, refused, err := n.semanticMatchLocked(node, descVec, pathVec)
	n.ideaMutex.Unlock()
	if err != nil {
		t.Fatalf("semanticMatchLocked: %v", err)
	}
	if links != nil || projects != nil {
		t.Fatalf("public node matched: links=%v projects=%+v", links, projects)
	}
	if refused != 0 {
		t.Fatalf("public node refusal count = %d, want 0", refused)
	}
}
