package locator

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strconv"
	"time"

	"github.com/KNIRV/KNIRV_NETWORK/KNIRVGRAPH/internal/protocol/proto"

	"google.golang.org/protobuf/types/known/structpb"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// maxExactInteger is 2^53. structpb stores every number as float64, so an
// integer above it cannot round-trip exactly through the shared proto.
const maxExactInteger = 1 << 53

// ErrInexactRequirement reports a requirements integer that the shared proto
// (a protobuf Struct, float64 numbers) cannot hold exactly. createSkill maps it to 400.
var ErrInexactRequirement = errors.New("requirements integer exceeds 2^53 and cannot be stored exactly")

// newSkillNode builds the default SkillNode record shared by CreateSkillNode and
// CreateSkillNodeWithID. Zero metrics are set explicitly so the wire keeps its
// performance and validation objects.
func newSkillNode(skillID, skillType string, capabilities []string, requirements map[string]interface{}) (*SkillNode, error) {
	reqs, err := skillRequirementsStruct(requirements)
	if err != nil {
		return nil, err
	}
	now := time.Now()
	return &SkillNode{
		Id:           skillID,
		SkillType:    skillType,
		Capabilities: capabilities,
		Requirements: reqs,
		RuntimePerformance: &proto.RuntimePerformanceMetrics{
			SuccessRate:      0.0,
			AverageLatency:   0.0,
			TotalInvocations: 0,
			LastUpdated:      timestamppb.New(now),
		},
		Validation: &proto.SkillValidationStatus{
			IsValidated:     false,
			ValidatedBy:     []string{},
			ValidationScore: 0.0,
			LastValidated:   timestamppb.New(time.Time{}),
		},
		Timestamp: timestamppb.New(now),
	}, nil
}

// skillRequirementsStruct converts requirements to the proto Struct. A nil map
// stays nil (wire null); an empty map stays an empty Struct (wire {}).
// Values go through a JSON round trip so Go-typed values ([]string, int) and
// json.Number values from the wire both become the Struct's JSON-native types.
// An integer literal above 2^53 is rejected with ErrInexactRequirement.
func skillRequirementsStruct(m map[string]interface{}) (*structpb.Struct, error) {
	if m == nil {
		return nil, nil
	}
	raw, err := json.Marshal(m)
	if err != nil {
		return nil, fmt.Errorf("requirements not JSON-encodable: %w", err)
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var generic map[string]interface{}
	if err := dec.Decode(&generic); err != nil {
		return nil, fmt.Errorf("requirements decode: %w", err)
	}
	normalized, err := exactNumbers(generic)
	if err != nil {
		return nil, err
	}
	return structpb.NewStruct(normalized.(map[string]interface{}))
}

// exactNumbers converts json.Number leaves to float64, rejecting integer
// literals that float64 cannot hold exactly.
func exactNumbers(v interface{}) (interface{}, error) {
	switch x := v.(type) {
	case map[string]interface{}:
		for k, e := range x {
			n, err := exactNumbers(e)
			if err != nil {
				return nil, err
			}
			x[k] = n
		}
		return x, nil
	case []interface{}:
		for i, e := range x {
			n, err := exactNumbers(e)
			if err != nil {
				return nil, err
			}
			x[i] = n
		}
		return x, nil
	case json.Number:
		if i, err := strconv.ParseInt(string(x), 10, 64); err == nil {
			if i > maxExactInteger || i < -maxExactInteger {
				return nil, ErrInexactRequirement
			}
			return float64(i), nil
		}
		f, err := x.Float64()
		if err != nil || math.IsInf(f, 0) {
			return nil, fmt.Errorf("requirements number %q not representable", string(x))
		}
		return f, nil
	default:
		return v, nil
	}
}
