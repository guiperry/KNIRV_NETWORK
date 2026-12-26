package locator

import (
	"context"
	"testing"

	"github.com/KNIRV/KNIRV_NETWORK/KNIRVGRAPH/internal/embeddings"
	"github.com/KNIRV/KNIRV_NETWORK/KNIRVGRAPH/internal/types"
)

// textEmbedderForTest adapts the repo's existing text-embedder provider to the locator interface.
type textEmbedderForTest struct{ p embeddings.Provider }

func newTextEmbedderForTest(t *testing.T) EmbeddingProvider {
	t.Helper()
	p, err := embeddings.NewProvider(embeddings.DefaultProviderConfig(types.EmbeddingProviderTextEmbedder))
	if err != nil {
		t.Fatalf("text embedder: %v", err)
	}
	return textEmbedderForTest{p: p}
}

func (a textEmbedderForTest) Embed(text string) ([]float64, error) {
	out, err := a.p.Embed(context.Background(), []string{text})
	if err != nil {
		return nil, err
	}
	return toFloat64(out[0]), nil
}

func (a textEmbedderForTest) EmbedBatch(texts []string) ([][]float64, error) {
	out, err := a.p.Embed(context.Background(), texts)
	if err != nil {
		return nil, err
	}
	res := make([][]float64, len(out))
	for i := range out {
		res[i] = toFloat64(out[i])
	}
	return res, nil
}

func toFloat64(v []float32) []float64 {
	out := make([]float64, len(v))
	for i := range v {
		out[i] = float64(v[i])
	}
	return out
}

func mustIdeaVis(t *testing.T, n *LocatorSystem, owner, repo, desc, vis string) *IdeaNode {
	t.Helper()
	node, err := n.CreateIdeaNode("feature", desc, nil, IdeaOwnership{OwnerCortexID: owner, RepoPath: repo, Visibility: vis})
	if err != nil {
		t.Fatalf("create idea: %v", err)
	}
	return node
}

// Story 4B: idea-to-project. A new idea is matched to its owner's project by path only.
func TestIdeaToProjectMatchByPath(t *testing.T) {
	n := newIdeaSystem(t)
	mustIdea(t, n, "cortex-a", "/home/dev/app", "parser cleanup", nil)
	idea := mustIdea(t, n, "cortex-a", "/home/dev/app/src/lib", "tighten parser errors", nil)
	if len(idea.GetProjectLinks()) != 1 || idea.GetProjectLinks()[0].RepoPath != "/home/dev/app" {
		t.Fatalf("idea not matched to its project by path: %+v", idea.GetProjectLinks())
	}
	sibling := mustIdea(t, n, "cortex-a", "/home/dev/application", "unrelated sibling repo", nil)
	if len(sibling.GetProjectLinks()) != 0 {
		t.Fatalf("sibling path linked as project: %+v", sibling.GetProjectLinks())
	}
}

// Story 4B: symbol names alone never create a project link.
func TestIdeaToProjectNeedsPathNotSymbols(t *testing.T) {
	n := newIdeaSystem(t)
	mustIdea(t, n, "cortex-a", "/home/dev/app", "parser cleanup", []string{"ParseConfig"})
	idea := mustIdea(t, n, "cortex-a", "", "parser cleanup", []string{"ParseConfig"})
	if len(idea.GetProjectLinks()) != 0 {
		t.Fatalf("symbols alone linked a project: %+v", idea.GetProjectLinks())
	}
}

// Story 4B: idea-to-idea link within one owner's private store.
func TestIdeaToIdeaLinkWithinOneOwner(t *testing.T) {
	n := newIdeaSystem(t)
	earlier := mustIdeaVis(t, n, "cortex-a", "", "retry queue for failed uploads", IdeaVisibilityPrivate)
	later := mustIdeaVis(t, n, "cortex-a", "", "retry queue for failed uploads with backoff", IdeaVisibilityPrivate)
	if len(later.GetSimilarIdeaIds()) != 1 || later.GetSimilarIdeaIds()[0] != earlier.GetId() {
		t.Fatalf("same-owner similar idea not linked: %v", later.GetSimilarIdeaIds())
	}
}

// Story 4B: another owner's similar idea is refused (not linked, not returned, counted).
func TestCrossOwnerSimilarIdeaRefused(t *testing.T) {
	n := newIdeaSystem(t)
	other := mustIdeaVis(t, n, "cortex-a", "", "retry queue for failed uploads", IdeaVisibilityPrivate)
	before := n.IdeaCandidateRefusals()
	mine := mustIdeaVis(t, n, "cortex-b", "", "retry queue for failed uploads with backoff", IdeaVisibilityPrivate)
	if len(mine.GetSimilarIdeaIds()) != 0 {
		t.Fatalf("cross-owner idea was linked: %v", mine.GetSimilarIdeaIds())
	}
	if n.IdeaCandidateRefusals() <= before {
		t.Fatal("owner gate did not refuse the other owner's candidate")
	}
	for _, node := range n.ListIdeaNodesForOwner("cortex-b") {
		if node.GetId() == other.GetId() {
			t.Fatal("cortex-b list returned cortex-a idea")
		}
	}
}

// Story 4B: another owner's project path is never a project candidate.
func TestCrossOwnerProjectNeverLinked(t *testing.T) {
	n := newIdeaSystem(t)
	mustIdeaVis(t, n, "cortex-a", "/home/dev/app", "parser cleanup", IdeaVisibilityPrivate)
	idea := mustIdeaVis(t, n, "cortex-b", "/home/dev/app/src", "tighten parser errors", IdeaVisibilityPrivate)
	if len(idea.GetProjectLinks()) != 0 {
		t.Fatalf("cross-owner project linked: %+v", idea.GetProjectLinks())
	}
}

// Story 4B: a public idea is never a candidate, even for the same owner.
func TestPublicIdeaIsNeverACandidate(t *testing.T) {
	n := newIdeaSystem(t)
	pub := mustIdeaVis(t, n, "cortex-a", "/home/dev/app", "retry queue for failed uploads", IdeaVisibilityPublic)
	idea := mustIdeaVis(t, n, "cortex-a", "/home/dev/app/src", "retry queue for failed uploads with backoff", IdeaVisibilityPrivate)
	for _, id := range idea.GetSimilarIdeaIds() {
		if id == pub.GetId() {
			t.Fatal("public idea linked as similar")
		}
	}
	if len(idea.GetProjectLinks()) != 0 {
		t.Fatalf("public idea's project linked: %+v", idea.GetProjectLinks())
	}
}
