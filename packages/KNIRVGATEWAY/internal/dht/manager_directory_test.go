package dht

import (
	"context"
	"net"
	"testing"
	"time"

	"github.com/libp2p/go-libp2p/core/peer"
	"github.com/libp2p/go-libp2p/core/protocol"
)

// m52aFreePort returns a TCP port that was free a moment ago. NewDHTManager listens on
// the port it is given, so each manager in these tests gets its own.
func m52aFreePort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("free port: %v", err)
	}
	defer ln.Close()
	return ln.Addr().(*net.TCPAddr).Port
}

// m52aManager builds a manager with NewDHTManager and does not Start it: the directory
// is wired at construction, so no bootstrap, registry or pubsub work is needed.
func m52aManager(t *testing.T, name string) *DHTManager {
	t.Helper()
	dm, err := NewDHTManager(&Config{
		ServiceID:       "m5-2a-" + name,
		ChainID:         m5Chain,
		NodeRole:        "Client",
		ChainP2PPort:    m52aFreePort(t),
		ChainClientOnly: true,
	})
	if err != nil {
		t.Fatalf("NewDHTManager(%s): %v", name, err)
	}
	t.Cleanup(func() { dm.Stop() })
	return dm
}

func m52aHasProtocol(dm *DHTManager, id protocol.ID) bool {
	for _, p := range dm.host.Mux().Protocols() {
		if p == id {
			return true
		}
	}
	return false
}

// A constructed manager owns a Directory bound to the manager's own host, DHT and
// chain, and its directory protocol is registered on that host.
func TestDHTManagerOwnsDirectoryBoundToItsHost(t *testing.T) {
	dm := m52aManager(t, "own")
	d := dm.Directory()
	if d == nil {
		t.Fatal("Directory() is nil for a manager built by NewDHTManager")
	}
	if d.h != dm.host || d.kad != dm.kadDHT || d.chainID != dm.chainID {
		t.Fatalf("directory is not bound to the manager's host/DHT/chain: %+v", d)
	}
	if !m52aHasProtocol(dm, DirectoryProtocolID) {
		t.Fatalf("directory protocol %s not registered on the manager's host", DirectoryProtocolID)
	}
}

// A record published on one manager's Directory is served over the real libp2p loopback
// to a second manager's Directory, verified, and not stored by the requester. The
// provider announce is replaced by a no-op: this test covers the stream handler on the
// manager host, not provider discovery (the Kademlia prefix is chain-wide since
// M5-2a(b); routing-table sharing is covered in protocol_prefix_test.go).
func TestDHTManagerDirectoryServesPublishedRecordToPeer(t *testing.T) {
	a := m52aManager(t, "a")
	b := m52aManager(t, "b")
	a.Directory().announce = func(context.Context, string) error { return nil }

	key := m5Key(t)
	id := m5OwnedID(t, key, "m52a")
	now := time.Now()
	rec, err := SignDirectoryRecord(key, m5Chain, id, []string{"/ip4/127.0.0.1/tcp/4001"}, 3, now.Add(time.Hour), m5Terms())
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := a.Directory().Publish(ctx, rec, now); err != nil {
		t.Fatalf("publish: %v", err)
	}

	info := peer.AddrInfo{ID: a.host.ID(), Addrs: a.host.Addrs()}
	got, err := b.Directory().fetch(ctx, a.host.ID(), info, id)
	if err != nil {
		t.Fatalf("fetch from the other manager: %v", err)
	}
	if got.ResourceID != id || got.Seq != 3 || got.Signature.Address != rec.Signature.Address {
		t.Fatalf("fetched record = %+v", got)
	}
	if _, err := VerifyDirectoryRecord(got, m5Chain, now); err != nil {
		t.Fatalf("fetched record does not verify: %v", err)
	}
	if _, ok := b.Directory().Local(id); ok {
		t.Fatal("the requesting manager stored the record it only fetched")
	}
}

// Stop unregisters the directory protocol. A manager that has been told to close its
// directory, or stopped, no longer answers directory requests.
func TestDHTManagerStopUnregistersDirectoryHandler(t *testing.T) {
	a := m52aManager(t, "stop-a")
	b := m52aManager(t, "stop-b")
	if !m52aHasProtocol(a, DirectoryProtocolID) {
		t.Fatal("directory protocol not registered before Stop")
	}

	a.closeDirectory()
	if m52aHasProtocol(a, DirectoryProtocolID) {
		t.Fatal("directory protocol still registered after closeDirectory")
	}
	a.closeDirectory() // idempotent

	a.Stop()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	info := peer.AddrInfo{ID: a.host.ID(), Addrs: a.host.Addrs()}
	if rec, err := b.Directory().fetch(ctx, a.host.ID(), info, "any-id"); err == nil {
		t.Fatalf("a stopped manager answered a directory request: %+v", rec)
	}
}
