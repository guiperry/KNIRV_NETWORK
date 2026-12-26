package locator

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// idea_store_test.go: T-348 / T-244 I2 durable per-Stem idea store (design §2.3, §6.1).

func createStemIdea(t *testing.T, n *LocatorSystem, owner, stem, desc string) *IdeaNode {
	t.Helper()
	node, err := n.CreateIdeaNode("feature", desc, nil, IdeaOwnership{OwnerCortexID: owner, CapturedByStemID: stem})
	if err != nil {
		t.Fatalf("create idea (%s/%s): %v", owner, stem, err)
	}
	return node
}

func TestIdeaPersistsAcrossRestart(t *testing.T) {
	dir := t.TempDir()
	first := newIdeaSystem(t)
	if err := first.SetIdeaStore(mustFileStore(t, dir)); err != nil {
		t.Fatalf("attach store: %v", err)
	}
	node := createStemIdea(t, first, "cortex-a", "stem-s1", "durable retry queue")

	second := newIdeaSystem(t)
	if err := second.SetIdeaStore(mustFileStore(t, dir)); err != nil {
		t.Fatalf("reattach store: %v", err)
	}
	got, ok := second.GetIdeaNodeForStem("cortex-a", "stem-s1", node.GetId())
	if !ok || got.GetDescription() != "durable retry queue" || got.GetCapturedByStemId() != "stem-s1" {
		t.Fatalf("idea did not survive restart: ok=%v got=%+v", ok, got)
	}
	if n := len(second.ListIdeaNodesForStem("cortex-a", "stem-s1")); n != 1 {
		t.Fatalf("restart list: %d ideas, want 1", n)
	}
}

func TestIdeaStorePerStemPartition(t *testing.T) {
	dir := t.TempDir()
	n := newIdeaSystem(t)
	if err := n.SetIdeaStore(mustFileStore(t, dir)); err != nil {
		t.Fatal(err)
	}
	s1 := createStemIdea(t, n, "cortex-a", "stem-s1", "idea captured on s1")
	createStemIdea(t, n, "cortex-a", "stem-s2", "idea captured on s2")

	if _, ok := n.GetIdeaNodeForStem("cortex-a", "stem-s2", s1.GetId()); ok {
		t.Fatal("stem s2 read an idea captured by stem s1")
	}
	if got := n.ListIdeaNodesForStem("cortex-a", "stem-s2"); len(got) != 1 || got[0].GetCapturedByStemId() != "stem-s2" {
		t.Fatalf("stem s2 list leaked: %d ideas", len(got))
	}
	// On disk the record sits under the Stem first, then the Cortex.
	want := filepath.Join(dir, "ideas", "stem-s1", "cortex-a", s1.GetId()+".pb")
	if _, err := os.Stat(want); err != nil {
		t.Fatalf("record not in its (stem, cortex) partition: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "ideas", "cortex-a", s1.GetId()+".pb")); err == nil {
		t.Fatal("record written without the Stem level")
	}
}

func TestIdeaStoreFileMode(t *testing.T) {
	dir := t.TempDir()
	n := newIdeaSystem(t)
	if err := n.SetIdeaStore(mustFileStore(t, dir)); err != nil {
		t.Fatal(err)
	}
	node := createStemIdea(t, n, "cortex-a", "stem-s1", "owner only")
	file := filepath.Join(dir, "ideas", "stem-s1", "cortex-a", node.GetId()+".pb")
	for path, want := range map[string]os.FileMode{
		file:                                   0o600,
		filepath.Join(dir, "ideas"):            0o700,
		filepath.Join(dir, "ideas", "stem-s1"): 0o700,
		filepath.Join(dir, "ideas", "stem-s1", "cortex-a"): 0o700,
	} {
		info, err := os.Stat(path)
		if err != nil {
			t.Fatalf("stat %s: %v", path, err)
		}
		if got := info.Mode().Perm(); got != want {
			t.Fatalf("%s mode %o, want %o", path, got, want)
		}
	}
}

func TestIdeaStoreRefusesUnsafePartition(t *testing.T) {
	dir := t.TempDir()
	n := newIdeaSystem(t)
	if err := n.SetIdeaStore(mustFileStore(t, dir)); err != nil {
		t.Fatal(err)
	}
	for _, stem := range []string{"../escape", "a/b", "..", "_unbound"} {
		if _, err := n.CreateIdeaNode("feature", "x", nil, IdeaOwnership{OwnerCortexID: "cortex-a", CapturedByStemID: stem}); err == nil {
			t.Fatalf("unsafe stem %q accepted", stem)
		}
	}
	if len(n.ListIdeaNodesForStem("cortex-a", "../escape")) != 0 {
		t.Fatal("unsafe stem produced a visible idea")
	}
	if _, err := os.Stat(filepath.Join(dir, "escape")); err == nil {
		t.Fatal("unsafe stem wrote outside the store")
	}
}

func TestIdeaStoreRefusedWriteLeavesNoRecord(t *testing.T) {
	dir := t.TempDir()
	n := newIdeaSystem(t)
	if err := n.SetIdeaStore(mustFileStore(t, dir)); err != nil {
		t.Fatal(err)
	}
	// No Stem: the partition is missing, so the write is refused and nothing is kept in memory.
	if _, err := n.CreateIdeaNode("feature", "no stem", nil, IdeaOwnership{OwnerCortexID: "cortex-a"}); err == nil {
		t.Fatal("idea without a Stem reached the durable store")
	}
	if len(n.ListIdeaNodesForStem("cortex-a", "stem-s1")) != 0 {
		t.Fatal("refused write left a visible record")
	}
}

func TestValidIdeaPartitionIDRules(t *testing.T) {
	ok := []string{"stem-1", "a.b:c_d", strings.Repeat("a", 128)}
	bad := []string{"", ".", "..", "_unbound", "a/b", `a\b`, "a b", "a\x00b", strings.Repeat("a", 129)}
	for _, s := range ok {
		if !ValidIdeaPartitionID(s) {
			t.Fatalf("%q should be a valid partition id", s)
		}
	}
	for _, s := range bad {
		if ValidIdeaPartitionID(s) {
			t.Fatalf("%q should be refused as a partition id", s)
		}
	}
}

func mustFileStore(t *testing.T, dir string) *FileIdeaStore {
	t.Helper()
	store, err := NewFileIdeaStore(dir)
	if err != nil {
		t.Fatalf("open idea store: %v", err)
	}
	return store
}

// T-348 / design §2.3: a similar idea captured on another Stem of the same owner is never linked.
func TestIdeaLinkStaysInStemPartition(t *testing.T) {
	n := newIdeaSystem(t)
	const text = "retry the failing sync job with backoff"
	s1 := createStemIdea(t, n, "cortex-a", "stem-s1", text)
	s2 := createStemIdea(t, n, "cortex-a", "stem-s2", text)
	got, ok := n.GetIdeaNodeForStem("cortex-a", "stem-s2", s2.GetId())
	if !ok {
		t.Fatal("stem s2 idea not readable by its own stem")
	}
	for _, link := range got.GetSimilarIdeaIds() {
		if link == s1.GetId() {
			t.Fatal("stem s2 idea linked to a stem s1 idea")
		}
	}
}
