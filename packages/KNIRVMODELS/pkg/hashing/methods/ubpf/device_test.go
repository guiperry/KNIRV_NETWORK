package ubpf

import (
	"os/exec"
	"testing"
)

// stopOwnedCGMiner must be a no-op when this method never started a CGMiner.
func TestStopOwnedCGMinerWithoutChildIsNoop(t *testing.T) {
	m := NewUbpfMethod("/dev/null", "/nonexistent/cgminer")
	m.stopOwnedCGMiner()
	if m.cgminerCmd != nil {
		t.Fatal("cgminerCmd should stay nil")
	}
}

// A cmd that was never started has no process to signal: it is dropped, nothing else happens.
func TestStopOwnedCGMinerClearsNeverStartedCmd(t *testing.T) {
	m := NewUbpfMethod("/dev/null", "/nonexistent/cgminer")
	m.cgminerCmd = &exec.Cmd{}
	m.stopOwnedCGMiner()
	if m.cgminerCmd != nil {
		t.Fatal("cgminerCmd not cleared after stop")
	}
}
