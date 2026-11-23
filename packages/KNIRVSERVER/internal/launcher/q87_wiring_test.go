package launcher

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// Q87b wiring pin (mutant V4, no_reexec_wiring).
//
// The updater's self re-exec must receive the launcher's scrubbed admin token.
// That only happens if the updater.Config literal built in launcher.go sets
// ReexecEnv to launcherReexecEnv. Nothing else in the package calls that
// literal, so a dropped line would leave the re-exec without the token and no
// behavioural test would notice.
//
// This test reads launcher.go from disk. It pins the exact field assignment,
// inside the updater.New(updater.Config{...}) literal, exactly once. The
// directory defaults to the package directory; Q87B_SCAN_DIR points it at a
// mutated copy for mutation runs (a go test -overlay does not change what
// os.ReadFile sees).
func q87bScanDir() string {
	if d := os.Getenv("Q87B_SCAN_DIR"); d != "" {
		return d
	}
	return "."
}

func TestQ87BUpdaterWiringPinsReexecEnv(t *testing.T) {
	path := filepath.Join(q87bScanDir(), "launcher.go")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	src := string(raw)

	const open = "updater.New(updater.Config{"
	start := strings.Index(src, open)
	if start < 0 {
		t.Fatalf("%s: no %q literal; the wiring pin cannot be checked", path, open)
	}
	// The literal closes on the first "\t})" line after it (gofmt layout in launcher.go).
	endRel := strings.Index(src[start:], "\n\t})")
	if endRel < 0 {
		t.Fatalf("%s: updater.Config literal has no closing \\t}) after its start", path)
	}
	block := src[start : start+endRel]

	// Exactly one assignment of the right identifier, on its own line.
	re := regexp.MustCompile(`(?m)^\s*ReexecEnv:\s+launcherReexecEnv,\s*$`)
	if n := len(re.FindAllStringIndex(block, -1)); n != 1 {
		t.Fatalf("%s: updater.Config literal has %d lines `ReexecEnv: launcherReexecEnv,`, want exactly 1 (self re-exec would lose the admin token otherwise)", path, n)
	}
}
