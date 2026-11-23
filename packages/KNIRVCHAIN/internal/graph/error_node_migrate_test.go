package graph

import (
	"errors"
	"reflect"
	"strings"
	"sync"
	"testing"

	pb "KNIRVCHAIN/internal/protocol/proto"
)

func migrateOpts() MigrateOptions {
	return MigrateOptions{IsNotFound: isFakeNotFound}
}

func mustGet(t *testing.T, ns *NodeStore, id string) *pb.ErrorNode {
	t.Helper()
	n, err := ns.GetErrorNode(id)
	if err != nil {
		t.Fatalf("GetErrorNode(%s): %v", id, err)
	}
	return n
}

// Fixture 1: fully populated legacy row, status Open.
func TestMigrateLegacyFullRowConverts(t *testing.T) {
	ns, kv := newTestStore(nil)
	seedRaw(t, kv, "legacy-1", `{"id":"legacy-1","error_type":"runtime","error_signature":"sig-1","model_origin":"llama-3-8b","context":{"host":"example.com"},"failure_count":2,"created_at":1700000000,"status":"Open"}`)

	rep, err := MigrateErrorNodeProto(ns, migrateOpts())
	if err != nil {
		t.Fatalf("migrate: %v (report %+v)", err, rep)
	}
	if rep.Scanned != 1 || rep.Converted != 1 || rep.Written != 1 || rep.Unchanged != 0 || rep.Corrupt != 0 {
		t.Fatalf("report = %+v", rep)
	}
	raw := kv.snapshot()["error_node:legacy-1"]
	if !strings.Contains(raw, `"failure_count":"2"`) || !strings.Contains(raw, `"created_at":"1700000000"`) {
		t.Fatalf("row was not rewritten to protojson shape: %s", raw)
	}
	n := mustGet(t, ns, "legacy-1")
	if n.GetErrorType() != "runtime" || n.GetErrorSignature() != "sig-1" || n.GetModelOrigin() != "llama-3-8b" ||
		n.GetFailureCount() != 2 || n.GetCreatedAt() != 1700000000 || n.GetStatus() != ErrorNodeStatusOpen ||
		n.GetContext().AsMap()["host"] != "example.com" {
		t.Fatalf("migrated node wrong: %v", n)
	}
	if _, ok := kv.snapshot()[ErrorNodeProtoMigrationMarker]; !ok {
		t.Fatal("marker not recorded")
	}
}

// Fixture 2: one row per remaining canonical status.
func TestMigrateEveryCanonicalStatus(t *testing.T) {
	ns, kv := newTestStore(nil)
	for _, st := range []string{"InProgress", "Resolved", "Validated", "Rejected"} {
		seedRaw(t, kv, "s-"+st, legacyRow("s-"+st, st, 1, 10, ""))
	}
	rep, err := MigrateErrorNodeProto(ns, migrateOpts())
	if err != nil {
		t.Fatalf("migrate: %v (%+v)", err, rep)
	}
	if rep.Converted != 4 {
		t.Fatalf("converted = %d, want 4", rep.Converted)
	}
	for _, st := range []string{"InProgress", "Resolved", "Validated", "Rejected"} {
		if got := mustGet(t, ns, "s-"+st).GetStatus(); got != st {
			t.Errorf("status %s round trip = %q", st, got)
		}
	}
}

// Fixture 3: "context": null becomes an unset Struct.
func TestMigrateNullContextBecomesUnset(t *testing.T) {
	ns, kv := newTestStore(nil)
	seedRaw(t, kv, "nullctx", legacyRow("nullctx", "Open", 1, 5, "null"))
	rep, err := MigrateErrorNodeProto(ns, migrateOpts())
	if err != nil {
		t.Fatalf("migrate: %v (%+v)", err, rep)
	}
	if rep.Corrupt != 0 || rep.Converted != 1 {
		t.Fatalf("report = %+v", rep)
	}
	if mustGet(t, ns, "nullctx").GetContext() != nil {
		t.Fatal("null context should be unset after migration")
	}
}

// Fixture 4: "context": {} is kept as an empty Struct, not dropped.
func TestMigrateEmptyContextObjectIsKept(t *testing.T) {
	ns, kv := newTestStore(nil)
	seedRaw(t, kv, "emptyctx", legacyRow("emptyctx", "Open", 1, 5, "{}"))
	if _, err := MigrateErrorNodeProto(ns, migrateOpts()); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	ctx := mustGet(t, ns, "emptyctx").GetContext()
	if ctx == nil || len(ctx.GetFields()) != 0 {
		t.Fatalf("empty context object should be an empty Struct, got %v", ctx)
	}
	if !strings.Contains(kv.snapshot()["error_node:emptyctx"], `"context":{}`) {
		t.Fatal("stored row lost the empty context object")
	}
}

// Fixture 5: nested arrays, bools, nested objects, floats, exponent form, and 2^53 exactly.
func TestMigrateNestedContextValuesSurvive(t *testing.T) {
	ns, kv := newTestStore(nil)
	ctx := `{"list":[1,"two",true,null],"obj":{"deep":{"x":0.5}},"f":3.25,"big":1e20,"edge":9007199254740992}`
	seedRaw(t, kv, "nested", legacyRow("nested", "Open", 1, 5, ctx))
	rep, err := MigrateErrorNodeProto(ns, migrateOpts())
	if err != nil {
		t.Fatalf("migrate: %v (%+v)", err, rep)
	}
	m := mustGet(t, ns, "nested").GetContext().AsMap()
	if m["f"] != 3.25 {
		t.Errorf("f = %v", m["f"])
	}
	if m["obj"].(map[string]interface{})["deep"].(map[string]interface{})["x"] != 0.5 {
		t.Errorf("nested object lost: %v", m["obj"])
	}
	list := m["list"].([]interface{})
	if len(list) != 4 || list[0] != 1.0 || list[1] != "two" || list[2] != true || list[3] != nil {
		t.Errorf("list = %v", list)
	}
	if m["edge"] != 9007199254740992.0 {
		t.Errorf("edge = %v", m["edge"])
	}
}

// Fixture 5b: an integer above 2^53 is refused. Nothing in the run is written.
func TestMigrateUnsafeIntegerRefusesWholeRun(t *testing.T) {
	ns, kv := newTestStore(nil)
	seedRaw(t, kv, "ok-row", legacyRow("ok-row", "Open", 1, 5, ""))
	seedRaw(t, kv, "big-row", legacyRow("big-row", "Open", 1, 5, `{"n":9007199254740993}`))
	before := kv.snapshot()
	puts := kv.putCount()

	rep, err := MigrateErrorNodeProto(ns, migrateOpts())
	if !errors.Is(err, ErrErrorNodeMigrationIncomplete) {
		t.Fatalf("err = %v, want ErrErrorNodeMigrationIncomplete", err)
	}
	if rep.Unrepresentable != 1 || len(rep.Problems) != 1 || !strings.Contains(rep.Problems[0], "error_node:big-row") {
		t.Fatalf("report = %+v", rep)
	}
	if kv.putCount() != puts {
		t.Fatal("rows were written although the run was refused")
	}
	if !equalSnap(before, kv.snapshot()) {
		t.Fatal("state changed on a refused run")
	}
}

// Fixture 6: context, failure_count and created_at omitted. Zero defaults, no rewrite needed.
func TestMigrateOmittedFieldsDefaultToZero(t *testing.T) {
	ns, kv := newTestStore(nil)
	seedRaw(t, kv, "omit", `{"id":"omit","error_type":"runtime","error_signature":"s","model_origin":"m","status":"Open"}`)
	before := kv.snapshot()["error_node:omit"]
	rep, err := MigrateErrorNodeProto(ns, migrateOpts())
	if err != nil {
		t.Fatalf("migrate: %v (%+v)", err, rep)
	}
	if rep.Unchanged != 1 || rep.Converted != 0 {
		t.Fatalf("report = %+v", rep)
	}
	if kv.snapshot()["error_node:omit"] != before {
		t.Fatal("row without numeric fields should not be rewritten")
	}
	n := mustGet(t, ns, "omit")
	if n.GetFailureCount() != 0 || n.GetCreatedAt() != 0 || n.GetContext() != nil {
		t.Fatalf("defaults wrong: %v", n)
	}
}

// Fixture 7: unknown statuses ("open" lowercase, "Bogus") are reported and not stored.
func TestMigrateUnknownStatusIsRejectedAndCounted(t *testing.T) {
	ns, kv := newTestStore(nil)
	seedRaw(t, kv, "lower", legacyRow("lower", "open", 1, 5, ""))
	seedRaw(t, kv, "bogus", legacyRow("bogus", "Bogus", 1, 5, ""))
	seedRaw(t, kv, "fine", legacyRow("fine", "Resolved", 1, 5, ""))
	before := kv.snapshot()

	rep, err := MigrateErrorNodeProto(ns, migrateOpts())
	if !errors.Is(err, ErrErrorNodeMigrationIncomplete) {
		t.Fatalf("err = %v", err)
	}
	if rep.UnknownStatus != 2 || len(rep.Problems) != 2 || rep.Written != 0 {
		t.Fatalf("report = %+v", rep)
	}
	if !equalSnap(before, kv.snapshot()) {
		t.Fatal("unknown-status run changed state")
	}
	if _, ok := kv.snapshot()[ErrorNodeProtoMigrationMarker]; ok {
		t.Fatal("marker recorded on a refused run")
	}
}

// Fixture 8: empty status becomes Open (the D3-4 policy).
func TestMigrateEmptyStatusBecomesOpen(t *testing.T) {
	ns, kv := newTestStore(nil)
	seedRaw(t, kv, "emptystatus", legacyRow("emptystatus", "", 1, 5, ""))
	rep, err := MigrateErrorNodeProto(ns, migrateOpts())
	if err != nil {
		t.Fatalf("migrate: %v (%+v)", err, rep)
	}
	if rep.Converted != 1 {
		t.Fatalf("report = %+v", rep)
	}
	if mustGet(t, ns, "emptystatus").GetStatus() != ErrorNodeStatusOpen {
		t.Fatal("empty status was not normalised to Open")
	}
}

// Fixture 9: corrupt rows are reported, never skipped silently. The run exits non-zero.
func TestMigrateCorruptRowsAreReported(t *testing.T) {
	cases := map[string]string{
		"truncated": `{"id":"bad-1","error_type":`,
		"null":      `null`,
		"array":     `[1,2]`,
		"unknown":   `{"id":"bad-1","status":"Open","surprise":1}`,
	}
	for name, raw := range cases {
		t.Run(name, func(t *testing.T) {
			ns, kv := newTestStore(nil)
			seedRaw(t, kv, "bad-1", raw)
			seedRaw(t, kv, "good-1", legacyRow("good-1", "Open", 1, 5, ""))
			before := kv.snapshot()

			rep, err := MigrateErrorNodeProto(ns, migrateOpts())
			if !errors.Is(err, ErrErrorNodeMigrationIncomplete) {
				t.Fatalf("err = %v, want incomplete", err)
			}
			if rep.Corrupt != 1 {
				t.Fatalf("corrupt = %d, want 1 (%+v)", rep.Corrupt, rep)
			}
			if len(rep.Problems) != 1 || !strings.Contains(rep.Problems[0], "error_node:bad-1") {
				t.Fatalf("problems = %v", rep.Problems)
			}
			if !equalSnap(before, kv.snapshot()) {
				t.Fatal("corrupt run changed state")
			}
		})
	}
}

// Idempotence: a second clean run is refused, not a silent no-op.
func TestMigrateRefusesSecondRun(t *testing.T) {
	ns, kv := newTestStore(nil)
	seedRaw(t, kv, "once", legacyRow("once", "Open", 1, 5, ""))
	if _, err := MigrateErrorNodeProto(ns, migrateOpts()); err != nil {
		t.Fatalf("first run: %v", err)
	}
	after := kv.snapshot()
	puts := kv.putCount()

	rep, err := MigrateErrorNodeProto(ns, migrateOpts())
	if !errors.Is(err, ErrErrorNodeMigrationAlreadyRun) {
		t.Fatalf("second run err = %v, want already-run", err)
	}
	if rep.Scanned != 0 || kv.putCount() != puts || !equalSnap(after, kv.snapshot()) {
		t.Fatalf("second run touched state: %+v", rep)
	}
}

// A row already in canonical shape is counted as unchanged and not rewritten.
func TestMigrateCanonicalRowIsUnchanged(t *testing.T) {
	ns, kv := newTestStore(nil)
	if err := ns.StoreErrorNode(fullErrorNode(t)); err != nil {
		t.Fatalf("seed via store: %v", err)
	}
	before := kv.snapshot()["error_node:err-full-1"]
	puts := kv.putCount()

	rep, err := MigrateErrorNodeProto(ns, migrateOpts())
	if err != nil {
		t.Fatalf("migrate: %v (%+v)", err, rep)
	}
	if rep.Unchanged != 1 || rep.Converted != 0 {
		t.Fatalf("report = %+v", rep)
	}
	if kv.snapshot()["error_node:err-full-1"] != before || kv.putCount() != puts+1 {
		// +1 is the marker write; the node row itself must not be written.
		t.Fatal("canonical row was rewritten")
	}
}

func TestMigrateDryRunWritesNothingAndRecordsNoMarker(t *testing.T) {
	ns, kv := newTestStore(nil)
	seedRaw(t, kv, "dry", legacyRow("dry", "Open", 1, 5, ""))
	before := kv.snapshot()
	puts := kv.putCount()

	rep, err := MigrateErrorNodeProto(ns, MigrateOptions{DryRun: true, IsNotFound: isFakeNotFound})
	if err != nil {
		t.Fatalf("dry run: %v", err)
	}
	if rep.Converted != 1 || rep.Written != 0 || !rep.DryRun {
		t.Fatalf("report = %+v", rep)
	}
	if kv.putCount() != puts || !equalSnap(before, kv.snapshot()) {
		t.Fatal("dry run wrote something")
	}

	// A real run afterwards must still be allowed.
	if _, err := MigrateErrorNodeProto(ns, migrateOpts()); err != nil {
		t.Fatalf("real run after dry run: %v", err)
	}
}

// Chroma is not rewritten: its metadata keys and value types are already the canonical ones.
func TestMigrateDoesNotTouchChroma(t *testing.T) {
	chroma := &fakeChroma{}
	ns, kv := newTestStore(chroma)
	seedRaw(t, kv, "chr", legacyRow("chr", "Open", 1, 5, ""))
	if _, err := MigrateErrorNodeProto(ns, migrateOpts()); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if chroma.callCount() != 0 {
		t.Fatalf("migration wrote to chroma %d times", chroma.callCount())
	}
}

func TestMigrateRequiresIsNotFound(t *testing.T) {
	ns, _ := newTestStore(nil)
	if _, err := MigrateErrorNodeProto(ns, MigrateOptions{}); err == nil {
		t.Fatal("missing IsNotFound accepted")
	}
}

// An unreadable marker must stop the run. It must not be read as "not migrated".
func TestMigrateStopsOnMarkerReadError(t *testing.T) {
	ns, kv := newTestStore(nil)
	seedRaw(t, kv, "m", legacyRow("m", "Open", 1, 5, ""))
	kv.getErr[ErrorNodeProtoMigrationMarker] = errors.New("disk on fire")
	before := kv.snapshot()
	if _, err := MigrateErrorNodeProto(ns, migrateOpts()); err == nil {
		t.Fatal("unreadable marker did not stop the run")
	}
	if !equalSnap(before, kv.snapshot()) {
		t.Fatal("state changed")
	}
}

// Concurrency note in code: writers and the migration share the NodeStore lock.
// Rows written during the run by StoreErrorNode are already canonical, so the
// run must not report them as corrupt.
func TestMigrateSerialisesWithStoreErrorNode(t *testing.T) {
	ns, kv := newTestStore(nil)
	for i := 0; i < 5; i++ {
		seedRaw(t, kv, "pre-"+string(rune('a'+i)), legacyRow("pre-"+string(rune('a'+i)), "Open", 1, 5, ""))
	}
	var wg sync.WaitGroup
	errs := make(chan error, 20)
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			n := &pb.ErrorNode{Id: "live-" + string(rune('a'+i)), ErrorType: "runtime", Status: ErrorNodeStatusOpen}
			errs <- ns.StoreErrorNode(n)
		}(i)
	}
	rep, err := MigrateErrorNodeProto(ns, migrateOpts())
	wg.Wait()
	close(errs)
	for e := range errs {
		if e != nil {
			t.Fatalf("concurrent store: %v", e)
		}
	}
	if err != nil {
		t.Fatalf("migrate: %v (%+v)", err, rep)
	}
	if rep.Corrupt != 0 || rep.UnknownStatus != 0 {
		t.Fatalf("concurrent live rows reported as bad: %+v", rep)
	}
	ids, _ := ns.ListNodesByType("error_node")
	if len(ids) != 25 {
		t.Fatalf("rows = %d, want 25", len(ids))
	}
	for _, id := range ids {
		if _, err := ns.GetErrorNode(id); err != nil {
			t.Fatalf("row %s unreadable after concurrent run: %v", id, err)
		}
	}
}

func equalSnap(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if b[k] != v {
			return false
		}
	}
	return true
}

// Fixture 11: the chroma copy of a migrated row must equal the proto-derived
// metadata. Migration never calls chroma; the copy written after migration must
// match ChromaErrorNodeMetadata of the migrated node, including value types.
func TestMigratedRowChromaCopyEqualsProtoDerivedMetadata(t *testing.T) {
	chroma := &fakeChroma{}
	ns, kv := newTestStore(chroma)
	seedRaw(t, kv, "legacy-chroma", `{"id":"legacy-chroma","error_type":"runtime","error_signature":"sig-1","model_origin":"llama-3-8b","context":{"host":"example.com"},"failure_count":2,"created_at":1700000000,"status":"Open"}`)

	if _, err := MigrateErrorNodeProto(ns, migrateOpts()); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if chroma.callCount() != 0 {
		t.Fatalf("migration touched chroma %d times", chroma.callCount())
	}

	migrated := mustGet(t, ns, "legacy-chroma")
	if err := ns.StoreErrorNode(migrated); err != nil {
		t.Fatalf("store migrated node: %v", err)
	}
	if len(chroma.docs) != 1 {
		t.Fatalf("chroma docs = %d, want 1", len(chroma.docs))
	}
	got := chroma.docs[0].Metadata
	want := ChromaErrorNodeMetadata(migrated)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("chroma metadata = %#v\nproto-derived   = %#v", got, want)
	}
	if got["failure_count"] != uint64(2) || got["created_at"] != int64(1700000000) ||
		got["status"] != ErrorNodeStatusOpen || got["error_type"] != "runtime" {
		t.Fatalf("chroma metadata has wrong values: %#v", got)
	}
}
