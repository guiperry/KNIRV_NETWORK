package knirvllama

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"knirvmodels/internal/pidstop"
)

// ownedChild starts a harmless sleep that this test owns. Only this pid is signalled.
func ownedChild(t *testing.T) *exec.Cmd {
	t.Helper()
	bin, err := exec.LookPath("sleep")
	if err != nil {
		t.Skipf("no sleep binary: %v", err)
	}
	cmd := exec.Command(bin, "60")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	return cmd
}

func TestKillStaleLlamaStopsRecordedChild(t *testing.T) {
	dir := t.TempDir()
	cmd := ownedChild(t)
	if err := pidstop.RecordCmd(dir, knirvllamaRecord, cmd); err != nil {
		t.Fatalf("RecordCmd: %v", err)
	}
	killStaleLlama(dir)
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("recorded child was not stopped")
	}
	if _, err := os.Stat(filepath.Join(dir, knirvllamaRecord+".pid")); !os.IsNotExist(err) {
		t.Errorf("pid record still present after stop: %v", err)
	}
}

func TestKillStaleLlamaForeignRecordLeavesChildAlive(t *testing.T) {
	dir := t.TempDir()
	cmd := ownedChild(t)
	path, _ := pidstop.PathFor(dir, knirvllamaRecord)
	if err := os.WriteFile(path, []byte("1\n"), 0600); err != nil { // legacy one-line record
		t.Fatal(err)
	}
	killStaleLlama(dir)
	if err := syscall.Kill(cmd.Process.Pid, 0); err != nil {
		t.Fatal("child with a legacy record was signalled")
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Error("legacy record was not removed")
	}
}

func TestKillStaleLlamaEmptyDirIsNoop(t *testing.T) {
	if err := killStaleLlama(""); err != nil {
		t.Fatalf("empty data dir: %v", err)
	}
}

func TestKillStaleLlamaRefusedFailsClosed(t *testing.T) {
	want := errors.New("refused for test")
	stopRecordedLlama = func(string, string) (pidstop.Outcome, error) {
		return pidstop.Refused, want
	}
	t.Cleanup(func() { stopRecordedLlama = pidstop.StopNamed })
	if err := killStaleLlama(t.TempDir()); !errors.Is(err, want) {
		t.Fatalf("killStaleLlama refusal = %v, want wrapped %v", err, want)
	}
}

func TestManagerStartRefusedRecordDoesNotStartChild(t *testing.T) {
	h := newHarness(t, ManagerConfig{StartTimeout: 20 * time.Second})
	want := errors.New("refused for test")
	killStale = func(string) error { return want }
	if err := h.m.Start(context.Background()); !errors.Is(err, want) {
		t.Fatalf("Start refusal = %v, want wrapped %v", err, want)
	}
	if pid := h.m.GetPID(); pid != 0 {
		t.Fatalf("Start launched child pid %d after refusal", pid)
	}
}

// A started child leaves its pid record behind while it runs, and Stop removes it once
// the child is reaped. Without the record a later manager cannot stop this child.
func TestStartWritesPidRecordThatStopRemoves(t *testing.T) {
	h := newHarness(t, ManagerConfig{StartTimeout: 20 * time.Second})
	if err := h.m.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(h.m.config.DataDir, knirvllamaRecord+".pid")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("no pid record after start: %v", err)
	}
	lines := strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n")
	if len(lines) != 3 {
		t.Fatalf("pid record has %d lines, want 3: %q", len(lines), raw)
	}
	if lines[0] != strconv.Itoa(h.m.GetPID()) {
		t.Fatalf("pid record names %s, child is %d", lines[0], h.m.GetPID())
	}
	if err := h.m.Stop(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("pid record still present after Stop: %v", err)
	}
}
