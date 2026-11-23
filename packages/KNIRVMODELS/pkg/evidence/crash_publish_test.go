package evidence

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Crash-ordering tests for Ingest. Ported from the validator's overlay test
// (DIRECT_V_FixEV, zz_vEV_crash_test.go). Fault injection models a process that stops
// at a durable step; it does not model page-cache loss on power cut. The ordering
// argument (batch directory sync before any segment or ledger write) covers that case.

// crashCompleteMarkers lists every COMPLETE file under the index's segments dir.
func crashCompleteMarkers(root string) []string {
	var out []string
	_ = filepath.Walk(filepath.Join(root, "segments"), func(p string, info os.FileInfo, err error) error {
		if err == nil && info != nil && !info.IsDir() && filepath.Base(p) == "COMPLETE" {
			out = append(out, p)
		}
		return nil
	})
	return out
}

// crashLedgerLines counts the lines in the ledger; a missing ledger counts as zero.
func crashLedgerLines(root string) int {
	b, err := os.ReadFile(filepath.Join(root, "evidence_writes.jsonl"))
	if err != nil {
		return 0
	}
	return strings.Count(string(b), "\n")
}

// A snapshot is renamed into its prefix dir, then the directory sync (the group commit)
// fails before any segment is written. The batch must fail and publish nothing. A retry
// after reopen must ingest cleanly.
func TestCrashBetweenSnapshotRenameAndDirSync(t *testing.T) {
	root := t.TempDir()
	ix, err := Open(root, "")
	if err != nil {
		t.Fatal(err)
	}
	storeDir := ix.Store().dir
	faultHook = func(step, p string) error {
		if step == "syncdir" && strings.HasPrefix(p, storeDir+string(filepath.Separator)) {
			return errInjected
		}
		return nil
	}
	t.Cleanup(func() { faultHook = nil })

	_, ingestErr := ix.Ingest(Batch{Tier: TierReference, Docs: corpus(6)})
	faultHook = nil
	ix.Close()
	if ingestErr == nil {
		t.Fatal("snapshot dir sync failed but Ingest reported success: the batch went on to publish")
	}
	if c := crashCompleteMarkers(root); len(c) != 0 {
		t.Fatalf("a segment was published (COMPLETE) after a failed snapshot dir sync: %v", c)
	}
	if n := crashLedgerLines(root); n != 0 {
		t.Fatalf("ledger got %d line(s) after a failed snapshot dir sync", n)
	}

	ix2, err := Open(root, "")
	if err != nil {
		t.Fatalf("reopen after crash: %v", err)
	}
	defer ix2.Close()
	res, err := ix2.Ingest(Batch{Tier: TierReference, Docs: corpus(6)})
	if err != nil {
		t.Fatalf("retry after crash: %v", err)
	}
	if res.Docs != 6 {
		t.Fatalf("retry ingested %d docs, want 6 (nothing was recorded by the crashed batch)", res.Docs)
	}
	if c := crashCompleteMarkers(root); len(c) == 0 {
		t.Fatal("retry published no segment")
	}
}

// The third snapshot rename of a six-document batch fails. Same contract: nothing is
// published, so no COMPLETE marker may exist.
func TestCrashAtSnapshotRenameMidBatch(t *testing.T) {
	root := t.TempDir()
	ix, err := Open(root, "")
	if err != nil {
		t.Fatal(err)
	}
	defer ix.Close()

	calls := 0
	faultHook = func(step, _ string) error {
		if step == "rename" {
			calls++
			if calls == 3 {
				return errInjected
			}
		}
		return nil
	}
	t.Cleanup(func() { faultHook = nil })

	_, ingestErr := ix.Ingest(Batch{Tier: TierReference, Docs: corpus(6)})
	faultHook = nil
	if ingestErr == nil {
		t.Fatal("rename failed mid-batch but Ingest reported success")
	}
	if c := crashCompleteMarkers(root); len(c) != 0 {
		t.Fatalf("segment published after a failed rename: %v", c)
	}
}
