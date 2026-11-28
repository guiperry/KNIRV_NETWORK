package main

// TTW6 tests: log and stdio leak checks for the tunnel seam. Every test here
// swaps global state (the stdlib logger, os.Stdout, os.Stderr), so none of them
// may call t.Parallel.

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"strings"
	"testing"

	"github.com/KNIRV/KNIRV_NETWORK/KNIRVGATEWAY/internal/cloudflare"
	"github.com/KNIRV/KNIRV_NETWORK/KNIRVGATEWAY/internal/config"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"
)

// ttw6MinLeak is the shortest run of a canary that counts as a leak. A run of
// this length identifies the token, so any shorter cut is not a leak to check.
const ttw6MinLeak = 8

// ttw7ControlCanary is a control canary for the detector (TTW7). Its bytes make
// the std base64 form contain '+' and '/' and the URL form contain '-' and '_',
// and its length (14) makes the std and URL forms padded, so the padded and raw
// variants differ. Without it the canary forms never differ in the characters
// that separate the URL form from the std form, and dropping one of them is
// invisible to the detector.
var ttw7ControlCanary = "ttw7-ctl-" + string([]byte{0xFB, 0xEF, 0xBE, 0xFF, 0xFF})

// ttw6Canaries is every value the detector checks: the token canaries plus the
// TTW7 control.
func ttw6Canaries() []string {
	return append(append([]string{}, secretCanaries...), ttw7ControlCanary)
}

// ttw6Forms returns the encodings a canary could take in a log line: the raw
// value, its hex and base64 encodings (padded and raw, standard and URL).
func ttw6Forms(c string) []string {
	b := []byte(c)
	return []string{
		c,
		hex.EncodeToString(b),
		strings.ToUpper(hex.EncodeToString(b)),
		base64.StdEncoding.EncodeToString(b),
		base64.URLEncoding.EncodeToString(b),
		base64.RawStdEncoding.EncodeToString(b),
		base64.RawURLEncoding.EncodeToString(b),
	}
}

// ttw6Leak reports the first run of ttw6MinLeak bytes, from any form of any
// canary, that s contains. Every substring of length >= ttw6MinLeak contains
// such a run, so this also catches a partial token (a prefix of the value).
func ttw6Leak(s string) (string, bool) {
	for _, c := range ttw6Canaries() {
		for _, f := range ttw6Forms(c) {
			for i := 0; i+ttw6MinLeak <= len(f); i++ {
				if strings.Contains(s, f[i:i+ttw6MinLeak]) {
					return f[i : i+ttw6MinLeak], true
				}
			}
		}
	}
	return "", false
}

// ttw6CaptureStdio runs run with the stdlib logger, os.Stdout and os.Stderr
// redirected, and returns everything written to them. All three are restored
// when run returns (or panics).
func ttw6CaptureStdio(t *testing.T, run func()) string {
	t.Helper()
	var logBuf bytes.Buffer
	prevLogOut := log.Writer()
	log.SetOutput(&logBuf)

	r, w, err := os.Pipe()
	if err != nil {
		log.SetOutput(prevLogOut)
		t.Fatalf("pipe: %v", err)
	}
	prevErr, prevStdout := os.Stderr, os.Stdout
	os.Stderr, os.Stdout = w, w
	// Buffered, so the reader goroutine can finish when run panics or calls
	// runtime.Goexit (as t.Fatal does) and nothing receives from done.
	done := make(chan string, 1)
	go func() {
		// Only this goroutine reads r, so it closes r here. That also covers the
		// panic and Goexit paths, where the caller never reaches its own close.
		b, _ := io.ReadAll(r)
		r.Close()
		done <- string(b)
	}()

	var out string
	func() {
		defer func() {
			os.Stderr, os.Stdout = prevErr, prevStdout
			log.SetOutput(prevLogOut)
			w.Close()
			// Wait for the reader here, on every path (normal, panic, Goexit), so
			// its close of r has happened before the capture returns.
			out = <-done
		}()
		run()
	}()
	return logBuf.String() + out
}

// ttw6Dump renders the notes and log entries as text for the leak check: every
// message, level and field, and every note's message and field values.
func ttw6Dump(entries []observer.LoggedEntry, notes []cloudflare.TunnelNote) string {
	var sb strings.Builder
	for _, e := range entries {
		sb.WriteString(logEntryDump(e))
		sb.WriteByte('\n')
	}
	for _, n := range notes {
		sb.WriteString(n.Message)
		for _, f := range n.Fields {
			sb.WriteString(" " + f.Key + "=" + f.Value)
		}
		sb.WriteByte('\n')
	}
	return sb.String()
}

func assertTTW6NoLeak(t *testing.T, where, text string) {
	t.Helper()
	if leak, ok := ttw6Leak(text); ok {
		t.Fatalf("%s: canary run %q reached the output: %q", where, leak, text)
	}
}

// TestTTW6CaptureSeesStdioAndStdlib is the control for the stdio checks: the
// capture must see a stdlib log line and writes to both os.Stderr and os.Stdout.
func TestTTW6CaptureSeesStdioAndStdlib(t *testing.T) {
	out := ttw6CaptureStdio(t, func() {
		log.Print("ttw6-sentinel-stdlib")
		fmt.Fprintln(os.Stderr, "ttw6-sentinel-stderr")
		fmt.Fprintln(os.Stdout, "ttw6-sentinel-stdout")
	})
	for _, want := range []string{"ttw6-sentinel-stdlib", "ttw6-sentinel-stderr", "ttw6-sentinel-stdout"} {
		if !strings.Contains(out, want) {
			t.Fatalf("capture missed %q: got %q", want, out)
		}
	}
}

// TestTTW6SeamStdlibAndStdioSilent runs the seam on the start, run-error and
// no-start paths with the stdlib logger, os.Stderr and os.Stdout captured, and
// checks no canary run reaches any of them. The seam's own logger is a no-op
// here, so this checks the output that does not go through it.
func TestTTW6SeamStdlibAndStdioSilent(t *testing.T) {
	cases := []struct {
		name   string
		env    map[string]string
		runErr error
	}{
		{"start", testTunnelEnv(), nil},
		{"run error", testTunnelEnv(), errors.New("run failure")},
		{"no start", map[string]string{"CLOUDFLARE_API_TOKEN": "synthetic-canary-api-token"}, nil},
	}
	for _, c := range cases {
		out := ttw6CaptureStdio(t, func() {
			f := &fakeFactory{runErr: c.runErr}
			startConfiguredTunnel(context.Background(), zap.NewNop(), testTunnelConfig(), testTunnelEndpoint(), envFrom(c.env), f.New)
		})
		assertTTW6NoLeak(t, c.name, out)
	}
}

// TestTTW6LeafOwnershipNoteIsInfo covers the Info-level decision note, which the
// existing level test never produced. A leaf node (neither root nor bootnode)
// with a testnet token gets the "ownership denied" note: it is an Info note, so
// it must be logged once at Info, and no tunnel may start.
func TestTTW6LeafOwnershipNoteIsInfo(t *testing.T) {
	const msg = "Cloudflare Tunnel ownership denied for node role and network"
	cfg := &config.Config{NetworkMode: "testnet", ChainNodeRole: "leaf", Port: 8081}
	ep := testTunnelEndpoint()
	notes := cloudflare.DecideTunnelStart(cloudflare.TunnelInputsFromConfig(
		cfg, ep.TunnelName, ep.Hostname, envFrom(testTunnelEnv()))).Notes

	sawNote := false
	for _, n := range notes {
		if n.Message != msg {
			continue
		}
		sawNote = true
		if n.Level != cloudflare.TunnelNoteInfo {
			t.Fatalf("decision gave the ownership note level %v, want info", n.Level)
		}
	}
	if !sawNote {
		t.Fatalf("leaf case produced no ownership note; notes = %+v", notes)
	}

	core, logs := observer.New(zapcore.DebugLevel)
	f := &fakeFactory{}
	started := startConfiguredTunnel(context.Background(), zap.New(core), cfg, ep, envFrom(testTunnelEnv()), f.New)
	if len(f.configs) != 0 || len(started) != 0 {
		t.Fatalf("leaf node must not build or start a runner: built %d, started %d", len(f.configs), len(started))
	}
	got := logs.FilterMessage(msg).All()
	if len(got) != 1 {
		t.Fatalf("ownership note logged %d times, want 1", len(got))
	}
	if got[0].Level != zapcore.InfoLevel {
		t.Fatalf("ownership note logged at %v, want info", got[0].Level)
	}
	if n := logs.FilterLevelExact(zapcore.WarnLevel).Len(); n != 0 {
		t.Fatalf("leaf case logged %d warn entries, want 0", n)
	}
	assertTTW6NoLeak(t, "leaf", ttw6Dump(logs.All(), notes))
}

// TestTTW6NoPartialCanaryInLogs checks that no 8-byte run of any canary, in raw,
// hex or base64 form, appears in any log entry, decision note, or error text on
// the seam's paths. The exact-substring check in TestStartConfiguredTunnel...
// misses a partial token; this one does not.
func TestTTW6NoPartialCanaryInLogs(t *testing.T) {
	cases := []struct {
		name   string
		env    map[string]string
		runErr error
	}{
		{"start", testTunnelEnv(), nil},
		{"run error", testTunnelEnv(), errors.New("run failure")},
		{"no start", map[string]string{"CLOUDFLARE_API_TOKEN": "synthetic-canary-api-token"}, nil},
		{"leaf role", testTunnelEnv(), nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			cfg, ep := testTunnelConfig(), testTunnelEndpoint()
			if c.name == "leaf role" {
				cfg = &config.Config{NetworkMode: "testnet", ChainNodeRole: "leaf", Port: 8081}
			}
			notes := cloudflare.DecideTunnelStart(cloudflare.TunnelInputsFromConfig(
				cfg, ep.TunnelName, ep.Hostname, envFrom(c.env))).Notes
			core, logs := observer.New(zapcore.DebugLevel)
			f := &fakeFactory{runErr: c.runErr}
			startConfiguredTunnel(context.Background(), zap.New(core), cfg, ep, envFrom(c.env), f.New)
			if leak, ok := ttw6Leak(ttw6Dump(logs.All(), notes)); ok {
				t.Fatalf("partial canary %q reached a log entry or note", leak)
			}
		})
	}
}

// TestTTW6DetectorCatchesLeaks is the control for the detector: it must flag a
// partial token, a hex form and a base64 form, and must pass clean text.
func TestTTW6DetectorCatchesLeaks(t *testing.T) {
	canary := secretCanaries[0]
	if _, ok := ttw6Leak("tunnel prefix " + canary[:8] + " end"); !ok {
		t.Fatal("detector missed an 8-byte raw prefix")
	}
	if _, ok := ttw6Leak("x " + hex.EncodeToString([]byte(canary[5:20]))); !ok {
		t.Fatal("detector missed a hex-encoded run")
	}
	if _, ok := ttw6Leak("x " + base64.StdEncoding.EncodeToString([]byte(canary))[4:20]); !ok {
		t.Fatal("detector missed a base64-encoded run")
	}
	if leak, ok := ttw6Leak("Cloudflare Tunnel initialized publicUrl=https://gw-test.example.test"); ok {
		t.Fatalf("detector flagged clean text on %q", leak)
	}
}
