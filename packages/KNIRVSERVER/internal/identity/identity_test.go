package identity

import (
	"slices"
	"strings"
	"testing"
)

func TestTruthTable(t *testing.T) {
	for _, want := range []struct {
		mode, chain, network, gateway, registry string
		aliases, recorded                       []string
	}{
		{"testnet", "knirv-testnet-1", "knirv-testnet", "testnet-gateway.knirv.com", "registry.knirv.com", []string{"knirv-server-testnet", "testnet"}, nil},
		{"production", "knirv-mainnet", "knirv-mainnet", "gateway.knirv.com", "registry.knirv.com", nil, []string{"knirv-server-mainnet"}},
		{"development", "knirv-1", "", "gateway.knirv.com", "registry.knirv.com", nil, nil},
		{"enterprise", "knirv-1", "", "gateway.knirv.com", "registry.knirv.com", nil, nil},
		{"devnet", "knirv-1", "knirv-devnet", "gateway.knirv.com", "registry.knirv.com", []string{"devnet"}, []string{"knirv-server-devnet"}},
	} {
		got := ResolveMode(want.mode, "")
		if got.Name != want.mode || got.ChainID != want.chain || got.NetworkID != want.network || got.GatewayHost != want.gateway || got.RegistryHost != want.registry || got.OracleChainID != "knirvoracle-1" || got.P2PPort != 4001 {
			t.Fatalf("%s truth table = %#v", want.mode, got)
		}
		if !slices.Equal(got.Aliases, want.aliases) {
			t.Fatalf("%s aliases = %#v, want %#v", want.mode, got.Aliases, want.aliases)
		}
		if !slices.Equal(got.RecordedNames, want.recorded) {
			t.Fatalf("%s recorded names = %#v, want %#v", want.mode, got.RecordedNames, want.recorded)
		}
		if !strings.HasSuffix(got.GatewayHost, ".com") || !strings.HasSuffix(got.RegistryHost, ".com") {
			t.Fatalf("%s hosts must use .com: %#v", want.mode, got)
		}
	}
	if root := RootRole(); root.ClientOnly || root.DefaultP2PPort != 4001 {
		t.Fatalf("root role must own p2p port 4001 and not be client-only: %#v", root)
	}
}

func TestModePrecedence(t *testing.T) {
	for _, want := range []struct{ networkMode, testnet, name string }{
		{"production", "yes", "production"},
		{"production", "1", "production"},
		{"development", "yes", "development"},
		{"enterprise", "true", "enterprise"},
		{"devnet", "yes", "devnet"},
		{"testnet", "no", "testnet"},
		{"", "yes", "testnet"},
		{"", "", "production"},
		{"knirv-1", "yes", "development"},
		{"knirv-server-devnet", "", "production"},
	} {
		if got := ResolveMode(want.networkMode, want.testnet); got.Name != want.name {
			t.Fatalf("ResolveMode(%q, %q) = %q, want %q", want.networkMode, want.testnet, got.Name, want.name)
		}
	}
}

func TestNoLegacyProductionAlias(t *testing.T) {
	production := modes["production"]
	if len(production.Aliases) != 0 {
		t.Fatalf("production aliases = %#v, want none", production.Aliases)
	}
	for _, mode := range modes {
		for _, alias := range mode.Aliases {
			if strings.EqualFold(strings.TrimSpace(alias), "knirv-1") {
				t.Fatalf("%s maps legacy knirv-1 as an alias: %#v", mode.Name, mode.Aliases)
			}
		}
	}
	for _, name := range []string{"knirv-1", "knirv-server-mainnet"} {
		if got := CanonicalChainID(name); got != name {
			t.Fatalf("CanonicalChainID(%q) = %q, want unchanged", name, got)
		}
	}
	if got := ResolveMode("knirv-1", ""); got.ChainID != "knirv-1" || got.ChainID == production.ChainID {
		t.Fatalf("knirv-1 resolved to %q, want legacy knirv-1", got.ChainID)
	}
	if !slices.Equal(production.RecordedNames, []string{"knirv-server-mainnet"}) {
		t.Fatalf("production recorded names = %#v, want only knirv-server-mainnet", production.RecordedNames)
	}
}

func TestDevnetLegacyName(t *testing.T) {
	devnet := modes["devnet"]
	production := modes["production"]
	if devnet.ChainID != "knirv-1" {
		t.Fatalf("devnet chain ID = %q, want knirv-1", devnet.ChainID)
	}
	if !slices.Equal(devnet.RecordedNames, []string{"knirv-server-devnet"}) {
		t.Fatalf("devnet recorded names = %#v, want only knirv-server-devnet", devnet.RecordedNames)
	}
	for _, mode := range modes {
		for _, alias := range mode.Aliases {
			if strings.EqualFold(strings.TrimSpace(alias), "knirv-server-devnet") {
				t.Fatalf("%s maps legacy knirv-server-devnet as an alias: %#v", mode.Name, mode.Aliases)
			}
		}
	}
	for _, name := range []string{"knirv-server-devnet", "knirv-1", "knirv-server-mainnet"} {
		if got := CanonicalChainID(name); got != name {
			t.Fatalf("CanonicalChainID(%q) = %q, want unchanged", name, got)
		}
	}
	if got := CanonicalChainID("Knirv-Server-Devnet"); got != "Knirv-Server-Devnet" {
		t.Fatalf("case-preserving CanonicalChainID = %q", got)
	}
	if got := CanonicalChainID(" DeVnEt "); got != "knirv-1" {
		t.Fatalf("folded CanonicalChainID = %q, want knirv-1", got)
	}
	if got := CanonicalChainID("devnet"); got != "knirv-1" {
		t.Fatalf("CanonicalChainID(devnet) = %q, want knirv-1", got)
	}
	for _, mode := range []string{"development", "enterprise", "devnet"} {
		got := ResolveMode(mode, "yes")
		if got.ChainID != "knirv-1" || got.ChainID == production.ChainID {
			t.Fatalf("ResolveMode(%q) chain ID = %q, want legacy knirv-1", mode, got.ChainID)
		}
	}
}
