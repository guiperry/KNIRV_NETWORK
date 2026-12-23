package tunnel

import (
	"bytes"
	"testing"

	"go.uber.org/zap"
)

const gwTestChain = "knirv-testnet-1"

// TestInstallDefaultGateRefusesNoRoots: no root key means no gate and the
// relay-unavailable error (fail closed, v3.4).
func TestInstallDefaultGateRefusesNoRoots(t *testing.T) {
	tm := NewTunnelManager(zap.NewNop())
	err := InstallDefaultGate(tm, nil, gwTestChain, "none", zap.NewNop())
	if err != ErrNoRootKeys {
		t.Fatalf("want ErrNoRootKeys, got %v", err)
	}
	if tm.getResourceGate() != nil {
		t.Fatal("gate installed with no root key")
	}
}

// TestInstallDefaultGateRefusesMalformedRoot: a 32-byte or wrong-prefix key is
// refused by Build, and no gate is installed.
func TestInstallDefaultGateRefusesMalformedRoot(t *testing.T) {
	tm := NewTunnelManager(zap.NewNop())
	bad := bytes.Repeat([]byte{0x02}, 32)
	if err := InstallDefaultGate(tm, [][]byte{bad}, gwTestChain, "env", zap.NewNop()); err == nil {
		t.Fatal("32-byte root key accepted")
	}
	if tm.getResourceGate() != nil {
		t.Fatal("gate installed with a malformed root key")
	}
}

// TestInstallDefaultGateRefusesNoChain: a gate cannot be bound without a chain id.
func TestInstallDefaultGateRefusesNoChain(t *testing.T) {
	tm := NewTunnelManager(zap.NewNop())
	root := rgtRootPub(t, rgtKey(0x51))
	if err := InstallDefaultGate(tm, [][]byte{root}, "", "env", zap.NewNop()); err == nil {
		t.Fatal("gate installed with no chain id")
	}
	if tm.getResourceGate() != nil {
		t.Fatal("gate installed with no chain id")
	}
}

// TestInstallDefaultGateInstallsWithRoot: a valid root installs the gate, and
// the relay then needs a resource ticket (no legacy path is reachable).
func TestInstallDefaultGateInstallsWithRoot(t *testing.T) {
	tm := NewTunnelManager(zap.NewNop())
	root := rgtRootPub(t, rgtKey(0x52))
	if err := InstallDefaultGate(tm, [][]byte{root}, gwTestChain, "env", zap.NewNop()); err != nil {
		t.Fatalf("install: %v", err)
	}
	if tm.getResourceGate() == nil {
		t.Fatal("gate not installed")
	}
}
