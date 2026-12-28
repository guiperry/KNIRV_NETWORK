package locator

import (
	"fmt"
	"sort"
	"strings"
)

// T-349 I3 (design §3.2, §3.3, §10 R3 / v2.1; OQ-41 = C per request): read-time owner-scoped
// match, linked-idea resolution and the partition-aware reads. Every read is authorised on
// (owner Cortex, reader DVE). crossDVE widens the read to every DVE of the owner, and it
// is set per request by the caller (never by a body value). Owner is always checked first.

// readablePartition reports whether node is visible to (ownerCortexID, dveID). The owner
// must match in every case. Without crossDVE the capturing DVE must match too. Empty
// owner or DVE fails closed.
func readablePartition(node *IdeaNode, ownerCortexID, dveID string, crossDVE bool) bool {
	if node == nil || ownerCortexID == "" || node.GetOwnerCortexId() != ownerCortexID {
		return false
	}
	if crossDVE {
		// Fail closed: the caller must still name a valid DVE, even when widening.
		return ValidIdeaPartitionID(dveID)
	}
	return dveID != "" && node.GetCapturedByStemId() == dveID
}

// ListIdeaNodesForReader returns the ideas the reader may see, newest first.
func (nrv *LocatorSystem) ListIdeaNodesForReader(ownerCortexID, dveID string, crossDVE bool) []*IdeaNode {
	out := make([]*IdeaNode, 0)
	if ownerCortexID == "" {
		return out
	}
	nrv.ideaMutex.RLock()
	for _, node := range nrv.ideaNodes {
		if readablePartition(node, ownerCortexID, dveID, crossDVE) {
			out = append(out, copyIdeaNode(node))
		}
	}
	nrv.ideaMutex.RUnlock()
	sort.Slice(out, func(i, j int) bool { return timeOrZero(out[i].GetTimestamp()).After(timeOrZero(out[j].GetTimestamp())) })
	return out
}

// GetIdeaNodeForReader returns an idea only when the reader may see it. Any other case,
// including an unknown ID, returns the same "not found" answer (no ID oracle).
func (nrv *LocatorSystem) GetIdeaNodeForReader(ownerCortexID, dveID, id string, crossDVE bool) (*IdeaNode, bool) {
	nrv.ideaMutex.RLock()
	defer nrv.ideaMutex.RUnlock()
	node, ok := nrv.ideaNodes[id]
	if !ok || !readablePartition(node, ownerCortexID, dveID, crossDVE) {
		return nil, false
	}
	return copyIdeaNode(node), true
}

// ResolveLinkedIdeas resolves node's SimilarIdeaIDs through the reader's partition (design
// n4, P8). A link the reader cannot read, or that is not private, is dropped silently, so a
// link never reveals another owner's or another DVE's idea.
func (nrv *LocatorSystem) ResolveLinkedIdeas(ownerCortexID, dveID string, crossDVE bool, node *IdeaNode) []*IdeaNode {
	out := make([]*IdeaNode, 0)
	if node == nil {
		return out
	}
	nrv.ideaMutex.RLock()
	defer nrv.ideaMutex.RUnlock()
	for _, id := range node.GetSimilarIdeaIds() {
		linked, ok := nrv.ideaNodes[id]
		if !ok || !readablePartition(linked, ownerCortexID, dveID, crossDVE) || ideaCandidateRefusal(ownerCortexID, linked) != "" {
			continue
		}
		out = append(out, copyIdeaNode(linked))
	}
	return out
}

// MatchIdeasForReader returns the private ideas the reader may see whose repo path equals
// the opened repo or is a parent of it at a "/" boundary, or whose non-empty repo_id equals
// the opened repo_id (cross-device identity). Symbols only annotate a match (SymbolHits).
// Every match needs owner confirmation.
func (nrv *LocatorSystem) MatchIdeasForReader(ownerCortexID, dveID string, crossDVE bool, openedRepo, openedRepoID string, openedSymbols []string) ([]IdeaMatch, error) {
	if strings.TrimSpace(ownerCortexID) == "" {
		return nil, fmt.Errorf("owner cortex is required")
	}
	repo, err := normalizeIdeaRepo(openedRepo)
	if err != nil {
		return nil, err
	}
	openedRepoID = strings.TrimSpace(openedRepoID)
	nrv.ideaMutex.RLock()
	defer nrv.ideaMutex.RUnlock()
	var out []IdeaMatch
	for _, node := range nrv.ideaNodes {
		// Q411 private-only, fail closed: anything that is not exactly "private" is skipped.
		if !readablePartition(node, ownerCortexID, dveID, crossDVE) || node.GetVisibility() != IdeaVisibilityPrivate {
			continue
		}
		pathHit := node.GetRepoPath() != "" && ideaRepoMatches(node.GetRepoPath(), repo)
		idHit := openedRepoID != "" && node.GetRepoId() == openedRepoID
		if !pathHit && !idHit {
			continue
		}
		out = append(out, IdeaMatch{
			Idea:                   copyIdeaNode(node),
			SymbolHits:             intersectSymbols(node.GetSymbols(), openedSymbols),
			NeedsOwnerConfirmation: true,
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Idea.GetId() < out[j].Idea.GetId() })
	return out, nil
}
