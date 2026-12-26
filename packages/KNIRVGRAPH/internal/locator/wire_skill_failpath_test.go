package locator

// T-576 failure-path tests for the GET /skills wire DTO (SkillWire), rev3.
// Rev3 decisions: OQ-1142 Q1 A (timestamps encode as UTC "Z"), Q3 A (empty
// lists encode []), and the >2^53 rule (refused with ErrInexactRequirement,
// which createSkill maps to 400; it is never silently rounded).

import (
	"encoding/json"
	"errors"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/KNIRV/KNIRV_NETWORK/KNIRVGRAPH/internal/protocol/proto"

	gproto "google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/structpb"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// roundTripProto serialises and parses a proto SkillNode, as the store would.
func roundTripProto(t *testing.T, n *proto.SkillNode) *proto.SkillNode {
	t.Helper()
	b, err := gproto.Marshal(n)
	if err != nil {
		t.Fatalf("proto marshal: %v", err)
	}
	out := &proto.SkillNode{}
	if err := gproto.Unmarshal(b, out); err != nil {
		t.Fatalf("proto unmarshal: %v", err)
	}
	return out
}

// Test 1: empty (set) lists and objects keep "[]" / "{}" after a real proto
// round trip. Proto drops empty repeated fields; a set empty message survives.
func TestSkillWire_ProtoRoundTripKeepsEmptyArrays(t *testing.T) {
	ts := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	n := &proto.SkillNode{
		Id: "skill-3", SkillType: "y", Capabilities: []string{},
		Requirements:       &structpb.Struct{},
		RuntimePerformance: &proto.RuntimePerformanceMetrics{LastUpdated: timestamppb.New(ts)},
		Validation:         &proto.SkillValidationStatus{ValidatedBy: []string{}, LastValidated: timestamppb.New(ts)},
		Timestamp:          timestamppb.New(ts),
	}
	const want = `{"id":"skill-3","skill_type":"y","capabilities":[],"requirements":{},"performance":{"success_rate":0,"average_latency":0,"total_invocations":0,"last_updated":"2026-12-01T12:00:00Z"},"validation":{"is_validated":false,"validated_by":[],"validation_score":0,"last_validated":"2026-12-01T12:00:00Z"},"timestamp":"2026-12-01T12:00:00Z"}`
	got := wireJSON(t, SkillWireFromProto(roundTripProto(t, n)))
	if got != want {
		t.Fatalf("empty-array drift after proto round trip\n want: %s\n  got: %s", want, got)
	}
}

// Test 2 (OQ-1142 Q1 A): a non-UTC instant encodes as the same instant in UTC "Z".
func TestSkillWire_NonUTCTimestampEncodesUTC(t *testing.T) {
	ist := time.FixedZone("IST", 5*3600+30*60)
	ts := time.Date(2026, 12, 1, 17, 30, 0, 0, ist)
	n := &proto.SkillNode{Id: "skill-4", SkillType: "x", Timestamp: timestamppb.New(ts)}
	const want = `{"id":"skill-4","skill_type":"x","capabilities":[],"requirements":null,"performance":null,"validation":null,"timestamp":"2026-12-01T12:00:00Z"}`
	if got := wireJSON(t, SkillWireFromProto(roundTripProto(t, n))); got != want {
		t.Fatalf("timezone drift\n want: %s\n  got: %s", want, got)
	}
}

// Test 3 (>2^53 rule): integers above 2^53 are refused, never rounded. Exactly
// 2^53 is still accepted and stored exactly.
func TestSkillWire_LargeIntegerRequirementRefused(t *testing.T) {
	for _, tc := range []struct {
		name string
		v    interface{}
	}{
		{"int64 above 2^53", int64(9007199254740993)},
		{"json.Number above 2^53", json.Number("9007199254740993")},
		{"negative above 2^53", json.Number("-9007199254740993")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := skillRequirementsStruct(map[string]interface{}{"nonce": tc.v})
			if !errors.Is(err, ErrInexactRequirement) {
				t.Fatalf("want ErrInexactRequirement, got %v", err)
			}
		})
	}

	nrv := NewLocatorSystem("test-peer", nil)
	if _, err := nrv.CreateSkillNode("debug", []string{"c"}, map[string]interface{}{"nonce": int64(9007199254740993)}); !errors.Is(err, ErrInexactRequirement) {
		t.Fatalf("store must refuse inexact integer, got %v", err)
	}

	st, err := skillRequirementsStruct(map[string]interface{}{"nonce": json.Number("9007199254740992")})
	if err != nil {
		t.Fatalf("2^53 must be accepted: %v", err)
	}
	if got := st.AsMap()["nonce"]; got != float64(9007199254740992) {
		t.Fatalf("2^53 not exact: %v", got)
	}
}

// Test 4 (privacy / chain-only fields): chain-only values set on the proto must
// not appear on the wire, neither as keys nor as values.
func TestSkillWire_ChainOnlyFieldsDoNotLeak(t *testing.T) {
	n := &proto.SkillNode{
		Id:              "skill-6",
		SkillType:       "debug",
		Name:            "chain-name",
		ErrorNodeId:     "err-secret-ref",
		ValidationProof: "proof-blob",
		MinerAddress:    "miner-addr",
		LoraPointer:     &proto.LoRAAdapterPointer{},
	}
	raw := wireJSON(t, SkillWireFromProto(roundTripProto(t, n)))
	for _, secret := range []string{"chain-name", "err-secret-ref", "proof-blob", "miner-addr"} {
		if strings.Contains(raw, secret) {
			t.Fatalf("chain-only value %q leaked to wire: %s", secret, raw)
		}
	}
	var m map[string]interface{}
	if err := json.Unmarshal([]byte(raw), &m); err != nil {
		t.Fatalf("unmarshal wire: %v", err)
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	want := []string{"capabilities", "id", "performance", "requirements", "skill_type", "timestamp", "validation"}
	if !reflect.DeepEqual(keys, want) {
		t.Fatalf("wire key set\n want: %v\n  got: %v\n json: %s", want, keys, raw)
	}
}
