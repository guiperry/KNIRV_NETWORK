package app

import (
	"os"
	"path/filepath"
	"testing"
)

// KNIRV_APP_DATA_DIR unset: KillDataminer finds no record location and signals nothing.
func TestKillDataminerWithoutAppDataDirSignalsNothing(t *testing.T) {
	t.Setenv("KNIRV_APP_DATA_DIR", "")
	if err := KillDataminer(); err != nil {
		t.Fatalf("KillDataminer with KNIRV_APP_DATA_DIR unset: %v", err)
	}
}

func TestStopRecordedDataminerNoRecordIsNoop(t *testing.T) {
	if err := stopRecordedDataminer(t.TempDir()); err != nil {
		t.Fatalf("no record: %v", err)
	}
}

// A two-line record from an older version is not ours: it is removed, and the
// error is returned before any signal could be sent.
func TestStopRecordedDataminerTwoLineRecordRemoved(t *testing.T) {
	dir := t.TempDir()
	run := filepath.Join(dir, "run")
	if err := os.MkdirAll(run, 0755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(run, "data-mapper.pid")
	if err := os.WriteFile(path, []byte("4242\n/opt/knirv/bin/data-mapper\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := stopRecordedDataminer(dir); err != nil {
		t.Fatalf("two-line record: %v", err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("two-line record not removed: %v", err)
	}
}

func TestStopRecordedDataminerGarbageRecordRemoved(t *testing.T) {
	dir := t.TempDir()
	run := filepath.Join(dir, "run")
	if err := os.MkdirAll(run, 0755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(run, "data-mapper.pid")
	if err := os.WriteFile(path, []byte("garbage\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := stopRecordedDataminer(dir); err != nil {
		t.Fatalf("garbage record: %v", err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("garbage record not removed: %v", err)
	}
}
