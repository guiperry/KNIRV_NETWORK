package launcher

import (
	"bytes"
	"errors"
	"io/fs"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"syscall"
	"testing"

	"knirv-server/internal/pidstop"
)

// privateRunDir returns a t.TempDir() with mode 0700, the mode the launcher gives its
// own run dir. t.TempDir() alone is 0775 under a 002 umask, and the run dir check
// (correctly) refuses that. The chmod is per directory, so no process-wide umask changes.
func privateRunDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatalf("chmod run dir: %v", err)
	}
	return dir
}

// Check 3: when the app data dir cannot be resolved, the launcher run dir is an error. It
// is never the world-writable os.TempDir() fallback that mustAppDataDir would use.
func TestLauncherRunDirRefusesTempFallback(t *testing.T) {
	dir, err := launcherRunDirFrom(func() (string, error) {
		return "", errors.New("app data dir unavailable")
	})
	if err == nil {
		t.Fatalf("launcherRunDirFrom accepted an unavailable app data dir: %q", dir)
	}
	if dir != "" {
		t.Fatalf("launcherRunDirFrom returned %q alongside the error", dir)
	}
	if strings.HasPrefix(dir, os.TempDir()) {
		t.Fatalf("run dir fell back under the temp dir: %q", dir)
	}
}

// Normal path: the run dir is <app data dir>/run.
func TestLauncherRunDirUsesAppDataDir(t *testing.T) {
	appDir := t.TempDir()
	got, err := launcherRunDirFrom(func() (string, error) { return appDir, nil })
	if err != nil {
		t.Fatalf("launcherRunDirFrom: %v", err)
	}
	if want := filepath.Join(appDir, "run"); got != want {
		t.Fatalf("run dir %q, want %q", got, want)
	}
}

// A relative app data dir is made absolute, so pidstop accepts the run dir.
func TestLauncherRunDirRelativeAppDataDirMadeAbsolute(t *testing.T) {
	got, err := launcherRunDirFrom(func() (string, error) { return "rel-app-data", nil })
	if err != nil {
		t.Fatalf("launcherRunDirFrom: %v", err)
	}
	abs, _ := filepath.Abs("rel-app-data")
	if want := filepath.Join(abs, "run"); got != want {
		t.Fatalf("run dir %q, want %q", got, want)
	}
}

// Fail closed (N4c): an empty run dir (no usable app data dir) refuses the start. The child
// is never spawned, an ERROR is logged, and no pid file is written to the working directory.
func TestStartBackendChildEmptyRunDirRefusedBeforeStart(t *testing.T) {
	cmd := stopTestSleep(t)
	var logs bytes.Buffer
	prev := log.Writer()
	log.SetOutput(&logs)
	defer log.SetOutput(prev)

	err := startBackendChild("", cmd)
	if err == nil {
		t.Fatal("startBackendChild accepted an empty run dir; want an error (fail closed)")
	}
	if cmd.Process != nil {
		t.Fatalf("backend_server was spawned (pid %d) with no usable run dir", cmd.Process.Pid)
	}
	if !strings.Contains(logs.String(), "ERROR") || !strings.Contains(logs.String(), "no usable run dir") {
		t.Fatalf("no ERROR logged for the refused start; log: %q", logs.String())
	}
	if _, err := os.Stat(backendRecord + ".pid"); err == nil {
		t.Fatal("a pid record was written to the working directory for an empty run dir")
	}
}

// L1: an app data dir that is empty with no error is refused. filepath.Abs("") would
// otherwise make the run dir <working directory>/run.
func TestLauncherRunDirEmptyAppDataDirWithNilErrorRefused(t *testing.T) {
	dir, err := launcherRunDirFrom(func() (string, error) { return "", nil })
	if err == nil {
		t.Fatalf("launcherRunDirFrom accepted an empty app data dir: %q", dir)
	}
	if dir != "" {
		t.Fatalf("launcherRunDirFrom returned %q alongside the error", dir)
	}
}

// Fail closed (N4c, F5): a run dir that pidstop refuses (group-writable, 0775) makes
// startBackendChild return an error BEFORE any child is started (pidstop.CheckRunDir runs
// before cmd.Start). An ERROR is logged and no record is written into the untrusted dir.
func TestStartBackendChildUntrustedRunDirRefusedAndStopped(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o775); err != nil {
		t.Fatalf("chmod run dir: %v", err)
	}
	cmd := stopTestSleep(t)
	var logs bytes.Buffer
	prev := log.Writer()
	log.SetOutput(&logs)
	defer log.SetOutput(prev)

	err := startBackendChild(dir, cmd)
	if err == nil {
		t.Fatal("startBackendChild returned nil for an untrusted run dir; want an error (fail closed)")
	}
	if cmd.Process != nil {
		t.Fatalf("a child (pid %d) was spawned for an untrusted run dir; it must be refused before start", cmd.Process.Pid)
	}
	if _, err := os.Lstat(filepath.Join(dir, backendRecord+".pid")); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("a record was written into an untrusted run dir: %v", err)
	}
	if !strings.Contains(logs.String(), "ERROR") || !strings.Contains(logs.String(), "not trusted") {
		t.Fatalf("no ERROR logged for the refused run dir; log: %q", logs.String())
	}
}

// Section 6, refused record: killStaleBackend on a record in an untrusted (0775) run dir
// logs and returns. The record names a live child this test started, and the child must
// survive, because the refusal happens before any signal.
func TestKillStaleBackendRefusedRecordLeavesChildAlive(t *testing.T) {
	priv := privateRunDir(t)
	cmd := stopTestSleep(t)
	if err := cmd.Start(); err != nil {
		t.Fatalf("start child: %v", err)
	}
	// A valid record for the live child, written while the dir is still private.
	if err := pidstop.RecordCmd(priv, backendRecord, cmd); err != nil {
		t.Fatalf("RecordCmd: %v", err)
	}
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o775); err != nil {
		t.Fatalf("chmod run dir: %v", err)
	}
	if err := os.Rename(filepath.Join(priv, backendRecord+".pid"), filepath.Join(dir, backendRecord+".pid")); err != nil {
		t.Fatalf("move record into untrusted dir: %v", err)
	}
	var logs bytes.Buffer
	prev := log.Writer()
	log.SetOutput(&logs)
	defer log.SetOutput(prev)

	killStaleBackend(dir)

	// Signal(0) still succeeds on a zombie, so it cannot show that no signal was sent.
	// Wait4 with WNOHANG|WUNTRACED reports an exited, signalled or stopped (SIGSTOP/SIGTSTP)
	// child that has not been reported yet; a result of 0 means the child is still running
	// and untouched, so nothing reached it. Without WUNTRACED a stopped child is invisible.
	// A signal takes effect asynchronously, so poll for a bounded window: a signalled or
	// stopped child shows up within it, and a child that was never signalled stays at 0.
	var ws syscall.WaitStatus
	for i := 0; i < 30; i++ {
		wpid, werr := waitTestSleep(cmd, &ws, syscall.WNOHANG|syscall.WUNTRACED)
		if werr != nil {
			t.Fatalf("wait4 on child named by a refused record: %v", werr)
		}
		if wpid != 0 {
			t.Fatalf("child named by a refused record was signalled or stopped (wait status %v)", ws)
		}
		_ = syscall.Nanosleep(&syscall.Timespec{Nsec: 10 * 1000 * 1000}, nil)
	}
	if !strings.Contains(logs.String(), "not usable") {
		t.Fatalf("no warning logged for the refused record; log: %q", logs.String())
	}
	if _, err := os.Lstat(filepath.Join(dir, backendRecord+".pid")); err != nil {
		t.Fatalf("refused record was removed from the untrusted dir: %v", err)
	}
	// Clean up by PID: SIGKILL the test's own child and check it died by SIGKILL.
	if err := syscall.Kill(cmd.Process.Pid, syscall.SIGKILL); err != nil {
		t.Fatalf("SIGKILL own child: %v", err)
	}
	var end syscall.WaitStatus
	if _, err := waitTestSleep(cmd, &end, 0); err != nil {
		t.Fatalf("wait own child after SIGKILL: %v", err)
	}
	if !end.Signaled() || end.Signal() != syscall.SIGKILL {
		t.Fatalf("own child wait status %v; want death by SIGKILL", end)
	}
}

// stubRunDir replaces runDirFn for one test and restores it at cleanup (N4d).
func stubRunDir(t *testing.T, fn func() (string, error)) {
	t.Helper()
	prev := runDirFn
	runDirFn = fn
	t.Cleanup(func() { runDirFn = prev })
}

// N4d (F2, mutant XA): when the launcher run dir cannot be resolved, startBackend refuses the
// start. It returns the cause, logs an ERROR, builds no backend_server command, and does not
// reach the stale-kill. The second case checks that an error wins even when a dir is returned.
func TestStartBackendRunDirErrorRefusesStart(t *testing.T) {
	cases := []struct {
		name string
		dir  string
	}{
		{name: "empty dir", dir: ""},
		{name: "dir returned with the error", dir: privateRunDir(t)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cause := errors.New("run dir cause sentinel")
			stubRunDir(t, func() (string, error) { return tc.dir, cause })
			var logs bytes.Buffer
			prev := log.Writer()
			log.SetOutput(&logs)
			defer log.SetOutput(prev)

			app := &ServerApp{config: &Config{}}
			err := app.startBackend()
			if !errors.Is(err, cause) {
				t.Fatalf("startBackend error = %v, want the run dir cause", err)
			}
			if app.backendCmd != nil {
				t.Fatalf("a backend_server command was built with no run dir: %+v", app.backendCmd)
			}
			if !strings.Contains(logs.String(), "ERROR") || !strings.Contains(logs.String(), "cannot resolve the launcher run dir") {
				t.Fatalf("no ERROR logged for the refused start; log: %q", logs.String())
			}
			if strings.Contains(logs.String(), "Stopping any stale backend_server") {
				t.Fatalf("stale backend_server kill ran after the run dir was refused; log: %q", logs.String())
			}
		})
	}
}

// N4d (F3, mutant XE): with a resolvable run dir, startBackend stops the backend_server that an
// earlier launcher recorded there, before anything else. The stale child is one this test
// started itself. The run then ends at the enterprise refusal (no user tag), which comes after
// the stale-kill and before any backend_server command is started. Only that test child is
// signalled. KNIRV_APP_DATA_DIR points at a temp dir, so nothing touches the real app data dir.
func TestStartBackendStaleKillRunsWithResolvedRunDir(t *testing.T) {
	t.Setenv("KNIRV_APP_DATA_DIR", t.TempDir())
	t.Setenv("KNIRV_PUBLIC_URL", "")
	priv := privateRunDir(t)
	stale := stopTestSleep(t)
	if err := startBackendChild(priv, stale); err != nil {
		t.Fatalf("start stale child: %v", err)
	}
	stubRunDir(t, func() (string, error) { return priv, nil })
	var logs bytes.Buffer
	prev := log.Writer()
	log.SetOutput(&logs)
	defer log.SetOutput(prev)

	app := &ServerApp{config: &Config{Enterprise: true}}
	err := app.startBackend()
	if err == nil || !strings.Contains(err.Error(), "enterprise mode requires") {
		t.Fatalf("startBackend error = %v; want the enterprise refusal that ends the run after the stale-kill", err)
	}
	if app.backendCmd != nil && app.backendCmd.Process != nil {
		t.Fatalf("backend_server was started (pid %d) on the refused run", app.backendCmd.Process.Pid)
	}
	// The stale child must be signalled by the stale-kill. Poll (WNOHANG) for a bounded window.
	var ws syscall.WaitStatus
	stopped := false
	for i := 0; i < 500 && !stopped; i++ {
		wpid, werr := waitTestSleep(stale, &ws, syscall.WNOHANG|syscall.WUNTRACED)
		if werr != nil {
			t.Fatalf("wait4 on the stale child: %v", werr)
		}
		stopped = wpid != 0
		if !stopped {
			_ = syscall.Nanosleep(&syscall.Timespec{Nsec: 10 * 1000 * 1000}, nil)
		}
	}
	if !stopped {
		t.Fatal("the backend_server recorded in the run dir was not stopped by startBackend's stale-kill")
	}
	if !ws.Signaled() {
		t.Fatalf("stale child changed state without a signal (wait status %v)", ws)
	}
}

// N4e (mutant: refusal after the stale kill, or no refusal): an empty run dir with a nil error
// refuses the start before the stale-kill. startBackend returns an error, logs an ERROR,
// builds no backend_server command, and never logs the stale-kill step.
func TestStartBackendEmptyRunDirRefusedBeforeStaleKill(t *testing.T) {
	stubRunDir(t, func() (string, error) { return "", nil })
	var logs bytes.Buffer
	prev := log.Writer()
	log.SetOutput(&logs)
	defer log.SetOutput(prev)

	app := &ServerApp{config: &Config{}}
	err := app.startBackend()
	if err == nil || !strings.Contains(err.Error(), "empty launcher run dir") {
		t.Fatalf("startBackend error = %v; want the empty run dir refusal", err)
	}
	if app.backendCmd != nil {
		t.Fatalf("a backend_server command was built with an empty run dir: %+v", app.backendCmd)
	}
	if !strings.Contains(logs.String(), "ERROR") || !strings.Contains(logs.String(), "run dir is empty") {
		t.Fatalf("no ERROR logged for the empty run dir; log: %q", logs.String())
	}
	if strings.Contains(logs.String(), "Stopping any stale backend_server") || strings.Contains(logs.String(), "not usable") {
		t.Fatalf("stale backend_server kill ran for an empty run dir; log: %q", logs.String())
	}
}

// Scratch fix (N4d validator F1, mutant O5): stubRunDir must put runDirFn back when its test ends.
func TestStubRunDirRestoresSeam(t *testing.T) {
	before := reflect.ValueOf(runDirFn).Pointer()
	t.Run("stubbed", func(t *testing.T) {
		stubRunDir(t, func() (string, error) { return "", nil })
		if reflect.ValueOf(runDirFn).Pointer() == before {
			t.Fatal("stubRunDir did not install the fake")
		}
	})
	if got := reflect.ValueOf(runDirFn).Pointer(); got != before {
		t.Fatalf("stubRunDir left the fake in runDirFn after its test ended")
	}
}

// N4f: stopBackend resolves the run dir through runDirFn, the same seam startBackend uses.
// ForgetNamed runs (deferred) only when that resolution succeeds. The pidstop record in the
// dir is what shows it: ForgetNamed removes the record when it still names the child's pid.
// startStopBackendChild starts a sleep child and, when dir is set, records it there.
func startStopBackendChild(t *testing.T, dir string) (*ServerApp, *exec.Cmd) {
	t.Helper()
	cmd := stopTestSleep(t)
	if err := cmd.Start(); err != nil {
		t.Fatalf("start child: %v", err)
	}
	if dir != "" {
		if err := pidstop.RecordCmd(dir, backendRecord, cmd); err != nil {
			t.Fatalf("RecordCmd: %v", err)
		}
	}
	return &ServerApp{backendCmd: cmd}, cmd
}

// assertStopBackendStoppedChild checks that stopBackend reaped the child with SIGTERM, the
// same stop as before the seam change.
func assertStopBackendStoppedChild(t *testing.T, cmd *exec.Cmd) {
	t.Helper()
	if cmd.ProcessState == nil {
		t.Fatal("stopBackend returned without reaping the backend child")
	}
	ws, ok := cmd.ProcessState.Sys().(syscall.WaitStatus)
	if !ok || !ws.Signaled() || ws.Signal() != syscall.SIGTERM {
		t.Fatalf("backend child wait status %v; want death by SIGTERM", cmd.ProcessState)
	}
}

// Run dir resolution error: ForgetNamed is not called, so the record in the dir survives.
// The child is still stopped.
func TestStopBackendRunDirErrorSkipsForgetAndStillStops(t *testing.T) {
	dir := privateRunDir(t)
	app, cmd := startStopBackendChild(t, dir)
	stubRunDir(t, func() (string, error) { return dir, errors.New("app data dir unavailable") })

	app.stopBackend()

	assertStopBackendStoppedChild(t, cmd)
	if _, err := os.Lstat(filepath.Join(dir, backendRecord+".pid")); err != nil {
		t.Fatalf("record was forgotten although the run dir did not resolve: %v", err)
	}
}

// Run dir resolved to "" with a nil error: no panic, the child is still stopped as before.
func TestStopBackendEmptyRunDirStillStopsChild(t *testing.T) {
	app, cmd := startStopBackendChild(t, "")
	stubRunDir(t, func() (string, error) { return "", nil })

	app.stopBackend()

	assertStopBackendStoppedChild(t, cmd)
}

// Good run dir: ForgetNamed is called with that dir, so the record for the stopped child is removed.
func TestStopBackendGoodRunDirForgetsRecord(t *testing.T) {
	dir := privateRunDir(t)
	app, cmd := startStopBackendChild(t, dir)
	stubRunDir(t, func() (string, error) { return dir, nil })

	app.stopBackend()

	assertStopBackendStoppedChild(t, cmd)
	if _, err := os.Lstat(filepath.Join(dir, backendRecord+".pid")); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("record for the stopped child was not forgotten: %v", err)
	}
}
