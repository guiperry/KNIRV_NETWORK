package graph

import (
	"strings"
	"testing"

	"google.golang.org/protobuf/encoding/protojson"
	gproto "google.golang.org/protobuf/proto"

	pb "KNIRVCHAIN/internal/protocol/proto"
)

func TestErrorNodeFixtureSetsAll27Fields(t *testing.T) {
	n := fullErrorNode(t)
	fields := n.ProtoReflect().Descriptor().Fields()
	if fields.Len() != 28 {
		t.Fatalf("ErrorNode has %d fields, want 28", fields.Len())
	}
	m := n.ProtoReflect()
	for i := 0; i < fields.Len(); i++ {
		fd := fields.Get(i)
		if !m.Has(fd) {
			t.Errorf("fixture leaves field %s (%d) unset", fd.Name(), fd.Number())
		}
	}
}

// The D3 exit test: a fully populated 28-field node (27 + resolved_by_skill, D5a-2) must survive store and read unchanged.
func TestStoreRoundTripsAll27Fields(t *testing.T) {
	ns, _ := newTestStore(nil)
	want := fullErrorNode(t)

	if err := ns.StoreErrorNode(want); err != nil {
		t.Fatalf("StoreErrorNode: %v", err)
	}
	got, err := ns.GetErrorNode(want.GetId())
	if err != nil {
		t.Fatalf("GetErrorNode: %v", err)
	}
	if !gproto.Equal(want, got) {
		t.Fatalf("round trip changed the node:\n got  %v\n want %v", got, want)
	}
	wantDigest, _ := ErrorNodeDigest(want)
	gotDigest, _ := ErrorNodeDigest(got)
	if wantDigest != gotDigest {
		t.Fatalf("digest changed across round trip")
	}
}

func TestStoreUsesStrictProtoJSONWithProtoNames(t *testing.T) {
	ns, kv := newTestStore(nil)
	if err := ns.StoreErrorNode(fullErrorNode(t)); err != nil {
		t.Fatalf("StoreErrorNode: %v", err)
	}
	raw := kv.snapshot()["error_node:err-full-1"]
	for _, want := range []string{`"error_type"`, `"failure_count":"12"`, `"created_at":"1700000000"`} {
		if !strings.Contains(raw, want) {
			t.Errorf("stored row missing %s; row = %s", want, raw)
		}
	}
	if strings.Contains(raw, "errorType") {
		t.Errorf("stored row uses camelCase names; row = %s", raw)
	}
}

func TestStoreEmptyStatusIsStoredAsOpen(t *testing.T) {
	ns, kv := newTestStore(nil)
	n := &pb.ErrorNode{Id: "err-empty", ErrorType: "runtime"}
	if err := ns.StoreErrorNode(n); err != nil {
		t.Fatalf("StoreErrorNode: %v", err)
	}
	if n.GetStatus() != "" {
		t.Fatalf("StoreErrorNode modified the caller's node")
	}
	got, err := ns.GetErrorNode("err-empty")
	if err != nil {
		t.Fatalf("GetErrorNode: %v", err)
	}
	if got.GetStatus() != ErrorNodeStatusOpen {
		t.Fatalf("status = %q, want %q", got.GetStatus(), ErrorNodeStatusOpen)
	}
	if !strings.Contains(kv.snapshot()["error_node:err-empty"], `"status":"Open"`) {
		t.Fatalf("stored row does not carry Open")
	}
}

func TestStoreRejectsUnknownStatusWithoutWriting(t *testing.T) {
	for _, status := range []string{"open", "Bogus", " Open"} {
		ns, kv := newTestStore(nil)
		before := kv.putCount()
		n := &pb.ErrorNode{Id: "err-bad", Status: status}
		if err := ns.StoreErrorNode(n); err == nil {
			t.Errorf("status %q: StoreErrorNode accepted it", status)
		}
		if kv.putCount() != before {
			t.Errorf("status %q: a row was written before the rejection", status)
		}
	}
}

// The skill miner writes an error node back with a new status (skill_mining.go:385-386).
func TestStatusWriteBackRoundTrips(t *testing.T) {
	chroma := &fakeChroma{}
	ns, _ := newTestStore(chroma)
	n := fullErrorNode(t)
	n.Status = ErrorNodeStatusOpen
	if err := ns.StoreErrorNode(n); err != nil {
		t.Fatalf("store: %v", err)
	}
	got, err := ns.GetErrorNode(n.GetId())
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	got.Status = ErrorNodeStatusResolved
	if err := ns.StoreErrorNode(got); err != nil {
		t.Fatalf("write-back: %v", err)
	}
	again, err := ns.GetErrorNode(n.GetId())
	if err != nil {
		t.Fatalf("get after write-back: %v", err)
	}
	if again.GetStatus() != ErrorNodeStatusResolved {
		t.Fatalf("status after write-back = %q, want Resolved", again.GetStatus())
	}
	if chroma.callCount() != 2 {
		t.Fatalf("chroma calls = %d, want 2", chroma.callCount())
	}
}

func TestStoreRejectsNilAndEmptyID(t *testing.T) {
	ns, kv := newTestStore(nil)
	if err := ns.StoreErrorNode(nil); err == nil {
		t.Error("nil node accepted")
	}
	if err := ns.StoreErrorNode(&pb.ErrorNode{ErrorType: "x"}); err == nil {
		t.Error("empty id accepted")
	}
	if kv.putCount() != 0 {
		t.Error("a row was written for an invalid node")
	}
}

func TestStrictReadRejectsUnknownField(t *testing.T) {
	ns, kv := newTestStore(nil)
	seedRaw(t, kv, "err-x", `{"id":"err-x","error_type":"runtime","status":"Open","not_a_field":1}`)
	if _, err := ns.GetErrorNode("err-x"); err == nil {
		t.Fatal("GetErrorNode accepted a row with an unknown field")
	}
}

func TestGetRejectsUnknownStatusInRow(t *testing.T) {
	ns, kv := newTestStore(nil)
	seedRaw(t, kv, "err-y", `{"id":"err-y","status":"Bogus"}`)
	if _, err := ns.GetErrorNode("err-y"); err == nil {
		t.Fatal("GetErrorNode accepted an unknown status")
	}
}

func TestGetRejectsKeyIDMismatch(t *testing.T) {
	ns, kv := newTestStore(nil)
	seedRaw(t, kv, "err-z", `{"id":"someone-else","status":"Open"}`)
	if _, err := ns.GetErrorNode("err-z"); err == nil {
		t.Fatal("GetErrorNode accepted a row whose id differs from its key")
	}
}

// Q-h: protojson text is not a stable identity. The canonical digest is.
func TestCanonicalDigestEqualForLogicallyEqualNodes(t *testing.T) {
	a := fullErrorNode(t)
	b := gproto.Clone(a).(*pb.ErrorNode)
	// Rebuild the context with its keys inserted in a different order.
	b.Context = mustStruct(t, map[string]interface{}{
		"nested":   map[string]interface{}{"a": 1.5},
		"flags":    []interface{}{true, "x"},
		"attempts": 3.0,
		"host":     "example.com",
	})
	if !gproto.Equal(a, b) {
		t.Fatal("test setup: nodes are not logically equal")
	}

	want, err := ErrorNodeDigest(a)
	if err != nil {
		t.Fatalf("digest: %v", err)
	}
	for i := 0; i < 25; i++ {
		got, err := ErrorNodeDigest(b)
		if err != nil {
			t.Fatalf("digest: %v", err)
		}
		if got != want {
			t.Fatalf("iteration %d: digest of equal node differs", i)
		}
	}

	// The two protojson name modes produce different text for the same node.
	snake, _ := protojson.MarshalOptions{UseProtoNames: true}.Marshal(a)
	camel, _ := protojson.MarshalOptions{UseProtoNames: false}.Marshal(a)
	if string(snake) == string(camel) {
		t.Fatal("expected protojson text to differ between name modes")
	}
}

func TestChromaMetadataMirrorsSemanticFields(t *testing.T) {
	chroma := &fakeChroma{}
	ns, _ := newTestStore(chroma)
	n := fullErrorNode(t)
	if err := ns.StoreErrorNode(n); err != nil {
		t.Fatalf("store: %v", err)
	}
	if len(chroma.docs) != 1 {
		t.Fatalf("chroma docs = %d, want 1", len(chroma.docs))
	}
	doc := chroma.docs[0]
	if doc.ID != n.GetId() {
		t.Errorf("doc id = %q", doc.ID)
	}
	if !strings.HasPrefix(doc.Content, "Error Type: runtime, Signature: sig-1, Model: llama-3-8b, Context: map[") {
		t.Errorf("content = %q", doc.Content)
	}
	wantKeys := map[string]bool{"type": true, "error_type": true, "model_origin": true, "failure_count": true, "created_at": true, "status": true}
	if len(doc.Metadata) != len(wantKeys) {
		t.Fatalf("metadata keys = %v", doc.Metadata)
	}
	for k := range wantKeys {
		if _, ok := doc.Metadata[k]; !ok {
			t.Errorf("metadata missing %q", k)
		}
	}
	if doc.Metadata["failure_count"] != uint64(12) {
		t.Errorf("failure_count metadata = %#v, want uint64(12)", doc.Metadata["failure_count"])
	}
	if doc.Metadata["created_at"] != int64(1700000000) {
		t.Errorf("created_at metadata = %#v", doc.Metadata["created_at"])
	}
	if doc.Metadata["status"] != ErrorNodeStatusInProgress {
		t.Errorf("status metadata = %#v", doc.Metadata["status"])
	}
}

func TestEffectiveStatusPolicy(t *testing.T) {
	cases := map[string]string{
		"":           ErrorNodeStatusOpen,
		"Open":       ErrorNodeStatusOpen,
		"InProgress": ErrorNodeStatusInProgress,
		"Resolved":   ErrorNodeStatusResolved,
		"Validated":  ErrorNodeStatusValidated,
		"Rejected":   ErrorNodeStatusRejected,
	}
	for in, want := range cases {
		got, err := EffectiveErrorNodeStatus(in)
		if err != nil || got != want {
			t.Errorf("EffectiveErrorNodeStatus(%q) = (%q, %v), want (%q, nil)", in, got, err, want)
		}
	}
	for _, bad := range []string{"open", "OPEN", "Bogus", "invalid", " Resolved"} {
		if _, err := EffectiveErrorNodeStatus(bad); err == nil {
			t.Errorf("EffectiveErrorNodeStatus(%q) accepted an unknown status", bad)
		}
	}
}

// Read-side policy: a stored "" status reads as Open, while the raw value
// stays "" for the mining gate. Kills mutant decode_no_status_normalise.
func TestGetErrorNodeNormalisesStoredEmptyStatusToOpen(t *testing.T) {
	ns, kv := newTestStore(nil)
	seedRaw(t, kv, "legacy-empty", `{"id":"legacy-empty","error_type":"runtime"}`)

	n, err := ns.GetErrorNode("legacy-empty")
	if err != nil {
		t.Fatalf("GetErrorNode: %v", err)
	}
	if n.GetStatus() != ErrorNodeStatusOpen {
		t.Fatalf("read status = %q, want Open", n.GetStatus())
	}
	raw, err := ns.ErrorNodeRawStatus("legacy-empty")
	if err != nil {
		t.Fatalf("ErrorNodeRawStatus: %v", err)
	}
	if raw != "" {
		t.Fatalf("raw status = %q, want empty (unmigrated)", raw)
	}
}

func TestErrorNodeRawStatusReturnsStoredValue(t *testing.T) {
	ns, _ := newTestStore(nil)
	n := fullErrorNode(t) // status InProgress
	if err := ns.StoreErrorNode(n); err != nil {
		t.Fatal(err)
	}
	raw, err := ns.ErrorNodeRawStatus(n.GetId())
	if err != nil || raw != ErrorNodeStatusInProgress {
		t.Fatalf("raw = %q, %v; want InProgress", raw, err)
	}
	if _, err := ns.ErrorNodeRawStatus("missing"); err == nil {
		t.Fatal("raw status of a missing node returned no error")
	}
}

func TestErrorNodeRawStatusRejectsUnknownStatusRow(t *testing.T) {
	ns, kv := newTestStore(nil)
	seedRaw(t, kv, "bogus", `{"id":"bogus","status":"Bogus"}`)
	if _, err := ns.ErrorNodeRawStatus("bogus"); err == nil {
		t.Fatal("raw status of an unknown-status row returned no error")
	}
}

// The mining gate's eligibility rule, on the raw stored value. Kills mutant empty_status_gate_flipped.
func TestRawErrorNodeStatusEligibility(t *testing.T) {
	cases := map[string]bool{
		"":                        false, // unmigrated: not eligible (pre-D3b behaviour)
		ErrorNodeStatusOpen:       true,
		ErrorNodeStatusInProgress: true,
		ErrorNodeStatusResolved:   false,
		ErrorNodeStatusValidated:  false,
		ErrorNodeStatusRejected:   false,
		"open":                    false,
		"Bogus":                   false,
	}
	for raw, want := range cases {
		if got := RawErrorNodeStatusEligible(raw); got != want {
			t.Errorf("RawErrorNodeStatusEligible(%q) = %v, want %v", raw, got, want)
		}
	}
}

// ScanErrorNodes must count every undecodable row, not skip it silently (finding F4).
func TestScanErrorNodesCountsUndecodableRows(t *testing.T) {
	ns, kv := newTestStore(nil)
	if err := ns.StoreErrorNode(fullErrorNode(t)); err != nil {
		t.Fatal(err)
	}
	seedRaw(t, kv, "corrupt-json", `{not json`)
	seedRaw(t, kv, "bad-status", `{"id":"bad-status","status":"Bogus"}`)

	nodes, skipped, err := ns.ScanErrorNodes()
	if err != nil {
		t.Fatalf("ScanErrorNodes: %v", err)
	}
	if len(nodes) != 1 || nodes[0].GetId() != "err-full-1" {
		t.Fatalf("decoded nodes = %d, want the one good row", len(nodes))
	}
	if len(skipped) != 2 {
		t.Fatalf("skipped = %d, want 2 (corrupt and bad status)", len(skipped))
	}
	seen := map[string]bool{}
	for _, s := range skipped {
		if s.Err == nil {
			t.Errorf("skip %s has nil error", s.ID)
		}
		seen[s.ID] = true
	}
	if !seen["corrupt-json"] || !seen["bad-status"] {
		t.Fatalf("skipped ids = %v", seen)
	}
}

// A nil context must survive encode, decode and the validation accessors without a panic.
func TestNilContextNodeRoundTripAndAccessors(t *testing.T) {
	n := fullErrorNode(t)
	n.Context = nil
	data, _, err := EncodeErrorNode(n)
	if err != nil {
		t.Fatalf("encode nil context: %v", err)
	}
	back, err := DecodeErrorNode(data)
	if err != nil {
		t.Fatalf("decode nil context: %v", err)
	}
	if got := back.GetContext().AsMap(); len(got) != 0 {
		t.Fatalf("nil context decoded to %v", got)
	}
	if _, err := ErrorNodeDigest(back); err != nil {
		t.Fatalf("digest of nil-context node: %v", err)
	}
}

// Golden digest of fullErrorNode. The digest is SHA-256 over CanonicalErrorNodeBytes
// (binary proto, Deterministic: true), which sorts the Context map keys and has
// no protojson whitespace. Pinning it fails any change to the digest input
// (for example, switching to protojson text). If the ErrorNode schema changes on
// purpose, recompute this value and update the comment.
// D5a-2 added resolved_by_skill (field 28, fixture value "skill-1"): the previous
// 27-field value was a3fecb58d677aa4172adfb417790025671e430ac29f03904cca9fefab633ac2d.
const goldenFullErrorNodeDigest = "99e440c52852113fa0ca84754442e6107f5fc3450d23e0bdd6c5f58c1e9823d1"

func TestErrorNodeDigestGolden(t *testing.T) {
	got, err := ErrorNodeDigest(fullErrorNode(t))
	if err != nil {
		t.Fatalf("digest: %v", err)
	}
	t.Logf("digest = %s", got)
	if got != goldenFullErrorNodeDigest {
		t.Fatalf("digest = %s, want %s", got, goldenFullErrorNodeDigest)
	}
}
