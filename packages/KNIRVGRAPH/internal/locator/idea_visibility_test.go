package locator

import "testing"

func newIdeaSystem(t *testing.T) *LocatorSystem {
	t.Helper()
	n := NewLocatorSystem("test-peer", nil)
	n.SetEmbeddingProvider(newTextEmbedderForTest(t))
	return n
}

func mustIdea(t *testing.T, n *LocatorSystem, owner, repo, desc string, symbols []string) *IdeaNode {
	t.Helper()
	node, err := n.CreateIdeaNode("feature", desc, nil, IdeaOwnership{OwnerCortexID: owner, RepoPath: repo, Symbols: symbols})
	if err != nil {
		t.Fatalf("create idea: %v", err)
	}
	return node
}

func TestIdeaDefaultsToPrivateAndStoresOwnerFields(t *testing.T) {
	n := newIdeaSystem(t)
	node := mustIdea(t, n, "cortex-work", "/home/dev/work/app/", "retry queue", []string{"Retry"})
	if node.Visibility != IdeaVisibilityPrivate || node.OwnerCortexID != "cortex-work" || node.RepoPath != "/home/dev/work/app" {
		t.Fatalf("fields not stored: %+v", node)
	}
	got, ok := n.GetIdeaNodeForOwner("cortex-work", node.ID)
	if !ok || got.OwnerCortexID != "cortex-work" || got.RepoPath != "/home/dev/work/app" || got.Visibility != IdeaVisibilityPrivate {
		t.Fatalf("stored record lost owner fields: %+v", got)
	}
}

func TestCreateIdeaRefusesOwnerlessOrBadRecords(t *testing.T) {
	n := newIdeaSystem(t)
	if _, err := n.CreateIdeaNode("feature", "x", nil, IdeaOwnership{}); err == nil {
		t.Fatal("ownerless idea accepted")
	}
	if _, err := n.CreateIdeaNode("feature", "x", nil, IdeaOwnership{OwnerCortexID: "c", Visibility: "world"}); err == nil {
		t.Fatal("bad visibility accepted")
	}
	if _, err := n.CreateIdeaNode("feature", "x", nil, IdeaOwnership{OwnerCortexID: "c", RepoPath: "relative/path"}); err == nil {
		t.Fatal("relative repo path accepted")
	}
}

// Story 4 acceptance: reads are owner-scoped.
func TestOwnerListAndGetNeverShowAnotherOwnersIdea(t *testing.T) {
	n := newIdeaSystem(t)
	work := mustIdea(t, n, "cortex-work", "/home/dev/work/app", "work only", nil)
	mine := mustIdea(t, n, "cortex-personal", "", "personal note", nil)

	list := n.ListIdeaNodesForOwner("cortex-personal")
	if len(list) != 1 || list[0].ID != mine.ID {
		t.Fatalf("personal list leaked: %d nodes", len(list))
	}
	if _, ok := n.GetIdeaNodeForOwner("cortex-personal", work.ID); ok {
		t.Fatal("personal Stem read a work idea by id")
	}
	if _, ok := n.GetIdeaNodeForOwner("", mine.ID); ok {
		t.Fatal("empty caller read an idea")
	}
	if got := n.ListIdeaNodesForOwner(""); len(got) != 0 {
		t.Fatalf("empty caller listed %d ideas", len(got))
	}
}

// Idea-to-project match: the path rule (owner decision Q412).
func TestMatchIdeaToOpenedRepoPathRule(t *testing.T) {
	n := newIdeaSystem(t)
	exact := mustIdea(t, n, "c", "/work/app", "exact", nil)
	root := mustIdea(t, n, "c", "/", "root", nil)
	sibling := mustIdea(t, n, "c", "/work/application", "sibling", nil)

	ms, err := n.MatchIdeasForRepo("c", "/work/app", nil)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]bool{}
	for _, m := range ms {
		got[m.Idea.ID] = true
		if !m.NeedsOwnerConfirmation {
			t.Fatal("match does not ask the owner")
		}
	}
	if !got[exact.ID] || !got[root.ID] || got[sibling.ID] {
		t.Fatalf("path rule wrong: exact=%v root=%v sibling=%v", got[exact.ID], got[root.ID], got[sibling.ID])
	}

	sub, _ := n.MatchIdeasForRepo("c", "/work/app/cmd/tool", nil)
	subGot := map[string]bool{}
	for _, m := range sub {
		subGot[m.Idea.ID] = true
	}
	if !subGot[exact.ID] || !subGot[root.ID] || subGot[sibling.ID] {
		t.Fatal("subdirectory of an opened repo did not match its parent idea")
	}
}

// Owner decision Q412: symbol names alone never surface an idea; they annotate a path match.
func TestSymbolsAloneNeverSurfaceIdea(t *testing.T) {
	n := newIdeaSystem(t)
	mustIdea(t, n, "c", "/work/app", "uses Retry", []string{"Retry", "Backoff"})

	if ms, _ := n.MatchIdeasForRepo("c", "/elsewhere/renamed", []string{"Retry"}); len(ms) != 0 {
		t.Fatalf("symbol-only match surfaced %d ideas", len(ms))
	}
	ms, _ := n.MatchIdeasForRepo("c", "/work/app", []string{"Backoff", "Other"})
	if len(ms) != 1 || len(ms[0].SymbolHits) != 1 || ms[0].SymbolHits[0] != "Backoff" {
		t.Fatalf("symbol annotation wrong: %+v", ms)
	}
}

// Idea-to-project matching must not reveal another owner's idea, even at the same repo path.
func TestMatchNeverRevealsAnotherOwnersIdea(t *testing.T) {
	n := newIdeaSystem(t)
	mustIdea(t, n, "cortex-work", "/work/app", "work", nil)
	if ms, _ := n.MatchIdeasForRepo("cortex-personal", "/work/app", nil); len(ms) != 0 {
		t.Fatalf("another owner's idea matched: %d", len(ms))
	}
}

// Slice-copy fix (DIRECT_V_Story4Ideas F3): callers cannot change the stored idea.
func TestMatchReturnsCopiesOfSymbols(t *testing.T) {
	n := newIdeaSystem(t)
	node := mustIdea(t, n, "c", "/work/app", "d", []string{"Retry"})
	ms, _ := n.MatchIdeasForRepo("c", "/work/app", []string{"Retry"})
	ms[0].Idea.Symbols[0] = "Mutated"
	list := n.ListIdeaNodesForOwner("c")
	list[0].Symbols[0] = "Mutated"
	stored, _ := n.GetIdeaNodeForOwner("c", node.ID)
	if stored.Symbols[0] != "Retry" {
		t.Fatalf("caller changed stored symbols: %v", stored.Symbols)
	}
}

func TestMatchRequiresOwnerAndAbsolutePath(t *testing.T) {
	n := newIdeaSystem(t)
	if _, err := n.MatchIdeasForRepo("", "/work/app", nil); err == nil {
		t.Fatal("match without owner accepted")
	}
	if _, err := n.MatchIdeasForRepo("c", "work/app", nil); err == nil {
		t.Fatal("relative opened repo accepted")
	}
}

// Fix (a): an existing idea ID is refused, and the stored idea is left unchanged.
func TestCreateIdeaRefusesDuplicateID(t *testing.T) {
	n := newIdeaSystem(t)
	first, err := n.createIdeaNodeWithID("fixed-id", "feature", "retry queue", nil, IdeaOwnership{OwnerCortexID: "cortex-a", RepoPath: "/home/dev/a"})
	if err != nil {
		t.Fatalf("first create: %v", err)
	}
	if _, err := n.createIdeaNodeWithID("fixed-id", "feature", "other owner idea", nil, IdeaOwnership{OwnerCortexID: "cortex-b", RepoPath: "/home/dev/b"}); err == nil {
		t.Fatal("duplicate idea ID must be refused")
	}
	got, ok := n.GetIdeaNodeForOwner("cortex-a", "fixed-id")
	if !ok || got.Description != "retry queue" || got.OwnerCortexID != "cortex-a" || got.RepoPath != "/home/dev/a" || got.ID != first.ID {
		t.Fatalf("stored idea changed by refused duplicate: %+v", got)
	}
	if list := n.ListIdeaNodesForOwner("cortex-b"); len(list) != 0 {
		t.Fatalf("refused duplicate must not be stored for cortex-b: %d", len(list))
	}
}

// Fix (b): a similar idea by the SAME owner is linked.
func TestIdeaLinksToSimilarIdeaOfSameOwner(t *testing.T) {
	n := newIdeaSystem(t)
	earlier := mustIdea(t, n, "cortex-a", "", "retry queue for failed uploads", nil)
	later := mustIdea(t, n, "cortex-a", "", "retry queue for failed uploads with backoff", nil)
	if len(later.SimilarIdeaIDs) != 1 || later.SimilarIdeaIDs[0] != earlier.ID {
		t.Fatalf("same-owner similar idea not linked: %v", later.SimilarIdeaIDs)
	}
}

// Fix (b): a similar idea owned by another owner is never linked and never returned.
func TestIdeaNeverLinksOrReturnsAnotherOwnersSimilarIdea(t *testing.T) {
	n := newIdeaSystem(t)
	other := mustIdea(t, n, "cortex-a", "", "retry queue for failed uploads", nil)
	mine := mustIdea(t, n, "cortex-b", "", "retry queue for failed uploads with backoff", nil)
	if len(mine.SimilarIdeaIDs) != 0 {
		t.Fatalf("cross-owner idea was linked: %v", mine.SimilarIdeaIDs)
	}
	for _, node := range n.ListIdeaNodesForOwner("cortex-b") {
		for _, id := range node.SimilarIdeaIDs {
			if id == other.ID {
				t.Fatalf("cortex-b sees cortex-a idea %s through a link", other.ID)
			}
		}
		if node.ID == other.ID {
			t.Fatalf("cortex-b list returned cortex-a idea")
		}
	}
	if _, ok := n.GetIdeaNodeForOwner("cortex-b", other.ID); ok {
		t.Fatal("cortex-b read cortex-a idea by id")
	}
}

// Gap 3: the PUBLIC CreateIdeaNode is refused on a forced ID collision, and the stored idea is unchanged.
func TestPublicCreateIdeaRefusesForcedIDCollision(t *testing.T) {
	saved := ideaIDGenerator
	defer func() { ideaIDGenerator = saved }()
	ideaIDGenerator = func(string, string) string { return "forced-collision-id" }
	n := newIdeaSystem(t)
	first, err := n.CreateIdeaNode("feature", "retry queue", nil, IdeaOwnership{OwnerCortexID: "cortex-a", RepoPath: "/home/dev/a"})
	if err != nil {
		t.Fatalf("first public create: %v", err)
	}
	if _, err := n.CreateIdeaNode("feature", "other owner idea", nil, IdeaOwnership{OwnerCortexID: "cortex-b", RepoPath: "/home/dev/b"}); err == nil {
		t.Fatal("public CreateIdeaNode accepted a colliding ID")
	}
	got, ok := n.GetIdeaNodeForOwner("cortex-a", "forced-collision-id")
	if !ok || got.ID != first.ID || got.Description != "retry queue" || got.OwnerCortexID != "cortex-a" || got.RepoPath != "/home/dev/a" {
		t.Fatalf("stored idea changed by refused public create: %+v", got)
	}
	if list := n.ListIdeaNodesForOwner("cortex-b"); len(list) != 0 {
		t.Fatalf("refused public create stored for cortex-b: %d", len(list))
	}
}
