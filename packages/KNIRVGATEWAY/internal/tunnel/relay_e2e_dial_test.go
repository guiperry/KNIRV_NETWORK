package tunnel

import (
	"context"
	"net"
	"time"

	"github.com/guiperry/knirv-sdk-go/relay"
	"github.com/guiperry/knirv-sdk-go/signing"
)

// T-232 E1 (library level): the ONE seam to the SDK relay client (I2, T-318).
//
// Every E1 test dials the gateway through e2eDial and nothing else, so when I2's
// final signature differs from the contract below, this file is the only one that
// changes. The contract assumed here is design v3.3-1 (I2 row):
//
//	relay.Dial(ctx, addr, targetPeerID, ticketFn, opts...) (net.Conn, error)
//
// where ticketFn(ctx, holderPubKeyHex, targetPeerID) returns the root-signed
// ticket for the per-session holder key Dial made in memory, and Dial writes the
// first relay line {targetPeerId, resourceAuth{ticket, connectionId, holderProof}}.
// It never writes a gatewayChallengeTicket field.

// e2eTicketFn is what the CLI's I1 client is in production: it receives the
// holder key the client made for this session and returns a ticket naming it.
type e2eTicketFn func(ctx context.Context, holderPubKeyHex, targetPeerID string) (signing.ResourceTicketRecord, error)

func e2eDial(ctx context.Context, addr, target string, fn e2eTicketFn) (net.Conn, error) {
	dctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	return relay.Dial(dctx, addr, target, relay.TicketFunc(fn), relay.WithChainID(rgtChain))
}
