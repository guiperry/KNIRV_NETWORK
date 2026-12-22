package token

// T-232 I1a: a relay ticket minted from two SDK signatures, with no internal
// token (design v3.4-2, owner OQ-47 = B).
//
//	(A) payer: the Cortex signs a relay-ticket-request (domain knirv.cortex),
//	    naming the Connection, the holder key, the resource, the audience and
//	    the most it may spend (E1). Its signer must be the hold's payer (E2).
//	(B) node:  a node key signs a spend-ticket-attest (domain knirv.oracle)
//	    binding the sha256 of (A)'s envelope, the hold and the same values. Its
//	    signer must be the root key, an enrolled boot node (OQ-47 B), or an
//	    active governance validator.
//
// Both nonces are consumed durably (E3) before the ticket leaves the Oracle.
// The ticket is signed by the root signer through IssueSpendTicketBig, so this
// adds no second signing path.

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"strings"
	"time"

	knirvsigning "github.com/guiperry/knirv-sdk-go/signing"
	"github.com/knirvcorp/knirvoracle/internal/oracle/types"
)

// Labels of the doubly signed relay-ticket request. The resource, action and
// audience are the relay scope confirmed by the owner (OQ-37).
const (
	PurposeRelayTicketRequest = "relay-ticket-request"
	PurposeSpendTicketAttest  = "spend-ticket-attest"
	RelayTicketResource       = "knirv://gateway/tunnel/relay"
	RelayTicketAction         = "open"
	RelayTicketAudience       = "gateway"

	// RelayRequestMaxWindow caps the payer message's lifetime.
	RelayRequestMaxWindow = 300 * time.Second
	// RelayAttestMaxWindow caps the node attestation's lifetime.
	RelayAttestMaxWindow = 120 * time.Second
	// relayTicketMaxUses: one ticket opens one relay tunnel.
	relayTicketMaxUses = 1
)

var (
	// ErrRelayTicketMessage: a message is malformed, has the wrong domain or
	// purpose, a bad signature, or is outside or above its window.
	ErrRelayTicketMessage = errors.New("relay ticket: signed message refused")
	// ErrRelayTicketBinding: the attestation does not bind the payer message or
	// disagrees with it on a value, or the payer nonce is not bound to the
	// Connection.
	ErrRelayTicketBinding = errors.New("relay ticket: attestation does not match the payer request")
	// ErrRelayTicketAttester: the attestation signer may not attest.
	ErrRelayTicketAttester = errors.New("relay ticket: attester is not the root, an enrolled boot node or an active validator")
	// ErrRelayTicketPayer: the payer signer is not the hold's payer.
	ErrRelayTicketPayer = errors.New("relay ticket: payer is not the hold's payer")
	// ErrRelayTicketScope: the request names another resource or audience.
	ErrRelayTicketScope = errors.New("relay ticket: resource or audience is not the relay scope")
)

// RelayTicketRequest is the payload of (A), the payer's signed request.
type RelayTicketRequest struct {
	ConnectionID  string `json:"connection_id"`
	StemID        string `json:"stem_id"`
	HolderPubKey  string `json:"holder_pubkey"`
	TargetPeerID  string `json:"target_peer_id"`
	Resource      string `json:"resource"`
	Audience      string `json:"audience"`
	MaxSpend      string `json:"max_spend"`
	IssuedAtUnix  int64  `json:"issued_at_unix"`
	ExpiresAtUnix int64  `json:"expires_at_unix"`
}

// SpendTicketAttest is the payload of (B), the node's attestation.
type SpendTicketAttest struct {
	PayerMessageSHA256 string `json:"payer_message_sha256"`
	HoldID             string `json:"hold_id"`
	ConnectionID       string `json:"connection_id"`
	HolderPubKey       string `json:"holder_pubkey"`
	Resource           string `json:"resource"`
	Audience           string `json:"audience"`
	MaxSpend           string `json:"max_spend"`
}

// AttesterPolicy decides whether a knirv address may attest. Build it with
// NewAttesterPolicy; a nil policy refuses everyone.
type AttesterPolicy func(address string) bool

// NewAttesterPolicy allows the root signer's address, every enrolled boot node
// of n (OQ-47 B) and, when activeValidator is set, every active governance
// validator. An empty root address allows no root.
//
// T-354 r2 (n2): a revoked address is refused on EVERY path, the enrolled
// boot-node path and the active-validator path alike. Revoking a validator's
// address therefore also blocks its validator attestation. The revoked check
// here makes the policy itself authoritative; the issuance check is a second
// guard, not the only one.
func (n *NRN) NewAttesterPolicy(rootAddress string, activeValidator func(types.Address) bool) AttesterPolicy {
	return func(address string) bool {
		if address == "" {
			return false
		}
		if n.IsRevokedBootnodeAttester(address) {
			return false
		}
		if rootAddress != "" && address == rootAddress {
			return true
		}
		if n.IsBootnodeAttester(address) {
			return true
		}
		if activeValidator != nil {
			if a, err := types.AddressFromString(address); err == nil && activeValidator(a) {
				return true
			}
		}
		return false
	}
}

// verifiedMessage checks one signed message: domain, purpose, chain, signature,
// window (now inside, length at most maxWindow) and a non-empty nonce. It
// returns the parsed envelope and the signer's knirv address.
func verifiedMessage(m knirvsigning.SignedMessage, domain, purpose, chainID string, maxWindow time.Duration, now time.Time) (knirvsigning.ParsedMessageEnvelope, string, error) {
	var none knirvsigning.ParsedMessageEnvelope
	env, err := knirvsigning.ParseMessageEnvelope(m.Envelope)
	if err != nil {
		return none, "", fmt.Errorf("%w: %s: %v", ErrRelayTicketMessage, purpose, err)
	}
	if env.Domain != domain || env.Purpose != purpose {
		return none, "", fmt.Errorf("%w: %s: domain/purpose %s/%s", ErrRelayTicketMessage, purpose, env.Domain, env.Purpose)
	}
	if env.Nonce == "" {
		return none, "", fmt.Errorf("%w: %s: empty nonce", ErrRelayTicketMessage, purpose)
	}
	if env.ExpiresAtUnix <= env.IssuedAtUnix || time.Duration(env.ExpiresAtUnix-env.IssuedAtUnix)*time.Second > maxWindow {
		return none, "", fmt.Errorf("%w: %s: window above %s", ErrRelayTicketMessage, purpose, maxWindow)
	}
	if err := knirvsigning.VerifyMessage(m, domain, purpose, chainID, env.Nonce, now); err != nil {
		return none, "", fmt.Errorf("%w: %s: %v", ErrRelayTicketMessage, purpose, err)
	}
	addr, err := knirvsigning.Address(m.PublicKey, knirvsigning.DefaultAddressPrefix)
	if err != nil {
		return none, "", fmt.Errorf("%w: %s: signer key: %v", ErrRelayTicketMessage, purpose, err)
	}
	return env, addr, nil
}

// strictJSON decodes exactly one JSON object with no unknown fields.
func strictJSON(raw []byte, v any) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return err
	}
	if dec.More() {
		return errors.New("trailing data")
	}
	return nil
}

// IssueRelayTicketSigned checks the payer request (A) and the node attestation
// (B), then signs a relay ticket against the attested hold with signer and
// consumes both nonces. Order, failing closed:
//
//  1. (A) verifies under knirv.cortex/relay-ticket-request, window <= 300 s;
//  2. its payload decodes strictly, names the relay scope, a positive
//     max_spend, and its nonce is bound to its Connection ("rt:<conn>:");
//  3. (B) verifies under knirv.oracle/spend-ticket-attest, window <= 120 s;
//  4. (B) binds sha256 of (A)'s envelope and repeats (A)'s values exactly;
//  5. (B)'s signer passes mayAttest;
//  6. (A)'s signer is the hold's payer;
//  7. the ticket is issued (hold open, Connection match, max spend within the
//     remainder, hold expiry: IssueSpendTicketBig);
//  8. both nonces are consumed in one ledger record. If that fails the ticket
//     is dropped and never returned.
func (n *NRN) IssueRelayTicketSigned(ctx context.Context, signer knirvsigning.RemoteSigner, chainID string, rootEpoch uint64, payer, attest knirvsigning.SignedMessage, mayAttest AttesterPolicy, now time.Time) (knirvsigning.ResourceTicketRecord, error) {
	var none knirvsigning.ResourceTicketRecord

	payEnv, payerAddr, err := verifiedMessage(payer, knirvsigning.CortexDomain, PurposeRelayTicketRequest, chainID, RelayRequestMaxWindow, now)
	if err != nil {
		return none, err
	}
	var req RelayTicketRequest
	if err := strictJSON(payEnv.Payload, &req); err != nil {
		return none, fmt.Errorf("%w: request payload: %v", ErrRelayTicketMessage, err)
	}
	if req.ConnectionID == "" || req.HolderPubKey == "" {
		return none, fmt.Errorf("%w: request needs connection_id and holder_pubkey", ErrRelayTicketMessage)
	}
	if req.Resource != RelayTicketResource || req.Audience != RelayTicketAudience {
		return none, fmt.Errorf("%w: %q/%q", ErrRelayTicketScope, req.Resource, req.Audience)
	}
	maxSpend, ok := new(big.Int).SetString(req.MaxSpend, 10)
	if !ok || maxSpend.Sign() <= 0 {
		return none, fmt.Errorf("%w: max_spend must be a positive decimal", ErrRelayTicketMessage)
	}
	if !strings.HasPrefix(payEnv.Nonce, "rt:"+req.ConnectionID+":") {
		return none, fmt.Errorf("%w: payer nonce is not bound to connection %q", ErrRelayTicketBinding, req.ConnectionID)
	}

	attEnv, attesterAddr, err := verifiedMessage(attest, knirvsigning.OracleDomain, PurposeSpendTicketAttest, chainID, RelayAttestMaxWindow, now)
	if err != nil {
		return none, err
	}
	var att SpendTicketAttest
	if err := strictJSON(attEnv.Payload, &att); err != nil {
		return none, fmt.Errorf("%w: attestation payload: %v", ErrRelayTicketMessage, err)
	}
	digest := sha256.Sum256(payer.Envelope)
	if att.PayerMessageSHA256 != hex.EncodeToString(digest[:]) {
		return none, fmt.Errorf("%w: payer_message_sha256", ErrRelayTicketBinding)
	}
	if att.ConnectionID != req.ConnectionID || att.HolderPubKey != req.HolderPubKey ||
		att.Resource != req.Resource || att.Audience != req.Audience || att.MaxSpend != req.MaxSpend {
		return none, fmt.Errorf("%w: values differ", ErrRelayTicketBinding)
	}
	if att.HoldID == "" {
		return none, fmt.Errorf("%w: attestation names no hold", ErrRelayTicketBinding)
	}

	// T-354: a revoked boot node is refused with its own reason, before the
	// policy, on every check (the revoked set is read live, never cached).
	if n.IsRevokedBootnodeAttester(attesterAddr) {
		return none, fmt.Errorf("%w: %w: %s", ErrRelayTicketAttester, ErrAttesterRevoked, attesterAddr)
	}
	if mayAttest == nil || !mayAttest(attesterAddr) {
		return none, fmt.Errorf("%w: %s", ErrRelayTicketAttester, attesterAddr)
	}

	hold, err := n.GetSpendHold(att.HoldID)
	if err != nil {
		return none, err
	}
	if hold.Operator.String() != payerAddr {
		return none, fmt.Errorf("%w: %s", ErrRelayTicketPayer, payerAddr)
	}

	digestHex := hex.EncodeToString(digest[:])
	ticket := knirvsigning.ResourceTicket{
		TicketID:     "rt-" + digestHex[:32],
		Resource:     RelayTicketResource,
		Action:       RelayTicketAction,
		ConnectionID: req.ConnectionID,
		HolderPubKey: req.HolderPubKey,
		Audience:     RelayTicketAudience,
		MaxUses:      relayTicketMaxUses,
	}
	keys := []string{
		PurposeRelayTicketRequest + "|" + payerAddr + "|" + payEnv.Nonce,
		PurposeSpendTicketAttest + "|" + attesterAddr + "|" + attEnv.Nonce,
	}
	// A consumed pair is refused before any ticket is indexed or signed. The ticket id
	// is derived from the payer message, so a replay would otherwise hit the id check
	// first and return ErrSpendTicketIDUsed. consumeSignedNonces re-checks under the lock.
	if err := n.checkSignedNoncesFree(keys, now); err != nil {
		return none, err
	}
	rec, err := n.IssueSpendTicketBig(ctx, signer, chainID, rootEpoch, att.HoldID, ticket, maxSpend, now, knirvsigning.MaxResourceTicketLifetime)
	if err != nil {
		return none, err
	}

	expires := payEnv.ExpiresAtUnix
	if attEnv.ExpiresAtUnix > expires {
		expires = attEnv.ExpiresAtUnix
	}
	// T-354 r2 (n1): the final revocation check runs under the same lock as the
	// nonce record. A revoke that landed while the ticket was being signed refuses
	// here, the nonces are not consumed and the ticket is never returned.
	if err := n.consumeSignedNonces(keys, time.Unix(expires, 0), now, attesterAddr); err != nil {
		return none, err
	}
	return rec, nil
}

// checkSignedNoncesFree refuses a request whose nonce window is still consumed.
// It reads under the read lock and mutates nothing.
func (n *NRN) checkSignedNoncesFree(keys []string, now time.Time) error {
	n.mu.RLock()
	defer n.mu.RUnlock()
	nowUnix := uint64(now.Unix())
	for _, k := range keys {
		if exp, used := n.signedNonces[k]; used && exp >= nowUnix {
			return fmt.Errorf("%w: %s", ErrSignedNonceUsed, k)
		}
	}
	return nil
}
