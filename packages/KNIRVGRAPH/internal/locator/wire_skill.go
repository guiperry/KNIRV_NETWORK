package locator

import (
	"time"

	"github.com/KNIRV/KNIRV_NETWORK/KNIRVGRAPH/internal/protocol/proto"

	"google.golang.org/protobuf/types/known/timestamppb"
)

// SkillWire is the JSON shape of GET /skills and the createSkill echo.
//
// T-576 (DVE-06): skills are held as the shared proto SkillNode, but the wire
// must not change. encoding/json on proto structs would leak chain-only fields,
// rename performance to runtime_performance and emit Timestamp messages, so the
// wire is an explicit DTO built from the proto. Keys stay snake_case (Q-j, Q-m).
type SkillWire struct {
	ID           string                 `json:"id"`
	SkillType    string                 `json:"skill_type"`
	Capabilities []string               `json:"capabilities"`
	Requirements map[string]interface{} `json:"requirements"`
	// Performance is the graph runtime metrics (proto runtime_performance); the wire key stays "performance".
	Performance *PerformanceWire `json:"performance"`
	Validation  *ValidationWire  `json:"validation"`
	Timestamp   time.Time        `json:"timestamp"`
}

// PerformanceWire is the wire form of proto RuntimePerformanceMetrics.
type PerformanceWire struct {
	SuccessRate      float64   `json:"success_rate"`
	AverageLatency   float64   `json:"average_latency"`
	TotalInvocations int64     `json:"total_invocations"`
	LastUpdated      time.Time `json:"last_updated"`
}

// ValidationWire is the wire form of proto SkillValidationStatus.
type ValidationWire struct {
	IsValidated     bool      `json:"is_validated"`
	ValidatedBy     []string  `json:"validated_by"`
	ValidationScore float64   `json:"validation_score"`
	LastValidated   time.Time `json:"last_validated"`
}

// SkillWireFromProto builds the GET /skills wire DTO from a proto SkillNode.
// A nil node yields nil. Chain-only fields (name, error_node_id, lora_pointer,
// validation_proof, miner_address, nrn_reward, created_at) are dropped, as the
// wire never carried them.
func SkillWireFromProto(n *proto.SkillNode) *SkillWire {
	if n == nil {
		return nil
	}
	w := &SkillWire{
		ID:           n.GetId(),
		SkillType:    n.GetSkillType(),
		Capabilities: nonNilStrings(n.GetCapabilities()),
		Timestamp:    timeOrZero(n.GetTimestamp()),
	}
	if r := n.GetRequirements(); r != nil {
		w.Requirements = r.AsMap()
	}
	if p := n.GetRuntimePerformance(); p != nil {
		w.Performance = &PerformanceWire{
			SuccessRate:      p.GetSuccessRate(),
			AverageLatency:   p.GetAverageLatency(),
			TotalInvocations: p.GetTotalInvocations(),
			LastUpdated:      timeOrZero(p.GetLastUpdated()),
		}
	}
	if v := n.GetValidation(); v != nil {
		w.Validation = &ValidationWire{
			IsValidated:     v.GetIsValidated(),
			ValidatedBy:     nonNilStrings(v.GetValidatedBy()),
			ValidationScore: v.GetValidationScore(),
			LastValidated:   timeOrZero(v.GetLastValidated()),
		}
	}
	return w
}

// nonNilStrings maps a repeated field to []. Proto storage drops empty repeated
// fields, so an empty legacy slice reads back nil; the wire keeps "[]" (t38 test 1).
// Consequence: a legacy nil slice now encodes [] instead of null. Recorded for the owner.
func nonNilStrings(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

// timeOrZero maps an absent timestamp to the zero time.Time, which the old
// struct also emitted for an unset time field. AsTime on nil would give the
// Unix epoch instead, so the nil check is required.
func timeOrZero(ts *timestamppb.Timestamp) time.Time {
	if ts == nil {
		return time.Time{}
	}
	return ts.AsTime()
}
