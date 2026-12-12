package oracle

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"testing"
)

// seedSDKCore points KNIRV_SDK_DATA_DIR at a private, per-test directory that
// holds a copy of the SDK core module, so Oracle tests no longer depend on a
// shared, hand-seeded directory (/tmp/knirvseed) that goes stale when the SDK
// core is rebuilt.
//
// The core is taken from KNIRV_SDK_DATA_DIR when that variable is set (the
// gate seeds it), otherwise from the in-repo KNIRVSDK/dist/<version> directory.
// Whatever is copied must hash to the digest the SDK pins in
// go-package/internal/core/stamp.go. If no core with that digest is found the
// test FAILS with a message that names the pin and what was found; it is never
// skipped, because a skipped Oracle test would look green without exercising
// the SDK.
func seedSDKCore(t *testing.T) {
	t.Helper()

	_, thisFile, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("seedSDKCore: cannot locate the test source directory")
	}
	// <pkg>/internal/oracle/sdk_seed_test.go -> the packages directory.
	packages := filepath.Join(filepath.Dir(thisFile), "..", "..", "..")
	stamp := filepath.Join(packages, "KNIRVSDK", "go-package", "internal", "core", "stamp.go")
	stampSrc, err := os.ReadFile(stamp)
	if err != nil {
		t.Fatalf("seedSDKCore: cannot read the SDK pin %s: %v", stamp, err)
	}
	version := stampConst(t, stamp, stampSrc, "Version")
	pin := stampConst(t, stamp, stampSrc, "Digest")

	var source string
	if dir := os.Getenv("KNIRV_SDK_DATA_DIR"); dir != "" {
		source = filepath.Join(dir, version, "knirv_core.wasm")
	} else {
		source = filepath.Join(packages, "KNIRVSDK", "dist", version, "knirv_core.wasm")
	}
	core, err := os.ReadFile(source)
	if err != nil {
		t.Fatalf("seedSDKCore: no SDK core at %s (%v); want a knirv_core.wasm whose sha256 is the pinned %s (%s). "+
			"Seed KNIRV_SDK_DATA_DIR/%s/knirv_core.wasm with that core", source, err, pin, stamp, version)
	}
	sum := sha256.Sum256(core)
	if got := hex.EncodeToString(sum[:]); got != pin {
		t.Fatalf("seedSDKCore: SDK core %s has sha256 %s, want the pinned %s (%s); rebuild or reseed the core", source, got, pin, stamp)
	}

	dataDir := t.TempDir()
	dst := filepath.Join(dataDir, version)
	if err := os.MkdirAll(dst, 0o755); err != nil {
		t.Fatalf("seedSDKCore: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dst, "knirv_core.wasm"), core, 0o644); err != nil {
		t.Fatalf("seedSDKCore: %v", err)
	}
	t.Setenv("KNIRV_SDK_DATA_DIR", dataDir)
}

// stampConst reads one string constant (Version or Digest) from stamp.go.
func stampConst(t *testing.T, path string, src []byte, name string) string {
	t.Helper()
	m := regexp.MustCompile(`(?m)^\s*` + name + `\s*=\s*"([^"]+)"`).FindSubmatch(src)
	if m == nil {
		t.Fatalf("seedSDKCore: no %s constant in %s", name, path)
	}
	return string(m[1])
}
