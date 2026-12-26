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
	if len(pub.GetSimilarIdeaIds()) != 0 {
		t.Fatalf("Q411 violated: public new idea linked by similarity: %v", pub.GetSimilarIdeaIds())
	}
	if len(pub.GetProjectLinks()) != 0 {
		t.Fatalf("Q411 violated: public new idea linked to a project: %+v", pub.GetProjectLinks())
	}
	if got := n.ideaNodes[priv.GetId()]; len(got.GetSimilarIdeaIds()) != 0 || len(got.GetProjectLinks()) != 0 {
		t.Fatalf("Q411 violated: private idea gained a link to a public idea: %v %+v", got.GetSimilarIdeaIds(), got.GetProjectLinks())
	}
}

// Positive control: a PRIVATE new idea still links to a same-owner private idea by
// similarity and by repo path, so the negative test above cannot pass by never linking.
func TestQ411PrivateNewIdeaStillLinksPrivate(t *testing.T) {
	n := newIdeaSystem(t)
	first := mustIdea(t, n, "c", "/work/app", "retry backoff for the app client", nil)
	second := mustIdea(t, n, "c", "/work/app", "retry backoff for the app client", nil)
	if len(second.GetSimilarIdeaIds()) != 1 || second.GetSimilarIdeaIds()[0] != first.GetId() {
		t.Fatalf("private similarity link missing: %v", second.GetSimilarIdeaIds())
	}
	if len(second.GetProjectLinks()) != 1 || second.GetProjectLinks()[0].RepoPath != "/work/app" {
		t.Fatalf("private project link missing: %+v", second.GetProjectLinks())
	}
}
