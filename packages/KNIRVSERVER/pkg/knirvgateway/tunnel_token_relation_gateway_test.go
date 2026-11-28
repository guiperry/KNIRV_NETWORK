package knirvgateway

import (
	"strings"
	"testing"
)

// gatewayRefusesTunnelTokenValue duplicates the gateway reader's value rule
// (KNIRVGATEWAY internal/cloudflare/tunnel_token_file.go, readTunnelTokenFileChecked): after one
// trailing LF and then one trailing CR are trimmed, a blank value or one holding CR, LF or NUL is
// refused, and the file is capped at 4 << 10 bytes. The modules cannot import each other, so this is
// a copy. The launcher pins the gateway source with a fingerprint (TestGatewayPredicateFingerprintPinned
// in KNIRVSERVER internal/launcher); this copy is checked behaviourally only.
func gatewayRefusesTunnelTokenValue(data string) bool {
	const gatewayFileCap = 4 << 10
	if len(data) > gatewayFileCap {
		return true
	}
	tok := strings.TrimSuffix(data, "\n")
	tok = strings.TrimSuffix(tok, "\r")
	if strings.TrimSpace(tok) == "" {
		return true
	}
	return strings.ContainsAny(tok, "\r\n\x00")
}

// writerRelationCases is the shared input set: every byte alone and inside a token at each position,
// named edge cases, and length boundaries around the cap.
func writerRelationCases() []string {
	var cases []string
	for b := 0; b < 256; b++ {
		c := string([]byte{byte(b)})
		cases = append(cases, c, "tok"+c+"tok", "tok"+c, c+"tok")
	}
	cases = append(cases,
		"", " ", "\t", "\r\n", "\n\n", "tok\n\n", "tok\r", "tok\r\n",
		"\u00a0tok", "tok\u00a0", "\u0085tok", "tok\u3000", "tok\u200b", "\ufefftok",
		"tok en", "tok\u00a0en", "tok\x7fen", "tok\x1ben",
		strings.Repeat("a", 4095), strings.Repeat("a", 4096), strings.Repeat("a", 4097),
		strings.Repeat("a", 4095)+"\n", strings.Repeat("a", 4096)+"\n",
		strings.Repeat("é", 2048), strings.Repeat("é", 2049),
	)
	return cases
}

// TestWriterRefusesSupersetOfGatewayValueRule pins the relation between this package's writer
// check (validateTunnelTokenValue, which writes the token file the gateway reads) and the gateway's
// reader. For every input, if the gateway refuses it the writer must refuse it too. A writer that
// accepts a value the gateway refuses hands the gateway a token it then rejects: a silent tunnel loss.
// The reverse (writer refuses, gateway accepts) is the accepted fail-closed over-refusal.
func TestWriterRefusesSupersetOfGatewayValueRule(t *testing.T) {
	var onlyWriter, both, neither, silentLoss int
	for _, in := range writerRelationCases() {
		gw := gatewayRefusesTunnelTokenValue(in)
		wr := validateTunnelTokenValue(in) != nil
		switch {
		case gw && !wr:
			silentLoss++
			t.Errorf("writer ACCEPTS a value the gateway refuses (silent tunnel loss): input %q", in)
		case gw && wr:
			both++
		case !gw && wr:
			onlyWriter++
		default:
			neither++
		}
	}
	t.Logf("relation over %d inputs: both refuse=%d, writer-only refuse (over-refusal)=%d, both accept=%d, silent loss=%d",
		len(writerRelationCases()), both, onlyWriter, neither, silentLoss)
}

// TestManagerChildEnvCarriesNoTunnelTokenNames follows the environment the embedded gateway manager
// builds for its child (Start: os.Environ, then env overrides, then gatewayTokenEnv). The base
// environment carries the three operator names, and the overrides carry a tunnel name too. No entry
// of the child environment may carry a tunnel name or a canary value. Only TUNNEL_TOKEN_FILE may
// remain, and it must be the path written for the selected token.
func TestManagerChildEnvCarriesNoTunnelTokenNames(t *testing.T) {
	base := []string{
		"PATH=/usr/bin",
		"KNIRV_NETWORK_MODE=production",
		envTunnelTokenMainnet + "=" + canaryMainnet,
		envTunnelTokenTestnet + "=" + canaryTestnet,
		envTunnelTokenOracle + "=" + canaryOracle,
	}
	env := withEnvOverrides(base, map[string]string{
		envTunnelTokenTestnet:  canaryTestnet,
		"CLOUDFLARE_API_TOKEN": "api-canary-not-a-tunnel-token",
	})
	runDir := newPrivateRunDir(t)
	out, notice, found, err := gatewayTokenEnv(env, envLookup(map[string]string{"KNIRV_NETWORK_MODE": "production"}), t.TempDir(), canaryCandidates(), runDir)
	if err != nil {
		t.Fatalf("gatewayTokenEnv: %v", err)
	}
	if found != nil {
		t.Fatalf("no .env files: gate fired with %v", found)
	}
	if notice != "" {
		t.Fatalf("unexpected notice: %q", notice)
	}
	assertNoTunnelTokenNames(t, out)
	assertNoCanary(t, "manager child env", out)
	if v, ok := envValueOf(out, "CLOUDFLARE_API_TOKEN"); !ok || v != "api-canary-not-a-tunnel-token" {
		t.Fatal("an unrelated override was dropped from the child env")
	}
	if !envHasValue(out, envTunnelTokenFile) {
		t.Fatal("the production token file path is missing from the child env")
	}
}

// envValueOf returns the value of the last entry named name, if any.
func envValueOf(env []string, name string) (string, bool) {
	v := envLastValue(env, name)
	return v, envHasValue(env, name)
}
