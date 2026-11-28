//go:build windows

package pidstop

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

// TestStopRecordedRefusesOnWindows: on Windows a recorded pid is never signalled and the
// record is kept, so the outcome is Refused with a non-nil error.
func TestStopRecordedRefusesOnWindows(t *testing.T) {
	path := filepath.Join(t.TempDir(), "child.pid")
	if err := os.WriteFile(path, []byte("1234\nC:\\child.exe\n99\n"), FileMode); err != nil {
		t.Fatal(err)
	}
	out, err := StopRecorded(path, DefaultOps())
	if err == nil || out != Refused {
		t.Fatalf("StopRecorded = (%d, %v), want (Refused, error)", out, err)
	}
	if _, statErr := os.Stat(path); statErr != nil {
		t.Fatalf("pid file removed on refusal: %v", statErr)
	}
}

// TestKillSignalRefusesOnWindows: the Windows stub never calls kill(2).
func TestKillSignalRefusesOnWindows(t *testing.T) {
	if err := killSignal(1234, syscall.SIGTERM); err == nil {
		t.Fatal("killSignal returned nil on windows")
	}
}
