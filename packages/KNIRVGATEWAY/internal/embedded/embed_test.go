package embedded

import (
	"os"
	"testing"
)

func TestLoadCoreConfigChainIDResolution(t *testing.T) {
	tests := []struct {
		name        string
		networkMode string
		testnet     string
		chainID     string
		want        string
	}{
		{name: "no mode variables", want: "knirv-mainnet"},
		{name: "network mode testnet", networkMode: "testnet", want: "knirv-testnet-1"},
		{name: "legacy testnet", testnet: "true", want: "knirv-testnet-1"},
		{name: "explicit chain ID", chainID: "embedded-explicit-chain", want: "embedded-explicit-chain"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("KNIRV_NETWORK_MODE", tt.networkMode)
			t.Setenv("KNIRV_TESTNET", tt.testnet)
			t.Setenv("KNIRV_CHAIN_ID", tt.chainID)
			t.Setenv("SESSION_SECRET", "embedded-test-session")
			t.Setenv("TURN_SERVER_ENABLED", "false")

			gateway := &Gateway{cfg: &GatewayConfig{Mode: "oracle_nest", ChainID: "testnet"}}
			cfg, err := gateway.loadCoreConfig()
			if err != nil {
				t.Fatalf("load core config: %v", err)
			}
			if cfg.ChainID != tt.want {
				t.Fatalf("resolved chain ID = %q, want %q", cfg.ChainID, tt.want)
			}
		})
	}
}

func TestDefaultConfigLeavesChainIDUnset(t *testing.T) {
	if got := DefaultConfig().ChainID; got != "" {
		t.Fatalf("default ChainID = %q, want unset", got)
	}
}

func TestLoadCoreConfigDoesNotSetLegacyChainID(t *testing.T) {
	t.Setenv("CHAIN_ID", "set-by-caller")
	t.Setenv("SESSION_SECRET", "embedded-test-session")
	t.Setenv("TURN_SERVER_ENABLED", "false")

	gateway := &Gateway{cfg: &GatewayConfig{Mode: "oracle_nest", ChainID: "testnet"}}
	if _, err := gateway.loadCoreConfig(); err != nil {
		t.Fatalf("load core config: %v", err)
	}
	if got := os.Getenv("CHAIN_ID"); got != "set-by-caller" {
		t.Fatalf("legacy CHAIN_ID = %q, want unchanged", got)
	}
}

// TestLoadCoreConfigLeavesUnsetLegacyChainIDAndSetsKNIRVMODE pins the two
// survivors of the V_InitOps7b3 mutant run: a CHAIN_ID write made only when
// unset (M4) and a dropped KNIRV_MODE write (M5). With CHAIN_ID unset,
// loadCoreConfig must leave it unset and must still export KNIRV_MODE.
func TestLoadCoreConfigLeavesUnsetLegacyChainIDAndSetsKNIRVMODE(t *testing.T) {
	t.Setenv("CHAIN_ID", "")
	os.Unsetenv("CHAIN_ID")
	t.Setenv("KNIRV_MODE", "")
	os.Unsetenv("KNIRV_MODE")
	t.Setenv("SESSION_SECRET", "embedded-test-session")
	t.Setenv("TURN_SERVER_ENABLED", "false")

	gateway := &Gateway{cfg: &GatewayConfig{Mode: "oracle_nest", ChainID: "testnet"}}
	if _, err := gateway.loadCoreConfig(); err != nil {
		t.Fatalf("load core config: %v", err)
	}
	if v, ok := os.LookupEnv("CHAIN_ID"); ok {
		t.Fatalf("legacy CHAIN_ID = %q, want unset", v)
	}
	if got := os.Getenv("KNIRV_MODE"); got != "oracle_nest" {
		t.Fatalf("KNIRV_MODE = %q, want oracle_nest", got)
	}
}
