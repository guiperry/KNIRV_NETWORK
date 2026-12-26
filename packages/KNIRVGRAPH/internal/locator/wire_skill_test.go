package locator

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/KNIRV/KNIRV_NETWORK/KNIRVGRAPH/internal/protocol/proto"

	"google.golang.org/protobuf/types/known/structpb"
	"google.golang.org/protobuf/types/known/timestamppb"
)

func wireJSON(t *testing.T, v interface{}) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	return string(b)
}

// T-576 step 3: the legacy graph SkillNode is gone, so the GET /skills bytes are
// pinned by literal goldens. These equal the bytes the legacy struct emitted.

var goldenFullWire = `{"id":"skill-1","skill_type":"debug","capabilities":["fix_null","retry"],"requirements":{"creator":"agent-a","resolves_errors":["err-1"]},"performance":{"success_rate":0.75,"average_latency":12.5,"total_invocations":4,"last_updated":"2026-12-01T12:00:00Z"},"validation":{"is_validated":true,"validated_by":["val-1"],"validation_score":0.9,"last_validated":"2026-12-01T12:00:00Z"},"timestamp":"2026-12-01T12:00:00Z"}`

func fullSkillProto(t *testing.T) *proto.SkillNode {
	t.Helper()
	ts := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	req, err := structpb.NewStruct(map[string]interface{}{"creator": "agent-a", "resolves_errors": []interface{}{"err-1"}})
	if err != nil {
		t.Fatalf("requirements: %v", err)
	}
	return &proto.SkillNode{
		Id:           "skill-1",
		SkillType:    "debug",
		Capabilities: []string{"fix_null", "retry"},
		Requirements: req,
		RuntimePerformance: &proto.RuntimePerformanceMetrics{
			SuccessRate: 0.75, AverageLatency: 12.5, TotalInvocations: 4, LastUpdated: timestamppb.New(ts),
		},
		Validation: &proto.SkillValidationStatus{
			IsValidated: true, ValidatedBy: []string{"val-1"}, ValidationScore: 0.9, LastValidated: timestamppb.New(ts),
		},
		Timestamp: timestamppb.New(ts),
	}
}

func TestSkillWire_GoldenFull(t *testing.T) {
	if got := wireJSON(t, SkillWireFromProto(fullSkillProto(t))); got != goldenFullWire {
		t.Fatalf("golden mismatch\n want: %s\n  got: %s", goldenFullWire, got)
	}
}

// Q3 A (OQ-1142): missing lists encode [], missing objects encode null.
func TestSkillWire_GoldenAbsentOptionals(t *testing.T) {
	ts := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	n := &proto.SkillNode{Id: "skill-2", SkillType: "x", Timestamp: timestamppb.New(ts)}
	const want = `{"id":"skill-2","skill_type":"x","capabilities":[],"requirements":null,"performance":null,"validation":null,"timestamp":"2026-12-01T12:00:00Z"}`
	if got := wireJSON(t, SkillWireFromProto(n)); got != want {
		t.Fatalf("absent-optionals drift\n want: %s\n  got: %s", want, got)
	}
}

// Empty (set, non-nil) requirements encode {}; zero metrics and unset times
// encode the zero time, as the legacy struct did.
func TestSkillWire_GoldenZeroMetrics(t *testing.T) {
	n := &proto.SkillNode{
		Id: "skill-3", SkillType: "y", Requirements: &structpb.Struct{},
		RuntimePerformance: &proto.RuntimePerformanceMetrics{},
		Validation:         &proto.SkillValidationStatus{},
	}
	const want = `{"id":"skill-3","skill_type":"y","capabilities":[],"requirements":{},"performance":{"success_rate":0,"average_latency":0,"total_invocations":0,"last_updated":"0001-01-01T00:00:00Z"},"validation":{"is_validated":false,"validated_by":[],"validation_score":0,"last_validated":"0001-01-01T00:00:00Z"},"timestamp":"0001-01-01T00:00:00Z"}`
	if got := wireJSON(t, SkillWireFromProto(n)); got != want {
		t.Fatalf("zero-metrics drift\n want: %s\n  got: %s", want, got)
	}
}

// A node the store creates (newSkillNode) keeps the wire's object and [] shapes.
func TestSkillWire_StoredNodeShape(t *testing.T) {
	n, err := newSkillNode("skill-4", "z", []string{"c"}, nil)
	if err != nil {
		t.Fatalf("newSkillNode: %v", err)
	}
	raw := wireJSON(t, SkillWireFromProto(n))
	for _, frag := range []string{`"requirements":null`, `"validated_by":[]`, `"performance":{`, `"validation":{`} {
		if !strings.Contains(raw, frag) {
			t.Fatalf("stored node wire missing %s: %s", frag, raw)
		}
	}
}

func TestSkillWireFromProto_NilSafe(t *testing.T) {
	if SkillWireFromProto(nil) != nil {
		t.Fatal("nil node must yield nil wire")
	}
	got := wireJSON(t, SkillWireFromProto(&proto.SkillNode{Id: "s"}))
	want := `{"id":"s","skill_type":"","capabilities":[],"requirements":null,"performance":null,"validation":null,"timestamp":"0001-01-01T00:00:00Z"}`
	if got != want {
		t.Fatalf("nil-field wire\n want: %s\n  got: %s", want, got)
	}
}
