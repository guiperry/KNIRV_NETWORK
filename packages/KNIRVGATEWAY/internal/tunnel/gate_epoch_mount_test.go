package tunnel

import (
	"errors"
	"testing"

	"go.uber.org/zap"
)

// T-822 (T-222 E4-H1) tests: InstallGateWithEpochSource mounts the epoch source
// with the gate, and fails closed on a configuration error (author t2f, tests
// t2j).

// No head_network_id: no epoch source, no error, and the gate is installed as
// before E4 (the floor stays the configured MinRootEpoch).
func TestInstallGateWithEpochSourceNoHeadNetworkInstallsGate(t *testing.T) {
	tm := NewTunnelManager(zap.NewNop())
	root := rgtRootPub(t, rgtKey(0x61))
	es, err := InstallGateWithEpochSource(tm, [][]byte{root}, gwTestChain, "env", nil, "", nil, nil, zap.NewNop())
	if err != nil {
		t.Fatalf("install: %v", err)
	}
	if es != nil {
		t.Fatal("epoch source built without head_network_id")
	}
	if tm.getResourceGate() == nil {
		t.Fatal("gate not installed")
	}
}

// A nil tunnel manager is refused with an error, not a panic.
func TestInstallGateWithEpochSourceRefusesNilManager(t *testing.T) {
	root := rgtRootPub(t, rgtKey(0x62))
	if _, err := InstallGateWithEpochSource(nil, [][]byte{root}, gwTestChain, "env", nil, "", nil, nil, zap.NewNop()); err == nil {
		t.Fatal("nil tunnel manager accepted")
	}
}

// No root key: ErrNoRootKeys, and nothing is installed (fail closed, v3.4).
func TestInstallGateWithEpochSourceNoRootsFailsClosed(t *testing.T) {
	tm := NewTunnelManager(zap.NewNop())
	_, err := InstallGateWithEpochSource(tm, nil, gwTestChain, "none", nil, "", nil, nil, zap.NewNop())
	if err != ErrNoRootKeys {
		t.Fatalf("want ErrNoRootKeys, got %v", err)
	}
	if tm.getResourceGate() != nil {
		t.Fatal("gate installed with no root key")
	}
}

// head_network_id set but no head source supplied: the epoch source cannot be
// built, so the call returns ErrEpochSourceWiring and installs NO gate. The
// floor must not be left at an unverified value.
func TestInstallGateWithEpochSourceConfigErrorFailsClosed(t *testing.T) {
	tm := NewTunnelManager(zap.NewNop())
	root := rgtRootPub(t, rgtKey(0x63))
	gc := &GateConfig{HeadNetworkID: "net-1"}
	_, err := InstallGateWithEpochSource(tm, [][]byte{root}, gwTestChain, "env", gc, "", nil, nil, zap.NewNop())
	if !errors.Is(err, ErrEpochSourceWiring) {
		t.Fatalf("want ErrEpochSourceWiring, got %v", err)
	}
	if tm.getResourceGate() != nil {
		t.Fatal("gate installed despite epoch source config error")
	}
}

// A malformed oracle head URL is a configuration error: wrapped as
// ErrEpochSourceWiring, and no gate is installed.
func TestInstallGateWithEpochSourceBadHeadURLFailsClosed(t *testing.T) {
	tm := NewTunnelManager(zap.NewNop())
	root := rgtRootPub(t, rgtKey(0x64))
	gc := &GateConfig{HeadNetworkID: "net-1", OracleHeadURLs: []string{"ftp://head.example"}}
	_, err := InstallGateWithEpochSource(tm, [][]byte{root}, gwTestChain, "env", gc, "", nil, nil, zap.NewNop())
	if !errors.Is(err, ErrEpochSourceWiring) {
		t.Fatalf("want ErrEpochSourceWiring, got %v", err)
	}
	if tm.getResourceGate() != nil {
		t.Fatal("gate installed with a malformed head URL")
	}
}

// head_network_id plus a local Oracle socket: the epoch source is built and
// returned for the caller to Run, and the gate is installed. Run is not called.
func TestInstallGateWithEpochSourceMountsSourceWhenConfigured(t *testing.T) {
	tm := NewTunnelManager(zap.NewNop())
	root := rgtRootPub(t, rgtKey(0x65))
	gc := &GateConfig{HeadNetworkID: "net-1"}
	es, err := InstallGateWithEpochSource(tm, [][]byte{root}, gwTestChain, "env", gc, "/nonexistent/oracle.sock", nil, nil, zap.NewNop())
	if err != nil {
		t.Fatalf("install: %v", err)
	}
	if es == nil {
		t.Fatal("epoch source not built despite head_network_id and a socket")
	}
	if tm.getResourceGate() == nil {
		t.Fatal("gate not installed")
	}
}
