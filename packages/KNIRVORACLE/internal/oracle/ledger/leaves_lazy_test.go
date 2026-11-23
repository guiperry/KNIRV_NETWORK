package ledger

import (
	"os"
	"path/filepath"
	"testing"
)

// Open must not create the leaf-hash list. A fresh log gets its list on the
// first append, and a legacy log (records, no list) stays visibly missing.
func TestOpenDoesNotCreateLeafList(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state_log.json")
	lg, err := Open(path)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	if _, err := os.Stat(LeafListPath(path)); !os.IsNotExist(err) {
		t.Fatalf("Open must not create the leaf list (stat err=%v)", err)
	}
	if _, err := lg.Append("a", 1); err != nil {
		t.Fatalf("append: %v", err)
	}
	if err := lg.VerifyLeafList(); err != nil {
		t.Fatalf("list created by the first append must verify: %v", err)
	}
	lg.Close()
}

func TestLegacyLogStartupLeavesListMissingAndReportsIt(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state_log.json")
	lg, err := Open(path)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	if _, err := lg.Append("a", 1); err != nil {
		t.Fatalf("append: %v", err)
	}
	lg.Close()
	if err := os.Remove(LeafListPath(path)); err != nil {
		t.Fatalf("remove list: %v", err)
	}

	reopened, err := Open(path)
	if err != nil {
		t.Fatalf("open legacy log: %v", err)
	}
	defer reopened.Close()
	if err := reopened.VerifyLeafList(); err == nil {
		t.Fatal("legacy log with records and no list must fail the startup check")
	}
	if _, err := os.Stat(LeafListPath(path)); !os.IsNotExist(err) {
		t.Fatalf("startup must not create the list (stat err=%v)", err)
	}
}
