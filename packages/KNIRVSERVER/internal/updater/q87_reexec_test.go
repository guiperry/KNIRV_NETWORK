package updater

import (
	"errors"
	"os"
	"reflect"
	"syscall"
	"testing"
)

// Q87b (mutants V6, updater_ignores_ReexecEnv, M1 and M4).
//
// checkAndApply hands the self re-exec to execFn (a seam over syscall.Exec). These tests
// drive checkAndApply all the way to that call with every gate passing (valid signature
// and checksum, served by the e2e fixture) and BinaryPath a regular file so the renames
// succeed. execFn is replaced by a fake that records the path, argv and environment and
// returns a sentinel error, so the test process is never replaced and the exec arguments
// are observable.

// errFakeExec is returned by the fake exec. checkAndApply returns it unchanged.
var errFakeExec = errors.New("fake exec: not replaced")

type execCall struct {
	path string
	argv []string
	env  []string
}

// stubExec replaces execFn for the test and returns the slice the fake appends to.
func stubExec(t *testing.T) *[]execCall {
	t.Helper()
	var calls []execCall
	prev := execFn
	execFn = func(path string, argv []string, env []string) error {
		calls = append(calls, execCall{path: path, argv: argv, env: env})
		return errFakeExec
	}
	t.Cleanup(func() { execFn = prev })
	return &calls
}

func TestQ87BReexecEnvIsTakenFromConfig(t *testing.T) {
	pub, priv := e2eKeypair(t)
	payload := []byte("q87b-not-an-executable-image")
	fx := newE2EFixture(t, e2eRelease{
		binary:   payload,
		sig:      e2eSign(priv, payload),
		checksum: e2eSHA256Hex(payload),
	})
	bin := e2eInstallFile(t, "knirv-server v1")
	calls := stubExec(t)

	u := e2eUpdater(fx, bin, pub)
	consulted := 0
	u.cfg.ReexecEnv = func() []string {
		consulted++
		return []string{"Q87B_REEXEC=1"}
	}

	err := u.checkAndApply()
	if consulted != 1 {
		t.Fatalf("ReexecEnv was consulted %d times, want 1: the re-exec environment must come from cfg.ReexecEnv, not os.Environ()", consulted)
	}
	if !errors.Is(err, errFakeExec) {
		t.Fatalf("checkAndApply error = %v, want the fake exec error", err)
	}
	if len(*calls) != 1 {
		t.Fatalf("exec called %d times, want 1", len(*calls))
	}
	got := (*calls)[0]
	if !reflect.DeepEqual(got.env, []string{"Q87B_REEXEC=1"}) {
		t.Fatalf("exec env = %q, want the ReexecEnv result [Q87B_REEXEC=1]", got.env)
	}
}

// M4: the exec must run the installed binary (BinaryPath), not the previous one (.prev).
// The rename ran before exec, so BinaryPath now holds the new payload.
func TestQ87BExecRunsBinaryPathNotPrev(t *testing.T) {
	pub, priv := e2eKeypair(t)
	payload := []byte("q87b-not-an-executable-image")
	fx := newE2EFixture(t, e2eRelease{
		binary:   payload,
		sig:      e2eSign(priv, payload),
		checksum: e2eSHA256Hex(payload),
	})
	bin := e2eInstallFile(t, "knirv-server v1")
	calls := stubExec(t)

	u := e2eUpdater(fx, bin, pub)
	u.cfg.ReexecEnv = func() []string { return []string{"Q87B_REEXEC=1"} }

	if err := u.checkAndApply(); !errors.Is(err, errFakeExec) {
		t.Fatalf("checkAndApply error = %v, want the fake exec error", err)
	}
	if len(*calls) != 1 {
		t.Fatalf("exec called %d times, want 1", len(*calls))
	}
	got := (*calls)[0]
	if got.path != bin {
		t.Fatalf("exec path = %q, want BinaryPath %q (not the .prev copy)", got.path, bin)
	}
	if !reflect.DeepEqual(got.argv, os.Args) {
		t.Fatalf("exec argv = %q, want os.Args %q", got.argv, os.Args)
	}
	e2eAssertFile(t, bin, string(payload))
}

// nil ReexecEnv is the documented fallback to os.Environ(): the exec environment must be the
// process environment, and the fallback must be reached (the exec is still called).
func TestQ87BNilReexecEnvUsesOSEnviron(t *testing.T) {
	pub, priv := e2eKeypair(t)
	payload := []byte("q87b-not-an-executable-image")
	fx := newE2EFixture(t, e2eRelease{
		binary:   payload,
		sig:      e2eSign(priv, payload),
		checksum: e2eSHA256Hex(payload),
	})
	bin := e2eInstallFile(t, "knirv-server v1")
	calls := stubExec(t)

	u := e2eUpdater(fx, bin, pub)
	if u.cfg.ReexecEnv != nil {
		t.Fatal("test setup: ReexecEnv must be nil for the fallback case")
	}
	want := os.Environ()

	if err := u.checkAndApply(); !errors.Is(err, errFakeExec) {
		t.Fatalf("checkAndApply error = %v, want the fake exec error", err)
	}
	if len(*calls) != 1 {
		t.Fatalf("exec called %d times, want 1", len(*calls))
	}
	if !reflect.DeepEqual((*calls)[0].env, want) {
		t.Fatalf("exec env with nil ReexecEnv is not os.Environ(); got %d vars, want %d", len((*calls)[0].env), len(want))
	}
}

// N4d (F4, mutant XI): stubExec must put execFn back when its test ends. A fake left in place
// would make every later re-exec in this package run the fake instead of syscall.Exec. The
// check compares code pointers: the fake is a different function, and once the subtest ends
// execFn must again be the real syscall.Exec.
func TestQ87BStubExecRestoresSeam(t *testing.T) {
	realExec := reflect.ValueOf(syscall.Exec).Pointer()
	if got := reflect.ValueOf(execFn).Pointer(); got != realExec {
		t.Fatalf("execFn is not syscall.Exec before the stub test runs (pointer %#x, want %#x)", got, realExec)
	}
	t.Run("stubbed", func(t *testing.T) {
		stubExec(t)
		if reflect.ValueOf(execFn).Pointer() == realExec {
			t.Fatal("stubExec did not install the fake")
		}
	})
	if got := reflect.ValueOf(execFn).Pointer(); got != realExec {
		t.Fatalf("stubExec left the fake in execFn after its test ended (pointer %#x, want syscall.Exec %#x)", got, realExec)
	}
}
