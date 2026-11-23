package validationchain

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"knirv-server/internal/pidstop"
)

const (
	fakeChildPid   = 4242
	fakeChildStart = uint64(777)
	fakeBinPath    = "/opt/knirv/validationchain"
)

var errFakeExtract = errors.New("fake extract: stop here")

// fakeChain is a stand-in process table for pidstop. No real process is ever signalled.
type fakeChain struct {
	alive   bool
	argv0   string
	start   uint64
	events  []string
	signals []syscall.Signal
}

func (f *fakeChain) ops() pidstop.Ops {
	return pidstop.Ops{
		Signal: func(pid int, sig syscall.Signal) error {
			if pid != fakeChildPid {
				return fmt.Errorf("unexpected pid %d", pid)
			}
			f.events = append(f.events, "signal")
			f.signals = append(f.signals, sig)
			f.alive = false
			return nil
		},
		Argv0: func(int) (string, bool) {
			if !f.alive {
				return "", false
			}
			return f.argv0, true
		},
		StartTime: func(int) (uint64, bool) {
			if !f.alive {
				return 0, false
			}
			return f.start, true
		},
		Sleep: func(time.Duration) {},
	}
}

// useFakeExtract replaces the binary staging step with one that records the call and fails,
// so Start never launches a real validation chain.
func useFakeExtract(t *testing.T, f *fakeChain) {
	t.Helper()
	prev := extractBinary
	extractBinary = func(string) (string, error) {
		f.events = append(f.events, "extract")
		return "", errFakeExtract
	}
	t.Cleanup(func() { extractBinary = prev })
}

// writeFakeRecord writes a pid record in the format pidstop reads: pid, binary, start time.
func writeFakeRecord(t *testing.T, dir string, pid int, binary string, start uint64) string {
	t.Helper()
	path := filepath.Join(dir, validationChainRecord+".pid")
	body := fmt.Sprintf("%d\n%s\n%d\n", pid, binary, start)
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func newTestChain(runDir string, f *fakeChain) *ValidationChain {
	ops := f.ops()
	return &ValidationChain{runDir: runDir, stopOps: &ops}
}

// privateDir returns a run dir that pidstop trusts (mode 0700, owned by this user). t.TempDir
// creates its subdirectories with the umask, which can leave them group-writable.
func privateDir(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "run")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	return dir
}

func fileExists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

func TestStaleChildRecordedIsStoppedBeforeStart(t *testing.T) {
	dir := privateDir(t)
	f := &fakeChain{alive: true, argv0: fakeBinPath, start: fakeChildStart}
	useFakeExtract(t, f)
	path := writeFakeRecord(t, dir, fakeChildPid, fakeBinPath, fakeChildStart)

	err := newTestChain(dir, f).Start(t.Context(), filepath.Join(dir, "vc.sock"), "key")
	if !errors.Is(err, errFakeExtract) {
		t.Fatalf("Start error = %v, want the fake extract error", err)
	}
	if got, want := f.events, []string{"signal", "extract"}; fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("order = %v, want %v (stale child must be stopped before staging a new one)", got, want)
	}
	if len(f.signals) != 1 || f.signals[0] != syscall.SIGTERM {
		t.Fatalf("signals = %v, want exactly one SIGTERM", f.signals)
	}
	if fileExists(path) {
		t.Fatal("stale record was not removed after its child was stopped")
	}
}

func TestReusedPidNotSignalledAndRecordCleared(t *testing.T) {
	dir := privateDir(t)
	// The pid now belongs to another program: same pid, different argv0.
	f := &fakeChain{alive: true, argv0: "/usr/bin/bash", start: fakeChildStart}
	useFakeExtract(t, f)
	path := writeFakeRecord(t, dir, fakeChildPid, fakeBinPath, fakeChildStart)

	_ = newTestChain(dir, f).Start(t.Context(), filepath.Join(dir, "vc.sock"), "key")
	if len(f.signals) != 0 {
		t.Fatalf("reused pid was signalled: %v", f.signals)
	}
	if fmt.Sprint(f.events) != "[extract]" {
		t.Fatalf("events = %v, want [extract]", f.events)
	}
	if fileExists(path) {
		t.Fatal("record naming a reused pid was not cleared")
	}
}

func TestSameArgv0DifferentStartTimeNotSignalled(t *testing.T) {
	dir := privateDir(t)
	f := &fakeChain{alive: true, argv0: fakeBinPath, start: fakeChildStart + 1}
	useFakeExtract(t, f)
	writeFakeRecord(t, dir, fakeChildPid, fakeBinPath, fakeChildStart)

	_ = newTestChain(dir, f).Start(t.Context(), filepath.Join(dir, "vc.sock"), "key")
	if len(f.signals) != 0 {
		t.Fatalf("pid with a different start time was signalled: %v", f.signals)
	}
}

func TestNoRecordLeavesStartUnchanged(t *testing.T) {
	dir := privateDir(t)
	f := &fakeChain{alive: true, argv0: fakeBinPath, start: fakeChildStart}
	useFakeExtract(t, f)

	err := newTestChain(dir, f).Start(t.Context(), filepath.Join(dir, "vc.sock"), "key")
	if !errors.Is(err, errFakeExtract) {
		t.Fatalf("Start error = %v, want the fake extract error", err)
	}
	if fmt.Sprint(f.events) != "[extract]" || len(f.signals) != 0 {
		t.Fatalf("events = %v signals = %v, want [extract] and no signal", f.events, f.signals)
	}
}

func TestUntrustedRunDirRefusedBeforeAnyStart(t *testing.T) {
	dir := privateDir(t)
	if err := os.Chmod(dir, 0o777); err != nil {
		t.Fatal(err)
	}
	f := &fakeChain{alive: true, argv0: fakeBinPath, start: fakeChildStart}
	useFakeExtract(t, f)
	path := writeFakeRecord(t, dir, fakeChildPid, fakeBinPath, fakeChildStart)

	err := newTestChain(dir, f).Start(t.Context(), filepath.Join(dir, "vc.sock"), "key")
	if err == nil {
		t.Fatal("Start succeeded with a group-writable run dir")
	}
	if len(f.events) != 0 || len(f.signals) != 0 {
		t.Fatalf("events = %v signals = %v, want nothing (refused before any start)", f.events, f.signals)
	}
	if !fileExists(path) {
		t.Fatal("record in an untrusted run dir was touched")
	}
}

func TestUnsetRunDirRefused(t *testing.T) {
	f := &fakeChain{alive: true, argv0: fakeBinPath, start: fakeChildStart}
	useFakeExtract(t, f)

	err := newTestChain("", f).Start(t.Context(), "/tmp/unused.sock", "key")
	if err == nil {
		t.Fatal("Start succeeded without a run dir")
	}
	if len(f.events) != 0 {
		t.Fatalf("events = %v, want none", f.events)
	}
}

func TestMissingRunDirAllowed(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "run")
	f := &fakeChain{alive: true, argv0: fakeBinPath, start: fakeChildStart}
	useFakeExtract(t, f)

	err := newTestChain(dir, f).Start(t.Context(), filepath.Join(dir, "vc.sock"), "key")
	if !errors.Is(err, errFakeExtract) {
		t.Fatalf("Start error = %v, want the fake extract error (a missing run dir is created later)", err)
	}
	if fmt.Sprint(f.events) != "[extract]" {
		t.Fatalf("events = %v, want [extract]", f.events)
	}
}

func TestGarbageRecordRemovedWithoutSignal(t *testing.T) {
	dir := privateDir(t)
	f := &fakeChain{alive: true, argv0: fakeBinPath, start: fakeChildStart}
	useFakeExtract(t, f)
	path := filepath.Join(dir, validationChainRecord+".pid")
	if err := os.WriteFile(path, []byte("not a record\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	_ = newTestChain(dir, f).Start(t.Context(), filepath.Join(dir, "vc.sock"), "key")
	if len(f.signals) != 0 {
		t.Fatalf("garbage record led to a signal: %v", f.signals)
	}
	if fileExists(path) {
		t.Fatal("garbage record was not removed")
	}
}

// spawnChild starts a real child in its own process group. Only the test starts and signals it.
func spawnChild(t *testing.T, argv ...string) *exec.Cmd {
	t.Helper()
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Skipf("cannot start %v: %v", argv, err)
	}
	return cmd
}

// monitored returns a ValidationChain that owns cmd and runs monitorProcess, the goroutine that
// observes the child's exit. done is closed when the monitor returns. The chain is running until
// Stop is called, so a restart is never attempted in these tests. Cleanup kills the child's group
// and waits for the monitor, so no child or goroutine outlives the test.
func monitored(t *testing.T, dir string, cmd *exec.Cmd) (*ValidationChain, <-chan struct{}) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	vc := &ValidationChain{runDir: dir, running: true, ctx: ctx, cancelFunc: cancel, cmd: cmd}
	done := make(chan struct{})
	go func() {
		vc.monitorProcess("/nonexistent/validationchain")
		close(done)
	}()
	t.Cleanup(func() {
		_ = vc.Stop()
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Error("monitor did not return after the child exited")
		}
	})
	return vc, done
}

// waitClosed waits for ch to close and fails the test if it does not within a few seconds.
func waitClosed(t *testing.T, ch <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(5 * time.Second):
		t.Fatalf("%s did not happen in time", what)
	}
}

// awaitFile waits until path exists, so a child has reached the point the test relies on.
func awaitFile(t *testing.T, path string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !fileExists(path) {
		if time.Now().After(deadline) {
			t.Fatalf("%s was never created", path)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// TestCleanStopRemovesRecord: a child that exits on SIGTERM. Stop sends the signal, and the
// record is removed once monitorProcess observes the exit.
func TestCleanStopRemovesRecord(t *testing.T) {
	dir := privateDir(t)
	cmd := spawnChild(t, "/bin/sleep", "30")
	if err := pidstop.RecordCmd(dir, validationChainRecord, cmd); err != nil {
		t.Fatalf("RecordCmd: %v", err)
	}
	path := filepath.Join(dir, validationChainRecord+".pid")
	vc, done := monitored(t, dir, cmd)

	if err := vc.Stop(); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	waitClosed(t, done, "child exit after Stop")
	if fileExists(path) {
		t.Fatal("record still present after the child exited on Stop")
	}
}

// TestStopKeepsRecordWhileChildAlive: a child that ignores SIGTERM. Stop returns with the child
// still alive, and the record must stay until the exit is observed.
func TestStopKeepsRecordWhileChildAlive(t *testing.T) {
	dir := privateDir(t)
	ready := filepath.Join(t.TempDir(), "ready")
	// The trap is installed before the ready file appears, so Stop cannot race it. exec keeps the
	// ignored SIGTERM disposition for sleep.
	cmd := spawnChild(t, "/bin/sh", "-c", "trap '' TERM; touch "+ready+"; exec /bin/sleep 30")
	awaitFile(t, ready)
	if err := pidstop.RecordCmd(dir, validationChainRecord, cmd); err != nil {
		t.Fatalf("RecordCmd: %v", err)
	}
	path := filepath.Join(dir, validationChainRecord+".pid")
	vc, done := monitored(t, dir, cmd)

	stopStart := time.Now()
	if err := vc.Stop(); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	// Stop only sends SIGTERM and returns. A Stop that waits for the child would block here.
	if d := time.Since(stopStart); d > time.Second {
		t.Fatalf("Stop took %v; it must return without waiting for the child", d)
	}
	select {
	case <-done:
		t.Fatal("child exited on SIGTERM; the test needs a child that ignores it")
	case <-time.After(300 * time.Millisecond):
	}
	if !fileExists(path) {
		t.Fatal("record removed while the child was still alive after Stop")
	}

	_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	waitClosed(t, done, "child exit after SIGKILL")
	if fileExists(path) {
		t.Fatal("record not removed once the child exit was observed")
	}
}

// TestExitForgetsOnlyOwnRecord: after Stop, a newer launcher writes a record for another pid. The
// exit of the old child must not remove it.
func TestExitForgetsOnlyOwnRecord(t *testing.T) {
	dir := privateDir(t)
	ready := filepath.Join(t.TempDir(), "ready")
	cmd := spawnChild(t, "/bin/sh", "-c", "trap '' TERM; touch "+ready+"; exec /bin/sleep 30")
	awaitFile(t, ready)
	if err := pidstop.RecordCmd(dir, validationChainRecord, cmd); err != nil {
		t.Fatalf("RecordCmd: %v", err)
	}
	path := filepath.Join(dir, validationChainRecord+".pid")
	vc, done := monitored(t, dir, cmd)
	if err := vc.Stop(); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	const newerPid = 999999
	writeFakeRecord(t, dir, newerPid, fakeBinPath, fakeChildStart)

	_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	waitClosed(t, done, "child exit after SIGKILL")
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("record of a newer start was removed by the old child's exit: %v", err)
	}
	if !strings.HasPrefix(string(body), fmt.Sprintf("%d\n", newerPid)) {
		t.Fatalf("record now %q, want the newer pid %d kept", body, newerPid)
	}
}

// TestLauncherDeathStopsStaleChild: the launcher died without stopping its child, so no monitor
// and no Stop ran. A new Start must stop the recorded child before it stages a new one.
func TestLauncherDeathStopsStaleChild(t *testing.T) {
	dir := privateDir(t)
	cmd := spawnChild(t, "/bin/sleep", "30")
	reaped := make(chan struct{})
	go func() { _ = cmd.Wait(); close(reaped) }()
	t.Cleanup(func() { _ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL); <-reaped })
	if err := pidstop.RecordCmd(dir, validationChainRecord, cmd); err != nil {
		t.Fatalf("RecordCmd: %v", err)
	}
	path := filepath.Join(dir, validationChainRecord+".pid")

	f := &fakeChain{}
	useFakeExtract(t, f)
	vc := &ValidationChain{runDir: dir}
	err := vc.Start(t.Context(), filepath.Join(dir, "vc.sock"), "key")
	if !errors.Is(err, errFakeExtract) {
		t.Fatalf("Start error = %v, want the fake extract error", err)
	}
	// The stale child is /bin/sleep, which dies on SIGTERM at once. The deadline is generous so a
	// loaded machine does not fail the test, and a failure reports the child's /proc state.
	select {
	case <-reaped:
	case <-time.After(20 * time.Second):
		stat, _ := os.ReadFile(filepath.Join("/proc", strconv.Itoa(cmd.Process.Pid), "stat"))
		t.Fatalf("stale child exit did not happen in time; pid %d /proc stat %q", cmd.Process.Pid, stat)
	}
	if fileExists(path) {
		t.Fatal("record of the stale child was not removed")
	}
	if fmt.Sprint(f.events) != "[extract]" {
		t.Fatalf("events = %v, want [extract]", f.events)
	}
}

// TestHealthFailureForgetsRecordAfterExit: the child never serves /health. Start must kill it,
// wait for its exit, and forget its pid record before it returns the health error.
func TestHealthFailureForgetsRecordAfterExit(t *testing.T) {
	dir := privateDir(t)
	prevDir := validationChainDataDir
	validationChainDataDir = filepath.Join(dir, "data")
	t.Cleanup(func() { validationChainDataDir = prevDir })
	prevHealth := healthTimeout
	healthTimeout = time.Second
	t.Cleanup(func() { healthTimeout = prevHealth })

	// A stub binary that runs but never serves /health.
	bin := filepath.Join(dir, "vc-stub")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\nexec /bin/sleep 30\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	prevExtract := extractBinary
	extractBinary = func(string) (string, error) { return bin, nil }
	t.Cleanup(func() { extractBinary = prevExtract })

	vc := &ValidationChain{runDir: dir}
	t.Cleanup(func() {
		if vc.cmd != nil && vc.cmd.Process != nil {
			_ = syscall.Kill(-vc.cmd.Process.Pid, syscall.SIGKILL)
		}
	})
	err := vc.Start(t.Context(), filepath.Join(dir, "vc.sock"), "key")
	if err == nil || !strings.Contains(err.Error(), "health") {
		t.Fatalf("Start error = %v, want a health-check failure", err)
	}
	if vc.cmd == nil || vc.cmd.ProcessState == nil {
		t.Fatal("the failed child was not waited for before Start returned")
	}
	if fileExists(filepath.Join(dir, validationChainRecord+".pid")) {
		t.Fatal("record not forgotten after the health-failure exit was observed")
	}
}

// TestProductionDefaultsPinned fails if a production default drifts. The seams above are
// overridden by tests, so without this check a default changed in manager.go would go unnoticed.
func TestProductionDefaultsPinned(t *testing.T) {
	if healthTimeout != 30*time.Second {
		t.Fatalf("healthTimeout default = %v, want 30s", healthTimeout)
	}
	if validationChainDataDir != "/var/lib/knirvserver/validationchain/data" {
		t.Fatalf("validationChainDataDir default = %q", validationChainDataDir)
	}
}
