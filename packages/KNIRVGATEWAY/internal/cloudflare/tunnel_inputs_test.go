package cloudflare

import (
	"reflect"
	"testing"

	"github.com/KNIRV/KNIRV_NETWORK/KNIRVGATEWAY/internal/config"
)

// Synthetic values for the input-gathering tests. Names and hosts match the
// constants the reference oracle hardcodes, so the oracle comparison is exact.
const (
	inputsTunnelName = "knirv-gateway"
	inputsHostname   = "gateway.example.test"
	inputsAPIToken   = "synthetic-canary-inputs-api-5a1c"
	inputsZone       = "zone-synthetic-inputs"
	inputsAccount    = "acct-synthetic-inputs"
	inputsMainnet    = "synthetic-canary-inputs-mainnet-6e2b"
	inputsTestnet    = "synthetic-canary-inputs-testnet-0f9d"
	inputsOracle     = "synthetic-canary-inputs-oracle-3c7a"
)

// inputsEnv returns a getenv stand-in. The tests never read the real
// environment.
func inputsEnv(m map[string]string) func(string) string {
	return func(k string) string { return m[k] }
}

// inputsBase is a root node on testnet with API credentials and a zone: the
// tunnel starts. Each per-field case changes one thing from this base.
func inputsBase() (config.Config, map[string]string) {
	cfg := config.Config{NetworkMode: "testnet", ChainNodeRole: "root", Port: 0}
	env := map[string]string{
		"CLOUDFLARE_API_TOKEN": inputsAPIToken,
		"CLOUDFLARE_ZONE_ID":   inputsZone,
	}
	return cfg, env
}

func decideFromInputs(cfg config.Config, env map[string]string) TunnelDecision {
	return DecideTunnelStart(TunnelInputsFromConfig(&cfg, inputsTunnelName, inputsHostname, inputsEnv(env)))
}

// TestTunnelInputsBaseStarts pins the base case. Several field mutants are
// killed here: the owner input, the API token and zone inputs, and the names.
func TestTunnelInputsBaseStarts(t *testing.T) {
	cfg, env := inputsBase()
	d := decideFromInputs(cfg, env)
	if !d.Start {
		t.Fatalf("base case must start: %+v", d)
	}
	want := TunnelRunnerConfig{
		APIToken: inputsAPIToken, ZoneID: inputsZone,
		TunnelName: inputsTunnelName, Hostname: inputsHostname, ServicePort: 8081,
	}
	if !reflect.DeepEqual(d.Config, want) {
		t.Fatalf("base config\n got: %+v\nwant: %+v", d.Config, want)
	}
}

// TestTunnelInputsFieldReachesDecision changes one config or env field at a
// time, from the base, and asserts the decision changes as that field requires.
// A dropped or zeroed input makes the matching case fail.
func TestTunnelInputsFieldReachesDecision(t *testing.T) {
	type tc struct {
		name  string
		set   func(cfg *config.Config, env map[string]string)
		check func(t *testing.T, d TunnelDecision)
	}
	wantStart := func(t *testing.T, d TunnelDecision) {
		t.Helper()
		if !d.Start {
			t.Fatalf("want start, got %+v", d)
		}
	}
	cases := []tc{
		{
			name: "TokenFile (config CloudflaredTokenFile)",
			set:  func(c *config.Config, _ map[string]string) { c.CloudflaredTokenFile = "/synthetic/canary/tunnel.token" },
			check: func(t *testing.T, d TunnelDecision) {
				wantStart(t, d)
				if d.Config.TunnelTokenFile != "/synthetic/canary/tunnel.token" {
					t.Fatalf("token file did not reach the decision: %+v", d.Config)
				}
			},
		},
		{
			name: "ServicePort (config Port)",
			set:  func(c *config.Config, _ map[string]string) { c.Port = 9000 },
			check: func(t *testing.T, d TunnelDecision) {
				wantStart(t, d)
				if d.Config.ServicePort != 9000 {
					t.Fatalf("port did not reach the decision: got %d", d.Config.ServicePort)
				}
			},
		},
		{
			name: "NetworkMode (config NetworkMode selects mainnet token)",
			set: func(c *config.Config, env map[string]string) {
				c.NetworkMode = "production"
				env["CLOUDFLARE_MAINNET_TUNNEL_TOKEN"] = inputsMainnet
				env["CLOUDFLARE_TESTNET_TUNNEL_TOKEN"] = inputsTestnet
			},
			check: func(t *testing.T, d TunnelDecision) {
				wantStart(t, d)
				if d.Config.TunnelToken != inputsMainnet {
					t.Fatalf("production mode must select the mainnet token")
				}
			},
		},
		{
			name: "NodeRole (config ChainNodeRole, in the ownership note)",
			set:  func(c *config.Config, _ map[string]string) { c.ChainNodeRole = "client" },
			check: func(t *testing.T, d TunnelDecision) {
				if d.Start {
					t.Fatal("a client node must not start the tunnel")
				}
				if len(d.Notes) != 1 {
					t.Fatalf("want one ownership note, got %+v", d.Notes)
				}
				got := d.Notes[0].Fields
				if len(got) != 2 || got[0].Key != "role" || got[0].Value != "client" {
					t.Fatalf("ownership note must carry role=client: %+v", got)
				}
			},
		},
		{
			name: "OwnerAllowed (root testnet is allowed; the start depends on it)",
			set:  func(c *config.Config, _ map[string]string) { c.ChainNodeRole = "client"; c.ChainIsBootnode = false },
			check: func(t *testing.T, d TunnelDecision) {
				if d.Start {
					t.Fatal("ownership denied: the tunnel must not start")
				}
			},
		},
		{
			name: "MainnetToken (env CLOUDFLARE_MAINNET_TUNNEL_TOKEN)",
			set: func(c *config.Config, env map[string]string) {
				c.NetworkMode = "production"
				delete(env, "CLOUDFLARE_API_TOKEN")
				delete(env, "CLOUDFLARE_ZONE_ID")
				env["CLOUDFLARE_MAINNET_TUNNEL_TOKEN"] = inputsMainnet
			},
			check: func(t *testing.T, d TunnelDecision) {
				wantStart(t, d)
				if d.Config.TunnelToken != inputsMainnet {
					t.Fatalf("mainnet token did not reach the decision")
				}
			},
		},
		{
			name: "TestnetToken (env CLOUDFLARE_TESTNET_TUNNEL_TOKEN)",
			set: func(c *config.Config, env map[string]string) {
				delete(env, "CLOUDFLARE_API_TOKEN")
				delete(env, "CLOUDFLARE_ZONE_ID")
				env["CLOUDFLARE_TESTNET_TUNNEL_TOKEN"] = inputsTestnet
			},
			check: func(t *testing.T, d TunnelDecision) {
				wantStart(t, d)
				if d.Config.TunnelToken != inputsTestnet {
					t.Fatalf("testnet token did not reach the decision")
				}
			},
		},
		{
			name: "OracleToken (env CLOUDFLARE_ORACLE_TUNNEL_TOKEN, migration fallback)",
			set: func(c *config.Config, env map[string]string) {
				delete(env, "CLOUDFLARE_API_TOKEN")
				delete(env, "CLOUDFLARE_ZONE_ID")
				env["CLOUDFLARE_ORACLE_TUNNEL_TOKEN"] = inputsOracle
			},
			check: func(t *testing.T, d TunnelDecision) {
				wantStart(t, d)
				if d.Config.TunnelToken != inputsOracle {
					t.Fatalf("oracle token did not reach the decision")
				}
			},
		},
		{
			name: "APIToken (env CLOUDFLARE_API_TOKEN)",
			set: func(c *config.Config, env map[string]string) {
				env["CLOUDFLARE_API_TOKEN"] = ""
				env["CLOUDFLARE_ORACLE_TUNNEL_TOKEN"] = inputsOracle
			},
			check: func(t *testing.T, d TunnelDecision) {
				wantStart(t, d)
				if d.Config.APIToken != "" {
					t.Fatalf("API token must be empty here: %+v", d.Config)
				}
			},
		},
		{
			name: "ZoneID (env CLOUDFLARE_ZONE_ID)",
			set:  func(c *config.Config, env map[string]string) { env["CLOUDFLARE_ZONE_ID"] = "" },
			check: func(t *testing.T, d TunnelDecision) {
				if d.Start {
					t.Fatal("API token without zone must not start")
				}
			},
		},
		{
			name: "AccountID (env CLOUDFLARE_ACCOUNT_ID)",
			set:  func(c *config.Config, env map[string]string) { env["CLOUDFLARE_ACCOUNT_ID"] = inputsAccount },
			check: func(t *testing.T, d TunnelDecision) {
				wantStart(t, d)
				if d.Config.AccountID != inputsAccount {
					t.Fatalf("account ID did not reach the decision")
				}
			},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			cfg, env := inputsBase()
			c.set(&cfg, env)
			c.check(t, decideFromInputs(cfg, env))
		})
	}
}

// TestTunnelInputsFieldMapping checks each gathered field against its source:
// the config field or the env name. It is a direct test of the wiring, separate
// from the decision.
func TestTunnelInputsFieldMapping(t *testing.T) {
	cfg := config.Config{
		NetworkMode: "production", ChainNodeRole: "bootnode", ChainIsBootnode: true,
		CloudflaredTokenFile: "/synthetic/canary/tunnel.token", Port: 9100,
	}
	env := map[string]string{
		"CLOUDFLARE_MAINNET_TUNNEL_TOKEN": inputsMainnet,
		"CLOUDFLARE_TESTNET_TUNNEL_TOKEN": inputsTestnet,
		"CLOUDFLARE_ORACLE_TUNNEL_TOKEN":  inputsOracle,
		"CLOUDFLARE_API_TOKEN":            inputsAPIToken,
		"CLOUDFLARE_ZONE_ID":              inputsZone,
		"CLOUDFLARE_ACCOUNT_ID":           inputsAccount,
	}
	in := TunnelInputsFromConfig(&cfg, "tn", "h.example", inputsEnv(env))
	want := TunnelDecisionInput{
		NetworkMode: "production", NodeRole: "bootnode", OwnerAllowed: false,
		MainnetToken: inputsMainnet, TestnetToken: inputsTestnet, OracleToken: inputsOracle,
		APIToken: inputsAPIToken, ZoneID: inputsZone, AccountID: inputsAccount,
		TokenFile: "/synthetic/canary/tunnel.token", ServicePort: 9100,
		TunnelName: "tn", Hostname: "h.example",
	}
	if !reflect.DeepEqual(in, want) {
		t.Fatalf("gathered inputs\n got: %+v\nwant: %+v", in, want)
	}
}

// TestTunnelInputsMatchReferenceOracle runs the end-to-end table: for every
// combination of the config fields and the environment variables it compares the
// gathered input with its source, then compares DecideTunnelStart with the
// reference oracle, notes included.
func TestTunnelInputsMatchReferenceOracle(t *testing.T) {
	modes := []string{"", "testnet", "production", "mainnet", "development"}
	roles := []string{"root", "bootnode", "client"}
	envNames := []string{
		"CLOUDFLARE_MAINNET_TUNNEL_TOKEN", "CLOUDFLARE_TESTNET_TUNNEL_TOKEN",
		"CLOUDFLARE_ORACLE_TUNNEL_TOKEN", "CLOUDFLARE_API_TOKEN",
		"CLOUDFLARE_ZONE_ID", "CLOUDFLARE_ACCOUNT_ID",
	}
	values := map[string]string{
		"CLOUDFLARE_MAINNET_TUNNEL_TOKEN": inputsMainnet,
		"CLOUDFLARE_TESTNET_TUNNEL_TOKEN": inputsTestnet,
		"CLOUDFLARE_ORACLE_TUNNEL_TOKEN":  inputsOracle,
		"CLOUDFLARE_API_TOKEN":            inputsAPIToken,
		"CLOUDFLARE_ZONE_ID":              inputsZone,
		"CLOUDFLARE_ACCOUNT_ID":           inputsAccount,
	}
	count := 0
	for _, mode := range modes {
		for _, role := range roles {
			for _, boot := range []bool{false, true} {
				for _, port := range []int{0, 9000} {
					for _, withFile := range []bool{false, true} {
						for mask := 0; mask < 1<<len(envNames); mask++ {
							cfg := config.Config{NetworkMode: mode, ChainNodeRole: role, ChainIsBootnode: boot, Port: port}
							if withFile {
								cfg.CloudflaredTokenFile = "/synthetic/canary/tunnel.token"
							}
							env := map[string]string{}
							for i, n := range envNames {
								if mask&(1<<i) != 0 {
									env[n] = values[n]
								}
							}
							in := TunnelInputsFromConfig(&cfg, inputsTunnelName, inputsHostname, inputsEnv(env))
							// Source-to-field mapping, checked directly.
							if in.NetworkMode != mode || in.NodeRole != role || in.TokenFile != cfg.CloudflaredTokenFile ||
								in.ServicePort != port || in.MainnetToken != env[envNames[0]] ||
								in.TestnetToken != env[envNames[1]] || in.OracleToken != env[envNames[2]] ||
								in.APIToken != env[envNames[3]] || in.ZoneID != env[envNames[4]] ||
								in.AccountID != env[envNames[5]] || in.OwnerAllowed != TunnelOwnerAllowed(&cfg) {
								t.Fatalf("field mapping mismatch for mode=%q role=%q mask=%06b: %+v", mode, role, mask, in)
							}
							got := DecideTunnelStart(in)
							want := referenceTunnelDecision(in)
							if !reflect.DeepEqual(got, want) {
								t.Fatalf("decision mismatch mode=%q role=%q boot=%v port=%d file=%v mask=%06b\n got: %+v\nwant: %+v",
									mode, role, boot, port, withFile, mask, got, want)
							}
							for _, n := range got.Notes {
								assertNoCanary(t, n.Message, in)
							}
							count++
						}
					}
				}
			}
		}
	}
	if count != len(modes)*len(roles)*2*2*2*(1<<len(envNames)) {
		t.Fatalf("enumerated %d cases", count)
	}
}

// TestTunnelOwnerAllowedRules pins the owner rule that TunnelInputsFromConfig
// now computes. It matches the cases in cmd/gateway/main_test.go.
func TestTunnelOwnerAllowedRules(t *testing.T) {
	cases := []struct {
		name string
		cfg  config.Config
		want bool
	}{
		{"root production", config.Config{NetworkMode: "production", ChainNodeRole: "Root"}, true},
		{"root devnet denied", config.Config{NetworkMode: "development", ChainNodeRole: "Root"}, false},
		{"bootnode testnet", config.Config{NetworkMode: "testnet", ChainNodeRole: "Bootnode"}, true},
		{"bootnode flag", config.Config{NetworkMode: "testnet", ChainNodeRole: "Client", ChainIsBootnode: true}, true},
		{"bootnode production denied", config.Config{NetworkMode: "production", ChainNodeRole: "Bootnode"}, false},
		{"client denied", config.Config{NetworkMode: "testnet", ChainNodeRole: "Client"}, false},
	}
	for _, c := range cases {
		if got := TunnelOwnerAllowed(&c.cfg); got != c.want {
			t.Errorf("%s: got %v want %v", c.name, got, c.want)
		}
	}
}
