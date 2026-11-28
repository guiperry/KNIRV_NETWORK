package launcher

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// stubLauncherEUID stands in for another launcher uid for the rest of the test.
func stubLauncherEUID(t *testing.T, uid int) {
	t.Helper()
	prev := launcherEUID
	launcherEUID = func() int { return uid }
	t.Cleanup(func() { launcherEUID = prev })
}

// TestValidateTunnelTokenValueRefusalSet is the launcher half of the refusal set. It mirrors
// readTunnelTokenFile in KNIRVGATEWAY (internal/cloudflare/tunnel_token_file.go): every value
// the gateway refuses must be refused here, and every plain token must be accepted.
func TestValidateTunnelTokenValueRefusalSet(t *testing.T) {
	refused := map[string]string{
		"empty":                       "",
		"spaces only":                 "   ",
		"tab only":                    "\t",
		"embedded LF":                 "tok\nen",
		"embedded CR":                 "tok\ren",
		"embedded NUL":                "tok\x00en",
		"trailing LF":                 "tok\n",
		"trailing CRLF":               "tok\r\n",
		"leading LF":                  "\ntok",
		"trailing space":              "tok ",
		"leading space":               " tok",
		"control 0x01":                "tok\x01en",
		"control 0x1b":                "tok\x1ben",
		"DEL 0x7f":                    "tok\x7fen",
		"embedded tab":                "tok\ten",
		"longer than the gateway cap": strings.Repeat("a", maxTunnelTokenBytes+1),
	}
	for name, tok := range refused {
		if err := validateTunnelTokenValue(tok); err == nil {
			t.Errorf("%s: accepted, must be refused", name)
		}
	}
	accepted := map[string]string{
		"canary-shaped token": canaryMainnet,
		"inner space":         "tok en",
		"exactly the cap":     strings.Repeat("a", maxTunnelTokenBytes),
	}
	for name, tok := range accepted {
		if err := validateTunnelTokenValue(tok); err != nil {
			t.Errorf("%s: refused: %v", name, err)
		}
	}
}

// TestWriteRefusesInvalidTunnelTokenAndWritesNothing covers F1 end to end: a bad token is refused
// before any directory or file is created, and the error never contains the token value.
func TestWriteRefusesInvalidTunnelTokenAndWritesNothing(t *testing.T) {
	bad := map[string]string{
		"embedded LF":   canaryTestnet + "\nTAIL",
		"embedded NUL":  canaryTestnet + "\x00",
		"trailing LF":   canaryTestnet + "\n",
		"control char":  "x\x1b" + canaryTestnet,
		"leading space": " " + canaryTestnet,
	}
	for name, tok := range bad {
		runDir := testRunDir(t)
		_, err := writeGatewayTunnelTokenFile(runDir, tok)
		if err == nil {
			t.Errorf("%s: write accepted an invalid token", name)
			continue
		}
		if strings.Contains(err.Error(), "CANARY") {
			t.Errorf("%s: error text contains the token value", name)
		}
		if _, serr := os.Lstat(filepath.Join(runDir, tunnelTokenDirName)); !errors.Is(serr, fs.ErrNotExist) {
			t.Errorf("%s: token dir created despite refusal: %v", name, serr)
		}
	}
}

// TestApplyRefusesInvalidTokenFailClosed: an invalid selected token leaves no TUNNEL_TOKEN_FILE,
// no path, and no token name in the child env.
func TestApplyRefusesInvalidTokenFailClosed(t *testing.T) {
	runDir := testRunDir(t)
	inherited := []string{"CLOUDFLARE_TESTNET_TUNNEL_TOKEN=" + canaryTestnet, "PATH=/usr/bin"}
	cands := tunnelTokenCandidates{Testnet: canaryTestnet + "\n"}
	env, path, err := applyGatewayTunnelTokenEnv(inherited, "testnet", cands, runDir)
	if err == nil {
		t.Fatal("an invalid token must return an error")
	}
	if path != "" {
		t.Fatalf("no path expected on refusal, got %q", path)
	}
	if _, present := envValue(env, envTunnelTokenFile); present {
		t.Fatal("TUNNEL_TOKEN_FILE must not be set for an invalid token")
	}
	assertNoCanary(t, "invalid token", env, err.Error())
}

// TestRemovalLeavesRunDirSiblingsAlone is X6: removal deletes only the token dir, never the run
// dir or anything else in it, at start and at stop.
func TestRemovalLeavesRunDirSiblingsAlone(t *testing.T) {
	runDir := testRunDir(t)
	sibFile := filepath.Join(runDir, "other.txt")
	sibDir := filepath.Join(runDir, "sibling-dir")
	sibInside := filepath.Join(sibDir, "inner.txt")
	if err := os.WriteFile(sibFile, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(sibDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(sibInside, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	assertSiblings := func(when string) {
		t.Helper()
		for _, p := range []string{runDir, sibFile, sibDir, sibInside} {
			if _, err := os.Lstat(p); err != nil {
				t.Fatalf("%s: %s removed by token-file removal: %v", when, p, err)
			}
		}
	}
	// Start: a stale token from an earlier run is removed.
	if _, err := writeGatewayTunnelTokenFile(runDir, canaryOracle); err != nil {
		t.Fatalf("write: %v", err)
	}
	if err := removeGatewayTunnelTokenFile(runDir); err != nil {
		t.Fatalf("start removal: %v", err)
	}
	assertSiblings("start")
	if _, err := os.Lstat(filepath.Join(runDir, tunnelTokenDirName)); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("token dir still present after start removal: %v", err)
	}
	// Stop: the token written for this run is removed.
	if _, err := writeGatewayTunnelTokenFile(runDir, canaryMainnet); err != nil {
		t.Fatalf("write: %v", err)
	}
	if err := removeGatewayTunnelTokenFile(runDir); err != nil {
		t.Fatalf("stop removal: %v", err)
	}
	assertSiblings("stop")
	if _, err := os.Lstat(filepath.Join(runDir, tunnelTokenDirName)); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("token dir still present after stop removal: %v", err)
	}
}

// TestTokenDirOwnedByOtherUIDRefused is X3: a token dir the launcher's euid does not own is refused
// by write and by removal, and is left in place.
func TestTokenDirOwnedByOtherUIDRefused(t *testing.T) {
	runDir := testRunDir(t)
	tokDir := filepath.Join(runDir, tunnelTokenDirName)
	if err := os.Mkdir(tokDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(tokDir, 0o700); err != nil {
		t.Fatal(err)
	}
	stubLauncherEUID(t, os.Geteuid()+1)
	_, err := writeGatewayTunnelTokenFile(runDir, canaryMainnet)
	if err == nil || !strings.Contains(err.Error(), "owned by uid") {
		t.Fatalf("token dir with another owner must be refused, got %v", err)
	}
	if err := removeGatewayTunnelTokenFile(runDir); err == nil {
		t.Fatal("removal of a token dir with another owner must be refused")
	}
	if _, err := os.Lstat(tokDir); err != nil {
		t.Fatalf("refused removal must leave the dir in place: %v", err)
	}
}

// TestTokenFileOwnedByOtherUIDRefused is X3 for the file: a token file the euid does not own fails
// the post-write check.
func TestTokenFileOwnedByOtherUIDRefused(t *testing.T) {
	runDir := testRunDir(t)
	path, err := writeGatewayTunnelTokenFile(runDir, canaryMainnet)
	if err != nil {
		t.Fatalf("write: %v", err)
	}
	stubLauncherEUID(t, os.Geteuid()+1)
	err = checkTunnelTokenFile(path, int64(len(canaryMainnet)))
	if err == nil || !strings.Contains(err.Error(), "owned by uid") {
		t.Fatalf("token file with another owner must be refused, got %v", err)
	}
}

// TestCheckTunnelTokenFileRefusesWrongSize is X9 at the check: the size must match exactly.
func TestCheckTunnelTokenFileRefusesWrongSize(t *testing.T) {
	runDir := testRunDir(t)
	path, err := writeGatewayTunnelTokenFile(runDir, canaryMainnet)
	if err != nil {
		t.Fatalf("write: %v", err)
	}
	n := int64(len(canaryMainnet))
	if err := checkTunnelTokenFile(path, n); err != nil {
		t.Fatalf("correct size refused: %v", err)
	}
	if err := checkTunnelTokenFile(path, n+1); err == nil {
		t.Fatal("a size one byte too large must be refused")
	}
	if err := checkTunnelTokenFile(path, n-1); err == nil {
		t.Fatal("a size one byte too small must be refused")
	}
}

// TestWriteCatchesShortWrite is X9 in the write path: a write that stores only part of the token
// and reports no error must fail the post-rename size check, and no partial file may remain.
func TestWriteCatchesShortWrite(t *testing.T) {
	prev := tokenFileWriteString
	tokenFileWriteString = func(f *os.File, s string) (int, error) {
		n := len(s) / 2
		if _, err := f.WriteString(s[:n]); err != nil {
			return 0, err
		}
		return n, nil
	}
	t.Cleanup(func() { tokenFileWriteString = prev })

	runDir := testRunDir(t)
	_, err := writeGatewayTunnelTokenFile(runDir, canaryMainnet)
	if err == nil {
		t.Fatal("a short write must be caught by the size check")
	}
	if strings.Contains(err.Error(), canaryMainnet) {
		t.Fatal("error text contains the token value")
	}
	entries, _ := os.ReadDir(filepath.Join(runDir, tunnelTokenDirName))
	if len(entries) != 0 {
		t.Fatalf("partial token file left behind: %d entries", len(entries))
	}
}

// TestGatewayTunnelTokenNoticeNamesPathNotValue: the start-up INFO line names the path and never
// the value.
func TestGatewayTunnelTokenNoticeNamesPathNotValue(t *testing.T) {
	path := "/run/x/gateway-tunnel-token/tunnel_token"
	msg := gatewayTunnelTokenNotice(path, canaryMainnet)
	if !strings.Contains(msg, envTunnelTokenFile+"=\""+path+"\"") {
		t.Fatalf("notice does not name the delivery path: %q", msg)
	}
	if strings.Contains(msg, canaryMainnet) {
		t.Fatal("notice contains the token value")
	}
}

// TestRolloutOrderIsDocumented: the rollout order is launcher and gateway together, then the
// gateway capability check, then the backend_server change. The order is checked so a later edit
// cannot silently reorder it.
func TestRolloutOrderIsDocumented(t *testing.T) {
	order := gatewayTunnelTokenRolloutOrder
	i1 := strings.Index(order, "1)")
	i2 := strings.Index(order, "2)")
	i3 := strings.Index(order, "3)")
	if i1 < 0 || i2 <= i1 || i3 <= i2 {
		t.Fatalf("rollout steps 1) 2) 3) missing or out of order: %q", order)
	}
	if !strings.Contains(order[i1:i2], "launcher and the gateway together") {
		t.Fatal("step 1 must deploy the launcher and the gateway together")
	}
	if !strings.Contains(order[i2:i3], "TUNNEL_TOKEN_FILE") {
		t.Fatal("step 2 must verify TUNNEL_TOKEN_FILE support")
	}
	if !strings.Contains(order[i3:], "backend_server") {
		t.Fatal("step 3 must name the backend_server change")
	}
}
