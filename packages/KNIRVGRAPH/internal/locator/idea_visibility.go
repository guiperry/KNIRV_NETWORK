package locator

import (
	"fmt"
	"path"
	"sort"
	"strings"

	gproto "google.golang.org/protobuf/proto"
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
	// T-348 / design §2.1: the Stem that captured the idea (from the Connection row, never
	// the body) and the cross-device repo identity. The Stem is the partition key with the owner.
	CapturedByStemID string
	RepoID           string
}

// maxIdeaPartitionIDLen bounds a Stem or Cortex id used as a partition key.
const maxIdeaPartitionIDLen = 128

// maxIdeaRepoIDLen bounds the cross-device repo identity.
const maxIdeaRepoIDLen = 512

// ValidIdeaPartitionID reports whether s may name an idea partition or record (design
// §2.3 v2-c): 1-128 bytes of [A-Za-z0-9._:-], never "." or "..", never "_unbound", no
// path separator. Ids that fail this are refused before they become a path.
func ValidIdeaPartitionID(s string) bool {
	if s == "" || len(s) > maxIdeaPartitionIDLen || s == "." || s == ".." || s == "_unbound" {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '.' || c == '_' || c == ':' || c == '-') {
			return false
		}
	}
	return true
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
	if o.CapturedByStemID != "" && !ValidIdeaPartitionID(o.CapturedByStemID) {
		return fmt.Errorf("captured_by_stem_id is not a valid partition id")
	}
	if len(o.RepoID) > maxIdeaRepoIDLen || strings.ContainsAny(o.RepoID, "\x00\n") {
		return fmt.Errorf("repo_id is invalid")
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
	Idea                   *IdeaNode
	SymbolHits             []string
	NeedsOwnerConfirmation bool
}

// ListIdeaNodesForOwner returns only the ideas captured by ownerCortexID, newest first.
func (nrv *LocatorSystem) ListIdeaNodesForOwner(ownerCortexID string) []*IdeaNode {
	nrv.ideaMutex.RLock()
	out := make([]*IdeaNode, 0)
	for _, node := range nrv.ideaNodes {
		if ownerCortexID != "" && node.GetOwnerCortexId() == ownerCortexID {
			out = append(out, copyIdeaNode(node))
		}
	}
	nrv.ideaMutex.RUnlock()
	sort.Slice(out, func(i, j int) bool { return timeOrZero(out[i].GetTimestamp()).After(timeOrZero(out[j].GetTimestamp())) })
	return out
}

// GetIdeaNodeForOwner returns an idea only when ownerCortexID captured it.
// Any other caller gets the same "not found" answer, so IDs do not leak.
func (nrv *LocatorSystem) GetIdeaNodeForOwner(ownerCortexID, id string) (*IdeaNode, bool) {
	nrv.ideaMutex.RLock()
	defer nrv.ideaMutex.RUnlock()
	node, ok := nrv.ideaNodes[id]
	if !ok || ownerCortexID == "" || node.GetOwnerCortexId() != ownerCortexID {
		return nil, false
	}
	return copyIdeaNode(node), true
}

// ListIdeaNodesForStem returns the ideas in the (owner Cortex, capturing Stem) partition,
// newest first. An empty stem or owner returns nothing (fail closed). T-348 / design §2.3.
func (nrv *LocatorSystem) ListIdeaNodesForStem(ownerCortexID, stemID string) []*IdeaNode {
	out := make([]*IdeaNode, 0)
	if ownerCortexID == "" || stemID == "" {
		return out
	}
	nrv.ideaMutex.RLock()
	for _, node := range nrv.ideaNodes {
		if inIdeaPartition(node, ownerCortexID, stemID) {
			out = append(out, copyIdeaNode(node))
		}
	}
	nrv.ideaMutex.RUnlock()
	sort.Slice(out, func(i, j int) bool { return timeOrZero(out[i].GetTimestamp()).After(timeOrZero(out[j].GetTimestamp())) })
	return out
}

// GetIdeaNodeForStem returns an idea only when it sits in the (owner, Stem) partition.
// Any other caller, including the same owner on another Stem, gets "not found".
func (nrv *LocatorSystem) GetIdeaNodeForStem(ownerCortexID, stemID, id string) (*IdeaNode, bool) {
	nrv.ideaMutex.RLock()
	defer nrv.ideaMutex.RUnlock()
	node, ok := nrv.ideaNodes[id]
	if !ok || !inIdeaPartition(node, ownerCortexID, stemID) {
		return nil, false
	}
	return copyIdeaNode(node), true
}

// inIdeaPartition is the partition predicate: both the owner and the capturing Stem must
// match, and both must be set.
func inIdeaPartition(node *IdeaNode, ownerCortexID, stemID string) bool {
	return ownerCortexID != "" && stemID != "" &&
		node.GetOwnerCortexId() == ownerCortexID && node.GetCapturedByStemId() == stemID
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
		if node.GetOwnerCortexId() != ownerCortexID || node.GetVisibility() != IdeaVisibilityPrivate || node.GetRepoPath() == "" || !ideaRepoMatches(node.GetRepoPath(), repo) {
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

// copyIdeaNode returns a deep copy, so no slice aliases the stored record.
func copyIdeaNode(n *IdeaNode) *IdeaNode {
	return gproto.Clone(n).(*IdeaNode)
}
