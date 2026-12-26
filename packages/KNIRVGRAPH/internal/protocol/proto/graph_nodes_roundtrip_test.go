package proto

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/encoding/protojson"
	gproto "google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/known/structpb"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// describeField renders a field as "<kind>" with list/map/message/enum detail,
// so the table below pins name, number and type of every new field.
func describeField(fd protoreflect.FieldDescriptor) string {
	if fd.IsMap() {
		return fmt.Sprintf("map<%s,%s>", fd.MapKey().Kind(), fd.MapValue().Kind())
	}
	base := fd.Kind().String()
	switch fd.Kind() {
	case protoreflect.MessageKind:
		base = "msg:" + string(fd.Message().Name())
	case protoreflect.EnumKind:
		base = "enum:" + string(fd.Enum().Name())
	}
	if fd.IsList() {
		return "[]" + base
	}
	return base
}

// wantFields: message -> "name:number:kind" per field. Source of truth is the
// validated DVE-D3-3 draft (shared-proto/graph/v1/graph.proto, additive block).
var wantFields = map[string][]string{
	"LoRAAdapterPointer": {"adapter_id:1:string", "ipfs_cid:2:string", "cmu:3:string",
		"base_model_ref:4:string", "rank:5:int32", "alpha:6:double",
		"target_modules:7:[]string", "created_at:8:int64"},
	"MCPServerPointer": {"server_id:1:string", "endpoint_uri:2:string", "cmu:3:string",
		"protocol_version:4:string", "capabilities:5:[]string", "auth_method:6:string",
		"metadata_cid:7:string", "created_at:8:int64"},
	"InferenceNFTPointer": {"token_id:1:string", "contract_address:2:string", "cmu:3:string",
		"metadata_uri:4:string", "provenance_chain:5:[]string", "license_terms:6:string",
		"created_at:7:int64"},
	"RoyaltyStructure": {"origin_nim_share:1:uint32", "network_share:2:uint32",
		"dependency_shares:3:map<string,uint32>"},
	"OwnershipRecord": {"current_owner:1:string", "history:2:[]msg:OwnershipEntry"},
	"OwnershipEntry":  {"owner:1:string", "acquired:2:int64", "price_nrn:3:uint64"},
	"NoveltyScore": {"score:1:double", "similar_ideas:2:uint64", "uniqueness:3:double",
		"assessment_by:4:string", "assessed_at:5:int64"},
	"SkillPerformance": {"accuracy:1:double", "precision:2:double", "recall:3:double",
		"f1_score:4:double", "test_cases_run:5:uint64", "test_cases_pass:6:uint64",
		"avg_response_time:7:int64"},
	"AccessControlPolicy": {"allowed_addresses:1:[]string", "required_nrn:2:uint64",
		"rate_limit:3:uint64"},
	"RuntimePerformanceMetrics": {"success_rate:1:double", "average_latency:2:double",
		"total_invocations:3:int64", "last_updated:4:msg:Timestamp"},
	"SkillValidationStatus": {"is_validated:1:bool", "validated_by:2:[]string",
		"validation_score:3:double", "last_validated:4:msg:Timestamp"},
	"SkillNode": {"id:1:string", "skill_type:2:string", "name:3:string",
		"error_node_id:4:string", "lora_pointer:5:msg:LoRAAdapterPointer",
		"validation_proof:6:string", "performance:7:msg:SkillPerformance",
		"miner_address:8:string", "nrn_reward:9:uint64", "created_at:10:int64",
		"capabilities:11:[]string", "requirements:12:msg:Struct",
		"validation:13:msg:SkillValidationStatus", "timestamp:14:msg:Timestamp",
		"runtime_performance:15:msg:RuntimePerformanceMetrics"},
	"CapabilityNode": {"id:1:string", "context_node_id:2:string",
		"mcp_pointer:3:msg:MCPServerPointer", "capability_type:4:enum:CapabilityType",
		"access_control:5:msg:AccessControlPolicy", "minter_address:6:string",
		"nrn_cost:7:uint64", "created_at:8:int64"},
	"PropertyNode": {"id:1:string", "idea_node_id:2:string",
		"nft_pointer:3:msg:InferenceNFTPointer", "ip_type:4:enum:IPType",
		"ownership:5:msg:OwnershipRecord", "royalties:6:msg:RoyaltyStructure",
		"maker_address:7:string", "created_at:8:int64"},
	"IdeaNode": {"id:1:string", "idea_type:2:string", "content_hash:3:string",
		"origin_nim:4:string", "novelty:5:msg:NoveltyScore", "dependencies:6:[]string",
		"created_at:7:int64", "description:8:string", "feasibility_data:9:msg:Struct",
		"timestamp:10:msg:Timestamp", "status:11:string",
		"owner_cortex_id:12:string", "repo_path:13:string", "visibility:14:string",
		"symbols:15:[]string", "similar_idea_ids:16:[]string", "project_links:17:[]msg:ProjectLink",
		"captured_by_stem_id:18:string", "repo_id:19:string"},
	"ContextCapabilitySource": {"id:1:string", "context_type:2:string",
		"description:3:string", "schema:4:msg:Struct", "location_hints:5:[]string",
		"gas_fee_nrn:6:uint64", "timestamp:7:msg:Timestamp", "status:8:string"},
	"MiningContextNode": {"id:1:string", "context_type:2:string",
		"pattern_signature:3:string", "usage_frequency:4:uint64",
		"required_resources:5:[]string", "metadata:6:msg:Struct", "created_at:7:int64"},
}

func newMessageByName(name string) gproto.Message {
	switch name {
	case "LoRAAdapterPointer":
		return &LoRAAdapterPointer{}
	case "MCPServerPointer":
		return &MCPServerPointer{}
	case "InferenceNFTPointer":
		return &InferenceNFTPointer{}
	case "RoyaltyStructure":
		return &RoyaltyStructure{}
	case "OwnershipRecord":
		return &OwnershipRecord{}
	case "OwnershipEntry":
		return &OwnershipEntry{}
	case "NoveltyScore":
		return &NoveltyScore{}
	case "SkillPerformance":
		return &SkillPerformance{}
	case "AccessControlPolicy":
		return &AccessControlPolicy{}
	case "RuntimePerformanceMetrics":
		return &RuntimePerformanceMetrics{}
	case "SkillValidationStatus":
		return &SkillValidationStatus{}
	case "SkillNode":
		return &SkillNode{}
	case "CapabilityNode":
		return &CapabilityNode{}
	case "PropertyNode":
		return &PropertyNode{}
	case "IdeaNode":
		return &IdeaNode{}
	case "ContextCapabilitySource":
		return &ContextCapabilitySource{}
	case "MiningContextNode":
		return &MiningContextNode{}
	}
	return nil
}

// TestNewNodeMessagesDescriptorTable pins the number, name and type of every
// field of every new message. A renumber or retype of the proto fails here.
func TestNewNodeMessagesDescriptorTable(t *testing.T) {
	if len(wantFields) != 17 {
		t.Fatalf("expected 17 new messages in table, got %d", len(wantFields))
	}
	for name, spec := range wantFields {
		msg := newMessageByName(name)
		if msg == nil {
			t.Fatalf("no constructor for %s", name)
		}
		md := msg.ProtoReflect().Descriptor()
		if got, want := md.Fields().Len(), len(spec); got != want {
			t.Errorf("%s: field count %d, want %d", name, got, want)
		}
		for _, entry := range spec {
			parts := strings.SplitN(entry, ":", 3)
			if len(parts) != 3 {
				t.Fatalf("bad spec entry %q", entry)
			}
			var num int
			if _, err := fmt.Sscanf(parts[1], "%d", &num); err != nil {
				t.Fatalf("bad number in %q: %v", entry, err)
			}
			fd := md.Fields().ByNumber(protoreflect.FieldNumber(num))
			if fd == nil {
				t.Errorf("%s: no field number %d (want %s)", name, num, parts[0])
				continue
			}
			if string(fd.Name()) != parts[0] {
				t.Errorf("%s #%d: name %q, want %q", name, num, fd.Name(), parts[0])
			}
			if got := describeField(fd); got != parts[2] {
				t.Errorf("%s.%s: type %q, want %q", name, parts[0], got, parts[2])
			}
		}
	}
}

func fullLoRA() *LoRAAdapterPointer {
	return &LoRAAdapterPointer{AdapterId: "a1", IpfsCid: "bafy", Cmu: "knirv://network/adapter_x",
		BaseModelRef: "base", Rank: 16, Alpha: 32.5, TargetModules: []string{"q", "v"}, CreatedAt: 1700000000}
}

func fullNode(seed int64) map[string]gproto.Message {
	ts := timestamppb.New(time.Unix(1700000000+seed, 0))
	st, _ := structpb.NewStruct(map[string]any{"k": "v", "n": float64(seed)})
	return map[string]gproto.Message{
		"LoRAAdapterPointer": fullLoRA(),
		"MCPServerPointer": &MCPServerPointer{ServerId: "s", EndpointUri: "https://x", Cmu: "knirv://network/mcp_y",
			ProtocolVersion: "1", Capabilities: []string{"tool"}, AuthMethod: "oauth", MetadataCid: "c", CreatedAt: 3},
		"InferenceNFTPointer": &InferenceNFTPointer{TokenId: "7", ContractAddress: "0xabc", Cmu: "knirv://network/nft_z",
			MetadataUri: "ipfs://m", ProvenanceChain: []string{"p1", "p2"}, LicenseTerms: "MIT", CreatedAt: 4},
		"RoyaltyStructure": &RoyaltyStructure{OriginNimShare: 10, NetworkShare: 5,
			DependencyShares: map[string]uint32{"dep1": 20, "dep2": 15}},
		"OwnershipRecord": &OwnershipRecord{CurrentOwner: "alice", History: []*OwnershipEntry{
			{Owner: "bob", Acquired: 5, PriceNrn: 100}, {Owner: "alice", Acquired: 6, PriceNrn: 250}}},
		"OwnershipEntry": &OwnershipEntry{Owner: "carol", Acquired: 9, PriceNrn: 1},
		"NoveltyScore": &NoveltyScore{Score: 0.75, SimilarIdeas: 3, Uniqueness: 0.25,
			AssessmentBy: "assessor", AssessedAt: 8},
		"SkillPerformance": &SkillPerformance{Accuracy: 0.9, Precision: 0.8, Recall: 0.7, F1Score: 0.75,
			TestCasesRun: 40, TestCasesPass: 36, AvgResponseTime: 120},
		"AccessControlPolicy": &AccessControlPolicy{AllowedAddresses: []string{"0x1"}, RequiredNrn: 9, RateLimit: 60},
		"RuntimePerformanceMetrics": &RuntimePerformanceMetrics{SuccessRate: 0.5, AverageLatency: 12.5,
			TotalInvocations: 99, LastUpdated: ts},
		"SkillValidationStatus": &SkillValidationStatus{IsValidated: true, ValidatedBy: []string{"v1"},
			ValidationScore: 0.99, LastValidated: ts},
		"SkillNode": &SkillNode{Id: "sk", SkillType: "tool", Name: "n", ErrorNodeId: "e", LoraPointer: fullLoRA(),
			ValidationProof: "proof", Performance: &SkillPerformance{Accuracy: 1},
			MinerAddress: "0xm", NrnReward: 11, CreatedAt: 12, Capabilities: []string{"c"}, Requirements: st,
			Validation: &SkillValidationStatus{IsValidated: false}, Timestamp: ts,
			RuntimePerformance: &RuntimePerformanceMetrics{TotalInvocations: 2}},
		"CapabilityNode": &CapabilityNode{Id: "cap", ContextNodeId: "ctx", McpPointer: &MCPServerPointer{ServerId: "s2"},
			CapabilityType: CapabilityType_CAPABILITY_TYPE_MEMORY_SERVICE,
			AccessControl:  &AccessControlPolicy{RequiredNrn: 1}, MinterAddress: "0xmint", NrnCost: 2, CreatedAt: 3},
		"PropertyNode": &PropertyNode{Id: "prop", IdeaNodeId: "idea", NftPointer: &InferenceNFTPointer{TokenId: "t"},
			IpType: IPType_IP_TYPE_TRADE_SECRET, Ownership: &OwnershipRecord{CurrentOwner: "o"},
			Royalties: &RoyaltyStructure{NetworkShare: 1}, MakerAddress: "0xmaker", CreatedAt: 4},
		"IdeaNode": &IdeaNode{Id: "idn", IdeaType: "hypothesis", ContentHash: "h", OriginNim: "nim",
			Novelty: &NoveltyScore{Score: 0.1}, Dependencies: []string{"d1"}, CreatedAt: 5,
			Description: "desc", FeasibilityData: st, Timestamp: ts, Status: "pending"},
		"ContextCapabilitySource": &ContextCapabilitySource{Id: "ccs", ContextType: "mcp_server", Description: "d",
			Schema: st, LocationHints: []string{"h1"}, GasFeeNrn: 6, Timestamp: ts, Status: "pending"},
		"MiningContextNode": &MiningContextNode{Id: "mcn", ContextType: "tool_use", PatternSignature: "sig",
			UsageFrequency: 7, RequiredResources: []string{"r"}, Metadata: st, CreatedAt: 8},
	}
}

// TestNewNodeMessagesRoundTrip fills every field of every new message and checks
// binary and protojson (proto names) round trips with proto.Equal.
func TestNewNodeMessagesRoundTrip(t *testing.T) {
	for name, msg := range fullNode(1) {
		// binary
		bin, err := gproto.Marshal(msg)
		if err != nil {
			t.Fatalf("%s: marshal: %v", name, err)
		}
		back := newMessageByName(name)
		if err := gproto.Unmarshal(bin, back); err != nil {
			t.Fatalf("%s: unmarshal: %v", name, err)
		}
		if !gproto.Equal(msg, back) {
			t.Errorf("%s: binary round trip not equal", name)
		}
		// protojson with proto names
		js, err := protojsonMarshal(msg)
		if err != nil {
			t.Fatalf("%s: protojson marshal: %v", name, err)
		}
		back2 := newMessageByName(name)
		if err := protojsonUnmarshal(js, back2); err != nil {
			t.Fatalf("%s: protojson unmarshal: %v (json=%s)", name, err, js)
		}
		if !gproto.Equal(msg, back2) {
			t.Errorf("%s: protojson round trip not equal (json=%s)", name, js)
		}
	}
}

func protojsonMarshal(m gproto.Message) ([]byte, error) {
	return protojson.MarshalOptions{UseProtoNames: true}.Marshal(m)
}

func protojsonUnmarshal(b []byte, m gproto.Message) error {
	return protojson.Unmarshal(b, m)
}
