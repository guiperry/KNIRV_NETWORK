package server

import (
	"encoding/hex"
	"errors"
	"os"
	"strings"

	"github.com/KNIRV/KNIRV_NETWORK/KNIRVGATEWAY/internal/config"
	"github.com/KNIRV/KNIRV_NETWORK/KNIRVGATEWAY/internal/dht"
	"github.com/KNIRV/KNIRV_NETWORK/KNIRVGATEWAY/internal/tunnel"
	"go.uber.org/zap"
)

// rootPubKeyEnv carries the Oracle root PUBLIC key (33-byte compressed hex) that
// KNIRVSERVER's launcher sets in the gateway's spawn env (T-232 W6). The gateway
// never reads root.key and never holds the root private key (design v3.3-2).
const rootPubKeyEnv = "KNIRV_ORACLE_ROOT_PUBKEY"

var errBadRootPubKey = errors.New("root public key must be 33-byte compressed secp256k1 hex (02/03 prefix)")

// parseRootPubKeyHex parses one strict root public key.
func parseRootPubKeyHex(s string) ([]byte, error) {
	raw, err := hex.DecodeString(s)
	if err != nil || len(raw) != 33 || (raw[0] != 0x02 && raw[0] != 0x03) {
		return nil, errBadRootPubKey
	}
	return raw, nil
}

// pinnedRootAnchor returns the SDK-pinned root public key for a network mode.
// The pin step (SDK signing/rootanchor.go, design v3.3-2) has not run, so no
// value is pinned yet and this returns nil. A node with no env key therefore
// refuses the relay (v3.4) until a pin is published.
func pinnedRootAnchor(networkMode string) []byte {
	_ = networkMode
	return nil
}

// resolveRootPubKey picks the root public key: the env value first, then the
// pinned anchor, else none (source "none", key nil). A malformed env value is an
// error and is never silently replaced by the pin.
func resolveRootPubKey(networkMode string, getenv func(string) string) ([]byte, string, error) {
	if v := strings.TrimSpace(getenv(rootPubKeyEnv)); v != "" {
		raw, err := parseRootPubKeyHex(v)
		if err != nil {
			return nil, "", err
		}
		return raw, "env", nil
	}
	if pin := pinnedRootAnchor(networkMode); pin != nil {
		return pin, "pinned", nil
	}
	return nil, "none", nil
}

// wireGatewayTrust installs the relay resource ticket gate and attaches the DHT
// resource directory (T-232 W5, design v3.2). It runs once at startup, after the
// tunnel service and the DHT manager exist, and before tunnelSvc.Start. Defaults
// with nothing set: the gate is installed only when a root key is known; the
// relay is refused otherwise (v3.4). Nothing here is fatal: a missing key logs
// one line and the rest of the gateway starts.
func wireGatewayTrust(tunnelSvc *tunnel.Service, dhtMgr *dht.DHTManager, cfg *config.Config, logger *zap.Logger) {
	roots, source, err := resolveRootPubKey(cfg.NetworkMode, os.Getenv)
	switch {
	case err != nil:
		logger.Warn("Relay gate not installed: root public key rejected",
			zap.String("env", rootPubKeyEnv))
	case roots == nil:
		logger.Warn("Relay refused: no root key known on this node (no root public key from KNIRVSERVER or pinned anchor)")
	default:
		if err := tunnel.InstallDefaultGate(tunnelSvc.TunnelManager(), [][]byte{roots}, cfg.ChainID, source, logger); err != nil {
			logger.Warn("Relay gate not installed", zap.Error(err))
		}
	}
	if dhtMgr != nil {
		// Directory() may be nil; SetResourceDirectory treats a nil *dht.Directory as detach.
		tunnelSvc.RegistryManager().SetResourceDirectory(dhtMgr.Directory())
	}
}
