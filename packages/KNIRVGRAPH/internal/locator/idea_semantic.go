package locator

import (
	"fmt"
	"math"
	"sort"
)

// Story 4B: semantic matching at idea creation (owner decision Q411: private-only,
// owner-scoped). Idea-to-idea and idea-to-project matching both run through the
// locator's injected EmbeddingProvider (SetEmbeddingProvider). With no provider set,
// semantic matching is off and no links are made.
//
// Owner scope is fail closed at one gate, ideaCandidateRefusal. Every candidate passes
// it. A refused candidate is never linked and never returned; it is counted in
// IdeaCandidateRefusals so the refusal is visible.

// ideaLinkMinCosine is the minimum cosine similarity for two ideas of one owner to be linked.
const ideaLinkMinCosine = 0.80

// ideaCandidateRefusal returns why other may not be matched against an idea owned by owner.
// Only the owner's own private ideas are candidates. An empty string means allowed.
func ideaCandidateRefusal(owner string, other *IdeaNode) string {
	switch {
	case other == nil:
		return "missing record"
	case other.GetOwnerCortexId() != owner:
		return "other owner"
	case other.GetVisibility() != IdeaVisibilityPrivate:
		return "not private"
	}
	return ""
}

// embedIdeaText vectorises owner's idea text with the provider that may see it
// (ideaEmbedderFor, T-244 I4 / OQ-43 B). It returns nil, with no error, when no
// provider may embed it or text is empty.
func (nrv *LocatorSystem) embedIdeaText(stem, owner, text string) ([]float64, error) {
	ep := nrv.ideaEmbedderFor(stem, owner)
	if ep == nil || text == "" {
		return nil, nil
	}
	v, err := ep.Embed(text)
	if err != nil {
		return nil, fmt.Errorf("idea embedding: %w", err)
	}
	return v, nil
}

// semanticMatchLocked runs the creation-time semantic search for node. The caller holds
// ideaMutex for writing. It returns the same-owner idea IDs whose description vector
// reaches ideaLinkMinCosine, the project links for node's repo path, and the number of
// candidates refused at the owner gate.
func (nrv *LocatorSystem) semanticMatchLocked(node *IdeaNode, descVec, pathVec []float64) (links []string, projects []*ProjectLink, refused int, err error) {
	// Q411 private-only, both sides: a public idea is never linked or matched by semantics.
	// Fail closed: anything that is not exactly "private" makes no links.
	if node.GetVisibility() != IdeaVisibilityPrivate {
		return nil, nil, 0, nil
	}
	for id, vec := range nrv.ideaVectors {
		if ideaCandidateRefusal(node.GetOwnerCortexId(), nrv.ideaNodes[id]) != "" {
			refused++
			continue
		}
		// T-348 / design §2.3: an idea link never crosses a Stem partition. Same-owner ideas
		// from another Stem are not linked (their IDs would reveal them).
		if nrv.ideaNodes[id].GetCapturedByStemId() != node.GetCapturedByStemId() {
			continue
		}
		if cosineSim(descVec, vec) >= ideaLinkMinCosine {
			links = append(links, id)
		}
	}
	sort.Strings(links)

	if node.GetRepoPath() == "" || pathVec == nil {
		return links, nil, refused, nil
	}
	seen := make(map[string]bool)
	for _, other := range nrv.ideaNodes {
		if ideaCandidateRefusal(node.GetOwnerCortexId(), other) != "" {
			refused++
			continue
		}
		// Path rule: the candidate project must equal the idea's repo path or be a parent of it.
		if other.GetRepoPath() == "" || seen[other.GetRepoPath()] || !ideaRepoMatches(other.GetRepoPath(), node.GetRepoPath()) {
			continue
		}
		seen[other.GetRepoPath()] = true
		candVec, err := nrv.embedIdeaText(node.GetCapturedByStemId(), node.GetOwnerCortexId(), other.GetRepoPath())
		if err != nil {
			return nil, nil, refused, err
		}
		projects = append(projects, &ProjectLink{RepoPath: other.GetRepoPath(), Score: cosineSim(pathVec, candVec)})
	}
	sort.Slice(projects, func(i, j int) bool { return projects[i].GetRepoPath() < projects[j].GetRepoPath() })
	return links, projects, refused, nil
}

// IdeaCandidateRefusals reports how many candidates the owner gate has refused since start.
func (nrv *LocatorSystem) IdeaCandidateRefusals() int {
	nrv.ideaMutex.RLock()
	defer nrv.ideaMutex.RUnlock()
	return nrv.ideaRefusals
}

// cosineSim returns the cosine similarity of a and b, or 0 when either is empty or zero.
func cosineSim(a, b []float64) float64 {
	if len(a) == 0 || len(a) != len(b) {
		return 0
	}
	var dot, na, nb float64
	for i := range a {
		dot += a[i] * b[i]
		na += a[i] * a[i]
		nb += b[i] * b[i]
	}
	if na == 0 || nb == 0 {
		return 0
	}
	return dot / (math.Sqrt(na) * math.Sqrt(nb))
}
