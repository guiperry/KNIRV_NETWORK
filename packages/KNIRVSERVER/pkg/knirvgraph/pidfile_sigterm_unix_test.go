//go:build !windows

package knirvgraph

import (
	"path/filepath"
	"testing"
	"time"
)

// SIGTERM must reach a recorded child. The child is a shell named knirvgraph whose TERM trap
// writes a marker and exits. A SIGKILL escalation alone would not write the marker, so the
// marker proves the TERM was delivered.
func TestKillStaleGraphDeliversSIGTERMToRecordedChild(t *testing.T) {
	bin := f7CopyNamed(t, "/bin/sh", "knirvgraph")
	dir := t.TempDir()
	marker := filepath.Join(dir, "term")
	ready := filepath.Join(dir, "ready")
	c := f7Start(t, bin, "-c", `trap 'echo x > "$1"; exit 0' TERM; : > "$2"; while :; do sleep 0.1; done`, "sh", marker, ready)
	deadline := time.Now().Add(2 * time.Second)
	for !fileExists(ready) && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if !fileExists(ready) {
		t.Fatal("trap not installed")
	}
	p := f7Record(t, c.cmd.Process.Pid, f7StartOf(t, c.cmd.Process.Pid))
	killStaleGraph(p, "knirvgraph")
	if !fileExists(marker) {
		t.Fatal("SIGTERM was not delivered to the recorded child (no TERM trap marker)")
	}
}
