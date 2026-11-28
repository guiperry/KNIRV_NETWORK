package launcher

import (
	"bytes"
	"errors"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

// Canary values are fake. They must never appear in any child environment entry or log line.
const (
	canaryMainnet = "CANARY-MAINNET-TUNNEL-TOKEN-7f3a9c"
	canaryTestnet = "CANARY-TESTNET-TUNNEL-TOKEN-2b8e41"
	canaryOracle  = "CANARY-ORACLE-TUNNEL-TOKEN-9d0c77"
)

func testRunDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	return dir
}

func envValue(env []string, name string) (string, bool) {
	for _, e := range env {
		if strings.HasPrefix(e, name+"=") {
			return strings.TrimPrefix(e, name+"="), true
		}
	}
	return "", false
}

// assertNoCanary fails if any canary appears in any env entry or in captured log output.
func assertNoCanary(t *testing.T, where string, env []string, logged string) {
	t.Helper()
	for _, c := range []string{canaryMainnet, canaryTestnet, canaryOracle} {
		for _, e := range env {
			if strings.Contains(e, c) {
				t.Fatalf("%s: canary token found in a child env entry", where)
			}
		}
		if strings.Contains(logged, c) {
			t.Fatalf("%s: canary token found in log output", where)
		}
	}
}

func TestSelectGatewayTunnelTokenTable(t *testing.T) {
	both := tunnelTokenCandidates{Mainnet: "M", Testnet: "T", Oracle: "O"}
	cases := []struct {
		name string
		mode string
		c    tunnelTokenCandidates
		want string
	}{
		{"production selects mainnet", "production", both, "M"},
		{"prod selects mainnet", "prod", both, "M"},
		{"mainnet selects mainnet", "mainnet", both, "M"},
		{"mode is case and space insensitive", "  PROD ", both, "M"},
		{"testnet selects testnet", "testnet", both, "T"},
		{"development selects testnet", "development", both, "T"},
		{"enterprise selects testnet", "enterprise", both, "T"},
		{"empty mode selects testnet", "", both, "T"},
		{"production with no mainnet falls back to oracle", "production", tunnelTokenCandidates{Testnet: "T", Oracle: "O"}, "O"},
		{"testnet with no testnet falls back to oracle", "testnet", tunnelTokenCandidates{Mainnet: "M", Oracle: "O"}, "O"},
		{"production does not use testnet", "production", tunnelTokenCandidates{Testnet: "T"}, ""},
		{"nothing set", "testnet", tunnelTokenCandidates{}, ""},
	}
	for _, tc := range cases {
		if got := selectGatewayTunnelToken(tc.mode, tc.c); got != tc.want {
			t.Errorf("%s: got %q want %q", tc.name, got, tc.want)
		}
	}
}

func TestStripEnvNamesDropsOnlyNamedEntries(t *testing.T) {
	env := []string{"A=1", "CLOUDFLARE_MAINNET_TUNNEL_TOKEN=x", "CLOUDFLARE_MAINNET_TUNNEL_TOKEN_EXTRA=keep", "B=2"}
	got := stripEnvNames(env, envTunnelTokenMainnet)
	want := []string{"A=1", "CLOUDFLARE_MAINNET_TUNNEL_TOKEN_EXTRA=keep", "B=2"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("stripEnvNames: got %v want %v", got, want)
	}
}

func TestWriteGatewayTunnelTokenFileModeOwnerContent(t *testing.T) {
	runDir := testRunDir(t)
	path, err := writeGatewayTunnelTokenFile(runDir, canaryTestnet)
	if err != nil {
		t.Fatalf("write: %v", err)
	}
	if !filepath.IsAbs(path) {
		t.Fatalf("path not absolute: %s", path)
	}
	if filepath.Dir(path) != filepath.Join(runDir, tunnelTokenDirName) {
		t.Fatalf("token file not in the private token dir: %s", path)
	}
	fi, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	if !fi.Mode().IsRegular() {
		t.Fatalf("token file is not a regular file")
	}
	if fi.Mode().Perm() != 0o600 {
		t.Fatalf("token file mode %04o, want 0600", fi.Mode().Perm())
	}
	st := fi.Sys().(*syscall.Stat_t)
	if int(st.Uid) != os.Geteuid() {
		t.Fatalf("token file owner uid %d, want euid %d", st.Uid, os.Geteuid())
	}
	di, err := os.Lstat(filepath.Dir(path))
	if err != nil {
		t.Fatal(err)
	}
	if di.Mode().Perm() != 0o700 {
		t.Fatalf("token dir mode %04o, want 0700", di.Mode().Perm())
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != canaryTestnet {
		t.Fatalf("token file content does not equal the selected token (or has extra bytes)")
	}
	entries, _ := os.ReadDir(filepath.Dir(path))
	if len(entries) != 1 {
		t.Fatalf("token dir has %d entries, want exactly the token file (no leftover temp file)", len(entries))
	}
}

func TestOpenTokenTempExclRefusesExisting(t *testing.T) {
	dir := testRunDir(t)
	p := filepath.Join(dir, "x")
	f, err := openTokenTempExcl(p)
	if err != nil {
		t.Fatalf("first create: %v", err)
	}
	_ = f.Close()
	_, err = openTokenTempExcl(p)
	if !errors.Is(err, fs.ErrExist) {
		t.Fatalf("second create must fail with ErrExist, got %v", err)
	}
}

func TestWriteRemovesStaleTokenFile(t *testing.T) {
	runDir := testRunDir(t)
	tokDir := filepath.Join(runDir, tunnelTokenDirName)
	if err := os.Mkdir(tokDir, 0o700); err != nil {
		t.Fatal(err)
	}
	stale := filepath.Join(tokDir, tunnelTokenFileName)
	if err := os.WriteFile(stale, []byte("OLD-STALE-VALUE"), 0o600); err != nil {
		t.Fatal(err)
	}
	leftover := filepath.Join(tokDir, "leftover-from-earlier-run")
	if err := os.WriteFile(leftover, []byte("OLD-LEFTOVER"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := writeGatewayTunnelTokenFile(runDir, canaryMainnet); err != nil {
		t.Fatalf("write: %v", err)
	}
	data, err := os.ReadFile(stale)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != canaryMainnet {
		t.Fatalf("stale token file was kept instead of replaced")
	}
	if _, err := os.Lstat(leftover); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("stale leftover entry in the token dir was kept: %v", err)
	}
}

func TestRemoveGatewayTunnelTokenFileAtStartAndStop(t *testing.T) {
	runDir := testRunDir(t)
	if _, err := writeGatewayTunnelTokenFile(runDir, canaryOracle); err != nil {
		t.Fatalf("write: %v", err)
	}
	if err := removeGatewayTunnelTokenFile(runDir); err != nil {
		t.Fatalf("remove: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(runDir, tunnelTokenDirName)); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("token dir still present after removal: %v", err)
	}
	// Removing when nothing exists is not an error.
	if err := removeGatewayTunnelTokenFile(runDir); err != nil {
		t.Fatalf("remove on empty run dir: %v", err)
	}
}

func TestWriteRefusesWideTokenDir(t *testing.T) {
	runDir := testRunDir(t)
	tokDir := filepath.Join(runDir, tunnelTokenDirName)
	if err := os.Mkdir(tokDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(tokDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := writeGatewayTunnelTokenFile(runDir, canaryMainnet); err == nil {
		t.Fatal("write into a 0755 token dir must be refused")
	}
	if _, err := os.Lstat(filepath.Join(tokDir, tunnelTokenFileName)); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("token file created despite refusal: %v", err)
	}
	// Removal refuses to touch a non-private directory.
	if err := removeGatewayTunnelTokenFile(runDir); err == nil {
		t.Fatal("removal of a 0755 token dir must be refused, not silently applied")
	}
	if _, err := os.Lstat(tokDir); err != nil {
		t.Fatalf("refused removal must leave the dir in place: %v", err)
	}
}

func TestWriteRefusesSymlinkTokenDir(t *testing.T) {
	runDir := testRunDir(t)
	target := t.TempDir()
	if err := os.Chmod(target, 0o700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(runDir, tunnelTokenDirName)
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	if _, err := writeGatewayTunnelTokenFile(runDir, canaryMainnet); err == nil {
		t.Fatal("a symlinked token dir must be refused")
	}
	entries, _ := os.ReadDir(target)
	if len(entries) != 0 {
		t.Fatalf("write followed the symlink into its target (%d entries)", len(entries))
	}
}

func TestWriteRefusesGroupWritableRunDir(t *testing.T) {
	runDir := testRunDir(t)
	if err := os.Chmod(runDir, 0o770); err != nil {
		t.Fatal(err)
	}
	if _, err := writeGatewayTunnelTokenFile(runDir, canaryMainnet); err == nil {
		t.Fatal("a group-writable run dir must be refused")
	}
}

func TestApplyGatewayTunnelTokenEnvCanaryAbsentAndFileMatches(t *testing.T) {
	runDir := testRunDir(t)
	inherited := []string{
		"PATH=/usr/bin",
		"CLOUDFLARE_MAINNET_TUNNEL_TOKEN=" + canaryMainnet,
		"CLOUDFLARE_TESTNET_TUNNEL_TOKEN=" + canaryTestnet,
		"CLOUDFLARE_ORACLE_TUNNEL_TOKEN=" + canaryOracle,
		"KNIRV_NETWORK_MODE=production",
	}
	cands := tunnelTokenCandidates{Mainnet: canaryMainnet, Testnet: canaryTestnet, Oracle: canaryOracle}

	var buf bytes.Buffer
	prevOut := log.Writer()
	log.SetOutput(&buf)
	defer log.SetOutput(prevOut)

	env, path, err := applyGatewayTunnelTokenEnv(inherited, "production", cands, runDir)
	if err != nil {
		t.Fatalf("apply: %v", err)
	}
	if path == "" {
		t.Fatal("expected a token file path")
	}
	got, ok := envValue(env, envTunnelTokenFile)
	if !ok || got != path {
		t.Fatalf("TUNNEL_TOKEN_FILE = %q (present=%v), want %q", got, ok, path)
	}
	for _, name := range []string{envTunnelTokenMainnet, envTunnelTokenTestnet, envTunnelTokenOracle} {
		if _, present := envValue(env, name); present {
			t.Fatalf("%s must not be in the gateway child env", name)
		}
	}
	if v, _ := envValue(env, "KNIRV_NETWORK_MODE"); v != "production" {
		t.Fatal("unrelated inherited entries must be kept")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != canaryMainnet {
		t.Fatal("token file must hold the mainnet token for production mode")
	}
	assertNoCanary(t, "success path", env, buf.String())
}

func TestApplyFailClosedNoEnvFallback(t *testing.T) {
	runDir := testRunDir(t)
	tokDir := filepath.Join(runDir, tunnelTokenDirName)
	if err := os.Mkdir(tokDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(tokDir, 0o755); err != nil {
		t.Fatal(err)
	}
	inherited := []string{"CLOUDFLARE_TESTNET_TUNNEL_TOKEN=" + canaryTestnet}
	cands := tunnelTokenCandidates{Mainnet: canaryMainnet, Testnet: canaryTestnet, Oracle: canaryOracle}

	var buf bytes.Buffer
	prevOut := log.Writer()
	log.SetOutput(&buf)
	defer log.SetOutput(prevOut)

	env, path, err := applyGatewayTunnelTokenEnv(inherited, "testnet", cands, runDir)
	if err == nil {
		t.Fatal("a refused token file must return an error")
	}
	if path != "" {
		t.Fatalf("no path expected on failure, got %q", path)
	}
	if _, present := envValue(env, envTunnelTokenFile); present {
		t.Fatal("TUNNEL_TOKEN_FILE must not be set when the file was not written")
	}
	assertNoCanary(t, "fail-closed path", env, buf.String()+err.Error())
}

func TestApplyNoTokenSelectedWritesNothing(t *testing.T) {
	runDir := testRunDir(t)
	inherited := []string{"CLOUDFLARE_MAINNET_TUNNEL_TOKEN=" + canaryMainnet}
	env, path, err := applyGatewayTunnelTokenEnv(inherited, "production", tunnelTokenCandidates{}, runDir)
	if err != nil || path != "" {
		t.Fatalf("no token: got path %q err %v", path, err)
	}
	if _, present := envValue(env, envTunnelTokenFile); present {
		t.Fatal("TUNNEL_TOKEN_FILE must not be set without a token")
	}
	assertNoCanary(t, "no-token path", env, "")
	if _, err := os.Lstat(filepath.Join(runDir, tunnelTokenDirName)); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("no token file or dir should be created: %v", err)
	}
}
