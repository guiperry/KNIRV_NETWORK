package dht

import (
	"fmt"

	"github.com/libp2p/go-libp2p/core/protocol"
)

// ChainDHTProtocolPrefix is the Kademlia protocol prefix every node of one chain uses:
// "/KNIRVCHAIN-dht/<chainID>" (M5-2a(b), owner decision 2026-12-09 14:01). It is shared
// by all gateways of the chain and carries NO per-peer part, so their DHTs form one
// routing network and Directory provider lookups can find peers on other gateways.
//
// Compatibility: this is a protocol id. A node on this prefix and a node on the old
// per-peer prefix ("/KNIRVCHAIN-dht/<chainID>/<first 8 chars of its own peer id>")
// share no Kademlia protocol, so they do not enter each other's routing tables. Every
// gateway of a chain must be updated together; the owner deploys. KNIRVCHAIN's p2p
// discovery manager builds the same string (internal/p2p/dht_prefix.go): keep the two
// identical.
func ChainDHTProtocolPrefix(chainID string) protocol.ID {
	return protocol.ID(fmt.Sprintf("/KNIRVCHAIN-dht/%s", chainID))
}
