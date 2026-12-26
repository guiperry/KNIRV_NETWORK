package locator

import (
	"time"

	"google.golang.org/protobuf/types/known/structpb"
)

// T-576 rev4: explicit wire DTOs for the idea and context routes. Keys, key order
// and omitempty rules match the retired hand-written structs (IdeaNode, ContextNode,
// ProjectLink). Timestamps are UTC, the same rule GET /skills follows (OQ-1142 Q1 A).

// ProjectLinkWire is the wire form of an idea's repo link.
type ProjectLinkWire struct {
	RepoPath string  `json:"repo_path"`
	Score    float64 `json:"score"`
}

// IdeaWire is the JSON of GET/POST idea routes.
//
// TODO(OQ-1115): collaborators and stakes have no reader yet. They are kept on the
// wire with their constant values ([] and {}), and existence_check is always absent,
// so the output matches the retired struct. Nothing stores them in the shared proto.
type IdeaWire struct {
	ID               string                 `json:"id"`
	IdeaType         string                 `json:"idea_type"`
	Description      string                 `json:"description"`
	FeasibilityData  map[string]interface{} `json:"feasibility_data"`
	Collaborators    []string               `json:"collaborators"`
	Stakes           map[string]float64     `json:"stakes"`
	Timestamp        time.Time              `json:"timestamp"`
	Status           string                 `json:"status"`
	OwnerCortexID    string                 `json:"owner_cortex_id"`
	RepoPath         string                 `json:"repo_path,omitempty"`
	Visibility       string                 `json:"visibility"`
	Symbols          []string               `json:"symbols,omitempty"`
	SimilarIdeaIDs   []string               `json:"similar_idea_ids,omitempty"`
	ProjectLinks     []ProjectLinkWire      `json:"project_links,omitempty"`
	CapturedByStemID string                 `json:"captured_by_stem_id,omitempty"`
	RepoID           string                 `json:"repo_id,omitempty"`
}

// IdeaWireFromProto builds the idea wire DTO. A nil node yields nil.
func IdeaWireFromProto(n *IdeaNode) *IdeaWire {
	if n == nil {
		return nil
	}
	w := &IdeaWire{
		ID:               n.GetId(),
		IdeaType:         n.GetIdeaType(),
		Description:      n.GetDescription(),
		FeasibilityData:  structMapOrNil(n.GetFeasibilityData()),
		Collaborators:    []string{},
		Stakes:           map[string]float64{},
		Timestamp:        timeOrZero(n.GetTimestamp()),
		Status:           n.GetStatus(),
		OwnerCortexID:    n.GetOwnerCortexId(),
		RepoPath:         n.GetRepoPath(),
		Visibility:       n.GetVisibility(),
		Symbols:          n.GetSymbols(),
		SimilarIdeaIDs:   n.GetSimilarIdeaIds(),
		CapturedByStemID: n.GetCapturedByStemId(),
		RepoID:           n.GetRepoId(),
	}
	for _, p := range n.GetProjectLinks() {
		w.ProjectLinks = append(w.ProjectLinks, ProjectLinkWire{RepoPath: p.GetRepoPath(), Score: p.GetScore()})
	}
	return w
}

// ContextWire is the JSON of GET/POST context routes.
type ContextWire struct {
	ID            string                 `json:"id"`
	ContextType   string                 `json:"context_type"`
	Description   string                 `json:"description"`
	Schema        map[string]interface{} `json:"schema"`
	LocationHints []string               `json:"location_hints"`
	GasFeeNRN     uint64                 `json:"gas_fee_nrn,omitempty"`
	Timestamp     time.Time              `json:"timestamp"`
	Status        string                 `json:"status"`
}

// ContextWireFromProto builds the context wire DTO. A nil node yields nil.
func ContextWireFromProto(n *ContextNode) *ContextWire {
	if n == nil {
		return nil
	}
	return &ContextWire{
		ID:            n.GetId(),
		ContextType:   n.GetContextType(),
		Description:   n.GetDescription(),
		Schema:        structMapOrNil(n.GetSchema()),
		LocationHints: n.GetLocationHints(),
		GasFeeNRN:     n.GetGasFeeNrn(),
		Timestamp:     timeOrZero(n.GetTimestamp()),
		Status:        n.GetStatus(),
	}
}

// structMapOrNil keeps an absent Struct absent (JSON null), as the legacy nil map did.
func structMapOrNil(s *structpb.Struct) map[string]interface{} {
	if s == nil {
		return nil
	}
	return s.AsMap()
}
