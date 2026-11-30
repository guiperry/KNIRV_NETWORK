package launcher

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestIPFSConfigArgsSwarmLoopbackNoRelay drives startIPFS against a synthetic stub ipfs
// binary that only appends its argv to a log and exits. Nothing real is started. The test
// asserts the swarm is pinned to loopback off 4001 with the relay transport disabled
// (audit row 18), and that no argument binds a public or 4001 swarm address.
func TestIPFSConfigArgsSwarmLoopbackNoRelay(t *testing.T) {
	dir := t.TempDir()
	logPath := filepath.Join(dir, "ipfs-calls.log")
	bin := filepath.Join(dir, "fake-ipfs")
	script := "#!/bin/sh\nprintf '%s\\n' \"$*\" >> '" + logPath + "'\nexit 0\n"
	if err := os.WriteFile(bin, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("KNIRV_APP_DATA_DIR", filepath.Join(dir, "appdata"))
	t.Setenv("IPFS_BINARY_PATH", bin)
	// No config file in IPFS_PATH, so the stub also receives the init call.
	t.Setenv("IPFS_PATH", filepath.Join(dir, "ipfs"))

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	app := &ServerApp{}
	if err := app.startIPFS(ctx); err != nil {
		t.Fatalf("startIPFS: %v", err)
	}

	// The stub daemon exits at once; wait until its "daemon" call has been logged.
	var raw []byte
	deadline := time.Now().Add(5 * time.Second)
	for {
		raw, _ = os.ReadFile(logPath)
		if strings.Contains(string(raw), "daemon") || time.Now().After(deadline) {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	calls := strings.Split(strings.TrimSpace(string(raw)), "\n")

	wantSwarm := "config --json Addresses.Swarm " + ipfsSwarmAddressesJSON
	wantRelay := "config --bool Swarm.Transports.Network.Relay false"
	var sawSwarm, sawRelay bool
	for _, c := range calls {
		if c == wantSwarm {
			sawSwarm = true
		}
		if c == wantRelay {
			sawRelay = true
		}
		for _, bad := range []string{"0.0.0.0", "[::]", "/ip6/", "/tcp/4001", "/udp/4001", "/ip4/127.0.0.1/tcp/4001"} {
			if strings.Contains(c, bad) {
				t.Errorf("ipfs call %q contains forbidden public or 4001 bind %q", c, bad)
			}
		}
	}
	if !sawSwarm {
		t.Errorf("missing swarm loopback config call %q in calls:\n%s", wantSwarm, raw)
	}
	if !sawRelay {
		t.Errorf("missing relay-off config call %q in calls:\n%s", wantRelay, raw)
	}
	if !strings.Contains(ipfsSwarmAddressesJSON, "/ip4/127.0.0.1/tcp/4101") ||
		!strings.Contains(ipfsSwarmAddressesJSON, "/ip4/127.0.0.1/udp/4101/quic-v1") {
		t.Errorf("swarm addresses %s are not the loopback 4101 pair", ipfsSwarmAddressesJSON)
	}
}
