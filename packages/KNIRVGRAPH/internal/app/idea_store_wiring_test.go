package app

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/KNIRV/KNIRV_NETWORK/KNIRVGRAPH/internal/locator"
)

// idea_store_wiring_test.go: T-348 wiring. The idea store lives under <home>/data/ideas,
// owner-only, and attaches before any idea exists.
func TestAttachIdeaStoreCreatesOwnerOnlyDirs(t *testing.T) {
	home := t.TempDir()
	nrv := locator.NewLocatorSystem("wiring-test", nil)
	if err := attachIdeaStore(nrv, home); err != nil {
		t.Fatalf("attach: %v", err)
	}
	info, err := os.Stat(filepath.Join(home, "data", "ideas"))
	if err != nil {
		t.Fatalf("ideas dir: %v", err)
	}
	if got := info.Mode().Perm(); got != 0o700 {
		t.Fatalf("ideas dir mode %o, want 700", got)
	}
}
