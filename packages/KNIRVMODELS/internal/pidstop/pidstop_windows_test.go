//go:build windows

package pidstop

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

func TestStopRecordedRefusesOnWindowsWithoutRemovingRecord(t *testing.T) {
	path := filepath.Join(t.TempDir(), "child.pid")
	if err := os.WriteFile(path, []byte("1234\nchild\n1\n"), FileMode); err != nil {
		t.Fatal(err)
	}
	out, err := StopRecorded(path, DefaultOps())
	if err == nil || out != Refused {
		t.Fatalf("StopRecorded = (%d, %v), want (Refused, error)", out, err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("pid file removed on refusal: %v", err)
	}
}

func TestKillSignalRefusesOnWindows(t *testing.T) {
	if err := killSignal(1234, syscall.SIGTERM); err == nil {
		t.Fatal("killSignal returned nil on windows")
	}
}
