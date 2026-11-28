package oracle

import (
	"math/big"
	"testing"
	"time"
)

// clearBlockTimeEnv ensures LoadConfigFromEnv's other required env vars don't
// leak between test cases and that each case starts from a clean slate for
// the two env vars this file is actually about.
func clearBlockTimeEnv(t *testing.T) {
	t.Helper()
	t.Setenv("ORACLE_BLOCK_TIME", "")
	t.Setenv("ORACLE_NETWORK_ID", "")
	t.Setenv("KNIRV_NETWORK_MODE", "")
	t.Setenv("KNIRV_TESTNET", "")
}

// TestLoadConfigFromEnvDefaultsHeartbeatByNetworkMode verifies the Oracle
// follows the Gateway precedence rule: mode, then KNIRV_TESTNET, then
// production. ChainID and NetworkID remain deliberately distinct.
func TestLoadConfigFromEnvDefaultsHeartbeatByNetworkMode(t *testing.T) {
	tests := []struct {
		name        string
		networkMode string
		testnet     string
		wantNetwork string
		wantBlock   time.Duration
	}{
		{"unset defaults to production", "", "", "knirv-mainnet", 0},
		{"legacy testnet true", "", "true", "knirv-testnet", 30 * time.Minute},
		{"legacy testnet one", "", "1", "knirv-testnet", 30 * time.Minute},
		{"legacy testnet yes", "", "yes", "knirv-testnet", 30 * time.Minute},
		{"explicit testnet", "testnet", "", "knirv-testnet", 30 * time.Minute},
		{"explicit mode wins over legacy testnet", "production", "true", "knirv-mainnet", 0},
		{"production alias", "prod", "true", "knirv-mainnet", 0},
		{"mainnet alias", "mainnet", "true", "knirv-mainnet", 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			clearBlockTimeEnv(t)
			t.Setenv("KNIRV_NETWORK_MODE", tt.networkMode)
			t.Setenv("KNIRV_TESTNET", tt.testnet)
			cfg, err := LoadConfigFromEnv()
			if err != nil {
				t.Fatalf("LoadConfigFromEnv: %v", err)
			}
			if cfg.ChainID != "knirvoracle-1" {
				t.Fatalf("ChainID = %q, want knirvoracle-1", cfg.ChainID)
			}
			if cfg.NetworkID != tt.wantNetwork {
				t.Fatalf("NetworkID = %q, want %q", cfg.NetworkID, tt.wantNetwork)
			}
			if cfg.BlockTime != tt.wantBlock {
				t.Fatalf("BlockTime = %v, want %v", cfg.BlockTime, tt.wantBlock)
			}
		})
	}
}

// TestDefaultOracleConfigDoesNotClaimALibp2PListen verifies tcp/26656 is not
// reintroduced as an Oracle listener while the Gateway owns libp2p transport.
func TestDefaultOracleConfigDoesNotClaimALibp2PListen(t *testing.T) {
	cfg := DefaultOracleConfig()
	if cfg.P2PListenAddr != "" {
		t.Fatalf("P2PListenAddr = %q, want disabled", cfg.P2PListenAddr)
	}
	cfg.InitialSupply = big.NewInt(1000)
	cfg.MaxSupply = big.NewInt(2000)
	cfg.DataDir = t.TempDir()
	if err := ValidateConfig(cfg); err != nil {
		t.Fatalf("ValidateConfig with gateway-owned transport: %v", err)
	}
}

// TestLoadConfigFromEnvExplicitBlockTimeAlwaysWins verifies an operator's
// explicit ORACLE_BLOCK_TIME overrides the network-mode default in either
// direction (including forcing a heartbeat back on in production).
func TestLoadConfigFromEnvExplicitBlockTimeAlwaysWins(t *testing.T) {
	clearBlockTimeEnv(t)
	t.Setenv("KNIRV_NETWORK_MODE", "production")
	t.Setenv("ORACLE_BLOCK_TIME", "120")

	cfg, err := LoadConfigFromEnv()
	if err != nil {
		t.Fatalf("LoadConfigFromEnv: %v", err)
	}
	if want := 120 * time.Second; cfg.BlockTime != want {
		t.Fatalf("BlockTime = %v, want %v (explicit override must win over the production default)", cfg.BlockTime, want)
	}
}

// TestValidateConfigAllowsZeroBlockTimeRejectsNegative verifies 0 (heartbeat
// disabled) is accepted — it is the production default — while a negative
// value, which time.NewTicker would panic on, is rejected.
func TestValidateConfigAllowsZeroBlockTimeRejectsNegative(t *testing.T) {
	base := func() *OracleConfig {
		cfg := DefaultOracleConfig()
		cfg.InitialSupply = big.NewInt(1000)
		cfg.MaxSupply = big.NewInt(2000)
		cfg.DataDir = t.TempDir()
		return cfg
	}

	zero := base()
	zero.BlockTime = 0
	if err := ValidateConfig(zero); err != nil {
		t.Fatalf("BlockTime=0 should be valid (disabled heartbeat): %v", err)
	}

	negative := base()
	negative.BlockTime = -time.Second
	if err := ValidateConfig(negative); err == nil {
		t.Fatal("BlockTime<0 should be rejected")
	}
}

// TestLoadConfigFromEnvLegacyTestnetMatchesGatewayGetEnvBool is the Oracle half
// of the KNIRV_TESTNET rule. KNIRVGATEWAY getEnvBool is an exact, case-sensitive
// match on true|1|yes with no trimming. gatewayTestnet is that rule's result for
// each spelling; Oracle must produce the same class (testnet NetworkID or not).
func TestLoadConfigFromEnvLegacyTestnetMatchesGatewayGetEnvBool(t *testing.T) {
	tests := []struct {
		value          string
		gatewayTestnet bool
	}{
		{"", false},
		{"true", true},
		{"1", true},
		{"yes", true},
		{"false", false},
		{"0", false},
		{"no", false},
		{"on", false},
		{"TRUE", false},
		{"Yes", false},
		{" true", false},
		{"true ", false},
	}
	for _, tt := range tests {
		t.Run(tt.value, func(t *testing.T) {
			clearBlockTimeEnv(t)
			t.Setenv("KNIRV_TESTNET", tt.value)
			cfg, err := LoadConfigFromEnv()
			if err != nil {
				t.Fatalf("LoadConfigFromEnv: %v", err)
			}
			gotTestnet := cfg.NetworkID == "knirv-testnet"
			if gotTestnet != tt.gatewayTestnet {
				t.Fatalf("KNIRV_TESTNET=%q: oracle testnet=%v (NetworkID %q), gateway testnet=%v",
					tt.value, gotTestnet, cfg.NetworkID, tt.gatewayTestnet)
			}
			wantNetworkID := "knirv-mainnet"
			if tt.gatewayTestnet {
				wantNetworkID = "knirv-testnet"
			}
			if cfg.NetworkID != wantNetworkID {
				t.Fatalf("KNIRV_TESTNET=%q: NetworkID = %q, want exact %q",
					tt.value, cfg.NetworkID, wantNetworkID)
			}
		})
	}
}

// TestLoadConfigFromEnvNetworkModeBlockTimeAndNetworkID pins the resolved
// NetworkID and BlockTime for every env combination, including an explicit
// ORACLE_BLOCK_TIME override. Owner decision 2026-11-28 00:11 ET (Q332):
// heartbeat OFF (BlockTime=0) IS the intended production behaviour for a
// production node with no mode variable set; this is held on purpose pending
// liveness verification at zero heartbeat. An explicit ORACLE_BLOCK_TIME always
// wins over the network-mode default.
func TestLoadConfigFromEnvNetworkModeBlockTimeAndNetworkID(t *testing.T) {
	tests := []struct {
		name        string
		networkMode string
		testnet     string
		blockTime   string
		wantNetwork string
		wantBlock   time.Duration
	}{
		{name: "production default, no mode vars", wantNetwork: "knirv-mainnet", wantBlock: 0},
		{name: "legacy KNIRV_TESTNET=true", testnet: "true", wantNetwork: "knirv-testnet", wantBlock: 30 * time.Minute},
		{name: "legacy KNIRV_TESTNET=1", testnet: "1", wantNetwork: "knirv-testnet", wantBlock: 30 * time.Minute},
		{name: "legacy KNIRV_TESTNET=yes", testnet: "yes", wantNetwork: "knirv-testnet", wantBlock: 30 * time.Minute},
		{name: "legacy KNIRV_TESTNET=false stays production", testnet: "false", wantNetwork: "knirv-mainnet", wantBlock: 0},
		{name: "explicit testnet mode", networkMode: "testnet", wantNetwork: "knirv-testnet", wantBlock: 30 * time.Minute},
		{name: "explicit production mode", networkMode: "production", wantNetwork: "knirv-mainnet", wantBlock: 0},
		{name: "explicit prod alias", networkMode: "prod", wantNetwork: "knirv-mainnet", wantBlock: 0},
		{name: "explicit mainnet alias", networkMode: "mainnet", wantNetwork: "knirv-mainnet", wantBlock: 0},
		{name: "mode is whitespace-trimmed before matching", networkMode: " production ", testnet: "true", wantNetwork: "knirv-mainnet", wantBlock: 0},
		{name: "explicit mode wins over legacy testnet", networkMode: "production", testnet: "true", wantNetwork: "knirv-mainnet", wantBlock: 0},
		{name: "explicit testnet mode wins over legacy false", networkMode: "testnet", testnet: "false", wantNetwork: "knirv-testnet", wantBlock: 30 * time.Minute},
		{name: "explicit ORACLE_BLOCK_TIME overrides production default", networkMode: "production", blockTime: "120", wantNetwork: "knirv-mainnet", wantBlock: 120 * time.Second},
		{name: "explicit ORACLE_BLOCK_TIME=0 keeps heartbeat off in production", networkMode: "production", blockTime: "0", wantNetwork: "knirv-mainnet", wantBlock: 0},
		{name: "explicit ORACLE_BLOCK_TIME overrides testnet default", networkMode: "testnet", blockTime: "60", wantNetwork: "knirv-testnet", wantBlock: 60 * time.Second},
		{name: "explicit ORACLE_BLOCK_TIME=0 disables heartbeat in testnet", networkMode: "testnet", blockTime: "0", wantNetwork: "knirv-testnet", wantBlock: 0},
		{name: "explicit ORACLE_BLOCK_TIME wins with no mode vars", blockTime: "45", wantNetwork: "knirv-mainnet", wantBlock: 45 * time.Second},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			clearBlockTimeEnv(t)
			if tt.networkMode != "" {
				t.Setenv("KNIRV_NETWORK_MODE", tt.networkMode)
			}
			if tt.testnet != "" {
				t.Setenv("KNIRV_TESTNET", tt.testnet)
			}
			if tt.blockTime != "" {
				t.Setenv("ORACLE_BLOCK_TIME", tt.blockTime)
			}
			cfg, err := LoadConfigFromEnv()
			if err != nil {
				t.Fatalf("LoadConfigFromEnv: %v", err)
			}
			if cfg.NetworkID != tt.wantNetwork {
				t.Fatalf("NetworkID = %q, want exact %q", cfg.NetworkID, tt.wantNetwork)
			}
			if cfg.BlockTime != tt.wantBlock {
				t.Fatalf("BlockTime = %v, want %v", cfg.BlockTime, tt.wantBlock)
			}
		})
	}
}

// TestLoadConfigFromEnvNetworkIDOverrideHonoured verifies ORACLE_NETWORK_ID
// replaces the mode-derived NetworkID in every mode, and that an empty value
// leaves the mode-derived NetworkID in place.
func TestLoadConfigFromEnvNetworkIDOverrideHonoured(t *testing.T) {
	tests := []struct {
		name        string
		networkMode string
		testnet     string
		networkID   string
		wantNetwork string
	}{
		{name: "override beats production default", networkID: "knirv-custom-7", wantNetwork: "knirv-custom-7"},
		{name: "override beats explicit production mode", networkMode: "production", networkID: "knirv-custom-7", wantNetwork: "knirv-custom-7"},
		{name: "override beats legacy testnet", testnet: "true", networkID: "knirv-custom-7", wantNetwork: "knirv-custom-7"},
		{name: "override beats explicit testnet mode", networkMode: "testnet", networkID: "knirv-custom-7", wantNetwork: "knirv-custom-7"},
		{name: "empty override keeps production default", networkID: "", wantNetwork: "knirv-mainnet"},
		{name: "empty override keeps testnet default", networkMode: "testnet", networkID: "", wantNetwork: "knirv-testnet"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			clearBlockTimeEnv(t)
			if tt.networkMode != "" {
				t.Setenv("KNIRV_NETWORK_MODE", tt.networkMode)
			}
			if tt.testnet != "" {
				t.Setenv("KNIRV_TESTNET", tt.testnet)
			}
			t.Setenv("ORACLE_NETWORK_ID", tt.networkID)
			cfg, err := LoadConfigFromEnv()
			if err != nil {
				t.Fatalf("LoadConfigFromEnv: %v", err)
			}
			if cfg.NetworkID != tt.wantNetwork {
				t.Fatalf("NetworkID = %q, want %q", cfg.NetworkID, tt.wantNetwork)
			}
		})
	}
}
