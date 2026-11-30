package main

import (
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"knirvmodels/pkg/evidence"
	"knirvmodels/pkg/models"
)

// serveDaemon runs a models daemon over a unix socket in front of an index in dir, the way
// the real daemon serves /models/hasher. The socket dir is short (unix socket path limit).
func serveDaemon(t *testing.T, dir string) (*models.Hasher, string) {
	t.Helper()
	h := models.NewHasher(nil)
	h.UseIndex(dir, "")
	mux := http.NewServeMux()
	h.Mount(mux, "/models/hasher")
	sockDir, err := os.MkdirTemp("", "evd")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(sockDir) })
	sock := filepath.Join(sockDir, "d.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: mux}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
	return h, sock
}

func writeFixture(t *testing.T) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "docs.jsonl")
	line := `{"id":"everest","title":"Everest","text":"Mount Everest is 8849 metres high.","url":"https://example.org/everest"}` + "\n"
	if err := os.WriteFile(p, []byte(line), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

// A submit while a daemon runs lands in the daemon's own handle at once (the F2 stale-handle
// case): the handle the daemon already holds reports the new span without being reopened.
func TestSubmitGoesThroughARunningDaemon(t *testing.T) {
	// Keep defaultDir() off the real data directory whatever the flags say.
	t.Setenv("KNIRV_EVIDENCE_DIR", t.TempDir())
	dir := t.TempDir()
	h, sock := serveDaemon(t, dir)
	ix, err := h.Index()
	if err != nil {
		t.Fatal(err)
	}
	if got := ix.Status().Spans; got != 0 {
		t.Fatalf("fresh index has %d spans", got)
	}
	if err := cmdSubmit([]string{"-socket", sock, "-tier", "reference", "-jsonl", writeFixture(t), "-license", "CC0"}); err != nil {
		t.Fatal(err)
	}
	if got := ix.Status().Spans; got == 0 {
		t.Fatal("the daemon's handle does not see the batch the CLI sent through the daemon")
	}
	res, err := ix.Search(evidence.Claim{Text: "Mount Everest height 8849 metres"}, evidence.Options{K: 3})
	if err != nil || len(res.Hits) == 0 {
		t.Fatalf("search on the daemon's handle missed the new document: %v %+v", err, res)
	}
}

// While a daemon serves its own index, -index would write the directory behind it: refused,
// and nothing is written there.
func TestSubmitRefusesIndexFlagWhileDaemonRuns(t *testing.T) {
	// Keep defaultDir() off the real data directory whatever the flags say.
	t.Setenv("KNIRV_EVIDENCE_DIR", t.TempDir())
	_, sock := serveDaemon(t, t.TempDir())
	other := t.TempDir()
	err := cmdSubmit([]string{"-socket", sock, "-index", other, "-tier", "reference", "-jsonl", writeFixture(t), "-license", "CC0"})
	if err == nil || !strings.Contains(err.Error(), "serves its own index") {
		t.Fatalf("want a refusal, got %v", err)
	}
	if _, statErr := os.Stat(filepath.Join(other, "index.json")); statErr == nil {
		t.Fatal("the refused write still created an index in the other directory")
	}
}

// With no daemon the CLI writes the directory itself, as it always has.
func TestSubmitWritesDirectlyWithoutADaemon(t *testing.T) {
	// Keep defaultDir() off the real data directory whatever the flags say.
	t.Setenv("KNIRV_EVIDENCE_DIR", t.TempDir())
	dir := t.TempDir()
	missing := filepath.Join(t.TempDir(), "none.sock")
	if err := cmdSubmit([]string{"-socket", missing, "-index", dir, "-tier", "reference", "-jsonl", writeFixture(t), "-license", "CC0"}); err != nil {
		t.Fatal(err)
	}
	ix, err := evidence.Open(dir, "")
	if err != nil {
		t.Fatal(err)
	}
	defer ix.Close()
	if ix.Status().Spans == 0 {
		t.Fatal("direct write with no daemon left the index empty")
	}
}

// A socket file with no listener (ECONNREFUSED) is not a running daemon.
func TestStaleSocketFileMeansNoDaemon(t *testing.T) {
	// Keep defaultDir() off the real data directory whatever the flags say.
	t.Setenv("KNIRV_EVIDENCE_DIR", t.TempDir())
	stale := filepath.Join(t.TempDir(), "stale.sock")
	if err := os.WriteFile(stale, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	up, err := daemonRunning(stale)
	if err != nil || up {
		t.Fatalf("stale socket file: running=%v err=%v", up, err)
	}
	dir := t.TempDir()
	if err := cmdSubmit([]string{"-socket", stale, "-index", dir, "-tier", "reference", "-jsonl", writeFixture(t), "-license", "CC0"}); err != nil {
		t.Fatal(err)
	}
}

// A socket that exists but cannot be reached must refuse, not fall back to a direct write.
func TestUnreachableDaemonRefusesTheDirectWrite(t *testing.T) {
	// Keep defaultDir() off the real data directory whatever the flags say.
	t.Setenv("KNIRV_EVIDENCE_DIR", t.TempDir())
	root := t.TempDir()
	notDir := filepath.Join(root, "file")
	if err := os.WriteFile(notDir, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	err := cmdSubmit([]string{"-socket", filepath.Join(notDir, "d.sock"), "-index", dir, "-tier", "reference", "-jsonl", writeFixture(t), "-license", "CC0"})
	if err == nil || !strings.Contains(err.Error(), "cannot be reached") {
		t.Fatalf("want a refusal, got %v", err)
	}
	if _, statErr := os.Stat(filepath.Join(dir, "index.json")); statErr == nil {
		t.Fatal("an unreachable daemon was bypassed: the index was written directly")
	}
}

// Ontology loads and removals go to the daemon too.
func TestOntologyGoesThroughARunningDaemon(t *testing.T) {
	// Keep defaultDir() off the real data directory whatever the flags say.
	t.Setenv("KNIRV_EVIDENCE_DIR", t.TempDir())
	dir := t.TempDir()
	h, sock := serveDaemon(t, dir)
	ix, err := h.Index()
	if err != nil {
		t.Fatal(err)
	}
	cfg := filepath.Join(t.TempDir(), "acme.json")
	if err := os.WriteFile(cfg, []byte(`{"organization_id":"acme","ontology":{"decision_rights":{"refund_approval":"manager"}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := cmdOntology([]string{"-socket", sock, "-file", cfg}); err != nil {
		t.Fatal(err)
	}
	if ix.Status().Tiers[evidence.TierOntology] == 0 {
		t.Fatal("the daemon's handle does not see the ontology the CLI loaded through it")
	}
	if err := cmdOntology([]string{"-socket", sock, "-remove", "acme"}); err != nil {
		t.Fatal(err)
	}
	if err := cmdOntology([]string{"-socket", sock, "-index", t.TempDir(), "-remove", "acme"}); err == nil {
		t.Fatal("-index with a running daemon was accepted for ontology")
	}
}
