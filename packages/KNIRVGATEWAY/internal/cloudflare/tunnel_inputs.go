package cloudflare

import (
	"strings"

	"github.com/KNIRV/KNIRV_NETWORK/KNIRVGATEWAY/internal/config"
)

// Environment variable names read by TunnelInputsFromConfig.
const (
	envMainnetTunnelToken = "CLOUDFLARE_MAINNET_TUNNEL_TOKEN"
	envTestnetTunnelToken = "CLOUDFLARE_TESTNET_TUNNEL_TOKEN"
	envOracleTunnelToken  = "CLOUDFLARE_ORACLE_TUNNEL_TOKEN"
	envAPIToken           = "CLOUDFLARE_API_TOKEN"
	envZoneID             = "CLOUDFLARE_ZONE_ID"
	envAccountID          = "CLOUDFLARE_ACCOUNT_ID"
)

// TunnelOwnerAllowed reports whether this node's role and network mode may own
// the gateway's public Cloudflare Tunnel. Root nodes may on production, testnet
// and mainnet; bootnodes may on testnet and development. Every other node may
// not.
func TunnelOwnerAllowed(cfg *config.Config) bool {
	mode := strings.ToLower(strings.TrimSpace(cfg.NetworkMode))
	isRoot := strings.EqualFold(cfg.ChainNodeRole, "root")
	isBootnode := cfg.ChainIsBootnode || strings.EqualFold(cfg.ChainNodeRole, "bootnode")

	switch {
	case isRoot:
		return mode == "" || mode == "testnet" || mode == "production" || mode == "prod" || mode == "mainnet"
	case isBootnode:
		return mode == "" || mode == "testnet" || mode == "development" || mode == "dev" || mode == "devnet"
	default:
		return false
	}
}

// TunnelInputsFromConfig gathers the inputs of DecideTunnelStart from the
// gateway config, the public endpoint's tunnel name and hostname, and the
// environment. getenv is os.Getenv in production; tests pass a fake. The
// function does no logging and reads nothing but cfg and getenv.
func TunnelInputsFromConfig(cfg *config.Config, tunnelName, hostname string, getenv func(string) string) TunnelDecisionInput {
	return TunnelDecisionInput{
		NetworkMode:  cfg.NetworkMode,
		NodeRole:     cfg.ChainNodeRole,
		OwnerAllowed: TunnelOwnerAllowed(cfg),
		MainnetToken: getenv(envMainnetTunnelToken),
		TestnetToken: getenv(envTestnetTunnelToken),
		OracleToken:  getenv(envOracleTunnelToken),
		APIToken:     getenv(envAPIToken),
		ZoneID:       getenv(envZoneID),
		AccountID:    getenv(envAccountID),
		TokenFile:    cfg.CloudflaredTokenFile,
		ServicePort:  cfg.Port,
		TunnelName:   tunnelName,
		Hostname:     hostname,
	}
}
