// Package identity defines the reviewed network identity values used by KNIRV
// services.  Producer migration is deliberately separate: the table makes
// disagreement explicit until each producer is moved to this package.
package identity

import "strings"

type Mode struct {
	Name          string
	ChainID       string
	Aliases       []string
	RecordedNames []string
	NetworkID     string // Oracle replication network, intentionally not ChainID.
	OracleChainID string
	GatewayHost   string
	RegistryHost  string
	P2PPort       int
}

type Role struct {
	Name           string
	ClientOnly     bool
	DefaultP2PPort int
}

var modes = map[string]Mode{
	"testnet": {
		Name: "testnet", ChainID: "knirv-testnet-1",
		Aliases:   []string{"knirv-server-testnet", "testnet"},
		NetworkID: "knirv-testnet", OracleChainID: "knirvoracle-1",
		GatewayHost: "testnet-gateway.knirv.com", RegistryHost: "registry.knirv.com", P2PPort: 4001,
	},
	"production": {
		Name: "production", ChainID: "knirv-mainnet",
		RecordedNames: []string{"knirv-server-mainnet"},
		NetworkID:     "knirv-mainnet", OracleChainID: "knirvoracle-1",
		GatewayHost: "gateway.knirv.com", RegistryHost: "registry.knirv.com", P2PPort: 4001,
	},
	"development": {
		Name: "development", ChainID: "knirv-1",
		NetworkID: "", OracleChainID: "knirvoracle-1",
		GatewayHost: "gateway.knirv.com", RegistryHost: "registry.knirv.com", P2PPort: 4001,
	},
	"enterprise": {
		Name: "enterprise", ChainID: "knirv-1",
		NetworkID: "", OracleChainID: "knirvoracle-1",
		GatewayHost: "gateway.knirv.com", RegistryHost: "registry.knirv.com", P2PPort: 4001,
	},
	"devnet": {
		Name: "devnet", ChainID: "knirv-1",
		Aliases:       []string{"devnet"},
		RecordedNames: []string{"knirv-server-devnet"},
		NetworkID:     "knirv-devnet", OracleChainID: "knirvoracle-1",
		GatewayHost: "gateway.knirv.com", RegistryHost: "registry.knirv.com", P2PPort: 4001,
	},
}

var rootRole = Role{Name: "Root", ClientOnly: false, DefaultP2PPort: 4001}

// ResolveMode follows the Gateway rule: KNIRV_NETWORK_MODE wins; otherwise a
// true KNIRV_TESTNET selects testnet; production is the safe default.
func ResolveMode(networkMode, testnet string) Mode {
	switch strings.ToLower(strings.TrimSpace(networkMode)) {
	case "testnet":
		return modes["testnet"]
	case "devnet":
		return modes["devnet"]
	case "development", "knirv-1":
		return modes["development"]
	case "enterprise":
		return modes["enterprise"]
	case "production", "prod", "mainnet":
		return modes["production"]
	}
	switch strings.ToLower(strings.TrimSpace(testnet)) {
	case "1", "true", "yes", "on":
		return modes["testnet"]
	default:
		return modes["production"]
	}
}

func CanonicalChainID(id string) string {
	key := strings.ToLower(strings.TrimSpace(id))
	for _, mode := range modes {
		for _, alias := range mode.Aliases {
			if strings.EqualFold(strings.TrimSpace(alias), key) {
				return mode.ChainID
			}
		}
	}
	return id
}

func RootRole() Role { return rootRole }
