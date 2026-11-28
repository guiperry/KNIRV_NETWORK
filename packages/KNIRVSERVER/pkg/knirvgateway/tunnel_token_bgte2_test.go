package knirvgateway

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

// envLookupFrom returns an os.Getenv-style lookup over a fixed list of KEY=VALUE entries. It never
// touches the real process environment.
func envLookupFrom(entries ...string) func(string) string {
	return func(name string) string { return envLastValue(entries, name) }
}

// writeLauncherTokenFile writes token to a 0600 regular file in a private temp dir and returns its
// path. It stands in for the file the KNIRVSERVER launcher hands over.
func writeLauncherTokenFile(t *testing.T, token string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "tunnel_token")
	if err := os.WriteFile(p, []byte(token), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(p, 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

// TestGatewayNetworkModeMirrorsGateway pins gatewayNetworkMode to config.go resolveNetworkMode, one
// row per combination of KNIRV_NETWORK_MODE and KNIRV_TESTNET.
func TestGatewayNetworkModeMirrorsGateway(t *testing.T) {
	cases := []struct {
		name string
		env  []string
		want string
	}{
		{"nothing set is production", nil, "production"},
		{"empty mode, no testnet flag", []string{"KNIRV_NETWORK_MODE="}, "production"},
		{"testnet flag true", []string{"KNIRV_TESTNET=true"}, "testnet"},
		{"testnet flag 1", []string{"KNIRV_TESTNET=1"}, "testnet"},
		{"testnet flag yes", []string{"KNIRV_TESTNET=yes"}, "testnet"},
		{"testnet flag TRUE is not accepted", []string{"KNIRV_TESTNET=TRUE"}, "production"},
		{"testnet flag false", []string{"KNIRV_TESTNET=false"}, "production"},
		{"testnet flag 0", []string{"KNIRV_TESTNET=0"}, "production"},
		{"explicit mode beats testnet flag", []string{"KNIRV_NETWORK_MODE=production", "KNIRV_TESTNET=true"}, "production"},
		{"explicit testnet mode", []string{"KNIRV_NETWORK_MODE=testnet", "KNIRV_TESTNET=false"}, "testnet"},
		{"explicit mode is not trimmed", []string{"KNIRV_NETWORK_MODE=  "}, "  "},
		{"explicit development mode", []string{"KNIRV_NETWORK_MODE=development"}, "development"},
	}
	for _, tc := range cases {
		if got := gatewayNetworkMode(envLookupFrom(tc.env...)); got != tc.want {
			t.Fatalf("%s: got %q, want %q", tc.name, got, tc.want)
		}
	}
}

// TestEndToEndHandModeSelectsGatewayToken checks the path a hand-started backend takes: no mode
// variables at all must give the mainnet token, as the production-default gateway expects.
func TestEndToEndHandModeSelectsGatewayToken(t *testing.T) {
	cases := []struct {
		name string
		env  []string
		want string
	}{
		{"unset mode is production, mainnet token", nil, canaryMainnet},
		{"KNIRV_TESTNET=true selects testnet token", []string{"KNIRV_TESTNET=true"}, canaryTestnet},
		{"explicit production selects mainnet token", []string{"KNIRV_NETWORK_MODE=production"}, canaryMainnet},
	}
	for _, tc := range cases {
		runDir := newPrivateRunDir(t)
		base := append([]string{"PATH=/usr/bin"}, tc.env...)
		mode := gatewayNetworkMode(envLookupFrom(base...))
		env, _, err := applyTunnelTokenEnv(base, mode, canaryCandidates(), runDir)
		if err != nil {
			t.Fatalf("%s: applyTunnelTokenEnv: %v", tc.name, err)
		}
		assertNoCanary(t, "child env", env)
		content, err := os.ReadFile(tunnelTokenFileFromEnv(t, env))
		if err != nil {
			t.Fatal(err)
		}
		if string(content) != tc.want {
			t.Fatalf("%s: wrong token file content", tc.name)
		}
	}
}

// TestSelectTunnelTokenSpellings pins every accepted mode spelling. The gateway lower-cases and
// trims the mode before the comparison; anything else selects testnet.
func TestSelectTunnelTokenSpellings(t *testing.T) {
	c := canaryCandidates()
	for _, mode := range []string{"production", "PRODUCTION", "Prod", " prod ", "mainnet", "MAINNET"} {
		if got := selectTunnelToken(mode, c); got != canaryMainnet {
			t.Fatalf("mode %q: want mainnet token", mode)
		}
	}
	for _, mode := range []string{"testnet", "TESTNET", "development", "enterprise", "unknown", "  ", "mainnet-x"} {
		if got := selectTunnelToken(mode, c); got != canaryTestnet {
			t.Fatalf("mode %q: want testnet token", mode)
		}
	}
}

// TestValidateTunnelTokenValue pins the content predicate, one row per character class. Good rows
// must pass; each bad row must be refused, and the error must not contain the value.
func TestValidateTunnelTokenValue(t *testing.T) {
	long := strings.Repeat("a", maxTunnelTokenBytes)
	tooLong := strings.Repeat("a", maxTunnelTokenBytes+1)
	bad := map[string]string{
		"empty":              "",
		"carriage return":    "tok\rx",
		"newline":            "tok\nx",
		"trailing newline":   canaryTestnet + "\n",
		"crlf":               canaryTestnet + "\r\n",
		"NUL":                "tok\x00x",
		"other control 0x01": "tok\x01x",
		"tab":                "tok\tx",
		"DEL 0x7f":           "tok\x7fx",
		"leading space":      " tok",
		"trailing space":     "tok ",
		"leading tab":        "\ttok",
		"too long":           tooLong,
	}
	for name, token := range bad {
		err := validateTunnelTokenValue(token)
		if err == nil {
			t.Fatalf("%s: accepted", name)
		}
		// The leak check uses only long values: a 3-byte value would match words in the message.
		if len(token) >= 12 && strings.Contains(err.Error(), token) {
			t.Fatalf("%s: error contains the value", name)
		}
	}
	for _, good := range []string{"abc", "a-b_c.d", "tok en", long} {
		if err := validateTunnelTokenValue(good); err != nil {
			t.Fatalf("good token refused: %v", err)
		}
	}
}

// TestWriteRefusesInvalidTokenContent: an invalid token must be refused before anything is
// created on disk, and the error must not carry the value.
func TestWriteRefusesInvalidTokenContent(t *testing.T) {
	for _, token := range []string{canaryTestnet + "\n", "x\x00" + canaryTestnet, " " + canaryTestnet} {
		runDir := newPrivateRunDir(t)
		_, err := writeTunnelTokenFile(runDir, token)
		if err == nil {
			t.Fatalf("invalid token content was written")
		}
		assertNoCanary(t, "error", []string{err.Error()})
		if _, err := os.Lstat(backendTunnelTokenDir(runDir)); err == nil {
			t.Fatalf("token dir created for an invalid token")
		}
	}
}

// TestWriteENOSPCLeavesNoTempFile: a failed write removes the temp file and writes no final file.
func TestWriteENOSPCLeavesNoTempFile(t *testing.T) {
	runDir := newPrivateRunDir(t)
	saved := writeTokenBytes
	writeTokenBytes = func(*os.File, string) error { return syscall.ENOSPC }
	t.Cleanup(func() { writeTokenBytes = saved })

	_, err := writeTunnelTokenFile(runDir, canaryTestnet)
	if !errors.Is(err, syscall.ENOSPC) {
		t.Fatalf("want ENOSPC, got %v", err)
	}
	assertNoCanary(t, "error", []string{err.Error()})
	entries, err := os.ReadDir(backendTunnelTokenDir(runDir))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("%d entries left after a failed write, want 0", len(entries))
	}
}

// TestCheckInheritedTokenFile covers each rule of the inherited-file check.
func TestCheckInheritedTokenFile(t *testing.T) {
	dir := t.TempDir()
	mk := func(name string, mode os.FileMode, content string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(p, mode); err != nil {
			t.Fatal(err)
		}
		return p
	}
	okFile := mk("ok", 0o600, canaryTestnet)
	ro := mk("readonly", 0o400, canaryTestnet)
	wide := mk("wide", 0o644, canaryTestnet)
	empty := mk("empty", 0o600, "")
	setuid := mk("setuid", 0o600, canaryTestnet)
	if err := os.Chmod(setuid, 0o600|os.ModeSetuid); err != nil {
		t.Fatal(err)
	}
	target := mk("target", 0o600, canaryTestnet)
	link := filepath.Join(dir, "link")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	subdir := filepath.Join(dir, "subdir")
	if err := os.Mkdir(subdir, 0o700); err != nil {
		t.Fatal(err)
	}

	pass := map[string]string{"0600": okFile, "0400": ro}
	for name, p := range pass {
		if err := checkInheritedTokenFile(p); err != nil {
			t.Fatalf("%s: refused: %v", name, err)
		}
	}
	refuse := map[string]string{
		"wide 0644":  wide,
		"empty":      empty,
		"setuid":     setuid,
		"symlink":    link,
		"directory":  subdir,
		"missing":    filepath.Join(dir, "absent"),
		"relative":   "relative/path",
		"empty path": "",
	}
	for name, p := range refuse {
		err := checkInheritedTokenFile(p)
		if err == nil {
			t.Fatalf("%s: accepted", name)
		}
		assertNoCanary(t, name, []string{err.Error()})
	}
}

// TestCheckOwnerUIDRule pins the owner rule: root or the effective uid.
func TestCheckOwnerUIDRule(t *testing.T) {
	cases := []struct {
		uid, euid int
		ok        bool
	}{
		{0, 1000, true},
		{1000, 1000, true},
		{1001, 1000, false},
		{1001, 0, false},
	}
	for _, tc := range cases {
		err := checkOwnerUID("p", tc.uid, tc.euid)
		if (err == nil) != tc.ok {
			t.Fatalf("uid %d euid %d: got err=%v, want ok=%v", tc.uid, tc.euid, err, tc.ok)
		}
	}
}

// TestApplyInheritedInvalidFallsThrough: an inherited TUNNEL_TOKEN_FILE that is missing is dropped,
// a notice names the reason without the value, and this backend's own token is written instead.
func TestApplyInheritedInvalidFallsThrough(t *testing.T) {
	runDir := newPrivateRunDir(t)
	missing := filepath.Join(t.TempDir(), "gone")
	base := append(canaryBaseEnv(), "TUNNEL_TOKEN_FILE="+missing)
	env, notice, err := applyTunnelTokenEnv(base, "testnet", canaryCandidates(), runDir)
	if err != nil {
		t.Fatalf("applyTunnelTokenEnv: %v", err)
	}
	if notice == "" {
		t.Fatalf("no notice for a refused inherited file")
	}
	assertNoCanary(t, "notice", []string{notice})
	assertNoCanary(t, "child env", env)
	assertNoTunnelTokenNames(t, env)
	path := tunnelTokenFileFromEnv(t, env)
	if path == missing {
		t.Fatalf("the refused inherited path was passed through")
	}
	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(content) != canaryTestnet {
		t.Fatalf("fallback did not write the selected token")
	}
}
