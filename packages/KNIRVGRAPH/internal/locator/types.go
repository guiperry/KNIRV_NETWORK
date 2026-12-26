package locator

import (
	"time"

	"github.com/KNIRV/KNIRV_NETWORK/KNIRVGRAPH/internal/protocol/proto"

	"google.golang.org/protobuf/types/known/structpb"
)

// ResolutionLocator represents a vector in the NRV system
type ResolutionLocator struct {
	ID          string                 `json:"id"`
	SourcePeer  string                 `json:"source_peer"`
	TargetHash  string                 `json:"target_hash"`
	Coordinates []float64              `json:"coordinates"`
	Confidence  float64                `json:"confidence"`
	Timestamp   time.Time              `json:"timestamp"`
	Metadata    map[string]interface{} `json:"metadata"`
	Signatures  []LocatorSignature     `json:"signatures"`
}

// LocatorSignature represents a signature on a vector
type LocatorSignature struct {
	PeerID    string    `json:"peer_id"`
	Signature []byte    `json:"signature"`
	Timestamp time.Time `json:"timestamp"`
}

// LocatorUpdate represents an update to a vector
type LocatorUpdate struct {
	Vector    *ResolutionLocator `json:"vector"`
	Operation string             `json:"operation"` // "create", "update", "validate"
}

// ErrorNode is the canonical error node, generated from
// shared-proto/graph/v1/graph.proto into internal/protocol/proto.
//
// This package previously declared its own ErrorNode (and its own
// ResolutionPath/ResolutionStep), as did KNIRVCHAIN's types and three proto
// files — four divergent shapes for one concept. There is now exactly one
// definition, and these are aliases to it.
type ErrorNode = proto.ErrorNode

// SourceRef is where an ErrorNode was first observed: pointers and digests
// only, never code or diffs. See source_ref.go.
type SourceRef = proto.SourceRef

// SkillNode is the shared proto SkillNode (T-576 step 3: the hand-written graph
// shape is retired). GET /skills and createSkill serialize it through SkillWire,
// so the wire JSON is unchanged. Deprecated for new registrations: KNIRVCHAIN's
// mining pipeline is canonical (chain_refactor.md Open Decision #3).
type SkillNode = proto.SkillNode

// ResolutionPath and ResolutionStep are the canonical definitions from the
// shared proto, aliased for the same reason as ErrorNode.
type ResolutionPath = proto.ResolutionPath

type ResolutionStep = proto.ResolutionStep

// NewErrorContextStruct converts a Go map into the protobuf Struct the shared
// contract carries. A nil or empty map yields a nil Struct, so an absent
// context stays absent rather than becoming an empty object.
func NewErrorContextStruct(values map[string]interface{}) (*structpb.Struct, error) {
	if len(values) == 0 {
		return nil, nil
	}
	return structpb.NewStruct(values)
}

// ResolverContextKeys are the Context keys that attribute an error's fix to an
// agent. DRQ computes cluster ownership and bounty shares from them, so they
// are a reward claim: error-creation routes strip them from submitted context
// (attribution comes from graded solutions, never from the error report).
var ResolverContextKeys = []string{"resolved_by", "resolver", "agent_id", "owner_agent"}

// StripResolverClaims returns a copy of context without ResolverContextKeys,
// and the keys it removed.
func StripResolverClaims(context map[string]interface{}) (map[string]interface{}, []string) {
	if context == nil {
		return nil, nil
	}
	clean := make(map[string]interface{}, len(context))
	for k, v := range context {
		clean[k] = v
	}
	var removed []string
	for _, k := range ResolverContextKeys {
		if _, ok := clean[k]; ok {
			delete(clean, k)
			removed = append(removed, k)
		}
	}
	return clean, removed
}

// ErrorContextMap returns a node's structured context as a Go map, tolerating a
// nil node or an absent context.
func ErrorContextMap(node *ErrorNode) map[string]interface{} {
	if node == nil {
		return nil
	}
	fields := node.GetContext()
	if fields == nil {
		return nil
	}
	return fields.AsMap()
}

// NewResolutionStep builds a canonical resolution step, converting the
// parameters map into the protobuf Struct the contract uses.
func NewResolutionStep(action string, parameters map[string]interface{}, skillID string, confidence float64) (ResolutionStep, error) {
	params, err := NewErrorContextStruct(parameters)
	if err != nil {
		return ResolutionStep{}, err
	}
	return ResolutionStep{
		Action:     action,
		Parameters: params,
		SkillId:    skillID,
		Confidence: float32(confidence),
	}, nil
}

// PerformanceMetrics tracks skill performance
type PerformanceMetrics struct {
	SuccessRate      float64   `json:"success_rate"`
	AverageLatency   float64   `json:"average_latency"`
	TotalInvocations int64     `json:"total_invocations"`
	LastUpdated      time.Time `json:"last_updated"`
}

// ValidationStatus tracks validation state
type ValidationStatus struct {
	IsValidated     bool      `json:"is_validated"`
	ValidatedBy     []string  `json:"validated_by"`
	ValidationScore float64   `json:"validation_score"`
	LastValidated   time.Time `json:"last_validated"`
}

// ContextNode is the shared proto ContextCapabilitySource (T-576 rev4; Q-c: the
// graph-side context-to-capability record). Wire JSON is produced by ContextWire.
type ContextNode = proto.ContextCapabilitySource

// IdeaNode is the shared proto IdeaNode (T-576 rev4; OQ-1116 added the owner,
// visibility and repo-link fields). Wire JSON is produced by IdeaWire.
type IdeaNode = proto.IdeaNode

// ProjectLink ties an idea to one of its owner's repo paths (shared proto).
type ProjectLink = proto.ProjectLink

// TODO(OQ-1115): CapabilityNode has no reader yet; kept on purpose, not in the shared proto.
// CapabilityNode represents capabilities created from context nodes
type CapabilityNode struct {
	ID             string                 `json:"id"`
	SourceContext  string                 `json:"source_context"` // ContextNode ID
	Name           string                 `json:"name"`
	CapabilityType string                 `json:"capability_type"`
	Schema         map[string]interface{} `json:"schema"`
	LocationHints  []string               `json:"location_hints"`
	GasFeeNRN      uint64                 `json:"gas_fee_nrn"`
	Performance    *PerformanceMetrics    `json:"performance"`
	Timestamp      time.Time              `json:"timestamp"`
}

// TODO(OQ-1115): PropertyNode has no reader yet; kept on purpose, not in the shared proto.
// PropertyNode represents properties created from idea nodes
type PropertyNode struct {
	ID           string                 `json:"id"`
	SourceIdea   string                 `json:"source_idea"` // IdeaNode ID
	Name         string                 `json:"name"`
	PropertyType string                 `json:"property_type"`
	ValueType    string                 `json:"value_type"`
	Constraints  map[string]interface{} `json:"constraints"`
	Immutable    bool                   `json:"immutable"`
	Category     string                 `json:"category,omitempty"`
	Owners       map[string]float64     `json:"owners"` // Agent ownership stakes
	Timestamp    time.Time              `json:"timestamp"`
}

// TODO(OQ-1115): ExistenceReport was IdeaNode.ExistenceCheck (zero readers); kept on purpose.
// ExistenceReport tracks whether an idea already exists
type ExistenceReport struct {
	Exists       bool                   `json:"exists"`
	ExistingRefs []string               `json:"existing_refs,omitempty"`
	Similarity   float64                `json:"similarity"`
	Analysis     map[string]interface{} `json:"analysis"`
	CheckedAt    time.Time              `json:"checked_at"`
}

// LocatorConfig holds configuration for the NRV system
type LocatorConfig struct {
	MaxVectors        int           `json:"max_vectors"`
	VectorTTL         time.Duration `json:"vector_ttl"`
	ConfidenceDecay   float64       `json:"confidence_decay"`
	ValidationTimeout time.Duration `json:"validation_timeout"`
	DHTBootstrapPeers []string      `json:"dht_bootstrap_peers"`
}

// DefaultLocatorConfig returns default configuration
func DefaultLocatorConfig() *LocatorConfig {
	return &LocatorConfig{
		MaxVectors:        10000,
		VectorTTL:         24 * time.Hour,
		ConfidenceDecay:   0.95,
		ValidationTimeout: 30 * time.Second,
		DHTBootstrapPeers: []string{},
	}
}
