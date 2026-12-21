package services

import (
	"os"
	"strings"
	"testing"
)

// A record for a PID that is not alive must be dropped without signalling
// anything. 2147483646 is far above any real PID on linux and darwin.
func TestCleanOrphansDropsStaleRecord(t *testing.T) {
	m := NewManager()
	svc := Service{Name: "stale", Command: "knirv-no-such-child", DataDir: t.TempDir()}
	if err := m.Register(svc); err != nil {
		t.Fatal(err)
	}
	if err := writePIDRecord(svc, 2147483646); err != nil {
		t.Fatal(err)
	}

	report := m.CleanOrphans()
	if len(report) != 1 || !strings.Contains(report[0], "record removed") {
		t.Fatalf("report = %q, want one stale-record line", report)
	}
	if _, err := os.Stat(pidRecordPath(svc)); !os.IsNotExist(err) {
		t.Fatalf("record still present after clean: %v", err)
	}
}

// An unreadable record is removed and reported, not left to block later starts.
func TestCleanOrphansDropsUnreadableRecord(t *testing.T) {
	m := NewManager()
	svc := Service{Name: "bad", Command: "x", DataDir: t.TempDir()}
	if err := m.Register(svc); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(pidRecordPath(svc), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}

	report := m.CleanOrphans()
	if len(report) != 1 || !strings.Contains(report[0], "unreadable") {
		t.Fatalf("report = %q, want one unreadable-record line", report)
	}
}

// A service with no data dir never has a record, so cleanup is a no-op.
func TestWritePIDRecordNoDataDirIsNoop(t *testing.T) {
	svc := Service{Name: "nodir", Command: "x"}
	if err := writePIDRecord(svc, 123); err != nil {
		t.Fatal(err)
	}
	if got := NewManager(); len(got.CleanOrphans()) != 0 {
		t.Fatal("expected no report with no registered services")
	}
}
