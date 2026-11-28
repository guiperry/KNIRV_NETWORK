package cloudflare

import (
	"reflect"
	"strings"
	"testing"
)

// Synthetic tokens only. They are canaries: no note or error may contain them.
const (
	canaryMainnetToken = "synthetic-canary-mainnet-token-7f3a"
	canaryTestnetToken = "synthetic-canary-testnet-token-9b21"
	canaryOracleToken  = "synthetic-canary-oracle-token-4c58"
	canaryAPIToken     = "synthetic-canary-api-token-e014"
	canaryTokenFile    = "/synthetic/canary/tunnel.token"
)

// referenceTunnelDecision is the oracle for DecideTunnelStart. It is a
// transcription of the gate conditions in the pre-change cmd/gateway/main.go
// (pre-image: scratch_ttw/pre/cmd/gateway/main.go) with the validated
// TUNNEL_TOKEN_FILE changes written as literal conditions. It is kept separate
// from DecideTunnelStart on purpose: it is not a call into the code under test.
func referenceTunnelDecision(in TunnelDecisionInput) TunnelDecision {
	var want TunnelDecision
	const name, host = "knirv-gateway", "gateway.example.test"
	port := in.ServicePort
	if port == 0 {
		port = 8081
	}

	// pre-image: token selected by network mode, then the oracle fallback.
	mode := strings.ToLower(strings.TrimSpace(in.NetworkMode))
	cfGatewayToken := in.TestnetToken
	if mode == "production" || mode == "prod" || mode == "mainnet" {
		cfGatewayToken = in.MainnetToken
	}
	cfOracleToken := in.OracleToken
	if cfGatewayToken == "" && cfOracleToken != "" {
		cfGatewayToken = cfOracleToken
	}

	// TUNNEL_TOKEN_FILE: the file is the only source; the env token is ignored
	// and a warning is logged when there was one to ignore.
	tokenFileSet := in.TokenFile != ""
	if tokenFileSet && cfGatewayToken != "" {
		want.Notes = append(want.Notes, TunnelNote{Level: TunnelNoteWarn,
			Message: "TUNNEL_TOKEN_FILE is set: the tunnel token from the environment is ignored; the file is the only tunnel token source"})
	}
	if tokenFileSet {
		cfGatewayToken = ""
	}

	cfAPIToken := in.APIToken
	cfZone := in.ZoneID
	if cfAPIToken != "" || cfGatewayToken != "" || cfOracleToken != "" || tokenFileSet {
		if !in.OwnerAllowed {
			want.Notes = append(want.Notes, TunnelNote{Level: TunnelNoteInfo,
				Message: "Cloudflare Tunnel ownership denied for node role and network",
				Fields:  []TunnelNoteField{{"role", in.NodeRole}, {"network", in.NetworkMode}}})
			return want
		}
		if cfZone == "" && cfGatewayToken == "" && cfOracleToken == "" && !tokenFileSet {
			want.Notes = append(want.Notes, TunnelNote{Level: TunnelNoteWarn,
				Message: "CLOUDFLARE_API_TOKEN set but CLOUDFLARE_ZONE_ID missing — skipping Cloudflare Tunnels"})
			return want
		}
		canStart := cfGatewayToken != "" || (cfAPIToken != "" && cfZone != "")
		if !canStart && !tokenFileSet {
			want.Notes = append(want.Notes, TunnelNote{Level: TunnelNoteWarn,
				Message: "Cloudflare Tunnel skipped — tunnel token or API credentials required",
				Fields:  []TunnelNoteField{{"hostname", host}, {"tunnel", name}}})
			return want
		}
		want.Start = true
		want.Config = TunnelRunnerConfig{
			APIToken: cfAPIToken, ZoneID: cfZone, AccountID: in.AccountID,
			TunnelToken: cfGatewayToken, TunnelTokenFile: in.TokenFile,
			TunnelName: name, Hostname: host, ServicePort: port,
		}
	}
	return want
}

func truthTableInput(mask int) TunnelDecisionInput {
	bit := func(i int) bool { return mask&(1<<i) != 0 }
	val := func(i int, s string) string {
		if bit(i) {
			return s
		}
		return ""
	}
	mode := "testnet"
	if bit(1) {
		mode = "production"
	}
	in := TunnelDecisionInput{
		NetworkMode:  mode,
		NodeRole:     "root",
		OwnerAllowed: bit(0),
		MainnetToken: val(3, canaryMainnetToken),
		TestnetToken: val(4, canaryTestnetToken),
		OracleToken:  val(5, canaryOracleToken),
		APIToken:     val(2, canaryAPIToken),
		ZoneID:       val(6, "zone-synthetic"),
		AccountID:    "acct-synthetic",
		TokenFile:    val(7, canaryTokenFile),
		TunnelName:   "knirv-gateway",
		Hostname:     "gateway.example.test",
	}
	if mask%3 == 0 {
		in.ServicePort = 0 // exercises the default port
	} else {
		in.ServicePort = 9443
	}
	return in
}

// TestDecideTunnelStartTruthTable compares DecideTunnelStart with the oracle for
// every combination of the eight on/off inputs: owner, mode, API token, mainnet
// token, testnet token, oracle token, zone, token file. Each value is either
// empty or a synthetic canary.
func TestDecideTunnelStartTruthTable(t *testing.T) {
	for mask := 0; mask < 256; mask++ {
		in := truthTableInput(mask)
		got := DecideTunnelStart(in)
		want := referenceTunnelDecision(in)
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("mask %08b: decision mismatch\n got: %+v\nwant: %+v\ninput: %+v", mask, got, want, in)
		}
		for _, n := range got.Notes {
			assertNoCanary(t, n.Message, in)
			for _, f := range n.Fields {
				assertNoCanary(t, f.Value, in)
			}
		}
	}
}

func assertNoCanary(t *testing.T, s string, in TunnelDecisionInput) {
	t.Helper()
	for _, c := range []string{in.MainnetToken, in.TestnetToken, in.OracleToken, in.APIToken} {
		if c != "" && strings.Contains(s, c) {
			t.Fatalf("note leaks a token value: %q", s)
		}
	}
}

func TestDecideTunnelStartFileOnlyStarts(t *testing.T) {
	// No env token, no API token, no zone: only the file. Kills the outer-gate,
	// zone-skip and start-gate mutants and the runner wiring mutant.
	in := TunnelDecisionInput{NetworkMode: "production", OwnerAllowed: true,
		TokenFile: canaryTokenFile, TunnelName: "knirv-gateway", Hostname: "h.example.test", ServicePort: 8080}
	d := DecideTunnelStart(in)
	if !d.Start {
		t.Fatalf("file-only setup did not start: notes=%+v", d.Notes)
	}
	if d.Config.TunnelTokenFile != canaryTokenFile {
		t.Fatalf("runner lost the token file: %q", d.Config.TunnelTokenFile)
	}
	if d.Config.TunnelToken != "" {
		t.Fatalf("file-only setup passed a token value to the runner")
	}
	if len(d.Notes) != 0 {
		t.Fatalf("file-only setup logged notes: %+v", d.Notes)
	}
}

func TestDecideTunnelStartFileWinsOverEnvToken(t *testing.T) {
	in := TunnelDecisionInput{NetworkMode: "production", OwnerAllowed: true,
		MainnetToken: canaryMainnetToken, TokenFile: canaryTokenFile,
		TunnelName: "knirv-gateway", Hostname: "h.example.test"}
	d := DecideTunnelStart(in)
	if !d.Start || d.Config.TunnelToken != "" || d.Config.TunnelTokenFile != canaryTokenFile {
		t.Fatalf("file must win: start=%v config=%+v", d.Start, d.Config)
	}
	if len(d.Notes) != 1 || d.Notes[0].Level != TunnelNoteWarn {
		t.Fatalf("want exactly one warning about the ignored env token, got %+v", d.Notes)
	}
	assertNoCanary(t, d.Notes[0].Message, in)
}

func TestDecideTunnelStartFileRespectsOwnership(t *testing.T) {
	in := TunnelDecisionInput{NetworkMode: "production", OwnerAllowed: false, NodeRole: "client",
		TokenFile: canaryTokenFile, TunnelName: "knirv-gateway", Hostname: "h.example.test"}
	d := DecideTunnelStart(in)
	if d.Start {
		t.Fatalf("file set on a node that may not own a tunnel must not start")
	}
	if len(d.Notes) != 1 || d.Notes[0].Level != TunnelNoteInfo {
		t.Fatalf("want one ownership note, got %+v", d.Notes)
	}
}

func TestDecideTunnelStartModeSelectsToken(t *testing.T) {
	cases := []struct {
		mode string
		want string
	}{
		{"production", canaryMainnetToken},
		{" PROD ", canaryMainnetToken},
		{"mainnet", canaryMainnetToken},
		{"testnet", canaryTestnetToken},
		{"development", canaryTestnetToken},
		{"", canaryTestnetToken},
	}
	for _, c := range cases {
		in := TunnelDecisionInput{NetworkMode: c.mode, OwnerAllowed: true,
			MainnetToken: canaryMainnetToken, TestnetToken: canaryTestnetToken,
			TunnelName: "knirv-gateway", Hostname: "h.example.test"}
		d := DecideTunnelStart(in)
		if !d.Start || d.Config.TunnelToken != c.want {
			t.Fatalf("mode %q: want token %q, got start=%v token=%q", c.mode, c.want, d.Start, d.Config.TunnelToken)
		}
	}
}

func TestDecideTunnelStartOracleFallbackOnlyWhenSelectedEmpty(t *testing.T) {
	in := TunnelDecisionInput{NetworkMode: "testnet", OwnerAllowed: true,
		OracleToken: canaryOracleToken, TunnelName: "knirv-gateway", Hostname: "h.example.test"}
	d := DecideTunnelStart(in)
	if !d.Start || d.Config.TunnelToken != canaryOracleToken {
		t.Fatalf("oracle token must be the fallback: %+v", d.Config)
	}
	in.TestnetToken = canaryTestnetToken
	d = DecideTunnelStart(in)
	if d.Config.TunnelToken != canaryTestnetToken {
		t.Fatalf("selected token must beat the oracle fallback")
	}
}

func TestDecideTunnelStartDefaultPort(t *testing.T) {
	base := TunnelDecisionInput{NetworkMode: "testnet", OwnerAllowed: true,
		TestnetToken: canaryTestnetToken, TunnelName: "knirv-gateway", Hostname: "h.example.test"}
	if d := DecideTunnelStart(base); d.Config.ServicePort != 8081 {
		t.Fatalf("port 0 must default to 8081, got %d", d.Config.ServicePort)
	}
	base.ServicePort = 9000
	if d := DecideTunnelStart(base); d.Config.ServicePort != 9000 {
		t.Fatalf("explicit port must be kept, got %d", d.Config.ServicePort)
	}
}

func TestCanStartTunnel(t *testing.T) {
	cases := []struct {
		api, zone, tok string
		want           bool
	}{
		{"", "", "", false},
		{canaryAPIToken, "", "", false},
		{"", "z", "", false},
		{canaryAPIToken, "z", "", true},
		{"", "", canaryTestnetToken, true},
		{"", "z", canaryTestnetToken, true},
	}
	for _, c := range cases {
		if got := CanStartTunnel(c.api, c.zone, c.tok); got != c.want {
			t.Errorf("CanStartTunnel(api=%v,zone=%v,tok=%v)=%v want %v", c.api != "", c.zone != "", c.tok != "", got, c.want)
		}
	}
}
