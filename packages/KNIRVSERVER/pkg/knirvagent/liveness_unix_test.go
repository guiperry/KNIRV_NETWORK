//go:build !windows

package knirvagent

import (
	"os/exec"
	"testing"
)

// processAlive must see a running child as alive and an exited, reaped child as gone.
// The agent reaper relies on this: a false "gone" on a live agent removes its socket.
func TestProcessAliveTracksChildLifetime(t *testing.T) {
	cmd := exec.Command("sleep", "30")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer cmd.Process.Kill()
	if !processAlive(cmd.Process) {
		t.Fatal("running child reported gone")
	}
	if err := cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = cmd.Wait()
	if processAlive(cmd.Process) {
		t.Fatal("exited, reaped child reported alive")
	}
}
