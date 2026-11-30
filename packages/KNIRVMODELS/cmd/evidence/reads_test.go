package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"knirvmodels/pkg/evidence"
)

// Reads (status, search, verify) go through a running daemon and see its index.
func TestReadsGoThroughARunningDaemon(t *testing.T) {
	t.Setenv("KNIRV_EVIDENCE_DIR", t.TempDir())
	dir := t.TempDir()
	_, sock := serveDaemon(t, dir)
	if err := cmdSubmit([]string{"-socket", sock, "-tier", "reference", "-jsonl", writeFixture(t), "-license", "CC0"}); err != nil {
		t.Fatal(err)
	}
	c := newDaemonClient(sock)
	data, err := searchThroughDaemon(c, evidence.Claim{Text: "Mount Everest height 8849 metres"}, 3, "")
	if err != nil {
		t.Fatal(err)
	}
	var res evidence.Result
	if err := json.Unmarshal(data, &res); err != nil || len(res.Hits) == 0 {
		t.Fatalf("search through the daemon found no hits: %v %s", err, data)
	}
	st, err := statusThroughDaemon(c)
	if err != nil || !strings.Contains(string(st), "index_version") {
		t.Fatalf("status through the daemon: %v %s", err, st)
	}
	checked, corrupt, err := verifyThroughDaemon(c)
	if err != nil || checked == 0 || len(corrupt) != 0 {
		t.Fatalf("verify through the daemon: checked=%d corrupt=%v err=%v", checked, corrupt, err)
	}
	if err := cmdSearch([]string{"-socket", sock, "-q", "Mount Everest height"}); err != nil {
		t.Fatal(err)
	}
	if err := cmdStatus([]string{"-socket", sock}); err != nil {
		t.Fatal(err)
	}
	if err := cmdVerify([]string{"-socket", sock}); err != nil {
		t.Fatal(err)
	}
}

// The tenant of a search goes in the tenant header, so a user document is found only by its
// own tenant, through the daemon as it is directly.
func TestSearchTenantReachesTheDaemon(t *testing.T) {
	t.Setenv("KNIRV_EVIDENCE_DIR", t.TempDir())
	_, sock := serveDaemon(t, t.TempDir())
	if err := cmdSubmit([]string{"-socket", sock, "-tier", "user", "-tenant", "acme", "-jsonl", writeFixture(t), "-license", "internal"}); err != nil {
		t.Fatal(err)
	}
	c := newDaemonClient(sock)
	hits := func(tenant string) int {
		data, err := searchThroughDaemon(c, evidence.Claim{Text: "Mount Everest height 8849 metres"}, 3, tenant)
		if err != nil {
			t.Fatal(err)
		}
		var res evidence.Result
		if err := json.Unmarshal(data, &res); err != nil {
			t.Fatal(err)
		}
		return len(res.Hits)
	}
	if n := hits(""); n != 0 {
		t.Fatalf("a search without a tenant saw a user document: %d hits", n)
	}
	if n := hits("acme"); n == 0 {
		t.Fatal("the owning tenant's search did not find its document through the daemon")
	}
}

// -index on a read is refused while a daemon serves its index, as it is for writes.
func TestReadsRefuseIndexFlagWhileDaemonRuns(t *testing.T) {
	t.Setenv("KNIRV_EVIDENCE_DIR", t.TempDir())
	_, sock := serveDaemon(t, t.TempDir())
	other := t.TempDir()
	for name, run := range map[string]func() error{
		"status": func() error { return cmdStatus([]string{"-socket", sock, "-index", other}) },
		"search": func() error { return cmdSearch([]string{"-socket", sock, "-index", other, "-q", "x"}) },
		"verify": func() error { return cmdVerify([]string{"-socket", sock, "-index", other}) },
	} {
		err := run()
		if err == nil || !strings.Contains(err.Error(), "serves its own index") {
			t.Fatalf("%s with -index: want a refusal, got %v", name, err)
		}
	}
}

// A direct write is refused while another process holds the index's writer lock. The lock
// is taken here in-process by a second handle, which conflicts the same way as a process.
func TestDirectWriteRefusedWhileAnotherWriterHoldsTheLock(t *testing.T) {
	t.Setenv("KNIRV_EVIDENCE_DIR", t.TempDir())
	dir := t.TempDir()
	holder, err := evidence.OpenWritable(dir, "")
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Close()
	missing := filepath.Join(t.TempDir(), "none.sock")
	err = cmdSubmit([]string{"-socket", missing, "-index", dir, "-tier", "reference", "-jsonl", writeFixture(t), "-license", "CC0"})
	if !errors.Is(err, evidence.ErrIndexLocked) {
		t.Fatalf("direct write under another writer: want ErrIndexLocked, got %v", err)
	}
}

// While a daemon serves an index it holds that directory's writer lock, so a direct writer
// is refused for as long as the daemon is up.
func TestDaemonHoldsTheWriterLock(t *testing.T) {
	t.Setenv("KNIRV_EVIDENCE_DIR", t.TempDir())
	dir := t.TempDir()
	h, _ := serveDaemon(t, dir)
	if _, err := h.Index(); err != nil {
		t.Fatal(err)
	}
	if _, err := evidence.OpenWritable(dir, ""); !errors.Is(err, evidence.ErrIndexLocked) {
		t.Fatalf("a second writer while the daemon runs: want ErrIndexLocked, got %v", err)
	}
}

// A direct read while a writer holds the lock succeeds and changes nothing.
func TestDirectReadWhileAnotherWriterHoldsTheLock(t *testing.T) {
	t.Setenv("KNIRV_EVIDENCE_DIR", t.TempDir())
	dir := t.TempDir()
	holder, err := evidence.OpenWritable(dir, "")
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Close()
	missing := filepath.Join(t.TempDir(), "none.sock")
	if err := cmdStatus([]string{"-socket", missing, "-index", dir}); err != nil {
		t.Fatalf("direct status under a writer: %v", err)
	}
}

// A non-2xx answer from the daemon is an error to the caller, not an empty success.
func TestDaemonErrorStatusIsSurfaced(t *testing.T) {
	t.Setenv("KNIRV_EVIDENCE_DIR", t.TempDir())
	_, sock := serveDaemon(t, t.TempDir())
	c := newDaemonClient(sock)
	// Quarantine is refused by the daemon's ingest route with 400.
	_, err := ingestThroughDaemon(c, evidence.Batch{Tier: evidence.TierQuarantine, Docs: []evidence.Doc{{ID: "q", Text: "x", URL: "https://example.org", License: "CC0"}}})
	if err == nil || !strings.Contains(err.Error(), "400") {
		t.Fatalf("a 400 from the daemon was not surfaced: %v", err)
	}
}

// F1: a submit of documents that together exceed the daemon's 64 MiB body cap succeeds with
// the default batch size, because the CLI cuts batches by bytes. Each document is 7 MiB.
func TestSubmitLargeDocumentsUnderTheRouteCap(t *testing.T) {
	if testing.Short() {
		t.Skip("writes about 70 MiB of documents")
	}
	t.Setenv("KNIRV_EVIDENCE_DIR", t.TempDir())
	src := t.TempDir()
	const docs = 10
	unit := strings.Repeat("Mount Everest is 8849 metres high and lies on the border of Nepal and China. ", 7<<20/80)
	for i := 0; i < docs; i++ {
		p := filepath.Join(src, fmt.Sprintf("doc%02d.txt", i))
		if err := os.WriteFile(p, []byte(fmt.Sprintf("Document %d. %s", i, unit)), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	h, sock := serveDaemon(t, t.TempDir())
	if err := cmdSubmit([]string{"-socket", sock, "-tier", "reference", "-dir", src, "-license", "CC0"}); err != nil {
		t.Fatalf("default-batch submit of %d large documents: %v", docs, err)
	}
	ix, err := h.Index()
	if err != nil {
		t.Fatal(err)
	}
	if ix.Status().Spans == 0 {
		t.Fatal("the large submit wrote no passages")
	}
}
