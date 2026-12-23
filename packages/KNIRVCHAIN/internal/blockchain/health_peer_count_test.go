package blockchain

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"KNIRVCHAIN/internal/p2p"

	"github.com/libp2p/go-libp2p"
	"github.com/libp2p/go-libp2p/core/host"
)

// hostDiscovery is a discovery stub that exposes a libp2p host, as the real
// DiscoveryManager does. Other methods panic through the nil embedded interface.
type hostDiscovery struct {
	p2p.DiscoveryService
	h host.Host
}

func (d hostDiscovery) GetHost() host.Host { return d.h }

// healthPeerCount calls /health on bcs and returns the peer_count field.
func healthPeerCount(t *testing.T, bcs *BlockchainServer) int {
	t.Helper()
	rec := httptest.NewRecorder()
	bcs.handleHealth(rec, httptest.NewRequest(http.MethodGet, "/health", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("health status %d", rec.Code)
	}
	var body struct {
		PeerCount *int `json:"peer_count"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode health: %v (%s)", err, rec.Body.String())
	}
	if body.PeerCount == nil {
		t.Fatalf("peer_count missing from /health: %s", rec.Body.String())
	}
	return *body.PeerCount
}

func TestHealthPeerCountWithoutDiscovery(t *testing.T) {
	captureLog(t)
	bcs := &BlockchainServer{port: 8082}
	if got := healthPeerCount(t, bcs); got != 0 {
		t.Fatalf("peer_count with no discovery manager = %d, want 0", got)
	}
}

func TestHealthPeerCountWithNilHost(t *testing.T) {
	captureLog(t)
	bcs := &BlockchainServer{port: 8082, discoveryManager: hostDiscovery{h: nil}}
	if got := healthPeerCount(t, bcs); got != 0 {
		t.Fatalf("peer_count with nil host = %d, want 0", got)
	}
}

func TestHealthPeerCountCountsConnectedPeers(t *testing.T) {
	captureLog(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	newHost := func() host.Host {
		h, err := libp2p.New(libp2p.ListenAddrStrings("/ip4/127.0.0.1/tcp/0"))
		if err != nil {
			t.Fatalf("libp2p.New: %v", err)
		}
		t.Cleanup(func() { _ = h.Close() })
		return h
	}
	a := newHost()
	b := newHost()

	if got := healthPeerCount(t, &BlockchainServer{discoveryManager: hostDiscovery{h: a}}); got != 0 {
		t.Fatalf("peer_count before connect = %d, want 0", got)
	}
	if err := b.Connect(ctx, a.Peerstore().PeerInfo(a.ID())); err != nil {
		t.Fatalf("connect: %v", err)
	}
	if got := healthPeerCount(t, &BlockchainServer{discoveryManager: hostDiscovery{h: a}}); got != 1 {
		t.Fatalf("peer_count after connect = %d, want 1", got)
	}
}
