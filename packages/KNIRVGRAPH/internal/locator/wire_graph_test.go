package locator

import (
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/types/known/structpb"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// T-576 rev4 golden: the retired hand-written structs, copied here with their exact
// JSON tags, are the reference. The DTOs must produce the same bytes for the same data.
// Timestamps are UTC so the reference and the DTO print the same string.

type retiredProjectLink struct {
	RepoPath string  `json:"repo_path"`
	Score    float64 `json:"score"`
}

type retiredIdea struct {
	ID              string                 `json:"id"`
	IdeaType        string                 `json:"idea_type"`
	Description     string                 `json:"description"`
	FeasibilityData map[string]interface{} `json:"feasibility_data"`
	ExistenceCheck  *ExistenceReport       `json:"existence_check,omitempty"`
	Collaborators   []string               `json:"collaborators"`
	Stakes          map[string]float64     `json:"stakes"`
	Timestamp       time.Time              `json:"timestamp"`
	Status          string                 `json:"status"`
	OwnerCortexID   string                 `json:"owner_cortex_id"`
	RepoPath        string                 `json:"repo_path,omitempty"`
	Visibility      string                 `json:"visibility"`
	Symbols         []string               `json:"symbols,omitempty"`
	SimilarIdeaIDs  []string               `json:"similar_idea_ids,omitempty"`
	ProjectLinks    []retiredProjectLink   `json:"project_links,omitempty"`
}

type retiredContext struct {
	ID            string                 `json:"id"`
	ContextType   string                 `json:"context_type"`
	Description   string                 `json:"description"`
	Schema        map[string]interface{} `json:"schema"`
	LocationHints []string               `json:"location_hints"`
	GasFeeNRN     uint64                 `json:"gas_fee_nrn,omitempty"`
	Timestamp     time.Time              `json:"timestamp"`
	Status        string                 `json:"status"`
}

func goldenIdeaFixture(t *testing.T) (*retiredIdea, *IdeaNode) {
	t.Helper()
	ts := time.Date(2026, 12, 2, 9, 0, 0, 0, time.UTC)
	feas := map[string]interface{}{"score": 0.7, "submitted_by": "user-42"}
	st, err := structpb.NewStruct(feas)
	if err != nil {
		t.Fatalf("struct: %v", err)
	}
	old := &retiredIdea{
		ID: "idea-1", IdeaType: "feature", Description: "retry queue",
		FeasibilityData: feas, Collaborators: []string{}, Stakes: map[string]float64{},
		Timestamp: ts, Status: "pending", OwnerCortexID: "cortex-a",
		RepoPath: "/home/dev/app", Visibility: "private",
		Symbols: []string{"Retry"}, SimilarIdeaIDs: []string{"idea-0"},
		ProjectLinks: []retiredProjectLink{{RepoPath: "/home/dev", Score: 0.9}},
	}
	node := &IdeaNode{
		Id: "idea-1", IdeaType: "feature", Description: "retry queue",
		FeasibilityData: st, Timestamp: timestamppb.New(ts), Status: "pending",
		OwnerCortexId: "cortex-a", RepoPath: "/home/dev/app", Visibility: "private",
		Symbols: []string{"Retry"}, SimilarIdeaIds: []string{"idea-0"},
		ProjectLinks: []*ProjectLink{{RepoPath: "/home/dev", Score: 0.9}},
	}
	return old, node
}

func TestIdeaWire_MatchesRetiredEncoding(t *testing.T) {
	old, node := goldenIdeaFixture(t)
	want, got := wireJSON(t, old), wireJSON(t, IdeaWireFromProto(node))
	if got != want {
		t.Fatalf("idea wire drift\n want: %s\n  got: %s", want, got)
	}
}

// A public idea with no repo, symbols or links: omitempty keys are absent, nil
// feasibility is null. Same bytes as the retired struct.
func TestIdeaWire_MatchesRetiredEncodingBare(t *testing.T) {
	ts := time.Date(2026, 12, 2, 9, 0, 0, 0, time.UTC)
	old := &retiredIdea{
		ID: "idea-2", IdeaType: "asset", Description: "d", Collaborators: []string{},
		Stakes: map[string]float64{}, Timestamp: ts, Status: "pending",
		OwnerCortexID: "cortex-b", Visibility: "public",
	}
	node := &IdeaNode{
		Id: "idea-2", IdeaType: "asset", Description: "d",
		Timestamp: timestamppb.New(ts), Status: "pending", OwnerCortexId: "cortex-b", Visibility: "public",
	}
	if want, got := wireJSON(t, old), wireJSON(t, IdeaWireFromProto(node)); got != want {
		t.Fatalf("bare idea wire drift\n want: %s\n  got: %s", want, got)
	}
}

func TestContextWire_MatchesRetiredEncoding(t *testing.T) {
	ts := time.Date(2026, 12, 2, 9, 0, 0, 0, time.UTC)
	schema := map[string]interface{}{"category": "integration", "submitted_by": "user-42"}
	st, err := structpb.NewStruct(schema)
	if err != nil {
		t.Fatalf("struct: %v", err)
	}
	old := &retiredContext{
		ID: "ctx-1", ContextType: "mcp_server", Description: "Weather", Schema: schema,
		LocationHints: []string{"https://x"}, GasFeeNRN: 5, Timestamp: ts, Status: "pending",
	}
	node := &ContextNode{
		Id: "ctx-1", ContextType: "mcp_server", Description: "Weather", Schema: st,
		LocationHints: []string{"https://x"}, GasFeeNrn: 5, Timestamp: timestamppb.New(ts), Status: "pending",
	}
	if want, got := wireJSON(t, old), wireJSON(t, ContextWireFromProto(node)); got != want {
		t.Fatalf("context wire drift\n want: %s\n  got: %s", want, got)
	}
}

// Privacy (OQ-1116 item 3, Q411, Story 4B): a private idea with repo, symbols and
// links is visible only to its owner. Other owners get nothing from any read path.
func TestIdeaPrivacy_PrivateFieldsStayWithOwner(t *testing.T) {
	n := NewLocatorSystem("test-peer", nil)
	mine, err := n.CreateIdeaNode("feature", "retry queue", nil,
		IdeaOwnership{OwnerCortexID: "cortex-a", RepoPath: "/home/dev/app", Symbols: []string{"Retry"}})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if got := n.ListIdeaNodesForOwner("cortex-b"); len(got) != 0 {
		t.Fatalf("other owner listed %d ideas", len(got))
	}
	if _, ok := n.GetIdeaNodeForOwner("cortex-b", mine.GetId()); ok {
		t.Fatal("other owner read a private idea by ID")
	}
	ms, err := n.MatchIdeasForRepo("cortex-b", "/home/dev/app", []string{"Retry"})
	if err != nil {
		t.Fatalf("match: %v", err)
	}
	if len(ms) != 0 {
		t.Fatalf("other owner matched %d private ideas", len(ms))
	}
	// Owner still sees the fields; the wire for the owner carries them as before.
	raw := wireJSON(t, IdeaWireFromProto(mine))
	if !strings.Contains(raw, `"repo_path":"/home/dev/app"`) || !strings.Contains(raw, `"visibility":"private"`) {
		t.Fatalf("owner wire lost private fields: %s", raw)
	}
}

// The owner gate for public ideas: a public idea never carries repo links out of the
// store (Q411). Matching and linking skip it, so its wire has no links.
func TestIdeaPrivacy_PublicIdeaCarriesNoLinks(t *testing.T) {
	n := NewLocatorSystem("test-peer", nil)
	pub, err := n.CreateIdeaNode("feature", "open idea", nil,
		IdeaOwnership{OwnerCortexID: "cortex-a", RepoPath: "/home/dev/app", Visibility: IdeaVisibilityPublic})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	raw := wireJSON(t, IdeaWireFromProto(pub))
	for _, key := range []string{`"similar_idea_ids"`, `"project_links"`} {
		if strings.Contains(raw, key) {
			t.Fatalf("public idea leaked %s: %s", key, raw)
		}
	}
}
