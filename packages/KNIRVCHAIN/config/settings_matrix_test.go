package config

import (
	_ "embed"
	"encoding/json"
	"testing"

	"github.com/spf13/viper"
)

func TestRoleDefaultsDisableChainWalletServer(t *testing.T) {
	roles := []Role{Root, RoleBootnode, RolePeer, RoleClient}

	for _, role := range roles {
		cfg := DefaultConfig()
		ApplyRoleDefaults(cfg, role)

		if !cfg.NoWalletServer {
			t.Fatalf("role %s should always disable the KNIRVCHAIN wallet server", role)
		}
		if cfg.WalletPort != 0 {
			t.Fatalf("role %s should not advertise a KNIRVCHAIN wallet port, got %d", role, cfg.WalletPort)
		}
		if role == Root && cfg.ClientOnly {
			t.Fatal("Root must not be client-only")
		}
	}
}

func TestTestnetDefaultsUseGatewayP2PPort(t *testing.T) {
	cfg := DefaultConfig()
	cfg.Testnet.Enabled = true
	cfg.IsRoot = true
	cfg.ClientOnly = true

	ApplyTestnetDefaults(cfg)

	if cfg.Testnet.ChainID != "knirv-testnet-1" || cfg.ChainID != "knirv-testnet-1" {
		t.Fatalf("testnet chain IDs = %q and %q, want knirv-testnet-1", cfg.Testnet.ChainID, cfg.ChainID)
	}
	if cfg.Testnet.P2PPort != 4001 || cfg.P2PPort != 4001 {
		t.Fatalf("testnet P2P ports = %d and %d, want 4001", cfg.Testnet.P2PPort, cfg.P2PPort)
	}
	if cfg.ClientOnly {
		t.Fatal("testnet Root must not remain client-only")
	}
}

func TestConfigManagerUsesCanonicalTestnetChainID(t *testing.T) {
	v := viper.New()
	setDefaultConfig(v)
	if got := v.GetString("node.chain_id"); got != "knirv-testnet-1" {
		t.Fatalf("default chain ID = %q, want knirv-testnet-1", got)
	}
}

//go:embed testnet_config.json
var testnetConfigJSON []byte

func TestTestnetConfigUsesGatewayP2PPort(t *testing.T) {
	data := testnetConfigJSON
	var cfg Config
	if err := json.Unmarshal(data, &cfg); err != nil {
		t.Fatalf("parse testnet config: %v", err)
	}
	if cfg.ChainID != "knirv-testnet-1" || cfg.Testnet.ChainID != "knirv-testnet-1" {
		t.Fatalf("testnet config chain IDs = %q and %q, want knirv-testnet-1", cfg.ChainID, cfg.Testnet.ChainID)
	}
	if cfg.P2PPort != 4001 || cfg.Testnet.P2PPort != 4001 {
		t.Fatalf("testnet config P2P ports = %d and %d, want 4001", cfg.P2PPort, cfg.Testnet.P2PPort)
	}
}
