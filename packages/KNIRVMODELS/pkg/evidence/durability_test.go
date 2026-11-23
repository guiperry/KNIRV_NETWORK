package evidence

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

var errInjected = errors.New("injected crash")

// withFault makes the named step fail for the given path (or any path when path is "").
func withFault(t *testing.T, step, path string) {
	t.Helper()
	faultHook = func(s, p string) error {
		if s == step && (path == "" || p == path) {
			return errInjected
		}
		return nil
	}
	t.Cleanup(func() { faultHook = nil })
}

func entries(t *testing.T, dir string) []string {
	t.Helper()
	es, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range es {
		out = append(out, e.Name())
	}
	return out
}

func TestWriteFileAtomicStepOrder(t *testing.T) {
	var got []string
	faultHook = func(step, _ string) error { got = append(got, step); return nil }
	t.Cleanup(func() { faultHook = nil })
	dir := t.TempDir()
	p := filepath.Join(dir, "f.json")
	if err := writeFileAtomic(p, []byte("new")); err != nil {
		t.Fatal(err)
	}
	want := []string{"write", "sync", "close", "rename", "syncdir"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("step order = %v, want %v", got, want)
	}
	if b, _ := os.ReadFile(p); string(b) != "new" {
		t.Fatalf("content = %q", b)
	}
	if n := entries(t, dir); len(n) != 1 {
		t.Fatalf("leftovers after happy path: %v", n)
	}
}

// A crash at each step leaves the old file or the new one, never a mix, and no temp file.
func TestWriteFileAtomicCrashEachStep(t *testing.T) {
	for _, step := range []string{"write", "sync", "close", "rename", "syncdir"} {
		t.Run(step, func(t *testing.T) {
			dir := t.TempDir()
			p := filepath.Join(dir, "f.json")
			if err := os.WriteFile(p, []byte("old"), 0o640); err != nil {
				t.Fatal(err)
			}
			withFault(t, step, "")
			if err := writeFileAtomic(p, []byte("new")); err == nil {
				t.Fatalf("expected error at %s", step)
			}
			b, _ := os.ReadFile(p)
			if s := string(b); s != "old" && s != "new" {
				t.Fatalf("torn content %q", s)
			}
			if step == "write" || step == "sync" || step == "close" {
				if string(b) != "old" {
					t.Fatalf("before rename the old file must stand, got %q", b)
				}
			}
			if n := entries(t, dir); len(n) != 1 {
				t.Fatalf("temp file left behind: %v", n)
			}
		})
	}
}

// The batch form stops before the directory sync: the rename happened, and the caller
// owns the sync. It returns the directory the name landed in.
func TestWriteFileAtomicNoDirSyncLeavesSyncToCaller(t *testing.T) {
	var got []string
	faultHook = func(step, _ string) error { got = append(got, step); return nil }
	t.Cleanup(func() { faultHook = nil })
	dir := t.TempDir()
	p := filepath.Join(dir, "f.bin")
	d, err := writeFileAtomicNoDirSync(p, []byte("x"))
	if err != nil {
		t.Fatal(err)
	}
	if d != dir {
		t.Fatalf("returned dir %q, want %q", d, dir)
	}
	if want := []string{"write", "sync", "close", "rename"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("step order = %v, want %v", got, want)
	}
	if err := syncDirs(map[string]bool{d: true}); err != nil {
		t.Fatal(err)
	}
}

func TestSyncDirsSyncsEachDirOnce(t *testing.T) {
	var got []string
	faultHook = func(step, p string) error {
		if step == "syncdir" {
			got = append(got, p)
		}
		return nil
	}
	t.Cleanup(func() { faultHook = nil })
	a, b := t.TempDir(), t.TempDir()
	if err := syncDirs(map[string]bool{b: true, a: true}); err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0] > got[1] {
		t.Fatalf("syncdir calls = %v, want two calls in sorted order", got)
	}
}

func TestPrepareSegDirRemovesStaleComplete(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "seg-000001")
	if err := os.MkdirAll(dir, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "COMPLETE"), []byte("fs1\n"), 0o640); err != nil {
		t.Fatal(err)
	}
	if err := prepareSegDir(dir); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "COMPLETE")); !os.IsNotExist(err) {
		t.Fatalf("stale COMPLETE survived: %v", err)
	}
}

func TestRetireSegmentCompleteFirst(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "seg-000002")
	if err := os.MkdirAll(dir, 0o750); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(dir, "COMPLETE"), []byte("fs1\n"), 0o640)
	os.WriteFile(filepath.Join(dir, "spans.jsonl"), []byte("x"), 0o640)

	// The "retire" seam fires before anything is removed.
	withFault(t, "retire", dir)
	if err := retireSegment(dir); err == nil {
		t.Fatal("expected error from retire seam")
	}
	if _, err := os.Stat(filepath.Join(dir, "COMPLETE")); err != nil {
		t.Fatalf("retire seam must leave COMPLETE in place: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "spans.jsonl")); err != nil {
		t.Fatalf("retire seam must leave contents in place: %v", err)
	}
	faultHook = nil

	// A crash after COMPLETE is removed (its directory sync fails) leaves a directory
	// without COMPLETE, which Open ignores; the contents are still there, not yet removed.
	withFault(t, "syncdir", dir)
	if err := retireSegment(dir); err == nil {
		t.Fatal("expected error from syncdir seam")
	}
	if _, err := os.Stat(filepath.Join(dir, "COMPLETE")); !os.IsNotExist(err) {
		t.Fatalf("COMPLETE must be gone before the rest is removed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "spans.jsonl")); err != nil {
		t.Fatalf("contents must survive a crash before their removal: %v", err)
	}
	faultHook = nil

	if err := retireSegment(dir); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("directory not removed: %v", err)
	}
}

func TestMaxSegNumberAndName(t *testing.T) {
	paths := []string{"/x/segments/seg-000003", "/x/segments/seg-000011", "/x/segments/seg-000007", "/x/segments/other"}
	if got := maxSegNumber(paths); got != 11 {
		t.Fatalf("maxSegNumber = %d, want 11", got)
	}
	if got := maxSegNumber(nil); got != 0 {
		t.Fatalf("maxSegNumber(nil) = %d", got)
	}
	if got := segDirName(7); got != "seg-000007" {
		t.Fatalf("segDirName(7) = %q", got)
	}
}

// supersededSegments is a candidate test only: it is logged, never used to drop.
func TestSupersededCandidates(t *testing.T) {
	cases := []struct {
		name  string
		roots [][]string
		want  []bool
	}{
		{"proper subset is a candidate", [][]string{{"r1"}, {"r1", "r2"}}, []bool{true, false}},
		{"reversed containment", [][]string{{"r1", "r2"}, {"r1"}}, []bool{false, true}},
		{"equal root sets are never candidates", [][]string{{"r1"}, {"r1"}}, []bool{false, false}},
		{"disjoint", [][]string{{"r1"}, {"r2"}}, []bool{false, false}},
		{"empty roots are skipped", [][]string{nil, {"r1"}}, []bool{false, false}},
		{"empty strings do not count as roots", [][]string{{""}, {"r1"}}, []bool{false, false}},
		{"two subsets of one", [][]string{{"r1"}, {"r2"}, {"r1", "r2", "r3"}}, []bool{true, true, false}},
		{"subset of one of two", [][]string{{"r2"}, {"r1", "r2"}, {"r3"}}, []bool{true, false, false}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := supersededSegments(c.roots); !reflect.DeepEqual(got, c.want) {
				t.Fatalf("got %v, want %v", got, c.want)
			}
		})
	}
}

// A segment is dropped only on an explicit merged_from record.
func TestMergedIntoByOnlyExplicitRecords(t *testing.T) {
	cases := []struct {
		name       string
		loaded     []string
		mergedFrom [][]string
		want       map[string]string
	}{
		// A {r1} and a separate ingest B {r1,r2}, no marker: nothing is dropped.
		{"no record, no drop", []string{"seg-000001", "seg-000002"}, [][]string{nil, nil}, map[string]string{}},
		{"explicit record drops the source", []string{"seg-000001", "seg-000003"}, [][]string{nil, {"seg-000001"}}, map[string]string{"seg-000001": "seg-000003"}},
		{"self-named is ignored", []string{"seg-000003"}, [][]string{{"seg-000003"}}, map[string]string{}},
		{"transitive record covers all sources", []string{"seg-000004"}, [][]string{{"seg-000001", "seg-000002", "seg-000003"}},
			map[string]string{"seg-000001": "seg-000004", "seg-000002": "seg-000004", "seg-000003": "seg-000004"}},
		{"record naming a segment not on disk", []string{"seg-000005"}, [][]string{{"seg-000009"}}, map[string]string{"seg-000009": "seg-000005"}},
		// A cycle of records must not drop both segments.
		{"cycle drops nothing", []string{"seg-000001", "seg-000002"}, [][]string{{"seg-000002"}, {"seg-000001"}}, map[string]string{}},
		// Records of a merged-away segment are not used; its successor's record covers its sources.
		{"record of a merged-away segment is not used", []string{"seg-000001", "seg-000002", "seg-000003"},
			[][]string{nil, {"seg-000001"}, {"seg-000002", "seg-000001"}},
			map[string]string{"seg-000002": "seg-000003", "seg-000001": "seg-000003"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := mergedIntoBy(c.loaded, c.mergedFrom)
			if !reflect.DeepEqual(got, c.want) {
				t.Fatalf("got %v, want %v", got, c.want)
			}
		})
	}
}

func TestSegDirNamesRoundTrip(t *testing.T) {
	for _, n := range []int{1, 42, 123456} {
		if got := segNumber(filepath.Join("a", segDirName(n))); got != n {
			t.Fatalf("segNumber(segDirName(%d)) = %d", n, got)
		}
	}
	if !strings.HasPrefix(segDirName(1), "seg-") {
		t.Fatal("prefix")
	}
}

// fsEvent is one durable step seen through the fault seam.
type fsEvent struct{ step, path string }

// recordSteps logs every durable step (and fails none) until the test ends.
func recordSteps(t *testing.T) *[]fsEvent {
	t.Helper()
	var events []fsEvent
	faultHook = func(step, p string) error {
		events = append(events, fsEvent{step, p})
		return nil
	}
	t.Cleanup(func() { faultHook = nil })
	return &events
}

// Group commit: a batch makes one directory fsync per snapshot directory, not one per
// document. The data-file fsync stays per snapshot (the contract is not relaxed), and each
// rename is synced before the segment that cites it is written.
func TestIngestGroupCommitDirSyncs(t *testing.T) {
	ix, err := Open(t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}
	defer ix.Close()
	storeDir := ix.Store().dir
	events := recordSteps(t)

	const n = 24
	if _, err := ix.Ingest(Batch{Tier: TierReference, Docs: corpus(n)}); err != nil {
		t.Fatal(err)
	}

	inStore := func(p string) bool { return strings.HasPrefix(p, storeDir+string(filepath.Separator)) }
	var snapSyncs int
	dirSeen := map[string]int{}
	prefixDirs := map[string]bool{}
	for _, e := range *events {
		if !inStore(e.path) {
			continue
		}
		switch e.step {
		case "sync":
			snapSyncs++
		case "syncdir":
			dirSeen[e.path]++
		case "rename":
			prefixDirs[filepath.Dir(e.path)] = true
		}
	}
	if snapSyncs != n {
		t.Fatalf("data-file fsyncs for %d new snapshots = %d; the per-file fsync must stay", n, snapSyncs)
	}
	for dir, c := range dirSeen {
		if c != 1 {
			t.Fatalf("directory %s synced %d times in one batch, want once", dir, c)
		}
	}
	for dir := range prefixDirs {
		if dirSeen[dir] == 0 {
			t.Fatalf("snapshot directory %s was never synced before the batch published", dir)
		}
	}
	if len(dirSeen) > len(prefixDirs)+1 {
		t.Fatalf("%d directory fsyncs for %d prefix directories (+ store root)", len(dirSeen), len(prefixDirs))
	}
}

// Ordering: every snapshot rename is followed by the sync of its directory, and that sync
// comes before the first segment or ledger write of the batch.
func TestIngestSyncsSnapshotDirsBeforePublishing(t *testing.T) {
	root := t.TempDir()
	ix, err := Open(root, "")
	if err != nil {
		t.Fatal(err)
	}
	defer ix.Close()
	storeDir := ix.Store().dir
	events := recordSteps(t)

	if _, err := ix.Ingest(Batch{Tier: TierReference, Docs: corpus(6)}); err != nil {
		t.Fatal(err)
	}

	lastSnapSync := -1
	firstPublish := -1
	for i, e := range *events {
		if strings.HasPrefix(e.path, storeDir+string(filepath.Separator)) && e.step == "syncdir" {
			lastSnapSync = i
		}
		if firstPublish < 0 && e.step == "write" && strings.Contains(e.path, string(filepath.Separator)+"segments"+string(filepath.Separator)) {
			firstPublish = i
		}
	}
	if lastSnapSync < 0 || firstPublish < 0 {
		t.Fatalf("missing events: last snapshot dir sync %d, first segment write %d", lastSnapSync, firstPublish)
	}
	if lastSnapSync > firstPublish {
		t.Fatalf("snapshot directory synced at %d, after a segment write at %d", lastSnapSync, firstPublish)
	}
	for i, e := range *events {
		if e.step != "rename" || !strings.HasPrefix(e.path, storeDir+string(filepath.Separator)) {
			continue
		}
		synced := false
		for j := i + 1; j < len(*events); j++ {
			if (*events)[j].step == "syncdir" && (*events)[j].path == filepath.Dir(e.path) {
				synced = true
				break
			}
		}
		if !synced {
			t.Fatalf("rename of %s is never followed by a sync of its directory", e.path)
		}
	}
}

// A new prefix directory is created in the store root, so the root must be synced too.
func TestPutDeferredRecordsStoreRootWhenPrefixDirIsCreated(t *testing.T) {
	s, err := OpenStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	dirs := map[string]bool{}
	d, err := s.putDeferred([]byte("fresh prefix"), dirs)
	if err != nil {
		t.Fatal(err)
	}
	if !dirs[s.dir] {
		t.Fatalf("store root not recorded for a newly created prefix directory: %v", dirs)
	}
	if !dirs[filepath.Dir(s.path(d))] {
		t.Fatalf("prefix directory not recorded: %v", dirs)
	}
}

// A name already on disk is only a claim until its directory is synced: putDeferred
// records the directory on that path too.
func TestPutDeferredRecordsDirForExistingSnapshot(t *testing.T) {
	s, err := OpenStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	data := []byte("hello durable world")
	if _, err := s.Put(data); err != nil {
		t.Fatal(err)
	}
	dirs := map[string]bool{}
	d, err := s.putDeferred(data, dirs)
	if err != nil {
		t.Fatal(err)
	}
	if !dirs[filepath.Dir(s.path(d))] {
		t.Fatalf("existing snapshot's directory not recorded: %v", dirs)
	}
	if dirs[s.dir] {
		t.Fatal("store root recorded although no prefix directory was created")
	}
}

// Standalone Put keeps its per-document durability: the rename is synced before it returns.
func TestPutSyncsItsDirectory(t *testing.T) {
	s, err := OpenStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	events := recordSteps(t)
	d, err := s.Put([]byte("standalone"))
	if err != nil {
		t.Fatal(err)
	}
	last := (*events)[len(*events)-1]
	if last.step != "syncdir" || last.path != filepath.Dir(s.path(d)) {
		t.Fatalf("last durable step = %+v, want a sync of the snapshot directory", last)
	}
}
