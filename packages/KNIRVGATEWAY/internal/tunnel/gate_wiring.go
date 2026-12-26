package tunnel

import (
	"encoding/hex"
	"errors"
	"fmt"

	"go.uber.org/zap"
)

// ErrNoRootKeys is returned by InstallDefaultGate when the node knows no Oracle
// root public key. The relay stays closed in that case (T-232 v3.4): nothing can
// tell a genuine resource ticket from a forged one.
var ErrNoRootKeys = errors.New("relay unavailable: no root key on this node")

// InstallDefaultGate builds the resource ticket gate from the Oracle root public
// keys and installs it on tm with the default relay scope (T-232 W2, design v3.2).
//
// roots are 33-byte compressed secp256k1 public keys. They come from the caller
// (server wiring), never from a file or a request. chainID binds the gate to one
// chain. source names where the root key came from ("env", "pinned"); it is logged
// and never a key byte.
//
// With no usable key, or a malformed key or chain id, it installs nothing and
// returns an error (fail closed). The relay then refuses every request.
func InstallDefaultGate(tm *TunnelManager, roots [][]byte, chainID string, source string, logger *zap.Logger) error {
	if tm == nil {
		return errors.New("tunnel: InstallDefaultGate needs a tunnel manager")
	}
	if len(roots) == 0 {
		return ErrNoRootKeys
	}
	hexKeys := make([]string, 0, len(roots))
	for _, r := range roots {
		hexKeys = append(hexKeys, hex.EncodeToString(r))
	}
	cfg := &GateConfig{ChainID: chainID, TrustedRootKeys: hexKeys}
	g, adm, err := cfg.Build(chainID)
	if err != nil {
		return fmt.Errorf("tunnel: relay gate not built: %w", err)
	}
	if err := tm.SetResourceTicketGate(g, adm); err != nil {
		return err
	}
	logger.Info("Relay resource ticket gate installed",
		zap.String("rootKeySource", source),
		zap.Int("rootKeys", len(roots)))
	return nil
}

// ErrEpochSourceWiring wraps every configuration error from the gateway epoch
// source mount. The gateway treats it as a startup failure (fail closed), unlike
// a missing root key, which only leaves the relay refused.
var ErrEpochSourceWiring = errors.New("gateway epoch source wiring: configuration invalid (fail closed)")

// InstallGateWithEpochSource is InstallDefaultGate plus the gateway epoch source
// (T-222 E4-H1). gc is the optional gate configuration (nil: none supplied). Its
// head_network_id and oracle_head_urls decide the head sources; without a
// head_network_id no source is built and the floor stays the configured
// MinRootEpoch. roots still come only from the caller, never from gc.
//
// The gate is installed only after the epoch source builds, so a configuration
// error installs nothing and returns an error wrapping ErrEpochSourceWiring. The
// returned source is nil when none is configured; the caller runs it with Run.
// socketPath and upstreams are the local Oracle socket and the upstream gateway
// candidates; raise receives each new floor (raise-only).
func InstallGateWithEpochSource(tm *TunnelManager, roots [][]byte, chainID string, source string, gc *GateConfig, socketPath string, upstreams []string, raise []func(uint64), logger *zap.Logger) (*EpochSource, error) {
	if tm == nil {
		return nil, errors.New("tunnel: InstallGateWithEpochSource needs a tunnel manager")
	}
	if len(roots) == 0 {
		return nil, ErrNoRootKeys
	}
	hexKeys := make([]string, 0, len(roots))
	for _, r := range roots {
		hexKeys = append(hexKeys, hex.EncodeToString(r))
	}
	cfg := &GateConfig{}
	if gc != nil {
		*cfg = *gc
	}
	cfg.TrustedRootKeys = hexKeys
	if cfg.ChainID == "" {
		cfg.ChainID = chainID
	}
	g, adm, err := cfg.Build(chainID)
	if err != nil {
		return nil, fmt.Errorf("tunnel: relay gate not built: %w", err)
	}
	raisers := append([]func(uint64){g.SetMinRootEpoch}, raise...)
	es, err := cfg.BuildEpochSource(chainID, socketPath, upstreams, raisers...)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrEpochSourceWiring, err)
	}
	if err := tm.SetResourceTicketGate(g, adm); err != nil {
		return nil, err
	}
	logger.Info("Relay resource ticket gate installed",
		zap.String("rootKeySource", source),
		zap.Int("rootKeys", len(roots)),
		zap.Bool("epochSource", es != nil))
	return es, nil
}
