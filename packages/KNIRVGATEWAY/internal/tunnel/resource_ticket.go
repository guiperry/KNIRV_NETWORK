package tunnel

// Gateway-side recheck of resource tickets (M3 / Q384). The gateway verifies a root
// (or promoted bootnode) signature locally against its trusted root keys. It makes
// no Proctor lookup. The ticket is bound to one connection: the signed
// connection_id must equal the connection the request arrives on. Single use is
// enforced here, keyed by ticket id until the ticket expires. This gate is separate from the M0 relay GatewayChallengeTicket
// (ed25519, relay admission only) and does not replace it.
//
// Holder proof of possession (M3_TICKET_POP, Q382: gateway challenge, single use).
// A ticket that names a holder key (holder_pubkey, hex compressed secp256k1) is
// admitted only with a holder proof: the holder's SDK canonical envelope over
// (ticket_id, connection_id, nonce), where the nonce is the gateway's challenge.
// The proof is checked before the ticket is marked used, so a refused ticket is
// not burned. A ticket with an empty holder_pubkey keeps the original behaviour:
// signature, scope, connection binding and single use, with no holder proof.

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"sync"
	"time"

	"github.com/guiperry/knirv-sdk-go/signing"
)

// holderProofPurpose labels a holder proof-of-possession envelope. It is signed
// under the SDK chain domain through the canonical envelope. The label is new and
// needs owner confirmation, like stemgrant's "stem-grant".
const holderProofPurpose = "resource-ticket-holder"

// holderProofLifetime bounds how long a holder proof verifies from its issue time.
const holderProofLifetime = 5 * time.Minute

var (
	// ErrResourceTicketReused is returned when a ticket id was already admitted.
	ErrResourceTicketReused = errors.New("resource ticket already used")
	// ErrResourceTicketScope is returned when the ticket does not cover the requested resource, action or audience.
	ErrResourceTicketScope = errors.New("resource ticket does not cover this resource, action or audience")
	// ErrResourceTicketConnection is returned when the ticket is not bound to the
	// connection it is presented on: the ticket names another connection, the ticket
	// names no connection, or the caller supplied no connection id (fail closed).
	ErrResourceTicketConnection = errors.New("resource ticket is not bound to this connection")
	// ErrResourceTicketNoRoots is returned when the gate is built with no trusted roots (fail closed).
	ErrResourceTicketNoRoots = errors.New("resource ticket gate has no trusted root keys (fail closed)")
	// ErrResourceTicketHolderKey is returned when the ticket's holder_pubkey is not a
	// compressed secp256k1 key (33 bytes, prefix 0x02 or 0x03). Fail closed.
	ErrResourceTicketHolderKey = errors.New("resource ticket holder key is not a compressed secp256k1 key (fail closed)")
	// ErrResourceTicketHolderProof is returned when the ticket names a holder key and
	// no holder proof was presented, or the proof does not verify over this ticket,
	// connection and nonce.
	ErrResourceTicketHolderProof = errors.New("resource ticket requires a valid holder proof of possession")
	// ErrResourceTicketHolderKeyMismatch is returned when the holder proof is signed
	// by a key other than the ticket's holder_pubkey.
	ErrResourceTicketHolderKeyMismatch = errors.New("holder proof is not signed by the ticket's holder key")
)

// ResourceTicketGate admits resource tickets. Safe for concurrent use.
type ResourceTicketGate struct {
	chainID string
	roots   [][]byte

	mu       sync.Mutex
	minEpoch uint64
	used     map[string]int64 // ticket id -> expires_at (unix); pruned on each admit
}

// HolderProof is the holder's answer to a gateway challenge. Nonce is the challenge
// the gateway issued; Signed is the holder's SDK canonical envelope over
// HolderProofPayload(ticket_id, connection_id, Nonce).
type HolderProof struct {
	Nonce  string
	Signed signing.SignedMessage
}

// holderClaim is the fixed-field payload a holder signs. Field order is fixed by
// the struct, so signer and verifier derive identical bytes.
type holderClaim struct {
	TicketID     string `json:"ticket_id"`
	ConnectionID string `json:"connection_id"`
	Nonce        string `json:"nonce"`
}

// HolderProofPayload returns the canonical bytes a holder signs for a ticket,
// connection and gateway nonce.
func HolderProofPayload(ticketID, connectionID, nonce string) ([]byte, error) {
	return json.Marshal(holderClaim{TicketID: ticketID, ConnectionID: connectionID, Nonce: nonce})
}

// SignHolderProof is the holder's side of the challenge. It signs (ticket_id,
// connection_id, nonce) with the holder's secp256k1 key through the SDK canonical
// envelope. The gateway supplies nonce (its challenge).
func SignHolderProof(holderPriv []byte, chainID, ticketID, connectionID, nonce string, now time.Time) (HolderProof, error) {
	payload, err := HolderProofPayload(ticketID, connectionID, nonce)
	if err != nil {
		return HolderProof{}, err
	}
	env := signing.MessageEnvelope{
		SchemaVersion: signing.MessageSchemaVersion,
		Domain:        signing.ChainDomain,
		Purpose:       holderProofPurpose,
		ChainID:       chainID,
		Nonce:         nonce,
		IssuedAtUnix:  now.Unix(),
		ExpiresAtUnix: now.Add(holderProofLifetime).Unix(),
		Payload:       payload,
	}
	signed, err := signing.SignMessage(holderPriv, env)
	if err != nil {
		return HolderProof{}, err
	}
	return HolderProof{Nonce: nonce, Signed: signed}, nil
}

// NewResourceTicketGate builds a gate that trusts the given compressed secp256k1
// root public keys (the root key and any promoted-bootnode keys). It fails closed
// when no roots are supplied.
func NewResourceTicketGate(chainID string, trustedRoots [][]byte, minRootEpoch uint64) (*ResourceTicketGate, error) {
	if len(trustedRoots) == 0 {
		return nil, ErrResourceTicketNoRoots
	}
	roots := make([][]byte, 0, len(trustedRoots))
	for _, r := range trustedRoots {
		if len(r) > 0 {
			roots = append(roots, append([]byte(nil), r...))
		}
	}
	if len(roots) == 0 {
		return nil, ErrResourceTicketNoRoots
	}
	return &ResourceTicketGate{
		chainID:  chainID,
		roots:    roots,
		minEpoch: minRootEpoch,
		used:     make(map[string]int64),
	}, nil
}

// SetMinRootEpoch raises the accepted root-epoch floor after a root rotation.
// Tickets below the floor are refused from then on.
func (g *ResourceTicketGate) SetMinRootEpoch(epoch uint64) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if epoch > g.minEpoch {
		g.minEpoch = epoch
	}
}

// Admit checks a presented ticket record for one request. The request names the
// resource URI, the action, the audience, the id of the connection the ticket was
// presented on, and the holder proof (nil when the caller holds none). Checks, in
// order: signature and window (via signing.VerifyResourceTicket), scope match,
// connection binding, holder proof, then single use. connection_id is part of the
// signed payload, so a holder cannot rebind a ticket. The binding fails closed: an
// empty connection argument or a ticket with no connection_id is refused. A ticket
// is recorded as used only after every check passes, so a refused ticket is not
// burned by a malformed, out-of-scope, wrong-connection or unproven attempt.
//
// A ticket with an empty holder_pubkey ignores proof (original behaviour). A ticket
// with a holder_pubkey requires a proof signed by that key over this ticket,
// connection and nonce.
func (g *ResourceTicketGate) Admit(rec signing.ResourceTicketRecord, resource, action, audience, connection string, now time.Time, proof *HolderProof) error {
	g.mu.Lock()
	floor := g.minEpoch
	g.mu.Unlock()

	if err := signing.VerifyResourceTicket(rec, g.roots, g.chainID, floor, now); err != nil {
		return err
	}
	t := rec.Ticket
	if t.Resource != resource || t.Action != action || t.Audience != audience {
		return ErrResourceTicketScope
	}
	if connection == "" || t.ConnectionID == "" || t.ConnectionID != connection {
		return ErrResourceTicketConnection
	}
	if err := checkHolderProof(t, g.chainID, connection, proof, now); err != nil {
		return err
	}

	g.mu.Lock()
	defer g.mu.Unlock()
	nowUnix := now.Unix()
	for id, exp := range g.used {
		if exp <= nowUnix {
			delete(g.used, id)
		}
	}
	if _, seen := g.used[t.TicketID]; seen {
		return ErrResourceTicketReused
	}
	g.used[t.TicketID] = t.ExpiresAtUnix
	return nil
}

// checkHolderProof verifies the holder proof of possession when the ticket names a
// holder key. It returns nil without checking anything when the ticket has no
// holder key. Fail closed: a malformed holder key, a missing proof, a proof from
// another key, or a proof over another ticket, connection or nonce is refused.
func checkHolderProof(t signing.ResourceTicket, chainID, connection string, proof *HolderProof, now time.Time) error {
	if t.HolderPubKey == "" {
		return nil
	}
	pinned, err := parseHolderKey(t.HolderPubKey)
	if err != nil {
		return err
	}
	if proof == nil || proof.Nonce == "" {
		return ErrResourceTicketHolderProof
	}
	if !bytes.Equal(proof.Signed.PublicKey, pinned) {
		return ErrResourceTicketHolderKeyMismatch
	}
	payload, err := HolderProofPayload(t.TicketID, connection, proof.Nonce)
	if err != nil {
		return ErrResourceTicketHolderProof
	}
	if err := signing.VerifyMessagePayload(proof.Signed, signing.ChainDomain, holderProofPurpose, chainID, payload, now); err != nil {
		return ErrResourceTicketHolderProof
	}
	return nil
}

// parseHolderKey decodes a hex compressed secp256k1 public key (33 bytes, prefix
// 0x02 or 0x03). Anything else is refused.
func parseHolderKey(encoded string) ([]byte, error) {
	raw, err := hex.DecodeString(encoded)
	if err != nil || len(raw) != 33 || (raw[0] != 0x02 && raw[0] != 0x03) {
		return nil, ErrResourceTicketHolderKey
	}
	return raw, nil
}
