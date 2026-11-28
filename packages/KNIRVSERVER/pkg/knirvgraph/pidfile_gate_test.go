package knirvgraph

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// The unsupported-platform gate (Windows in production) must run before the record is parsed.
// A record written there has start 0, which readPIDRecord rejects; checking the record first
// would delete it as garbage and let Start proceed. These tests drive the gate with the seam.
func withStopCheck(t *testing.T, err error) {
	t.Helper()
	prev := stopCheck
	stopCheck = func() error { return err }
	t.Cleanup(func() { stopCheck = prev })
}

func TestKillStaleGraphKeepsRecordWhenPlatformCannotStop(t *testing.T) {
	gate := errors.New("unsupported platform")
	withStopCheck(t, gate)
	p := filepath.Join(t.TempDir(), "run", "knirvgraph.pid")
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	// The record a Windows build writes: pid, then start 0.
	if err := os.WriteFile(p, []byte("2147483000\n0\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := killStaleGraph(p, "knirvgraph"); !errors.Is(err, gate) {
		t.Fatalf("killStaleGraph = %v, want the gate error", err)
	}
	if _, err := os.Stat(p); err != nil {
		t.Fatalf("record removed on an unsupported platform: %v", err)
	}
}

func TestKillStaleGraphWithoutRecordIgnoresPlatformGate(t *testing.T) {
	withStopCheck(t, errors.New("unsupported platform"))
	p := filepath.Join(t.TempDir(), "run", "knirvgraph.pid")
	if err := killStaleGraph(p, "knirvgraph"); err != nil {
		t.Fatalf("no record: killStaleGraph = %v, want nil", err)
	}
}
