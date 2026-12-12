package p2p

import (
	"fmt"

	"github.com/libp2p/go-libp2p/core/protocol"
)

// chainDHTProtocolPrefix is the Kademlia protocol prefix every node of one chain uses:
// "/KNIRVCHAIN-dht/<chainID>" (M5-2a(b), owner decision 2026-12-09 14:01). It has NO
// per-peer part, so all nodes of the chain (chain nodes and gateways) share one DHT
// routing network. KNIRVGATEWAY builds the same string (internal/dht ChainDHTProtocolPrefix):
// keep the two identical.
//
// Compatibility: a node on this prefix and a node on the old per-peer prefix
// ("/KNIRVCHAIN-dht/<chainID>/<first 8 chars of its own peer id>") share no Kademlia
// protocol and do not see each other. Update every node of a chain together; the owner
// deploys.
func chainDHTProtocolPrefix(chainID string) protocol.ID {
	return protocol.ID(fmt.Sprintf("/KNIRVCHAIN-dht/%s", chainID))
}
