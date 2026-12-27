package locator

import (
	"fmt"
	"testing"
)

// Q437 (owner answer 2026-12-06): Story4A gaps 1 and 3 as LOW-PRIORITY test-adds. Author t22.
// See reports/PREP_audit_STORY4A3_applied.md.
//
// Gap 1: the embed-error path in semanticMatchLocked (idea_semantic.go:83-86) returns the
// accumulated `refused` count early when the injected embedder fails, but createIdeaNodeWithID
// (nrv_system.go:401-408) discards that count on error — it returns nil,err WITHOUT adding to
// nrv.ideaRefusals. This test pins that IdeaCandidateRefusals stays UNCHANGED after a failed
// embed, even though a candidate was refused in loop 1 before the failure.
//
// Gap 3: the public-node early return (idea_semantic.go:55-57) skips semantic matching entirely,
// so creating a public idea must not change the refusals counter even when refused candidates
// exist that a private idea would have counted.

// failingEmbedder delegates to a working embedder except for one sentinel text, on which it errors.
type failingEmbedder struct {
	ok     EmbeddingProvider
	failOn string
}

func (f failingEmbedder) Embed(text string) ([]float64, error) {
	if text == f.failOn {
		return nil, fmt.Errorf("injected embed failure for %q", text)
	}
	return f.ok.Embed(text)
}

func (f failingEmbedder) EmbedBatch(texts []string) ([][]float64, error) {
	return f.ok.EmbedBatch(texts)
}

// Gap 1: a failing embedder mid project-loop must leave the refusal counter unchanged.
func TestEmbedErrorDiscardsRefusedCount(t *testing.T) {
	n := newIdeaSystem(t)
	// Candidate A: cross-owner private idea -> refused in loop 1 when the new node is matched.
	mustIdeaVis(t, n, "cortex-a", "", "retry queue for failed uploads", IdeaVisibilityPrivate)
	// Candidate B: same-owner private idea whose repo path the new node's path descends from, so
	// the project loop will try to embed B's repo path — the injected failure point.
	mustIdeaVis(t, n, "cortex-b", "/work/app", "parser cleanup", IdeaVisibilityPrivate)

	// Replace the working embedder with one that fails ONLY on B's repo path, so the new node's
	// own description and repo-path embeds still succeed.
	if err := n.SetIdeaEmbeddingProvider(failingEmbedder{ok: newTextEmbedderForTest(t), failOn: "/work/app"}, IdeaEmbeddingLocal, NoRemoteEmbeddingConsent{}); err != nil {
		t.Fatal(err)
	}

	before := n.IdeaCandidateRefusals()

	// New private node: its own embeds succeed (failOn is B's repo), but the project loop's embed
	// of "/work/app" fails. createIdeaNodeWithID returns an error and discards the refused count
	// accumulated in loop 1.
	_, err := n.CreateIdeaNode("feature", "retry queue for failed uploads with backoff", nil,
		IdeaOwnership{OwnerCortexID: "cortex-b", RepoPath: "/work/app/src", Visibility: IdeaVisibilityPrivate})
	if err == nil {
		t.Fatal("expected CreateIdeaNode to fail on injected embed error")
	}
	if got := n.IdeaCandidateRefusals() - before; got != 0 {
		t.Fatalf("refusal counter changed by %d on embed error, want unchanged (0)", got)
	}
}

// Gap 3: a public idea never runs semantic matching, so its creation must not change the refusals
// counter even though there is a candidate that would be refused for a private idea.
func TestPublicNodeDoesNotCountRefusals(t *testing.T) {
	n := newIdeaSystem(t)
	// A cross-owner private candidate that WOULD be refused if the new node were matched.
	mustIdeaVis(t, n, "cortex-a", "/work/app", "shared parser module", IdeaVisibilityPrivate)

	before := n.IdeaCandidateRefusals()
	pub := mustIdeaVis(t, n, "cortex-b", "/work/app/sub", "shared parser module public", IdeaVisibilityPublic)
	if pub == nil {
		t.Fatal("public idea not created")
	}
	if got := n.IdeaCandidateRefusals() - before; got != 0 {
		t.Fatalf("public idea changed refusal counter by %d, want unchanged (0)", got)
	}
}
