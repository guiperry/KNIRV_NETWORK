package locator

import "testing"

// Q411 private-only: a same-owner PUBLIC idea is never matched by repo path.
func TestQ411SameOwnerPublicIdeaNotMatchedByRepoPath(t *testing.T) {
	n := newIdeaSystem(t)
	if _, err := n.CreateIdeaNode("feature", "retry backoff for app", nil,
		IdeaOwnership{OwnerCortexID: "c", RepoPath: "/work/app", Visibility: IdeaVisibilityPublic}); err != nil {
		t.Fatalf("create public idea: %v", err)
	}
	ms, err := n.MatchIdeasForRepo("c", "/work/app", nil)
	if err != nil {
		t.Fatalf("match: %v", err)
	}
	if len(ms) != 0 {
		t.Fatalf("Q411 violated: public same-owner idea matched (%d matches)", len(ms))
	}
}

// Q411 private-only: a private idea is still matched when a public idea shares its repo.
func TestQ411PrivateIdeaStillMatchedBesidePublicIdea(t *testing.T) {
	n := newIdeaSystem(t)
	priv := mustIdea(t, n, "c", "/work/app", "retry backoff for app", nil)
	if _, err := n.CreateIdeaNode("feature", "other public note", nil,
		IdeaOwnership{OwnerCortexID: "c", RepoPath: "/work/app", Visibility: IdeaVisibilityPublic}); err != nil {
		t.Fatalf("create public idea: %v", err)
	}
	ms, err := n.MatchIdeasForRepo("c", "/work/app", nil)
	if err != nil {
		t.Fatalf("match: %v", err)
	}
	if len(ms) != 1 || ms[0].Idea.GetId() != priv.GetId() {
		t.Fatalf("expected only the private idea, got %d matches", len(ms))
	}
}

// Q411 private-only: a same-owner public idea is not linked to a private idea
// when the public idea is created second (new node -> existing private).
func TestQ411PublicNewIdeaNotLinkedToPrivate(t *testing.T) {
	n := newIdeaSystem(t)
	priv := mustIdea(t, n, "c", "", "retry backoff for the app client", nil)
	pub, err := n.CreateIdeaNode("feature", "retry backoff for the app client", nil,
		IdeaOwnership{OwnerCortexID: "c", Visibility: IdeaVisibilityPublic})
	if err != nil {
		t.Fatalf("create public idea: %v", err)
	}
	for _, id := range pub.GetSimilarIdeaIds() {
		if id == priv.GetId() {
			t.Fatal("Q411 violated: public idea linked to private idea (new public side)")
		}
	}
	if len(pub.GetSimilarIdeaIds()) != 0 {
		t.Fatalf("public idea must have no similar links, got %v", pub.GetSimilarIdeaIds())
	}
}

// Q411 private-only: a private idea created second must not link to an earlier public idea
// (the existing-public side of the same pair).
func TestQ411PrivateNewIdeaNotLinkedToPublic(t *testing.T) {
	n := newIdeaSystem(t)
	pub, err := n.CreateIdeaNode("feature", "retry backoff for the app client", nil,
		IdeaOwnership{OwnerCortexID: "c", Visibility: IdeaVisibilityPublic})
	if err != nil {
		t.Fatalf("create public idea: %v", err)
	}
	priv := mustIdea(t, n, "c", "", "retry backoff for the app client", nil)
	for _, id := range priv.GetSimilarIdeaIds() {
		if id == pub.GetId() {
			t.Fatal("Q411 violated: private idea linked to earlier public idea (existing public side)")
		}
	}
}
