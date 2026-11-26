package cloudflare

import (
	"bytes"
	"context"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// testTunnelToken is a fake value used only by these tests.
const testTunnelToken = "fake-tunnel-token-0123456789.abcdef"

type recordedSpawn struct {
	name string
	args []string
	cmd  *exec.Cmd
}

// recordCloudflared replaces the child-process seam. Each child is the test
// binary with -test.run=^$, so it exits at once without doing anything, and
// its argv and environment are recorded for inspection.
func recordCloudflared(t *testing.T) *[]recordedSpawn {
	t.Helper()
	var spawns []recordedSpawn
	old := cloudflaredCommand
	t.Cleanup(func() { cloudflaredCommand = old })
	cloudflaredCommand = func(ctx context.Context, name string, args ...string) *exec.Cmd {
		c := exec.CommandContext(ctx, os.Args[0], "-test.run=^$")
		spawns = append(spawns, recordedSpawn{name: name, args: args, cmd: c})
		return c
	}
	return &spawns
}

// fakeCloudflaredPath points EnsureCloudflared at a placeholder binary so no
// network download or version check happens.
func fakeCloudflaredPath(t *testing.T) {
	t.Helper()
	p := filepath.Join(t.TempDir(), "cloudflared")
	if err := os.WriteFile(p, []byte("cloudflared version 2026.11.2"), 0755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CLOUDFLARED_PATH", p)
}

// captureLog routes the standard logger into a buffer for the test.
func captureLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	oldOut, oldFlags := log.Writer(), log.Flags()
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(oldOut); log.SetFlags(oldFlags) })
	return &buf
}

// spawnWithToken runs spawnCloudflared with the given token and waits for the
// child to exit.
func spawnWithToken(t *testing.T, token string) {
	t.Helper()
	tr := NewTunnelRunner(TunnelRunnerConfig{Protocol: "http2"})
	if err := tr.spawnCloudflared(context.Background(), token, ""); err != nil {
		t.Fatalf("spawnCloudflared: %v", err)
	}
	tr.Wait()
}

func envValues(env []string, name string) []string {
	var out []string
	for _, kv := range env {
		if k, v, ok := strings.Cut(kv, "="); ok && k == name {
			out = append(out, v)
		}
	}
	return out
}

func TestTunnelTokenNotOnArgv(t *testing.T) {
	fakeCloudflaredPath(t)
	spawns := recordCloudflared(t)
	spawnWithToken(t, testTunnelToken)

	if len(*spawns) != 1 {
		t.Fatalf("spawns = %d, want 1", len(*spawns))
	}
	s := (*spawns)[0]
	want := []string{"tunnel", "--protocol", "http2", "run"}
	if strings.Join(s.args, " ") != strings.Join(want, " ") {
		t.Fatalf("argv = %q, want %q", s.args, want)
	}
	for _, a := range s.cmd.Args {
		if strings.Contains(a, testTunnelToken) || a == "--token" {
			t.Fatalf("token or --token on argv: %q", s.cmd.Args)
		}
	}
}

func TestTunnelTokenPassedViaEnvOnly(t *testing.T) {
	fakeCloudflaredPath(t)
	spawns := recordCloudflared(t)
	spawnWithToken(t, testTunnelToken)

	env := (*spawns)[0].cmd.Env
	got := envValues(env, "TUNNEL_TOKEN")
	if len(got) != 1 || got[0] != testTunnelToken {
		t.Fatalf("TUNNEL_TOKEN entries = %d, want exactly one with the test value", len(got))
	}
	count := 0
	for _, kv := range env {
		if strings.Contains(kv, testTunnelToken) {
			count++
		}
	}
	if count != 1 {
		t.Fatalf("token value appears in %d env entries, want 1", count)
	}
}

// refuseEmptyToken runs spawnCloudflared with token and returns its error. It
// fails the test if a child process was started.
func refuseEmptyToken(t *testing.T, token string) error {
	t.Helper()
	fakeCloudflaredPath(t)
	spawns := recordCloudflared(t)
	tr := NewTunnelRunner(TunnelRunnerConfig{Protocol: "http2"})
	err := tr.spawnCloudflared(context.Background(), token, "")
	if len(*spawns) != 0 {
		t.Fatalf("spawned %d cloudflared child(ren) for an empty token", len(*spawns))
	}
	return err
}

func TestEmptyTokenRefusedBeforeSpawn(t *testing.T) {
	t.Setenv("TUNNEL_TOKEN", "inherited-value-must-not-leak")
	for _, tok := range []string{"", " ", "\r\n", " \t\r\n "} {
		err := refuseEmptyToken(t, tok)
		if err == nil {
			t.Fatalf("token %q: expected refusal, got nil", tok)
		}
		if strings.Contains(err.Error(), "inherited-value") {
			t.Fatalf("error leaks inherited value: %v", err)
		}
	}
}

func TestTokenIsTrimmedOfCRLF(t *testing.T) {
	fakeCloudflaredPath(t)
	spawns := recordCloudflared(t)
	spawnWithToken(t, testTunnelToken+"\r\n")

	got := envValues((*spawns)[0].cmd.Env, "TUNNEL_TOKEN")
	if len(got) != 1 || got[0] != testTunnelToken {
		t.Fatalf("TUNNEL_TOKEN = %q, want exactly the trimmed test token", got)
	}
}

func TestChildEnvIsAllowlisted(t *testing.T) {
	fakeCloudflaredPath(t)
	forbidden := map[string]string{
		"CLOUDFLARE_MAINNET_TUNNEL_TOKEN": "other-tunnel-value-1",
		"CLOUDFLARE_ORACLE_TUNNEL_TOKEN":  "other-tunnel-value-2",
		"ORACLE_KEY_PASSWORD":             "oracle-value-3",
		"KNIRV_INTERNAL_AUTH_TOKEN":       "internal-value-4",
		"KNIRV_BAO_TOKEN":                 "bao-value-5",
		"MY_DB_PASSWORD":                  "password-value-6",
		"SOME_SECRET":                     "secret-value-7",
		"TUNNEL_ORIGIN_CERT":              "origin-value-8",
	}
	for k, v := range forbidden {
		t.Setenv(k, v)
	}
	t.Setenv("LC_TIME", "C.UTF-8")
	spawns := recordCloudflared(t)
	spawnWithToken(t, testTunnelToken)

	env := (*spawns)[0].cmd.Env
	for _, kv := range env {
		name, val, _ := strings.Cut(kv, "=")
		if _, bad := forbidden[name]; bad {
			t.Fatalf("forbidden variable %q reached cloudflared", name)
		}
		if strings.HasPrefix(name, "KNIRV_") || strings.HasPrefix(name, "ORACLE_") ||
			strings.HasPrefix(name, "CLOUDFLARE_") || strings.Contains(name, "PASSWORD") ||
			strings.Contains(name, "SECRET") {
			t.Fatalf("secret-named variable %q reached cloudflared", name)
		}
		for _, v := range forbidden {
			if strings.Contains(val, v) {
				t.Fatalf("forbidden value reached cloudflared under %q", name)
			}
		}
	}
	if pathVal, ok := os.LookupEnv("PATH"); ok {
		got := envValues(env, "PATH")
		if len(got) != 1 || got[0] != pathVal {
			t.Fatalf("PATH not forwarded to cloudflared child")
		}
	}
	if got := envValues(env, "LC_TIME"); len(got) != 1 || got[0] != "C.UTF-8" {
		t.Fatalf("LC_TIME not forwarded: %q", got)
	}
}

func TestParentEnvAndSecondChildNeverSeeToken(t *testing.T) {
	fakeCloudflaredPath(t)
	spawns := recordCloudflared(t)
	spawnWithToken(t, testTunnelToken)
	const secondToken = "fake-second-token-9876543210.zyx"
	spawnWithToken(t, secondToken)

	if v, ok := os.LookupEnv("TUNNEL_TOKEN"); ok {
		t.Fatalf("parent process env gained TUNNEL_TOKEN=%d bytes", len(v))
	}
	for _, kv := range os.Environ() {
		if strings.Contains(kv, testTunnelToken) {
			t.Fatal("parent process env contains the token value")
		}
	}
	second := (*spawns)[1].cmd.Env
	for _, kv := range second {
		if strings.Contains(kv, testTunnelToken) {
			t.Fatal("second cloudflared child received the first child's token")
		}
	}
}

func TestSpawnLogsNeverContainToken(t *testing.T) {
	fakeCloudflaredPath(t)
	recordCloudflared(t)
	buf := captureLog(t)
	spawnWithToken(t, testTunnelToken)

	if strings.Contains(buf.String(), testTunnelToken) {
		t.Fatalf("token value in spawn logs:\n%s", buf.String())
	}
	if !strings.Contains(buf.String(), "starting cloudflared") {
		t.Fatalf("expected spawn log lines, got:\n%s", buf.String())
	}
}

func TestStartErrorDoesNotContainToken(t *testing.T) {
	fakeCloudflaredPath(t)
	old := cloudflaredCommand
	t.Cleanup(func() { cloudflaredCommand = old })
	cloudflaredCommand = func(ctx context.Context, name string, args ...string) *exec.Cmd {
		return exec.CommandContext(ctx, filepath.Join(t.TempDir(), "missing-binary"))
	}
	tr := NewTunnelRunner(TunnelRunnerConfig{Protocol: "http2"})
	err := tr.spawnCloudflared(context.Background(), testTunnelToken, "")
	if err == nil {
		t.Fatal("expected start failure")
	}
	if strings.Contains(err.Error(), testTunnelToken) {
		t.Fatalf("start error contains token: %v", err)
	}
}

// TestChildReceivesTokenInEnvAndLogIsRedacted runs a real child (/bin/sh) that
// reads $TUNNEL_TOKEN, so it proves the child gets the token through its
// environment. The child writes an unterminated stderr line with the token,
// which must be logged redacted after the child exits (Flush path).
func TestChildReceivesTokenInEnvAndLogIsRedacted(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no sh")
	}
	fakeCloudflaredPath(t)
	old := cloudflaredCommand
	t.Cleanup(func() { cloudflaredCommand = old })
	cloudflaredCommand = func(ctx context.Context, name string, args ...string) *exec.Cmd {
		return exec.CommandContext(ctx, sh, "-c",
			`printf 'stdout-got=%s\n' "$TUNNEL_TOKEN"; printf 'stderr-got=%s' "$TUNNEL_TOKEN" >&2`)
	}
	buf := captureLog(t)
	tr := NewTunnelRunner(TunnelRunnerConfig{Protocol: "http2"})
	if err := tr.spawnCloudflared(context.Background(), testTunnelToken, ""); err != nil {
		t.Fatalf("spawnCloudflared: %v", err)
	}
	tr.Wait()

	out := buf.String()
	if strings.Contains(out, testTunnelToken) {
		t.Fatalf("token leaked into logs:\n%s", out)
	}
	if !strings.Contains(out, "[cloudflared] stdout-got=[redacted]") {
		t.Fatalf("child did not get TUNNEL_TOKEN or stdout not redacted:\n%s", out)
	}
	if !strings.Contains(out, "[cloudflared-err] stderr-got=[redacted]") {
		t.Fatalf("unterminated stderr line not flushed/redacted:\n%s", out)
	}
}

func TestLogWriterRedactsTokenAcrossWrites(t *testing.T) {
	buf := captureLog(t)
	w := &logWriter{prefix: "cloudflared-err", redact: testTunnelToken}
	w.Write([]byte("failed to parse token " + testTunnelToken + " ok\n"))
	// The token split across two writes, with no newline until the end.
	w.Write([]byte("retry token " + testTunnelToken[:9]))
	w.Write([]byte(testTunnelToken[9:] + "\r\n"))
	w.Write([]byte("tail " + testTunnelToken))
	w.Flush()

	out := buf.String()
	if strings.Contains(out, testTunnelToken) || strings.Contains(out, testTunnelToken[:9]+"\n") {
		t.Fatalf("token leaked into log:\n%s", out)
	}
	if strings.Count(out, "[redacted]") != 3 {
		t.Fatalf("want 3 redactions, got:\n%s", out)
	}
}

func TestLogWriterWithoutRedactLogsLines(t *testing.T) {
	buf := captureLog(t)
	w := &logWriter{prefix: "cloudflared"}
	w.Write([]byte("line one\n\nline two"))
	w.Flush()
	out := buf.String()
	if !strings.Contains(out, "[cloudflared] line one") || !strings.Contains(out, "[cloudflared] line two") {
		t.Fatalf("unexpected output:\n%s", out)
	}
	if strings.Count(out, "[cloudflared]") != 2 {
		t.Fatalf("empty lines must be skipped, got:\n%s", out)
	}
}

// boundaryToken uses only uppercase letters and digits, and the log output in
// these tests has no timestamp, so any byte of it in the output is a leak.
const boundaryToken = "QXZ7KJ2PLM9WRT4VBN8HGD3FYS6C"

// writeChunked writes data to w in pieces of at most size bytes.
func writeChunked(w *logWriter, data []byte, size int) {
	for len(data) > 0 {
		n := min(size, len(data))
		w.Write(data[:n])
		data = data[n:]
	}
}

// TestLogWriterHoldsBackTokenSplitAtFlushBoundary sweeps the position of the
// token relative to the 64 KiB flush point, for several write sizes. Every
// offset of the token across the boundary is covered, and no byte of the token
// may reach the log.
func TestLogWriterHoldsBackTokenSplitAtFlushBoundary(t *testing.T) {
	buf := captureLog(t)
	log.SetFlags(0)
	for _, size := range []int{1, 7, 65535, 65536, 65537} {
		for f := maxPendingLogBytes - len(boundaryToken) - 2; f <= maxPendingLogBytes+2; f++ {
			buf.Reset()
			w := &logWriter{prefix: "cloudflared", redact: boundaryToken}
			data := append(bytes.Repeat([]byte("#"), f), []byte(boundaryToken+"\n")...)
			writeChunked(w, data, size)
			w.Flush()
			out := buf.String()
			if strings.ContainsAny(out, boundaryToken) {
				t.Fatalf("size=%d filler=%d: token bytes reached the log:\n%s", size, f, out)
			}
			if strings.Count(out, "[redacted]") != 1 {
				t.Fatalf("size=%d filler=%d: want exactly 1 redaction, got:\n%s", size, f, out)
			}
		}
	}
}

// TestLogWriterPendingStaysBounded checks the memory bound: an unterminated
// stream is never held above maxPendingLogBytes, with or without a redact value.
func TestLogWriterPendingStaysBounded(t *testing.T) {
	captureLog(t)
	for _, redact := range []string{"", testTunnelToken} {
		w := &logWriter{prefix: "cloudflared", redact: redact}
		chunk := bytes.Repeat([]byte("x"), 65536)
		for i := 0; i < 4; i++ {
			w.Write(chunk)
			if len(w.pending) > maxPendingLogBytes {
				t.Fatalf("redact=%q: pending = %d bytes after write %d, bound is %d",
					redact, len(w.pending), i, maxPendingLogBytes)
			}
		}
	}
}

// TestLogWriterFlushesHeldTailAtClose checks that bytes held back at an overflow
// are logged at end of stream, and that a trailing partial token is masked.
func TestLogWriterFlushesHeldTailAtClose(t *testing.T) {
	buf := captureLog(t)
	log.SetFlags(0)
	w := &logWriter{prefix: "cloudflared", redact: testTunnelToken}
	w.Write(bytes.Repeat([]byte("#"), maxPendingLogBytes+1))
	w.Write([]byte("closing-tail " + testTunnelToken[:10]))
	w.Flush()
	out := buf.String()
	if !strings.Contains(out, "closing-tail [redacted]") {
		t.Fatalf("held tail not flushed/masked at close:\n%.200s", out)
	}
	if strings.Contains(out, testTunnelToken[:10]) {
		t.Fatalf("partial token logged at close")
	}
}

// TestAllowlistKeepsCertFileAndHome asserts the two allowlist members that had
// no test: SSL_CERT_FILE (TLS roots for the tunnel edge) and HOME.
func TestAllowlistKeepsCertFileAndHome(t *testing.T) {
	fakeCloudflaredPath(t)
	t.Setenv("SSL_CERT_FILE", "/etc/ssl/certs/test-bundle.pem")
	t.Setenv("HOME", "/home/test-operator")
	spawns := recordCloudflared(t)
	spawnWithToken(t, testTunnelToken)

	env := (*spawns)[0].cmd.Env
	if got := envValues(env, "SSL_CERT_FILE"); len(got) != 1 || got[0] != "/etc/ssl/certs/test-bundle.pem" {
		t.Fatalf("SSL_CERT_FILE not forwarded: %q", got)
	}
	if got := envValues(env, "HOME"); len(got) != 1 || got[0] != "/home/test-operator" {
		t.Fatalf("HOME not forwarded: %q", got)
	}
}
