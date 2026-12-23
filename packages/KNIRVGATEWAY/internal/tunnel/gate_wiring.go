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
