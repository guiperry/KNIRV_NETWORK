package launcher

import (
	"bytes"
	"encoding/hex"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// captureLauncherLog redirects the standard logger into a buffer for the test's lifetime.
func captureLauncherLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	prevOut := log.Writer()
	prevFlags := log.Flags()
	log.SetOutput(&buf)
	log.SetFlags(0)
	t.Cleanup(func() {
		log.SetOutput(prevOut)
		log.SetFlags(prevFlags)
	})
	return &buf
}

func TestInternalAuthTokenGeneratedWhenUnset(t *testing.T) {
	t.Setenv(internalAuthTokenEnv, "")
	first, err := internalAuthTokenForLaunch()
	if err != nil {
		t.Fatalf("internalAuthTokenForLaunch: %v", err)
	}
	raw, err := hex.DecodeString(first)
	if err != nil {
		t.Fatalf("generated token is not hex: %v", err)
	}
	if len(raw) != 32 {
		t.Fatalf("generated token is %d bytes, want 32", len(raw))
	}
	second, err := internalAuthTokenForLaunch()
	if err != nil {
		t.Fatalf("second internalAuthTokenForLaunch: %v", err)
	}
	if first == second {
		t.Fatalf("two launcher runs produced the same token; each run must get a fresh one")
	}
}

func TestInternalAuthTokenWhitespaceOperatorValueIsIgnored(t *testing.T) {
	t.Setenv(internalAuthTokenEnv, "   \t ")
	tok, err := internalAuthTokenForLaunch()
	if err != nil {
		t.Fatalf("internalAuthTokenForLaunch: %v", err)
	}
	if strings.TrimSpace(tok) == "" || len(tok) != 64 {
		t.Fatalf("whitespace-only operator value must fall back to a generated 64-hex token, got len %d", len(tok))
	}
}

func TestInternalAuthTokenOperatorValueAdoptedUnchanged(t *testing.T) {
	const operator = "operator-supplied-internal-token-0123456789abcdef"
	t.Setenv(internalAuthTokenEnv, operator)
	tok, err := internalAuthTokenForLaunch()
	if err != nil {
		t.Fatalf("internalAuthTokenForLaunch: %v", err)
	}
	if tok != operator {
		t.Fatalf("operator value not adopted unchanged: got %q", tok)
	}
}

func TestInternalAuthTokenShortOperatorValueKeptWithWarning(t *testing.T) {
	const short = "short-operator-value"
	t.Setenv(internalAuthTokenEnv, short)
	buf := captureLauncherLog(t)
	tok, err := internalAuthTokenForLaunch()
	if err != nil {
		t.Fatalf("internalAuthTokenForLaunch: %v", err)
	}
	if tok != short {
		t.Fatalf("short operator value must be kept as set, got %q", tok)
	}
	logged := buf.String()
	if !strings.Contains(logged, "WARN") {
		t.Fatalf("short operator value must log a WARN, log was %q", logged)
	}
	if strings.Contains(logged, short) {
		t.Fatalf("operator token value leaked into the log: %q", logged)
	}
}

func TestInternalAuthTokenNeverLogged(t *testing.T) {
	t.Setenv(internalAuthTokenEnv, "")
	buf := captureLauncherLog(t)
	tok, err := internalAuthTokenForLaunch()
	if err != nil {
		t.Fatalf("internalAuthTokenForLaunch: %v", err)
	}
	if strings.Contains(buf.String(), tok) {
		t.Fatalf("generated token leaked into the log")
	}

	const operator = "operator-supplied-internal-token-0123456789abcdef"
	t.Setenv(internalAuthTokenEnv, operator)
	buf.Reset()
	if _, err := internalAuthTokenForLaunch(); err != nil {
		t.Fatalf("internalAuthTokenForLaunch: %v", err)
	}
	if strings.Contains(buf.String(), operator) {
		t.Fatalf("operator token leaked into the log")
	}
}

// TestInternalAuthTokenReachesBackendChildEnvNotArgv checks the hop the launcher builds
// explicitly for backend_server: the same value arrives in the child environment, survives
// childEnv's Q87 scrub, and never appears in the command arguments.
func TestInternalAuthTokenReachesBackendChildEnvNotArgv(t *testing.T) {
	t.Setenv(internalAuthTokenEnv, "")
	tok, err := internalAuthTokenForLaunch()
	if err != nil {
		t.Fatalf("internalAuthTokenForLaunch: %v", err)
	}
	want := internalAuthTokenEnv + "=" + tok

	env := buildBackendEnv(os.Environ(), want)
	if got := lastEnvValue(env, internalAuthTokenEnv); got != tok {
		t.Fatalf("backend child env carries %q, want the launcher token", got)
	}
	scrubbed := childEnv(env)
	if got := lastEnvValue(scrubbed, internalAuthTokenEnv); got != tok {
		t.Fatalf("childEnv scrubbed or altered the internal token")
	}

	args := backendCommandArgs("", false, false, false, false, false, "")
	for _, a := range args {
		if strings.Contains(a, tok) {
			t.Fatalf("internal token found in backend argv: %q", a)
		}
	}
}

// A padded operator value is adopted trimmed: the launcher and its children see one token.
func TestInternalAuthTokenPaddedOperatorValueTrimmed(t *testing.T) {
	const core = "padded-operator-internal-token-0123456789abcdef"
	t.Setenv(internalAuthTokenEnv, "  "+core+" \t")
	tok, err := internalAuthTokenForLaunch()
	if err != nil {
		t.Fatalf("internalAuthTokenForLaunch: %v", err)
	}
	if tok != core {
		t.Fatalf("padded operator value must be adopted trimmed: got %q, want the trimmed value", tok)
	}
}

// normalizeInternalAuthTokenEnv rewrites only KNIRV_INTERNAL_AUTH_TOKEN, to its trimmed form.
func TestNormalizeInternalAuthTokenEnvTrimsOnlyThatVariable(t *testing.T) {
	const core = "normalize-internal-token-0123456789abcdef-padded"
	const other = "KNIRV_TEST_UNRELATED_PADDED_VALUE"
	t.Setenv(internalAuthTokenEnv, " \t"+core+"  ")
	t.Setenv(other, "  keep  ")

	normalizeInternalAuthTokenEnv()

	if got := os.Getenv(internalAuthTokenEnv); got != core {
		t.Fatalf("process env not normalised: got %q, want the trimmed value", got)
	}
	if got := os.Getenv(other); got != "  keep  " {
		t.Fatalf("unrelated variable changed: %q", got)
	}
}

// An unset variable stays unset: normalisation never creates it.
func TestNormalizeInternalAuthTokenEnvLeavesUnsetAlone(t *testing.T) {
	t.Setenv(internalAuthTokenEnv, "")
	os.Unsetenv(internalAuthTokenEnv)

	normalizeInternalAuthTokenEnv()

	if _, ok := os.LookupEnv(internalAuthTokenEnv); ok {
		t.Fatal("normalisation created an unset KNIRV_INTERNAL_AUTH_TOKEN")
	}
}

// An empty or whitespace-only value is no token: normalisation removes the entry entirely,
// so os.Environ() carries no KNIRV_INTERNAL_AUTH_TOKEN= for children to inherit.
func TestNormalizeInternalAuthTokenEnvRemovesEmptyOrWhitespace(t *testing.T) {
	for _, tc := range []struct{ name, value string }{{"empty", ""}, {"whitespace", " \t  "}} {
		v := tc.value
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv(internalAuthTokenEnv, v)

			normalizeInternalAuthTokenEnv()

			if _, ok := os.LookupEnv(internalAuthTokenEnv); ok {
				t.Fatalf("empty or whitespace-only %s stayed in os.Environ()", internalAuthTokenEnv)
			}
		})
	}
}

// With a whitespace-only operator value, the launcher generates a token and each child
// environment carries exactly one well-formed KNIRV_INTERNAL_AUTH_TOKEN entry (no empty
// duplicate inherited from the parent).
func TestWhitespaceOperatorTokenGivesChildExactlyOneEntry(t *testing.T) {
	t.Setenv(internalAuthTokenEnv, "  \t ")

	normalizeInternalAuthTokenEnv()
	tok, err := internalAuthTokenForLaunch()
	if err != nil {
		t.Fatalf("internalAuthTokenForLaunch: %v", err)
	}
	if tok == "" {
		t.Fatal("launcher adopted an empty token")
	}

	env := buildBackendEnv(os.Environ(), internalAuthTokenEnv+"="+tok)
	prefix := internalAuthTokenEnv + "="
	entries := 0
	for _, e := range env {
		if strings.HasPrefix(e, prefix) {
			entries++
			if got := strings.TrimPrefix(e, prefix); got != tok {
				t.Fatalf("child carries a token entry that is not the launcher token")
			}
		}
	}
	if entries != 1 {
		t.Fatalf("child environment has %d %s entries, want exactly 1", entries, internalAuthTokenEnv)
	}
}

// A padded token supplied only through .env is trimmed by the shared loader, so the value
// the launcher adopts is the same value os.Environ() carries for every child.
func TestLoadSharedEnvTrimsPaddedDotEnvToken(t *testing.T) {
	const core = "dotenv-operator-internal-token-0123456789abcdef"
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, ".env"), []byte(internalAuthTokenEnv+"=\"  "+core+"  \"\n"), 0o600); err != nil {
		t.Fatalf("write temp .env: %v", err)
	}
	t.Chdir(dir)
	t.Setenv(internalAuthTokenEnv, "")
	os.Unsetenv(internalAuthTokenEnv)
	t.Setenv(baoAdminTokenEnv, "")
	os.Unsetenv(baoAdminTokenEnv)
	prevBao := launcherBaoAdminToken
	t.Cleanup(func() { launcherBaoAdminToken = prevBao })

	loadSharedEnv()

	if got := os.Getenv(internalAuthTokenEnv); got != core {
		t.Fatalf("process env after .env load: got a padded or wrong value, want the trimmed token")
	}
	tok, err := internalAuthTokenForLaunch()
	if err != nil {
		t.Fatalf("internalAuthTokenForLaunch: %v", err)
	}
	if tok != os.Getenv(internalAuthTokenEnv) {
		t.Fatal("launcher token and the inherited environment value differ")
	}
}

// writeSharedEnvDir writes a .env with the given body into a temp dir and chdirs into it.
func writeSharedEnvDir(t *testing.T, body string) {
	t.Helper()
	dir := t.TempDir()
	if body != "" {
		if err := os.WriteFile(filepath.Join(dir, ".env"), []byte(body), 0o600); err != nil {
			t.Fatalf("write temp .env: %v", err)
		}
	}
	t.Chdir(dir)
	t.Setenv(baoAdminTokenEnv, "")
	os.Unsetenv(baoAdminTokenEnv)
	prevBao := launcherBaoAdminToken
	t.Cleanup(func() { launcherBaoAdminToken = prevBao })
}

// A blank ambient token must not shadow a real .env token: the blank entry is removed before
// gotenv.Load, so the .env value is adopted (trimmed).
func TestLoadSharedEnvBlankAmbientLetsDotEnvTokenWin(t *testing.T) {
	const core = "blank-ambient-dotenv-token-0123456789abcdef"
	writeSharedEnvDir(t, internalAuthTokenEnv+"=\"  "+core+"  \"\n")
	t.Setenv(internalAuthTokenEnv, "  \t ")

	loadSharedEnv()

	if got := os.Getenv(internalAuthTokenEnv); got != core {
		t.Fatalf("blank ambient token shadowed the .env token: got %q, want the trimmed .env value", got)
	}
}

// A blank ambient token with no .env value leaves the variable unset, so the launcher generates
// a fresh token rather than adopting an empty one.
func TestLoadSharedEnvBlankAmbientNoDotEnvUnsetAndGenerates(t *testing.T) {
	writeSharedEnvDir(t, "")
	t.Setenv(internalAuthTokenEnv, "")

	loadSharedEnv()

	if _, ok := os.LookupEnv(internalAuthTokenEnv); ok {
		t.Fatal("blank ambient token stayed set after loadSharedEnv with no .env value")
	}
	tok, err := internalAuthTokenForLaunch()
	if err != nil {
		t.Fatalf("internalAuthTokenForLaunch: %v", err)
	}
	if len(tok) != 64 {
		t.Fatalf("expected a generated 64-hex token, got len %d", len(tok))
	}
}

// A non-blank ambient token still wins over a different .env value.
func TestLoadSharedEnvNonBlankAmbientWinsOverDotEnv(t *testing.T) {
	const ambient = "ambient-operator-internal-token-0123456789abcdef"
	const fromFile = "dotenv-different-internal-token-0123456789abcdef"
	writeSharedEnvDir(t, internalAuthTokenEnv+"="+fromFile+"\n")
	t.Setenv(internalAuthTokenEnv, ambient)

	loadSharedEnv()

	if got := os.Getenv(internalAuthTokenEnv); got != ambient {
		t.Fatalf("non-blank ambient token was overridden by .env: got %q", got)
	}
}

// A padded non-blank ambient token is trimmed and still wins over .env.
func TestLoadSharedEnvPaddedAmbientTrimmedAndWins(t *testing.T) {
	const core = "padded-ambient-internal-token-0123456789abcdef"
	writeSharedEnvDir(t, internalAuthTokenEnv+"=dotenv-other-value-0123456789abcdef\n")
	t.Setenv(internalAuthTokenEnv, "  "+core+" \t")

	loadSharedEnv()

	if got := os.Getenv(internalAuthTokenEnv); got != core {
		t.Fatalf("padded ambient token not adopted trimmed: got %q, want %q", got, core)
	}
}

// The blank-ambient unset touches only KNIRV_INTERNAL_AUTH_TOKEN: another blank variable
// set in the ambient environment is left as it was.
func TestLoadSharedEnvBlankAmbientDoesNotTouchOtherVariables(t *testing.T) {
	const other = "KNIRV_TEST_UNRELATED_BLANK_VALUE"
	writeSharedEnvDir(t, "")
	t.Setenv(internalAuthTokenEnv, "")
	t.Setenv(other, "")

	loadSharedEnv()

	if v, ok := os.LookupEnv(other); !ok || v != "" {
		t.Fatalf("unrelated blank variable changed: present=%v value=%q", ok, v)
	}
}

// lastEnvValue returns the value of the last KEY=value entry for key (the entry a child
// process actually sees when a key is duplicated), or "" when absent.
func lastEnvValue(env []string, key string) string {
	value := ""
	prefix := key + "="
	for _, e := range env {
		if strings.HasPrefix(e, prefix) {
			value = strings.TrimPrefix(e, prefix)
		}
	}
	return value
}
