package main

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/KNIRV/KNIRV_NETWORK/KNIRVGATEWAY/internal/cloudflare"
	"github.com/KNIRV/KNIRV_NETWORK/KNIRVGATEWAY/internal/config"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"
)

// fakeTunnelRunner stands in for *cloudflare.TunnelRunner. It records how many
// times it ran and returns runErr from Run.
type fakeTunnelRunner struct {
	runs   int
	runErr error
}

func (f *fakeTunnelRunner) Run(context.Context) error {
	f.runs++
	return f.runErr
}

// fakeFactory records every config the seam asks a runner for, and hands out a
// fakeTunnelRunner per call, so a test can count builds and check configs.
type fakeFactory struct {
	configs []cloudflare.TunnelRunnerConfig
	runners []*fakeTunnelRunner
	runErr  error
}

func (f *fakeFactory) New(tc cloudflare.TunnelRunnerConfig) *fakeTunnelRunner {
	f.configs = append(f.configs, tc)
	r := &fakeTunnelRunner{runErr: f.runErr}
	f.runners = append(f.runners, r)
	return r
}

// testTunnelEnv is a root testnet node with a testnet connector token and API
// credentials. Every value is synthetic; no test contacts Cloudflare or reads a
// real token file.
func testTunnelEnv() map[string]string {
	return map[string]string{
		"CLOUDFLARE_TESTNET_TUNNEL_TOKEN": "synthetic-canary-testnet-token",
		"CLOUDFLARE_API_TOKEN":            "synthetic-canary-api-token",
		"CLOUDFLARE_ZONE_ID":              "synthetic-zone-id",
		"CLOUDFLARE_ACCOUNT_ID":           "synthetic-account-id",
	}
}

func testTunnelConfig() *config.Config {
	return &config.Config{NetworkMode: "testnet", ChainNodeRole: "root", Port: 8081}
}

func testTunnelEndpoint() publicEndpoint {
	return publicEndpoint{
		URL:        "https://gw-test.example.test",
		Hostname:   "gw-test.example.test",
		TunnelName: "knirv-gw-test-tunnel",
	}
}

func envFrom(m map[string]string) func(string) string {
	return func(k string) string { return m[k] }
}

// TestStartConfiguredTunnelEndpointNamesReachRunner checks the endpoint's tunnel
// name and hostname are the ones the runner is built with (not empty, not
// swapped).
func TestStartConfiguredTunnelEndpointNamesReachRunner(t *testing.T) {
	ep := testTunnelEndpoint()
	f := &fakeFactory{}
	started := startConfiguredTunnel(context.Background(), zap.NewNop(), testTunnelConfig(), ep, envFrom(testTunnelEnv()), f.New)
	if len(f.configs) != 1 {
		t.Fatalf("runner built %d times, want 1", len(f.configs))
	}
	got := f.configs[0]
	if got.TunnelName != ep.TunnelName || got.Hostname != ep.Hostname {
		t.Fatalf("endpoint names not wired: tunnel=%q hostname=%q, want tunnel=%q hostname=%q",
			got.TunnelName, got.Hostname, ep.TunnelName, ep.Hostname)
	}
	if len(started) != 1 || started[0] != f.runners[0] {
		t.Fatalf("started runners = %v, want the one built runner", started)
	}
}

// TestStartConfiguredTunnelBuildsOnlyWhenStart checks the runner is never built
// when the decision says no start, and is built exactly once when it says start.
func TestStartConfiguredTunnelBuildsOnlyWhenStart(t *testing.T) {
	cases := []struct {
		name      string
		env       map[string]string
		wantBuilt int
	}{
		{"start with testnet token", testTunnelEnv(), 1},
		{"no token and no API credentials", map[string]string{}, 0},
		{"API token without zone", map[string]string{"CLOUDFLARE_API_TOKEN": "synthetic-canary-api-token"}, 0},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := &fakeFactory{}
			started := startConfiguredTunnel(context.Background(), zap.NewNop(), testTunnelConfig(), testTunnelEndpoint(), envFrom(c.env), f.New)
			if len(f.configs) != c.wantBuilt {
				t.Fatalf("runner built %d times, want %d", len(f.configs), c.wantBuilt)
			}
			if c.wantBuilt == 0 && len(started) != 0 {
				t.Fatalf("no start must return no runners, got %d", len(started))
			}
			if c.wantBuilt == 1 && len(started) != 1 {
				t.Fatalf("start must return the runner, got %d", len(started))
			}
		})
	}
}

// TestStartConfiguredTunnelConfigIsVerbatim checks the runner receives the
// decision's config with every field set to the value the inputs give. The
// expected value is written out field by field, so a dropped or swapped field
// (or a zero config passed in its place) fails.
func TestStartConfiguredTunnelConfigIsVerbatim(t *testing.T) {
	f := &fakeFactory{}
	startConfiguredTunnel(context.Background(), zap.NewNop(), testTunnelConfig(), testTunnelEndpoint(), envFrom(testTunnelEnv()), f.New)
	if len(f.configs) != 1 {
		t.Fatalf("runner built %d times, want 1", len(f.configs))
	}
	want := cloudflare.TunnelRunnerConfig{
		APIToken:    "synthetic-canary-api-token",
		ZoneID:      "synthetic-zone-id",
		AccountID:   "synthetic-account-id",
		TunnelToken: "synthetic-canary-testnet-token",
		TunnelName:  "knirv-gw-test-tunnel",
		Hostname:    "gw-test.example.test",
		ServicePort: 8081,
	}
	if !reflect.DeepEqual(f.configs[0], want) {
		t.Fatalf("runner config = %+v\nwant %+v", f.configs[0], want)
	}
}

// TestStartConfiguredTunnelRunErrorNotReturned checks a runner that fails to run
// is built once, is not returned for shutdown, and leaves the seam quiet.
func TestStartConfiguredTunnelRunErrorNotReturned(t *testing.T) {
	f := &fakeFactory{runErr: errors.New("synthetic run failure")}
	started := startConfiguredTunnel(context.Background(), zap.NewNop(), testTunnelConfig(), testTunnelEndpoint(), envFrom(testTunnelEnv()), f.New)
	if len(f.configs) != 1 || f.runners[0].runs != 1 {
		t.Fatalf("built %d, ran %d; want built 1, ran 1", len(f.configs), f.runners[0].runs)
	}
	if len(started) != 0 {
		t.Fatalf("failed runner must not be returned, got %d", len(started))
	}
}

// ctxRecordingRunner records the context its Run received, so a test can check
// the seam passes its own context through to the runner.
type ctxRecordingRunner struct{ got context.Context }

func (c *ctxRecordingRunner) Run(ctx context.Context) error {
	c.got = ctx
	return nil
}

type seamCtxKey struct{}

// TestStartConfiguredTunnelRunGetsSeamContext checks the runner's Run receives
// the seam's own context: the value marker is visible, and cancelling the seam's
// context cancels what Run was given.
func TestStartConfiguredTunnelRunGetsSeamContext(t *testing.T) {
	base, cancel := context.WithCancel(context.WithValue(context.Background(), seamCtxKey{}, "seam-marker"))
	defer cancel()
	var built *ctxRecordingRunner
	startConfiguredTunnel(base, zap.NewNop(), testTunnelConfig(), testTunnelEndpoint(), envFrom(testTunnelEnv()),
		func(cloudflare.TunnelRunnerConfig) *ctxRecordingRunner {
			built = &ctxRecordingRunner{}
			return built
		})
	if built == nil || built.got == nil {
		t.Fatalf("runner was not built and run")
	}
	if v, _ := built.got.Value(seamCtxKey{}).(string); v != "seam-marker" {
		t.Fatalf("Run did not receive the seam context (marker = %q)", v)
	}
	if built.got.Err() != nil {
		t.Fatalf("Run context already done before cancel: %v", built.got.Err())
	}
	cancel()
	if !errors.Is(built.got.Err(), context.Canceled) {
		t.Fatalf("Run context not cancelled with the seam context: err = %v", built.got.Err())
	}
}

// logEntryDump renders everything a log entry carries (message, level and every
// field) as one string, so a secret anywhere in an entry is found.
func logEntryDump(e observer.LoggedEntry) string {
	return fmt.Sprintf("%s %s %v", e.Level, e.Message, e.ContextMap())
}

// secretCanaries are the synthetic token values from testTunnelEnv. No log entry
// from the seam may contain any of them.
var secretCanaries = []string{
	"synthetic-canary-testnet-token",
	"synthetic-canary-api-token",
}

// assertNoSecretInLogs fails if any entry carries a canary value.
func assertNoSecretInLogs(t *testing.T, entries []observer.LoggedEntry) {
	t.Helper()
	for _, e := range entries {
		dump := logEntryDump(e)
		for _, c := range secretCanaries {
			if strings.Contains(dump, c) {
				t.Fatalf("secret reached the log: %s", dump)
			}
		}
	}
}

// TestStartConfiguredTunnelLogsNeverCarrySecrets runs the seam with a logger at
// debug level and checks no entry (any message, level or field) carries the
// canary token, on the start path, the run-error path, and the no-start path.
func TestStartConfiguredTunnelLogsNeverCarrySecrets(t *testing.T) {
	cases := []struct {
		name     string
		env      map[string]string
		runErr   error
		wantLine string
	}{
		{"start", testTunnelEnv(), nil, "Cloudflare Tunnel initialized"},
		{"run error", testTunnelEnv(), errors.New("synthetic run failure"), "Cloudflare Tunnel failed"},
		{"no start", map[string]string{"CLOUDFLARE_API_TOKEN": "synthetic-canary-api-token"}, nil, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			core, logs := observer.New(zapcore.DebugLevel)
			f := &fakeFactory{runErr: c.runErr}
			startConfiguredTunnel(context.Background(), zap.New(core), testTunnelConfig(), testTunnelEndpoint(), envFrom(c.env), f.New)
			entries := logs.All()
			if len(entries) == 0 {
				t.Fatalf("expected log entries, got none")
			}
			assertNoSecretInLogs(t, entries)
			if c.wantLine != "" && logs.FilterMessage(c.wantLine).Len() != 1 {
				t.Fatalf("want exactly one %q entry, got %d", c.wantLine, logs.FilterMessage(c.wantLine).Len())
			}
		})
	}
}

// TestStartConfiguredTunnelNotesLevelsAndOnce checks every decision note is
// logged exactly once, at the level the decision gave it (warn notes at warn,
// the rest at info), and that the start line is logged once at info.
func TestStartConfiguredTunnelNotesLevelsAndOnce(t *testing.T) {
	cases := []struct {
		name string
		env  map[string]string
	}{
		{"start with testnet token", testTunnelEnv()},
		{"API token without zone", map[string]string{"CLOUDFLARE_API_TOKEN": "synthetic-canary-api-token"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			cfg, ep := testTunnelConfig(), testTunnelEndpoint()
			notes := cloudflare.DecideTunnelStart(cloudflare.TunnelInputsFromConfig(
				cfg, ep.TunnelName, ep.Hostname, envFrom(c.env))).Notes
			core, logs := observer.New(zapcore.DebugLevel)
			startConfiguredTunnel(context.Background(), zap.New(core), cfg, ep, envFrom(c.env), (&fakeFactory{}).New)
			for _, n := range notes {
				got := logs.FilterMessage(n.Message).All()
				if len(got) != 1 {
					t.Fatalf("note %q logged %d times, want 1", n.Message, len(got))
				}
				wantLevel := zapcore.InfoLevel
				if n.Level == cloudflare.TunnelNoteWarn {
					wantLevel = zapcore.WarnLevel
				}
				if got[0].Level != wantLevel {
					t.Fatalf("note %q logged at %v, want %v", n.Message, got[0].Level, wantLevel)
				}
			}
		})
	}
}

// TestStartConfiguredTunnelStartLineIsInfo checks the start line is logged once
// at info on the start path.
func TestStartConfiguredTunnelStartLineIsInfo(t *testing.T) {
	core, logs := observer.New(zapcore.DebugLevel)
	startConfiguredTunnel(context.Background(), zap.New(core), testTunnelConfig(), testTunnelEndpoint(), envFrom(testTunnelEnv()), (&fakeFactory{}).New)
	got := logs.FilterMessage("Starting Cloudflare Tunnel").All()
	if len(got) != 1 {
		t.Fatalf("start line logged %d times, want 1", len(got))
	}
	if got[0].Level != zapcore.InfoLevel {
		t.Fatalf("start line logged at %v, want info", got[0].Level)
	}
}
