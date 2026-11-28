//go:build !windows

package bridge

import (
	"os"
	"os/exec"
	"testing"
)

// TestOrphanAliveTracksChildLifetime starts a child this test owns, checks that
// orphanAlive reports it alive, kills and reaps it, then checks it reports dead.
func TestOrphanAliveTracksChildLifetime(t *testing.T) {
	cmd := exec.Command("sleep", "30")
	if err := cmd.Start(); err != nil {
		t.Skipf("cannot start sleep: %v", err)
	}
	p := cmd.Process
	t.Cleanup(func() { _ = p.Kill(); _ = cmd.Wait() })

	alive, err := orphanAlive(p)
	if err != nil || !alive {
		t.Fatalf("running child: alive=%v err=%v, want alive=true err=nil", alive, err)
	}

	if err := p.Kill(); err != nil {
		t.Fatalf("kill child: %v", err)
	}
	_, _ = cmd.Process.Wait()

	alive, err = orphanAlive(p)
	if err != nil {
		t.Fatalf("reaped child: unexpected error %v", err)
	}
	if alive {
		t.Fatalf("reaped child reported alive")
	}
}

// TestOrphanAliveUnknownPIDIsDead checks a pid that cannot exist is reported dead.
func TestOrphanAliveUnknownPIDIsDead(t *testing.T) {
	p, err := os.FindProcess(0x7ffffff0)
	if err != nil {
		t.Skipf("FindProcess: %v", err)
	}
	alive, _ := orphanAlive(p)
	if alive {
		t.Fatalf("nonexistent pid reported alive")
	}
}
