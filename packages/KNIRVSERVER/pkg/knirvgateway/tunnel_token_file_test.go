package knirvgateway

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Canary tokens. They are fake values that stand in for the three Cloudflare tunnel tokens.
// No test may let one reach an environment entry or an error string.
const (
	canaryMainnet = "CANARY-TOKEN-MAINNET-7f3a9c21"
	canaryTestnet = "CANARY-TOKEN-TESTNET-b41e0d77"
	canaryOracle  = "CANARY-TOKEN-ORACLE-e9c25a03"
)

// newPrivateRunDir returns a run dir that passes the run-dir check. t.TempDir may be created
// group-writable under the process umask, so the mode is set explicitly.
func newPrivateRunDir(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "run")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	return dir
}

func canaryCandidates() TunnelTokenCandidates {
	return TunnelTokenCandidates{Mainnet: canaryMainnet, Testnet: canaryTestnet, Oracle: canaryOracle}
}

// canaryBaseEnv is an environment that carries all three names, as the old code path produced.
func canaryBaseEnv() []string {
	return []string{
		"PATH=/usr/bin",
		"KNIRV_NETWORK_MODE=testnet",
		"CLOUDFLARE_MAINNET_TUNNEL_TOKEN=" + canaryMainnet,
		"CLOUDFLARE_TESTNET_TUNNEL_TOKEN=" + canaryTestnet,
		"CLOUDFLARE_ORACLE_TUNNEL_TOKEN=" + canaryOracle,
	}
}

func assertNoCanary(t *testing.T, where string, items []string) {
	t.Helper()
	for _, s := range items {
		for _, c := range []string{canaryMainnet, canaryTestnet, canaryOracle} {
			if strings.Contains(s, c) {
				t.Fatalf("%s: canary token leaked", where)
			}
		}
	}
}

func assertNoTunnelTokenNames(t *testing.T, env []string) {
	t.Helper()
	for _, name := range []string{envTunnelTokenMainnet, envTunnelTokenTestnet, envTunnelTokenOracle} {
		if envHasValue(env, name) {
			t.Fatalf("environment still carries %s", name)
		}
	}
}

func tunnelTokenFileFromEnv(t *testing.T, env []string) string {
	t.Helper()
	count := 0
	path := ""
	for _, e := range env {
		if strings.HasPrefix(e, envTunnelTokenFile+"=") {
			count++
			path = strings.TrimPrefix(e, envTunnelTokenFile+"=")
		}
	}
	if count != 1 {
		t.Fatalf("want exactly one %s entry, got %d", envTunnelTokenFile, count)
	}
	return path
}

func TestSelectTunnelTokenTable(t *testing.T) {
	c := canaryCandidates()
	cases := []struct {
		mode string
		want string
	}{
		{"production", canaryMainnet},
		{"prod", canaryMainnet},
		{" MAINNET ", canaryMainnet},
		{"testnet", canaryTestnet},
		{"development", canaryTestnet},
		{"enterprise", canaryTestnet},
		{"  ", canaryTestnet}, // whitespace-only KNIRV_NETWORK_MODE: gateway trims to "" and selects testnet
		{"something-else", canaryTestnet},
	}
	for _, tc := range cases {
		if got := selectTunnelToken(tc.mode, c); got != tc.want {
			t.Fatalf("mode %q: wrong token selected", tc.mode)
		}
	}
	// An empty selection falls back to the oracle token.
	onlyOracle := TunnelTokenCandidates{Oracle: canaryOracle}
	if got := selectTunnelToken("mainnet", onlyOracle); got != canaryOracle {
		t.Fatalf("mainnet with no mainnet token: want oracle fallback")
	}
	if got := selectTunnelToken("testnet", TunnelTokenCandidates{}); got != "" {
		t.Fatalf("no candidates: want empty selection")
	}
}

func TestApplyTunnelTokenEnvCanaryAbsentFileHasSelectedToken(t *testing.T) {
	runDir := newPrivateRunDir(t)
	env, _, err := applyTunnelTokenEnv(canaryBaseEnv(), "testnet", canaryCandidates(), runDir)
	if err != nil {
		t.Fatalf("applyTunnelTokenEnv: %v", err)
	}
	assertNoCanary(t, "child env", env)
	assertNoTunnelTokenNames(t, env)

	path := tunnelTokenFileFromEnv(t, env)
	if !filepath.IsAbs(path) {
		t.Fatalf("TUNNEL_TOKEN_FILE is not absolute")
	}
	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read token file: %v", err)
	}
	if string(content) != canaryTestnet {
		t.Fatalf("token file does not hold the selected token")
	}
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if perm := fi.Mode().Perm(); perm != 0o600 {
		t.Fatalf("token file mode %04o, want 0600", perm)
	}
	di, err := os.Stat(backendTunnelTokenDir(runDir))
	if err != nil {
		t.Fatal(err)
	}
	if perm := di.Mode().Perm(); perm != 0o700 {
		t.Fatalf("token dir mode %04o, want 0700", perm)
	}
}

func TestApplyTunnelTokenEnvSelectsMainnetFileForProduction(t *testing.T) {
	runDir := newPrivateRunDir(t)
	env, _, err := applyTunnelTokenEnv(canaryBaseEnv(), "production", canaryCandidates(), runDir)
	if err != nil {
		t.Fatalf("applyTunnelTokenEnv: %v", err)
	}
	content, err := os.ReadFile(tunnelTokenFileFromEnv(t, env))
	if err != nil {
		t.Fatal(err)
	}
	if string(content) != canaryMainnet {
		t.Fatalf("production must select the mainnet token file")
	}
}

func TestApplyTunnelTokenEnvKeepsLauncherHandedFile(t *testing.T) {
	runDir := newPrivateRunDir(t)
	launcherFile := writeLauncherTokenFile(t, canaryTestnet)
	base := append(canaryBaseEnv(), "TUNNEL_TOKEN_FILE="+launcherFile)
	env, notice, err := applyTunnelTokenEnv(base, "testnet", canaryCandidates(), runDir)
	if err != nil {
		t.Fatalf("applyTunnelTokenEnv: %v", err)
	}
	if notice != "" {
		t.Fatalf("a valid launcher file produced a notice: %q", notice)
	}
	assertNoCanary(t, "child env", env)
	assertNoTunnelTokenNames(t, env)
	if got := tunnelTokenFileFromEnv(t, env); got != launcherFile {
		t.Fatalf("launcher TUNNEL_TOKEN_FILE was not passed through")
	}
	if _, err := os.Lstat(backendTunnelTokenDir(runDir)); err == nil {
		t.Fatalf("a second token file was written although the launcher handed one over")
	}
}

func TestApplyTunnelTokenEnvNoTokenWritesNothing(t *testing.T) {
	runDir := newPrivateRunDir(t)
	env, _, err := applyTunnelTokenEnv([]string{"PATH=/usr/bin", "CLOUDFLARE_TESTNET_TUNNEL_TOKEN=" + canaryTestnet},
		"testnet", TunnelTokenCandidates{}, runDir)
	if err != nil {
		t.Fatalf("applyTunnelTokenEnv: %v", err)
	}
	assertNoCanary(t, "child env", env)
	assertNoTunnelTokenNames(t, env)
	if envHasValue(env, envTunnelTokenFile) {
		t.Fatalf("TUNNEL_TOKEN_FILE set with no token selected")
	}
	if _, err := os.Lstat(backendTunnelTokenDir(runDir)); err == nil {
		t.Fatalf("token dir created with no token selected")
	}
}

func TestApplyTunnelTokenEnvFailClosedNoEnvFallback(t *testing.T) {
	runDir := newPrivateRunDir(t)
	// A wide token directory must be refused, and the error must not carry a token.
	dir := backendTunnelTokenDir(runDir)
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	env, _, err := applyTunnelTokenEnv(canaryBaseEnv(), "testnet", canaryCandidates(), runDir)
	if err == nil {
		t.Fatalf("wide token dir was accepted")
	}
	assertNoCanary(t, "error", []string{err.Error()})
	assertNoCanary(t, "child env", env)
	assertNoTunnelTokenNames(t, env)
	if envHasValue(env, envTunnelTokenFile) {
		t.Fatalf("TUNNEL_TOKEN_FILE set after a failed write: that would be a fallback")
	}
	if _, err := os.Lstat(dir); err != nil {
		t.Fatalf("refused token dir was removed: %v", err)
	}
}

func TestApplyTunnelTokenEnvRefusesSymlinkTokenDir(t *testing.T) {
	runDir := newPrivateRunDir(t)
	target := t.TempDir()
	if err := os.Symlink(target, backendTunnelTokenDir(runDir)); err != nil {
		t.Fatal(err)
	}
	env, _, err := applyTunnelTokenEnv(canaryBaseEnv(), "testnet", canaryCandidates(), runDir)
	if err == nil {
		t.Fatalf("symlink token dir was accepted")
	}
	assertNoCanary(t, "error", []string{err.Error()})
	assertNoCanary(t, "child env", env)
	entries, err := os.ReadDir(target)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("a file was written through the symlink target")
	}
}

func TestWriteRemovesStaleEntries(t *testing.T) {
	runDir := newPrivateRunDir(t)
	dir := backendTunnelTokenDir(runDir)
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"stale", ".tmp-old"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("old"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	path, err := writeTunnelTokenFile(runDir, canaryTestnet)
	if err != nil {
		t.Fatalf("writeTunnelTokenFile: %v", err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || filepath.Join(dir, entries[0].Name()) != path {
		t.Fatalf("stale entries were not removed; %d entries left", len(entries))
	}
}

func TestOpenTokenTempExclRefusesExisting(t *testing.T) {
	p := filepath.Join(t.TempDir(), "tmp")
	if err := os.WriteFile(p, []byte("planted"), 0o600); err != nil {
		t.Fatal(err)
	}
	if f, err := openTokenTempExcl(p); err == nil {
		f.Close()
		t.Fatalf("O_EXCL did not refuse an existing file")
	}
	content, err := os.ReadFile(p)
	if err != nil || string(content) != "planted" {
		t.Fatalf("planted file was modified")
	}
}

func TestRemoveTunnelTokenFilesAtStartAndStop(t *testing.T) {
	runDir := newPrivateRunDir(t)
	if _, err := writeTunnelTokenFile(runDir, canaryTestnet); err != nil {
		t.Fatal(err)
	}
	if err := removeTunnelTokenFiles(runDir); err != nil {
		t.Fatalf("remove: %v", err)
	}
	if _, err := os.Lstat(backendTunnelTokenDir(runDir)); err == nil {
		t.Fatalf("token dir still present after remove")
	}
	// A missing directory is not an error (the start-time call on a clean run dir).
	if err := removeTunnelTokenFiles(runDir); err != nil {
		t.Fatalf("remove on missing dir: %v", err)
	}
}

func TestRemoveRefusesWideTokenDirAndLeavesIt(t *testing.T) {
	runDir := newPrivateRunDir(t)
	dir := backendTunnelTokenDir(runDir)
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := removeTunnelTokenFiles(runDir); err == nil {
		t.Fatalf("wide token dir was removed without refusal")
	}
	if _, err := os.Lstat(dir); err != nil {
		t.Fatalf("refused token dir was removed: %v", err)
	}
}

func TestWriteRefusesGroupWritableRunDir(t *testing.T) {
	runDir := newPrivateRunDir(t)
	if err := os.Chmod(runDir, 0o770); err != nil {
		t.Fatal(err)
	}
	if _, err := writeTunnelTokenFile(runDir, canaryTestnet); err == nil {
		t.Fatalf("group-writable run dir was accepted")
	} else {
		assertNoCanary(t, "error", []string{err.Error()})
	}
}

func TestStripEnvNamesDropsOnlyNamedEntries(t *testing.T) {
	env := []string{"A=1", "CLOUDFLARE_TESTNET_TUNNEL_TOKEN=x", "B=2", "CLOUDFLARE_TESTNET_TUNNEL_TOKENX=y"}
	got := stripEnvNames(env, envTunnelTokenTestnet)
	if len(got) != 3 || got[0] != "A=1" || got[1] != "B=2" || got[2] != "CLOUDFLARE_TESTNET_TUNNEL_TOKENX=y" {
		t.Fatalf("stripEnvNames kept or dropped the wrong entries: %v", got)
	}
}
