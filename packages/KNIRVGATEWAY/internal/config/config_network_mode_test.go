package config

import (
	"strings"
	"testing"
)

// oracleIsProduction mirrors KNIRVORACLE internal/oracle isProductionNetworkMode.
// The Oracle is a separate Go module and cannot be imported, so this copy is
// the parity reference. If the Oracle rule changes, update this copy and the
// rows below together.
func oracleIsProduction(mode, testnet string) bool {
	if m := strings.ToLower(strings.TrimSpace(mode)); m != "" {
		return m == "production" || m == "prod" || m == "mainnet"
	}
	return testnet != "true" && testnet != "1" && testnet != "yes"
}

// gatewayIsProduction is the production test used by the Gateway call sites
// (cmd/gateway, cloudflare tunnel code), which all lower-case and trim the class.
func gatewayIsProduction(class string) bool {
	switch strings.ToLower(strings.TrimSpace(class)) {
	case "production", "prod", "mainnet":
		return true
	}
	return false
}

func TestNetworkModeGatewayOracleParity(t *testing.T) {
	rows := []struct {
		name      string
		mode      string // KNIRV_NETWORK_MODE ("" = unset)
		testnet   string // KNIRV_TESTNET ("" = unset)
		wantClass string // resolveNetworkMode() result
		wantChain string // default chain ID (unchanged from HEAD)
		divergent bool   // known, documented Gateway/Oracle difference
	}{
		// Known values: folded to the canonical lower-case class.
		{name: "production", mode: "production", wantClass: "production", wantChain: ChainIDMainnet},
		{name: "PRODUCTION", mode: "PRODUCTION", wantClass: "production", wantChain: ChainIDMainnet},
		{name: "padded production", mode: "  Production\t", wantClass: "production", wantChain: ChainIDMainnet},
		{name: "testnet", mode: "testnet", wantClass: "testnet", wantChain: ChainIDTestnet},
		{name: "TESTNET", mode: "TESTNET", wantClass: "testnet", wantChain: ChainIDTestnet},
		{name: "development", mode: "development", wantClass: "development", wantChain: chainIDLegacyDefault},
		{name: "Development", mode: "Development", wantClass: "development", wantChain: chainIDLegacyDefault},
		{name: "enterprise", mode: "enterprise", wantClass: "enterprise", wantChain: chainIDLegacyDefault},
		{name: "padded ENTERPRISE", mode: " ENTERPRISE ", wantClass: "enterprise", wantChain: chainIDLegacyDefault},

		// Unknown values: verbatim, as before this change.
		{name: "staging verbatim", mode: "staging", wantClass: "staging", wantChain: chainIDLegacyDefault},
		{name: "Staging verbatim", mode: "Staging", wantClass: "Staging", wantChain: chainIDLegacyDefault},

		// Aliases: NOT folded to the canonical class (scope: no alias change).
		// Gateway call sites still treat them as production by lower-casing.
		{name: "prod alias", mode: "prod", wantClass: "prod", wantChain: ChainIDMainnet},
		{name: "MAINNET alias", mode: "MAINNET", wantClass: "MAINNET", wantChain: ChainIDMainnet},

		// Whitespace-only: Oracle treats it as unset and falls back to KNIRV_TESTNET;
		// Gateway keeps the verbatim value (unknown class). Documented divergence.
		{name: "whitespace-only mode, testnet unset", mode: "   ", wantClass: "   ", wantChain: chainIDLegacyDefault, divergent: true},

		// Unset mode falls back to the legacy KNIRV_TESTNET switch (exact match on both sides).
		{name: "unset, testnet unset", wantClass: "production", wantChain: ChainIDMainnet},
		{name: "unset, testnet=true", testnet: "true", wantClass: "testnet", wantChain: ChainIDTestnet},
		{name: "unset, testnet=1", testnet: "1", wantClass: "testnet", wantChain: ChainIDTestnet},
		{name: "unset, testnet=yes", testnet: "yes", wantClass: "testnet", wantChain: ChainIDTestnet},
		{name: "unset, testnet=false", testnet: "false", wantClass: "production", wantChain: ChainIDMainnet},
		{name: "unset, testnet=0", testnet: "0", wantClass: "production", wantChain: ChainIDMainnet},
		{name: "unset, testnet=TRUE (exact match)", testnet: "TRUE", wantClass: "production", wantChain: ChainIDMainnet},
		{name: "unset, testnet=padded true (exact match)", testnet: " true ", wantClass: "production", wantChain: ChainIDMainnet},

		// Explicit mode wins over KNIRV_TESTNET.
		{name: "production beats testnet=true", mode: "production", testnet: "true", wantClass: "production", wantChain: ChainIDMainnet},
		{name: "testnet mode with testnet=false", mode: "testnet", testnet: "false", wantClass: "testnet", wantChain: ChainIDTestnet},
		{name: "development beats testnet=true", mode: "development", testnet: "true", wantClass: "development", wantChain: chainIDLegacyDefault},
	}

	for _, r := range rows {
		t.Run(r.name, func(t *testing.T) {
			t.Setenv("KNIRV_NETWORK_MODE", r.mode)
			t.Setenv("KNIRV_TESTNET", r.testnet)

			class := resolveNetworkMode()
			if class != r.wantClass {
				t.Fatalf("resolveNetworkMode() = %q, want %q", class, r.wantClass)
			}
			if chain := defaultChainIDForMode(class); chain != r.wantChain {
				t.Fatalf("default chain ID = %q, want %q", chain, r.wantChain)
			}

			oracleProd := oracleIsProduction(r.mode, r.testnet)
			gwProd := gatewayIsProduction(class)
			if r.divergent {
				if gwProd == oracleProd {
					t.Fatalf("documented divergence no longer holds: gateway prod=%v, oracle prod=%v", gwProd, oracleProd)
				}
				return
			}
			if gwProd != oracleProd {
				t.Fatalf("production class mismatch: gateway(%q)=%v, oracle=%v", class, gwProd, oracleProd)
			}
		})
	}
}
