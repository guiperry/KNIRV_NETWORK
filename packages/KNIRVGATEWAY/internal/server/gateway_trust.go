package server

import (
	"encoding/hex"
	"errors"
	"fmt"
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

// gateConfigPathEnv names the optional strict-JSON gate configuration file
// (tunnel.LoadGateConfig). Unset: no gate configuration, so no head_network_id
// and no epoch source; the floor stays the built-in zero.
const gateConfigPathEnv = "KNIRV_GATE_CONFIG_PATH"

// loadGateConfigFromEnv reads the optional gate configuration named by
// gateConfigPathEnv. Unset gives (nil, nil). A named file that cannot be read or
// parsed is an error: the gateway must not start with a config it cannot read.
func loadGateConfigFromEnv(getenv func(string) string) (*tunnel.GateConfig, error) {
	path := strings.TrimSpace(getenv(gateConfigPathEnv))
	if path == "" {
		return nil, nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("%w: read %s: %v", tunnel.ErrEpochSourceWiring, gateConfigPathEnv, err)
	}
	gc, err := tunnel.LoadGateConfig(data)
	if err != nil {
		return nil, fmt.Errorf("%w: %s: %v", tunnel.ErrEpochSourceWiring, gateConfigPathEnv, err)
	}
	return gc, nil
}

// wireGatewayTrust installs the relay resource ticket gate, its epoch source and
// attaches the DHT resource directory (T-232 W5, design v3.2; T-222 E4-H1). It
// runs once at startup, after the tunnel service and the DHT manager exist, and
// before tunnelSvc.Start. Defaults with nothing set: the gate is installed only
// when a root key is known; the relay is refused otherwise (v3.4). A missing key
// is not fatal: it logs one line and the rest of the gateway starts. A gate
// configuration or epoch source configuration error is fatal and returned
// (fail closed). The returned epoch source is nil when none is configured; the
// caller runs it with Run.
func wireGatewayTrust(tunnelSvc *tunnel.Service, dhtMgr *dht.DHTManager, cfg *config.Config, logger *zap.Logger) (*tunnel.EpochSource, error) {
	gc, err := loadGateConfigFromEnv(os.Getenv)
	if err != nil {
		return nil, err
	}
	var epochSource *tunnel.EpochSource
	roots, source, err := resolveRootPubKey(cfg.NetworkMode, os.Getenv)
	switch {
	case err != nil:
		logger.Warn("Relay gate not installed: root public key rejected",
			zap.String("env", rootPubKeyEnv))
	case roots == nil:
		logger.Warn("Relay refused: no root key known on this node (no root public key from KNIRVSERVER or pinned anchor)")
	default:
		// T-222 E4-H1 (SUP ruling Q3): no DHT epoch raise is wired. dht.EpochGate has
		// no production reader, so a raise here would reach a gate nothing reads. The
		// DHT mount is a SUP follow-up; the gate floor raise is the only raiser.
		es, err := tunnel.InstallGateWithEpochSource(tunnelSvc.TunnelManager(), [][]byte{roots}, cfg.ChainID, source, gc,
			cfg.OracleSocketPath, oracleGatewayCandidates(cfg.OracleGatewayURL), nil, logger)
		if errors.Is(err, tunnel.ErrEpochSourceWiring) {
			return nil, err
		}
		if err != nil {
			logger.Warn("Relay gate not installed", zap.Error(err))
		}
		epochSource = es
	}
	if dhtMgr != nil {
		// Directory() may be nil; SetResourceDirectory treats a nil *dht.Directory as detach.
		tunnelSvc.RegistryManager().SetResourceDirectory(dhtMgr.Directory())
	}
	return epochSource, nil
}
