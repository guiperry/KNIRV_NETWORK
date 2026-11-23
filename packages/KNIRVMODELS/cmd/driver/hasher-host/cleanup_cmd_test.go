package main

import (
	"strings"
	"testing"
)

// The device-side cleanup must ask the device binary to stop its own recorded
// instance. It must never run a name-based kill on the device.
func TestBuildCleanupSSHCommandUsesRecordedStop(t *testing.T) {
	cmd := buildCleanupSSHCommand("pw", "10.0.0.5")
	for _, want := range []string{"/tmp/hasher-server -stop", "-run-dir " + hasherRunDir, "root@10.0.0.5"} {
		if !strings.Contains(cmd, want) {
			t.Errorf("cleanup command %q lacks %q", cmd, want)
		}
	}
	for _, banned := range []string{"pkill", "killall", "kill -9"} {
		if strings.Contains(cmd, banned) {
			t.Errorf("cleanup command %q contains name-based kill %q", cmd, banned)
		}
	}
}
