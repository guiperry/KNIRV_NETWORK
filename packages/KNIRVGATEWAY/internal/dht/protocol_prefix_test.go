package dht

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/libp2p/go-libp2p/core/peer"
)

// The prefix is exactly /KNIRVCHAIN-dht/<chainID>: no peer-id segment.
func TestChainDHTProtocolPrefixIsChainWide(t *testing.T) {
	got := string(ChainDHTProtocolPrefix("knirv-testnet-1"))
	if got != "/KNIRVCHAIN-dht/knirv-testnet-1" {
		t.Fatalf("prefix = %q", got)
	}
	if strings.Count(got, "/") != 2 {
		t.Fatalf("prefix %q has a segment after the chain id", got)
	}
	if ChainDHTProtocolPrefix("a") == ChainDHTProtocolPrefix("b") {
		t.Fatal("different chains must not share a prefix")
	}
}

func m52abManager(t *testing.T, name, chain string) *DHTManager {
	t.Helper()
	dm, err := NewDHTManager(&Config{
		ServiceID:       "m5-2ab-" + name,
		ChainID:         chain,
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

func m52abConnect(t *testing.T, from, to *DHTManager) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if err := from.host.Connect(ctx, peer.AddrInfo{ID: to.host.ID(), Addrs: to.host.Addrs()}); err != nil {
		t.Fatalf("connect: %v", err)
	}
}

func m52abInTable(dm *DHTManager, id peer.ID) bool {
	return dm.kadDHT.RoutingTable().Find(id) != ""
}

// Two managers of the SAME chain share the Kademlia protocol: after a connection each
// is in the other's routing table. (With the old per-peer prefix neither was.)
func TestManagersOfOneChainEnterEachOthersRoutingTable(t *testing.T) {
	a := m52abManager(t, "a", m5Chain)
	b := m52abManager(t, "b", m5Chain)
	m52abConnect(t, a, b)
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		if m52abInTable(a, b.host.ID()) && m52abInTable(b, a.host.ID()) {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("same-chain managers did not enter each other's routing table (a has b: %v, b has a: %v)",
		m52abInTable(a, b.host.ID()), m52abInTable(b, a.host.ID()))
}

// A manager of ANOTHER chain does not share the protocol, so it never enters the
// routing table of a manager of this chain.
func TestManagersOfDifferentChainsStayOutOfEachOthersRoutingTable(t *testing.T) {
	a := m52abManager(t, "a", m5Chain)
	o := m52abManager(t, "other", m5Chain+"-other")
	m52abConnect(t, a, o)
	time.Sleep(3 * time.Second)
	if m52abInTable(a, o.host.ID()) || m52abInTable(o, a.host.ID()) {
		t.Fatal("managers of different chains must not share a routing table")
	}
}
