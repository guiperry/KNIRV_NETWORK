package locator

import "testing"

// T-349 I3: linked-idea resolution and partition-aware reads (design §3.3, n4, P8).

// linkIdeasForTest makes from link to point at to, as a stored same-owner link would.
func linkIdeasForTest(n *LocatorSystem, from *IdeaNode, to ...string) {
	n.ideaNodes[from.GetId()].SimilarIdeaIds = append([]string(nil), to...)
}

func mustIdeaStem(t *testing.T, n *LocatorSystem, owner, stem, desc string) *IdeaNode {
	t.Helper()
	node, err := n.CreateIdeaNode("feature", desc, nil, IdeaOwnership{OwnerCortexID: owner, CapturedByStemID: stem})
	if err != nil {
		t.Fatalf("create idea: %v", err)
	}
	return node
}

func TestLinkedIdeaResolveDropsCrossOwner(t *testing.T) {
	n := NewLocatorSystem("peer", nil)
	src := mustIdeaStem(t, n, "cortex-a", "stem-s1", "source")
	own := mustIdeaStem(t, n, "cortex-a", "stem-s1", "own linked")
	other := mustIdeaStem(t, n, "cortex-b", "stem-s1", "other owner")
	linkIdeasForTest(n, src, own.GetId(), other.GetId())

	got := n.ResolveLinkedIdeas("cortex-a", "stem-s1", false, n.ideaNodes[src.GetId()])
	if len(got) != 1 || got[0].GetId() != own.GetId() {
		t.Fatalf("want only the own linked idea, got %d links", len(got))
	}
}

func TestLinkedIdeaResolveDropsOtherStem(t *testing.T) {
	n := NewLocatorSystem("peer", nil)
	src := mustIdeaStem(t, n, "cortex-a", "stem-s1", "source")
	sameStem := mustIdeaStem(t, n, "cortex-a", "stem-s1", "same stem")
	otherStem := mustIdeaStem(t, n, "cortex-a", "stem-s2", "other stem")
	linkIdeasForTest(n, src, sameStem.GetId(), otherStem.GetId())

	got := n.ResolveLinkedIdeas("cortex-a", "stem-s1", false, n.ideaNodes[src.GetId()])
	if len(got) != 1 || got[0].GetId() != sameStem.GetId() {
		t.Fatalf("other Stem link must be dropped, got %d links", len(got))
	}
	// crossStem widens the read to the owner's other Stems (OQ-41 = C, per request).
	wide := n.ResolveLinkedIdeas("cortex-a", "stem-s1", true, n.ideaNodes[src.GetId()])
	if len(wide) != 2 {
		t.Fatalf("crossStem read should resolve both links, got %d", len(wide))
	}
}

func TestLinkedIdeaResolveDropsPublic(t *testing.T) {
	n := NewLocatorSystem("peer", nil)
	src := mustIdeaStem(t, n, "cortex-a", "stem-s1", "source")
	pub, err := n.CreateIdeaNode("feature", "public one", nil, IdeaOwnership{OwnerCortexID: "cortex-a", CapturedByStemID: "stem-s1", Visibility: IdeaVisibilityPublic})
	if err != nil {
		t.Fatalf("create public idea: %v", err)
	}
	linkIdeasForTest(n, src, pub.GetId())
	if got := n.ResolveLinkedIdeas("cortex-a", "stem-s1", true, n.ideaNodes[src.GetId()]); len(got) != 0 {
		t.Fatalf("public link must never resolve, got %d", len(got))
	}
}

func TestMatchIdeasForReaderBoundaryAndPartition(t *testing.T) {
	n := NewLocatorSystem("peer", nil)
	if _, err := n.CreateIdeaNode("feature", "app idea", nil, IdeaOwnership{OwnerCortexID: "cortex-a", CapturedByStemID: "stem-s1", RepoPath: "/home/dev/app"}); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		repo string
		want int
	}{
		{"/home/dev/app", 1},
		{"/home/dev/app/sub", 1},
		{"/home/dev/apps", 0},
		{"/home/dev", 0},
	}
	for _, c := range cases {
		got, err := n.MatchIdeasForReader("cortex-a", "stem-s1", false, c.repo, "", nil)
		if err != nil {
			t.Fatal(err)
		}
		if len(got) != c.want {
			t.Fatalf("repo %s: want %d matches, got %d", c.repo, c.want, len(got))
		}
	}
	if got, _ := n.MatchIdeasForReader("cortex-a", "stem-s2", false, "/home/dev/app", "", nil); len(got) != 0 {
		t.Fatalf("other Stem must not match without crossStem, got %d", len(got))
	}
	if got, _ := n.MatchIdeasForReader("cortex-a", "stem-s2", true, "/home/dev/app", "", nil); len(got) != 1 {
		t.Fatalf("crossStem must match the owner's other Stem, got %d", len(got))
	}
}
