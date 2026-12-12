package wiring

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"testing"
)

// The stem-grant signature code runs the SDK's WASM core, which Go loads from a
// data directory. Like internal/authority's tests, seed a throwaway directory from
// KNIRVSDK/dist (the repo's pinned build). KNIRV_SDK_DATA_DIR, when set, wins.
// No key is read or stored: the tests sign with a fixed, throwaway test scalar.
func TestMain(m *testing.M) {
	cleanup := func() {}
	if os.Getenv("KNIRV_SDK_DATA_DIR") == "" {
		if dir, ok := seedCore(); ok {
			os.Setenv("KNIRV_SDK_DATA_DIR", dir)
			cleanup = func() { os.RemoveAll(dir) }
		}
	}
	code := m.Run()
	cleanup()
	os.Exit(code)
}

func seedCore() (string, bool) {
	matches, _ := filepath.Glob(filepath.Join("..", "..", "..", "..", "KNIRVSDK", "dist", "*", "knirv_core.wasm"))
	if len(matches) == 0 {
		return "", false
	}
	sort.Slice(matches, func(i, j int) bool {
		a, _ := os.Stat(matches[i])
		b, _ := os.Stat(matches[j])
		return a.ModTime().After(b.ModTime())
	})
	src := matches[0]
	version := filepath.Base(filepath.Dir(src))
	dir, err := os.MkdirTemp("", "wiring-core-")
	if err != nil {
		return "", false
	}
	if err := os.MkdirAll(filepath.Join(dir, version), 0o700); err != nil {
		return "", false
	}
	data, err := os.ReadFile(src)
	if err != nil {
		return "", false
	}
	if err := os.WriteFile(filepath.Join(dir, version, "knirv_core.wasm"), data, 0o600); err != nil {
		fmt.Fprintln(os.Stderr, "seed core:", err)
		return "", false
	}
	return dir, true
}
