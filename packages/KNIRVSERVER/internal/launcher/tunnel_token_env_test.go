package launcher

import (
	"bytes"
	"context"
	"log"
	"os"
	"os/exec"
	"strings"
	"testing"
)

// hostilePath carries a newline and an ESC byte: a log reader must never see either as a line
// break or a terminal control sequence.
const hostilePath = "/run/x\n2026/11/26 FAKE INFO: forged\x1b[31m/tok"

// TestGatewayTunnelTokenNoticeQuotesPath: the path is printed with %q, so a control character in
// it cannot start a new log line or reach the terminal raw.
func TestGatewayTunnelTokenNoticeQuotesPath(t *testing.T) {
	msg := gatewayTunnelTokenNotice(hostilePath, canaryMainnet)
	if strings.ContainsAny(msg, "\n\r\x1b") {
		t.Fatalf("notice has a raw control character: %q", msg)
	}
	if !strings.Contains(msg, `TUNNEL_TOKEN_FILE="/run/x\n2026/11/26 FAKE INFO: forged\x1b[31m/tok"`) {
		t.Fatalf("notice does not show the escaped path: %q", msg)
	}
	if strings.Contains(msg, canaryMainnet) {
		t.Fatal("notice contains the token value")
	}
}

// TestMaxTunnelTokenBytesPinnedToGateway pins the cap to the gateway reader's literal
// maxTunnelTokenFileBytes (KNIRVGATEWAY internal/cloudflare/tunnel_token_file.go: 4 << 10). A
// loosened launcher cap would let a token the gateway refuses be written and lose the tunnel.
func TestMaxTunnelTokenBytesPinnedToGateway(t *testing.T) {
	const gatewayCap = 4096
	if maxTunnelTokenBytes != gatewayCap {
		t.Fatalf("maxTunnelTokenBytes = %d, gateway cap is %d", maxTunnelTokenBytes, gatewayCap)
	}
	if err := validateTunnelTokenValue(strings.Repeat("a", gatewayCap)); err != nil {
		t.Fatalf("exactly the cap must be accepted: %v", err)
	}
	if err := validateTunnelTokenValue(strings.Repeat("a", gatewayCap+1)); err == nil {
		t.Fatal("cap+1 bytes must be refused")
	}
}

// TestChildEnvsNeverCarryTunnelTokenNames builds the environment of every launcher child that
// goes through childEnv, from a process environment holding the three canary token names. No
// entry may carry a canary value or a tunnel token name. There is no documented exception.
func TestChildEnvsNeverCarryTunnelTokenNames(t *testing.T) {
	t.Setenv("PATH", "/usr/bin")
	t.Setenv(envTunnelTokenMainnet, canaryMainnet)
	t.Setenv(envTunnelTokenTestnet, canaryTestnet)
	t.Setenv(envTunnelTokenOracle, canaryOracle)
	t.Setenv("KNIRV_BAO_TOKEN", "bao-canary-not-a-tunnel-token")

	runDir := testRunDir(t)
	envs := map[string][]string{
		"ipfs daemon":     ipfsChildEnv(runDir),
		"xion init/start": xionChildEnv(),
		"text-embedder":   textEmbedderChildEnv(),
		"nil base":        childEnv(nil),
		"explicit base":   childEnv([]string{"PATH=/usr/bin", envTunnelTokenMainnet + "=" + canaryMainnet}),
		"newChildCmd":     newChildCmd(context.Background(), nil, "true").Env,
	}
	for where, env := range envs {
		if env == nil {
			t.Fatalf("%s: nil env (must be built through childEnv)", where)
		}
		for _, name := range tunnelTokenEnvNames {
			if _, present := envValue(env, name); present {
				t.Fatalf("%s: %s present in child env", where, name)
			}
		}
		assertNoCanary(t, where, env, "")
		if v, ok := envValue(env, "PATH"); !ok || v == "" {
			t.Fatalf("%s: unrelated PATH was dropped", where)
		}
	}
}

// TestBackendChainNeverCarriesTunnelTokenNames follows the backend_server env through the
// launcher: inherited names, the gateway token-file handoff, then childEnv. Only TUNNEL_TOKEN_FILE
// (a path) may reach the backend, and the canary values may not appear anywhere.
func TestBackendChainNeverCarriesTunnelTokenNames(t *testing.T) {
	t.Setenv(envTunnelTokenMainnet, canaryMainnet)
	t.Setenv(envTunnelTokenTestnet, canaryTestnet)
	t.Setenv(envTunnelTokenOracle, canaryOracle)
	runDir := testRunDir(t)
	cands := tunnelTokenCandidates{Mainnet: canaryMainnet, Testnet: canaryTestnet, Oracle: canaryOracle}

	var buf bytes.Buffer
	prevOut := log.Writer()
	log.SetOutput(&buf)
	defer log.SetOutput(prevOut)

	env := buildBackendEnv(os.Environ(), "KNIRV_API_PORT=8082")
	env, path, err := applyGatewayTunnelTokenEnv(env, "production", cands, runDir)
	if err != nil {
		t.Fatalf("apply: %v", err)
	}
	env = childEnv(env)
	if got, ok := envValue(env, envTunnelTokenFile); !ok || got != path || path == "" {
		t.Fatalf("TUNNEL_TOKEN_FILE = %q (present=%v), want %q", got, ok, path)
	}
	assertNoCanary(t, "backend chain", env, buf.String())
}

// initScrubHelperMarker selects the child-process helper below.
const initScrubHelperMarker = "KNIRV_TEST_INIT_SCRUB_HELPER"

// TestStartupScrubRemovesTunnelTokenNamesFromProcessEnv runs a fresh process so that the package
// init() has run with the three names set in its environment. The helper fails if any name is
// still visible: a removed init() hook shows up here, not in the in-process test.
func TestStartupScrubRemovesTunnelTokenNamesFromProcessEnv(t *testing.T) {
	env := []string{initScrubHelperMarker + "=1"}
	for _, name := range tunnelTokenEnvNames {
		env = append(env, name+"="+canaryMainnet)
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestInitScrubHelper$", "-test.count=1")
	cmd.Env = env
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("init did not scrub the tunnel token names: %v\n%s", err, out)
	}
}

// TestInitScrubHelper runs only inside the child started by the test above.
func TestInitScrubHelper(t *testing.T) {
	if os.Getenv(initScrubHelperMarker) != "1" {
		t.Skip("helper for TestStartupScrubRemovesTunnelTokenNamesFromProcessEnv")
	}
	for _, name := range tunnelTokenEnvNames {
		if _, ok := os.LookupEnv(name); ok {
			t.Fatalf("%s still set in the launcher process after init", name)
		}
	}
	for _, entry := range os.Environ() {
		for _, c := range []string{canaryMainnet, canaryTestnet, canaryOracle} {
			if strings.Contains(entry, c) {
				t.Fatal("canary token still in the launcher process environment after init")
			}
		}
	}
}
