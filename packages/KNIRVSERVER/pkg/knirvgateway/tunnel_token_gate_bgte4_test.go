package knirvgateway

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// Tests for the .env gate (dotEnvModeGateFiles), for the Start-level token decision
// (gatewayTokenEnv), and for the app data dir isolation of the whole package. Every .env file here
// is an empty file or a symlink created in t.TempDir. No .env file is opened, and no real token,
// key or secret is read or written.

// TestMain points the app data dir at a process-private temp dir for the whole package. Without
// it, getGatewayAppDataDir falls back to /var/lib/knirvserver or ~/.local/share/knirvserver, which
// are real state. A test that sets KNIRV_APP_DATA_DIR itself still gets its own dir, restored
// after it.
func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "knirvgateway-appdata-")
	if err != nil {
		fmt.Fprintln(os.Stderr, "app data isolation: cannot create a temp dir:", err)
		os.Exit(1)
	}
	if err := os.Setenv("KNIRV_APP_DATA_DIR", dir); err != nil {
		fmt.Fprintln(os.Stderr, "app data isolation:", err)
		os.RemoveAll(dir)
		os.Exit(1)
	}
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}

// TestAppDataDirIsTemporaryDuringTests is the guard: it fails if the test process would resolve
// the app data dir to anything outside os.TempDir(), which would let a test write real state.
func TestAppDataDirIsTemporaryDuringTests(t *testing.T) {
	dir := getGatewayAppDataDir()
	if !strings.HasPrefix(dir, os.TempDir()+string(filepath.Separator)) {
		t.Fatalf("test app data dir %q is not under %q: tests would write under a real app data dir", dir, os.TempDir())
	}
}

// TestDotEnvGateDecisionTable covers KNIRV_TESTNET spellings x KNIRV_NETWORK_MODE x .env files.
// The gate fires exactly when KNIRV_NETWORK_MODE is unset or empty and at least one .env name
// exists in the working dir. KNIRV_TESTNET never changes the decision.
func TestDotEnvGateDecisionTable(t *testing.T) {
	testnetSpellings := []struct {
		name string
		vars map[string]string
	}{
		{"unset", nil},
		{"empty", map[string]string{"KNIRV_TESTNET": ""}},
		{"true", map[string]string{"KNIRV_TESTNET": "true"}},
		{"false", map[string]string{"KNIRV_TESTNET": "false"}},
		{"1", map[string]string{"KNIRV_TESTNET": "1"}},
		{"0", map[string]string{"KNIRV_TESTNET": "0"}},
		{"TRUE", map[string]string{"KNIRV_TESTNET": "TRUE"}},
		{"yes", map[string]string{"KNIRV_TESTNET": "yes"}},
	}
	modes := []struct {
		name string
		set  bool
	}{{"mode-unset", false}, {"mode-set", true}}
	fileSets := [][]string{
		nil,
		{".env.production"},
		{".env.testnet"},
		{".env"},
		{".env.production", ".env.testnet", ".env"},
	}
	for _, ts := range testnetSpellings {
		for _, md := range modes {
			for _, files := range fileSets {
				name := fmt.Sprintf("testnet=%s/%s/files=%v", ts.name, md.name, files)
				t.Run(name, func(t *testing.T) {
					dir := t.TempDir()
					for _, f := range files {
						if err := os.WriteFile(filepath.Join(dir, f), nil, 0600); err != nil {
							t.Fatal(err)
						}
					}
					vars := map[string]string{}
					for k, v := range ts.vars {
						vars[k] = v
					}
					if md.set {
						vars["KNIRV_NETWORK_MODE"] = "testnet"
					}
					var want []string
					if !md.set && len(files) > 0 {
						want = files
					}
					got := dotEnvModeGateFiles(envLookup(vars), dir)
					if !reflect.DeepEqual(got, want) {
						t.Fatalf("got %v, want %v", got, want)
					}
				})
			}
		}
	}
}

// TestDotEnvGateDanglingSymlinkCountsAsPresent: a .env symlink whose target is missing still
// counts as present, so the gate fails closed. Lstat sees the link, Stat would not.
func TestDotEnvGateDanglingSymlinkCountsAsPresent(t *testing.T) {
	dir := t.TempDir()
	if err := os.Symlink(filepath.Join(dir, "no-such-target"), filepath.Join(dir, ".env")); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	got := dotEnvModeGateFiles(envLookup(nil), dir)
	if !reflect.DeepEqual(got, []string{".env"}) {
		t.Fatalf("dangling .env symlink: got %v, want [.env]", got)
	}
}

// TestDotEnvGateLooksOnlyInWorkDir: a .env in the parent directory is not the gateway's working
// dir file, so it does not fire the gate.
func TestDotEnvGateLooksOnlyInWorkDir(t *testing.T) {
	base := t.TempDir()
	if err := os.WriteFile(filepath.Join(base, ".env"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	work := filepath.Join(base, "work")
	if err := os.Mkdir(work, 0700); err != nil {
		t.Fatal(err)
	}
	if got := dotEnvModeGateFiles(envLookup(nil), work); got != nil {
		t.Fatalf("gate looked outside the working dir: %v", got)
	}
}

// TestGatewayTokenEnvGateFiresWhateverKNIRVTESTNET is the F1 wrong-token scenario in both
// directions. The gate fires for every KNIRV_TESTNET value when .env is present, so the backend
// writes no token and fails closed instead of picking a token the gateway's .env would contradict.
// An inherited TUNNEL_TOKEN_FILE is dropped too.
func TestGatewayTokenEnvGateFiresWhateverKNIRVTESTNET(t *testing.T) {
	for _, v := range []string{"", "true", "false", "1", "0", "TRUE", "yes"} {
		t.Run("KNIRV_TESTNET="+v, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, ".env"), nil, 0600); err != nil {
				t.Fatal(err)
			}
			vars := map[string]string{"KNIRV_TESTNET": v}
			env := []string{
				"PATH=/usr/bin",
				"KNIRV_TESTNET=" + v,
				"CLOUDFLARE_MAINNET_TUNNEL_TOKEN=" + canaryMainnet,
				"CLOUDFLARE_TESTNET_TUNNEL_TOKEN=" + canaryTestnet,
				"CLOUDFLARE_ORACLE_TUNNEL_TOKEN=" + canaryOracle,
				"TUNNEL_TOKEN_FILE=/run/launcher/tunnel_token",
			}
			runDir := newPrivateRunDir(t)
			out, notice, found, err := gatewayTokenEnv(env, envLookup(vars), dir, canaryCandidates(), runDir)
			if err != nil {
				t.Fatalf("gatewayTokenEnv: %v", err)
			}
			if !reflect.DeepEqual(found, []string{".env"}) {
				t.Fatalf("found = %v, want [.env]", found)
			}
			if notice != "" {
				t.Fatalf("gate fired but a token notice was returned: %q", notice)
			}
			assertNoCanary(t, "child env", out)
			assertNoTunnelTokenNames(t, out)
			if envHasValue(out, envTunnelTokenFile) {
				t.Fatalf("gate fired but %s is still in the child env", envTunnelTokenFile)
			}
			if _, err := os.Lstat(backendTunnelTokenDir(runDir)); !os.IsNotExist(err) {
				t.Fatalf("gate fired but a token dir was written: %v", err)
			}
		})
	}
}

// TestGatewayTokenEnvWritesWhenGateDoesNotFire: with no .env file, the token is selected and
// written (mode unset means production, so the mainnet token). This is the other half of the
// Start decision, the one that mutant O6 would break in the opposite direction.
func TestGatewayTokenEnvWritesWhenGateDoesNotFire(t *testing.T) {
	dir := t.TempDir()
	runDir := newPrivateRunDir(t)
	env := []string{"PATH=/usr/bin", "CLOUDFLARE_MAINNET_TUNNEL_TOKEN=" + canaryMainnet}
	out, _, found, err := gatewayTokenEnv(env, envLookup(nil), dir, canaryCandidates(), runDir)
	if err != nil {
		t.Fatalf("gatewayTokenEnv: %v", err)
	}
	if found != nil {
		t.Fatalf("no .env files: gate fired with %v", found)
	}
	assertNoCanary(t, "child env", out)
	assertNoTunnelTokenNames(t, out)
	path := tunnelTokenFileFromEnv(t, out)
	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read token file: %v", err)
	}
	if string(content) != canaryMainnet {
		t.Fatalf("token file does not hold the production token")
	}
}

// TestGatewayTokenEnvLauncherStartedNodeIsNotGated: the launcher always sets KNIRV_NETWORK_MODE
// (launcher.go:3773), so a .env in the working dir does not gate it, and the token is written for
// the mode the launcher set, even when KNIRV_TESTNET is set to something else.
func TestGatewayTokenEnvLauncherStartedNodeIsNotGated(t *testing.T) {
	dir := t.TempDir()
	for _, name := range gatewayDotEnvFiles {
		if err := os.WriteFile(filepath.Join(dir, name), nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	vars := map[string]string{"KNIRV_NETWORK_MODE": "testnet", "KNIRV_TESTNET": "false"}
	env := []string{
		"PATH=/usr/bin",
		"KNIRV_NETWORK_MODE=testnet",
		"KNIRV_TESTNET=false",
		"CLOUDFLARE_MAINNET_TUNNEL_TOKEN=" + canaryMainnet,
		"CLOUDFLARE_TESTNET_TUNNEL_TOKEN=" + canaryTestnet,
	}
	runDir := newPrivateRunDir(t)
	out, _, found, err := gatewayTokenEnv(env, envLookup(vars), dir, canaryCandidates(), runDir)
	if err != nil {
		t.Fatalf("gatewayTokenEnv: %v", err)
	}
	if found != nil {
		t.Fatalf("launcher-set mode: gate fired with %v", found)
	}
	assertNoCanary(t, "child env", out)
	assertNoTunnelTokenNames(t, out)
	content, err := os.ReadFile(tunnelTokenFileFromEnv(t, out))
	if err != nil {
		t.Fatalf("read token file: %v", err)
	}
	if string(content) != canaryTestnet {
		t.Fatalf("launcher-set testnet: token file does not hold the testnet token")
	}
}
