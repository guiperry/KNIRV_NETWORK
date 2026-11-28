package launcher

import (
	"bytes"
	"log"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// synthetic value only; never a real credential
const testOraclePassword = "synthetic-oracle-pass-7f3a"

// captureOracleLog redirects the standard logger for one test.
func captureOracleLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	prev := log.Writer()
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(prev) })
	return &buf
}

// writeOracleSecret writes content to a new file with exactly mode (umask cannot widen it).
func writeOracleSecret(t *testing.T, content string, mode os.FileMode) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "oracle.pass")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
	return path
}

// unsetOracleEnv clears both variables for the test and restores them afterwards.
func unsetOracleEnv(t *testing.T) {
	t.Helper()
	t.Setenv(oracleKeyPasswordEnv, "")
	t.Setenv(oracleKeyPasswordFileEnv, "")
	_ = os.Unsetenv(oracleKeyPasswordEnv)
	_ = os.Unsetenv(oracleKeyPasswordFileEnv)
}

func TestOracleKeyPasswordFileLoadsAndTrimsOneNewline(t *testing.T) {
	cases := []struct {
		name, content, want string
	}{
		{"single trailing newline", testOraclePassword + "\n", testOraclePassword},
		{"no trailing newline", testOraclePassword, testOraclePassword},
		{"only one newline removed", "a\n\n", "a\n"},
		{"CRLF keeps the carriage return", testOraclePassword + "\r\n", testOraclePassword + "\r"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			unsetOracleEnv(t)
			logs := captureOracleLog(t)
			path := writeOracleSecret(t, tc.content, 0o600)
			t.Setenv(oracleKeyPasswordFileEnv, path)

			if err := resolveOracleKeyPasswordFile(); err != nil {
				t.Fatalf("resolve: %v", err)
			}
			if got := os.Getenv(oracleKeyPasswordEnv); got != tc.want {
				t.Fatalf("ORACLE_KEY_PASSWORD = %q, want %q", got, tc.want)
			}
			if strings.Contains(logs.String(), tc.want) {
				t.Fatalf("password value appeared in log output")
			}
		})
	}
}

func TestOracleKeyPasswordFileRefusesLooseModes(t *testing.T) {
	for _, mode := range []os.FileMode{0o644, 0o640, 0o604, 0o620, 0o700} {
		t.Run(mode.String(), func(t *testing.T) {
			unsetOracleEnv(t)
			logs := captureOracleLog(t)
			path := writeOracleSecret(t, testOraclePassword+"\n", mode)
			t.Setenv(oracleKeyPasswordFileEnv, path)

			err := resolveOracleKeyPasswordFile()
			if err == nil {
				t.Fatalf("mode %04o accepted; want refusal", mode.Perm())
			}
			if !strings.Contains(err.Error(), "too open") {
				t.Fatalf("error = %v, want mode refusal", err)
			}
			if os.Getenv(oracleKeyPasswordEnv) != "" {
				t.Fatalf("refused file still set ORACLE_KEY_PASSWORD")
			}
			if strings.Contains(err.Error()+logs.String(), testOraclePassword) {
				t.Fatalf("password value leaked into error or log")
			}
		})
	}
}

// The setuid, setgid and sticky bits are refused even though the permission bits are 0600.
func TestOracleKeyPasswordFileRefusesSpecialBits(t *testing.T) {
	for _, mode := range []os.FileMode{os.ModeSetuid | 0o600, os.ModeSetgid | 0o600, os.ModeSticky | 0o600} {
		t.Run(mode.String(), func(t *testing.T) {
			unsetOracleEnv(t)
			logs := captureOracleLog(t)
			path := writeOracleSecret(t, testOraclePassword+"\n", mode)
			t.Setenv(oracleKeyPasswordFileEnv, path)

			err := resolveOracleKeyPasswordFile()
			if err == nil {
				t.Fatalf("mode %s accepted; want refusal", mode)
			}
			if !strings.Contains(err.Error(), "too open") {
				t.Fatalf("error = %v, want mode refusal", err)
			}
			if os.Getenv(oracleKeyPasswordEnv) != "" {
				t.Fatalf("refused file still set ORACLE_KEY_PASSWORD")
			}
			if strings.Contains(err.Error()+logs.String(), testOraclePassword) {
				t.Fatalf("password value leaked into error or log")
			}
		})
	}
}

func TestOracleKeyPasswordFileAcceptsStricterModes(t *testing.T) {
	for _, mode := range []os.FileMode{0o600, 0o400} {
		t.Run(mode.String(), func(t *testing.T) {
			unsetOracleEnv(t)
			captureOracleLog(t)
			t.Setenv(oracleKeyPasswordFileEnv, writeOracleSecret(t, testOraclePassword+"\n", mode))
			if err := resolveOracleKeyPasswordFile(); err != nil {
				t.Fatalf("mode %04o refused: %v", mode.Perm(), err)
			}
		})
	}
}

func TestOracleKeyPasswordFileRefusesSymlink(t *testing.T) {
	unsetOracleEnv(t)
	captureOracleLog(t)
	target := writeOracleSecret(t, testOraclePassword+"\n", 0o600)
	link := filepath.Join(t.TempDir(), "link.pass")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	t.Setenv(oracleKeyPasswordFileEnv, link)
	if err := resolveOracleKeyPasswordFile(); err == nil {
		t.Fatal("symbolic link accepted; want refusal")
	}
	if os.Getenv(oracleKeyPasswordEnv) != "" {
		t.Fatal("symlink refusal still set ORACLE_KEY_PASSWORD")
	}
}

func TestOracleKeyPasswordFileRefusesDirectory(t *testing.T) {
	unsetOracleEnv(t)
	captureOracleLog(t)
	t.Setenv(oracleKeyPasswordFileEnv, t.TempDir())
	if err := resolveOracleKeyPasswordFile(); err == nil || !strings.Contains(err.Error(), "not a regular file") {
		t.Fatalf("directory: err = %v, want not-a-regular-file refusal", err)
	}
}

func TestOracleKeyPasswordFileRefusesFIFOWithoutBlocking(t *testing.T) {
	unsetOracleEnv(t)
	captureOracleLog(t)
	fifo := filepath.Join(t.TempDir(), "pass.fifo")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Skipf("mkfifo unavailable: %v", err)
	}
	t.Setenv(oracleKeyPasswordFileEnv, fifo)

	done := make(chan error, 1)
	go func() { done <- resolveOracleKeyPasswordFile() }()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("FIFO accepted; want refusal")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("resolve blocked on a FIFO")
	}
}

func TestOracleKeyPasswordFileRefusesForeignOwner(t *testing.T) {
	unsetOracleEnv(t)
	captureOracleLog(t)
	path := writeOracleSecret(t, testOraclePassword+"\n", 0o600)
	prev := oracleKeyPasswordEUID
	oracleKeyPasswordEUID = func() int { return os.Geteuid() + 1 }
	t.Cleanup(func() { oracleKeyPasswordEUID = prev })
	t.Setenv(oracleKeyPasswordFileEnv, path)
	if err := resolveOracleKeyPasswordFile(); err == nil || !strings.Contains(err.Error(), "owned by the effective user") {
		t.Fatalf("foreign owner: err = %v, want ownership refusal", err)
	}
}

func TestOracleKeyPasswordFileRefusesEmptyAndOversize(t *testing.T) {
	cases := map[string]string{
		"empty":    "",
		"newline":  "\n",
		"oversize": strings.Repeat("x", oracleKeyPasswordFileMax+1),
	}
	for name, content := range cases {
		t.Run(name, func(t *testing.T) {
			unsetOracleEnv(t)
			captureOracleLog(t)
			t.Setenv(oracleKeyPasswordFileEnv, writeOracleSecret(t, content, 0o600))
			if err := resolveOracleKeyPasswordFile(); err == nil {
				t.Fatalf("%s file accepted; want refusal", name)
			}
		})
	}
}

// The size cap is observable at the boundary: exactly 4096 bytes is accepted, 4097 is refused.
func TestOracleKeyPasswordFileSizeCapBoundary(t *testing.T) {
	unsetOracleEnv(t)
	captureOracleLog(t)
	t.Setenv(oracleKeyPasswordFileEnv, writeOracleSecret(t, strings.Repeat("x", 4096), 0o600))
	if err := resolveOracleKeyPasswordFile(); err != nil {
		t.Fatalf("4096-byte file refused: %v", err)
	}

	unsetOracleEnv(t)
	captureOracleLog(t)
	t.Setenv(oracleKeyPasswordFileEnv, writeOracleSecret(t, strings.Repeat("x", 4097), 0o600))
	if err := resolveOracleKeyPasswordFile(); err == nil {
		t.Fatal("4097-byte file accepted; want refusal")
	}
	if os.Getenv(oracleKeyPasswordEnv) != "" {
		t.Fatal("oversize refusal still set ORACLE_KEY_PASSWORD")
	}
}

func TestOracleKeyPasswordFileMissingIsError(t *testing.T) {
	unsetOracleEnv(t)
	captureOracleLog(t)
	t.Setenv(oracleKeyPasswordFileEnv, filepath.Join(t.TempDir(), "absent.pass"))
	if err := resolveOracleKeyPasswordFile(); err == nil {
		t.Fatal("missing file accepted")
	}
}

func TestOracleKeyPasswordFileWinsOverEnvAndWarnsOnce(t *testing.T) {
	unsetOracleEnv(t)
	logs := captureOracleLog(t)
	t.Setenv(oracleKeyPasswordEnv, "environment-value-should-lose")
	t.Setenv(oracleKeyPasswordFileEnv, writeOracleSecret(t, testOraclePassword+"\n", 0o600))

	if err := resolveOracleKeyPasswordFile(); err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if got := os.Getenv(oracleKeyPasswordEnv); got != testOraclePassword {
		t.Fatal("file did not win over the environment value")
	}
	if n := strings.Count(logs.String(), "both set"); n != 1 {
		t.Fatalf("both-set warning logged %d times, want 1", n)
	}
	if strings.Contains(logs.String(), testOraclePassword) || strings.Contains(logs.String(), "environment-value-should-lose") {
		t.Fatal("a password value appeared in log output")
	}
}

func TestOracleKeyPasswordEnvFormWarnsOnceWithoutLoggingValue(t *testing.T) {
	unsetOracleEnv(t)
	logs := captureOracleLog(t)
	t.Setenv(oracleKeyPasswordEnv, testOraclePassword)

	if err := resolveOracleKeyPasswordFile(); err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if got := os.Getenv(oracleKeyPasswordEnv); got != testOraclePassword {
		t.Fatal("environment form was altered")
	}
	if n := strings.Count(logs.String(), "visible to other local users"); n != 1 {
		t.Fatalf("env-form warning logged %d times, want 1", n)
	}
	if strings.Contains(logs.String(), testOraclePassword) {
		t.Fatal("password value appeared in log output")
	}
}

func TestOracleKeyPasswordNeitherSetIsNoOp(t *testing.T) {
	unsetOracleEnv(t)
	oldDefault := oracleKeyPasswordDefaultPath
	oracleKeyPasswordDefaultPath = func() string { return filepath.Join(t.TempDir(), "missing.pass") }
	t.Cleanup(func() { oracleKeyPasswordDefaultPath = oldDefault })
	logs := captureOracleLog(t)
	if err := resolveOracleKeyPasswordFile(); err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if os.Getenv(oracleKeyPasswordEnv) != "" || logs.Len() != 0 {
		t.Fatal("no-op path changed environment or logged")
	}
}

func TestOracleKeyPasswordDefaultFileLoadsForPlainSudoLaunch(t *testing.T) {
	unsetOracleEnv(t)
	path := writeOracleSecret(t, testOraclePassword+"\n", 0o600)
	oldDefault := oracleKeyPasswordDefaultPath
	oracleKeyPasswordDefaultPath = func() string { return path }
	t.Cleanup(func() { oracleKeyPasswordDefaultPath = oldDefault })
	logs := captureOracleLog(t)

	if err := resolveOracleKeyPasswordFile(); err != nil {
		t.Fatalf("resolve default password file: %v", err)
	}
	if got := os.Getenv(oracleKeyPasswordEnv); got != testOraclePassword {
		t.Fatalf("ORACLE_KEY_PASSWORD = %q, want default file value", got)
	}
	if !strings.Contains(logs.String(), "canonical password file") {
		t.Fatalf("log = %q, want canonical password file confirmation", logs.String())
	}
	if strings.Contains(logs.String(), testOraclePassword) {
		t.Fatal("password value appeared in log output")
	}
}

// The file value reaches children through their environment, which childEnv inherits, and it
// never appears in the launcher's argument vector.
func TestOracleKeyPasswordFileReachesChildEnvNotArgv(t *testing.T) {
	unsetOracleEnv(t)
	captureOracleLog(t)
	t.Setenv(oracleKeyPasswordFileEnv, writeOracleSecret(t, testOraclePassword+"\n", 0o600))
	if err := resolveOracleKeyPasswordFile(); err != nil {
		t.Fatalf("resolve: %v", err)
	}

	found := false
	for _, kv := range childEnv(nil) {
		if kv == oracleKeyPasswordEnv+"="+testOraclePassword {
			found = true
		}
	}
	if !found {
		t.Fatal("child environment does not carry ORACLE_KEY_PASSWORD")
	}
	if strings.Contains(strings.Join(os.Args, " "), testOraclePassword) {
		t.Fatal("password value found in argv")
	}
}
