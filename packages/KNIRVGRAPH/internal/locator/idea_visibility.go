package locator

import (
	"fmt"
	"path"
	"sort"
	"strings"
)

// Idea visibility and owner filtering (arena_fixes.md Story 4, owner decision Q412).
//
// Every idea belongs to exactly one owner Cortex. Reads are owner-scoped: a
// caller sees only the ideas its own Cortex captured. Symbol names never
// surface an idea on their own; a repo path match is required. Public ideas
// from other Cortexes are not searched here (separate owner decision).

const (
	IdeaVisibilityPrivate = "private"
	IdeaVisibilityPublic  = "public"
)

// IdeaOwnership is the owner-scoped part of an idea record, supplied at capture.
type IdeaOwnership struct {
	OwnerCortexID string
	RepoPath      string   // optional; absolute when set
	Visibility    string   // "" means private
	Symbols       []string // optional
}

func (o *IdeaOwnership) validate() error {
	if strings.TrimSpace(o.OwnerCortexID) == "" {
		return fmt.Errorf("owner cortex is required for an idea")
	}
	switch o.Visibility {
	case "":
		o.Visibility = IdeaVisibilityPrivate
	case IdeaVisibilityPrivate, IdeaVisibilityPublic:
	default:
		return fmt.Errorf("visibility must be private or public")
	}
	if o.RepoPath != "" {
		repo, err := normalizeIdeaRepo(o.RepoPath)
		if err != nil {
			return err
		}
		o.RepoPath = repo
	}
	return nil
}

// normalizeIdeaRepo returns the clean absolute form of a repo path.
func normalizeIdeaRepo(p string) (string, error) {
	if !strings.HasPrefix(p, "/") || strings.Contains(p, "\x00") {
		return "", fmt.Errorf("repo path must be absolute")
	}
	c := path.Clean(p)
	if c != "/" {
		c = strings.TrimSuffix(c, "/")
	}
	return c, nil
}

// IdeaMatch is an owner's idea whose repo path matches an opened repo.
// NeedsOwnerConfirmation is always true: a match is shown and asked, never acted on.
type IdeaMatch struct {
	Idea                   IdeaNode
	SymbolHits             []string
	NeedsOwnerConfirmation bool
}

// ListIdeaNodesForOwner returns only the ideas captured by ownerCortexID, newest first.
func (nrv *LocatorSystem) ListIdeaNodesForOwner(ownerCortexID string) []*IdeaNode {
	nrv.ideaMutex.RLock()
	out := make([]*IdeaNode, 0)
	for _, node := range nrv.ideaNodes {
		if ownerCortexID != "" && node.OwnerCortexID == ownerCortexID {
			out = append(out, copyIdeaNode(node))
		}
	}
	nrv.ideaMutex.RUnlock()
	sort.Slice(out, func(i, j int) bool { return out[i].Timestamp.After(out[j].Timestamp) })
	return out
}

// GetIdeaNodeForOwner returns an idea only when ownerCortexID captured it.
// Any other caller gets the same "not found" answer, so IDs do not leak.
func (nrv *LocatorSystem) GetIdeaNodeForOwner(ownerCortexID, id string) (*IdeaNode, bool) {
	nrv.ideaMutex.RLock()
	defer nrv.ideaMutex.RUnlock()
	node, ok := nrv.ideaNodes[id]
	if !ok || ownerCortexID == "" || node.OwnerCortexID != ownerCortexID {
		return nil, false
	}
	return copyIdeaNode(node), true
}

// MatchIdeasForRepo returns the ideas captured by ownerCortexID whose repo path
// equals the opened repo or is a parent directory of it (at a "/" boundary).
// Symbols annotate a match via SymbolHits. Matching only reads.
func (nrv *LocatorSystem) MatchIdeasForRepo(ownerCortexID, openedRepo string, openedSymbols []string) ([]IdeaMatch, error) {
	if strings.TrimSpace(ownerCortexID) == "" {
		return nil, fmt.Errorf("owner cortex is required")
	}
	repo, err := normalizeIdeaRepo(openedRepo)
	if err != nil {
		return nil, err
	}
	nrv.ideaMutex.RLock()
	defer nrv.ideaMutex.RUnlock()
	var out []IdeaMatch
	for _, node := range nrv.ideaNodes {
		// Q411 private-only: a public idea is never matched by repo path. Fail closed:
		// anything that is not exactly "private" is skipped.
		if node.OwnerCortexID != ownerCortexID || node.Visibility != IdeaVisibilityPrivate || node.RepoPath == "" || !ideaRepoMatches(node.RepoPath, repo) {
			continue
		}
		out = append(out, IdeaMatch{
			Idea:                   *copyIdeaNode(node),
			SymbolHits:             intersectSymbols(node.Symbols, openedSymbols),
			NeedsOwnerConfirmation: true,
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Idea.ID < out[j].Idea.ID })
	return out, nil
}

func ideaRepoMatches(ideaRepo, opened string) bool {
	if ideaRepo == opened {
		return true
	}
	return ideaRepo == "/" || strings.HasPrefix(opened, ideaRepo+"/")
}

func intersectSymbols(a, b []string) []string {
	set := make(map[string]bool, len(b))
	for _, s := range b {
		set[s] = true
	}
	var out []string
	for _, s := range a {
		if set[s] {
			out = append(out, s)
		}
	}
	sort.Strings(out)
	return out
}

// copyIdeaNode returns a copy whose slices do not alias the stored record.
func copyIdeaNode(n *IdeaNode) *IdeaNode {
	c := *n
	c.Symbols = append([]string(nil), n.Symbols...)
	c.SimilarIdeaIDs = append([]string(nil), n.SimilarIdeaIDs...)
	c.ProjectLinks = append([]ProjectLink(nil), n.ProjectLinks...)
	return &c
}
