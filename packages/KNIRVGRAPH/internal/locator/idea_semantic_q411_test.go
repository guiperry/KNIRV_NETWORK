package locator

import "testing"

// Q411 private-only, both sides (Story 4A r2 rule carried into 4B): a PUBLIC new idea
// is never linked to a same-owner private idea, by similarity or by repo path.
func TestQ411PublicNewIdeaHasNoSemanticOrProjectLinks(t *testing.T) {
	n := newIdeaSystem(t)
	priv := mustIdea(t, n, "c", "/work/app", "retry backoff for the app client", nil)
	pub, err := n.CreateIdeaNode("feature", "retry backoff for the app client", nil,
		IdeaOwnership{OwnerCortexID: "c", RepoPath: "/work/app", Visibility: IdeaVisibilityPublic})
	if err != nil {
		t.Fatalf("create public idea: %v", err)
	}
	if len(pub.SimilarIdeaIDs) != 0 {
		t.Fatalf("Q411 violated: public new idea linked by similarity: %v", pub.SimilarIdeaIDs)
	}
	if len(pub.ProjectLinks) != 0 {
		t.Fatalf("Q411 violated: public new idea linked to a project: %+v", pub.ProjectLinks)
	}
	if got := n.ideaNodes[priv.ID]; len(got.SimilarIdeaIDs) != 0 || len(got.ProjectLinks) != 0 {
		t.Fatalf("Q411 violated: private idea gained a link to a public idea: %v %+v", got.SimilarIdeaIDs, got.ProjectLinks)
	}
}

// Positive control: a PRIVATE new idea still links to a same-owner private idea by
// similarity and by repo path, so the negative test above cannot pass by never linking.
func TestQ411PrivateNewIdeaStillLinksPrivate(t *testing.T) {
	n := newIdeaSystem(t)
	first := mustIdea(t, n, "c", "/work/app", "retry backoff for the app client", nil)
	second := mustIdea(t, n, "c", "/work/app", "retry backoff for the app client", nil)
	if len(second.SimilarIdeaIDs) != 1 || second.SimilarIdeaIDs[0] != first.ID {
		t.Fatalf("private similarity link missing: %v", second.SimilarIdeaIDs)
	}
	if len(second.ProjectLinks) != 1 || second.ProjectLinks[0].RepoPath != "/work/app" {
		t.Fatalf("private project link missing: %+v", second.ProjectLinks)
	}
}
