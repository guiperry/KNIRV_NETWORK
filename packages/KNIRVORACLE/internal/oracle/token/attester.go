package token

// T-232 I1a (owner OQ-47 = B): the boot nodes that may attest a relay-ticket
// request, and the durable nonce store for doubly signed requests.
//
// A boot node becomes an attester only through its BootnodeEnrollment: a
// challenge signed by the node key and an approval countersigned by the ROOT
// key (DEC-2). The Oracle verifies the enrollment itself, against the root
// public key it signs tickets with, and records the node in the replicated
// ledger (KindBootnodeAttester). Nothing is set by hand, and no token or
// operator call can add an attester.
//
// The signed-request nonces (E3) ride the same ledger (KindSignedNonce), so a
// restarted or promoted Oracle refuses a replayed request.

import (
	"bytes"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	knirvsigning "github.com/guiperry/knirv-sdk-go/signing"
	"github.com/knirvcorp/knirvoracle/internal/oracle/ledger"
	"github.com/knirvcorp/knirvoracle/internal/oracle/types"
)

var (
	// ErrAttesterRootUnset is returned when the Oracle has no root public key to
	// check an enrollment against. Nothing is recorded (fail closed).
	ErrAttesterRootUnset = errors.New("bootnode attester: root public key unavailable")
	// ErrAttesterEnrollment is returned for an enrollment the SDK verifier
	// refuses (bad signature, untrusted root, window, operator, payload).
	ErrAttesterEnrollment = errors.New("bootnode attester: enrollment refused")
	// ErrAttesterChain is returned for an enrollment made on another chain.
	ErrAttesterChain = errors.New("bootnode attester: enrollment is for another chain")
	// ErrAttesterNonceUsed is returned when the enrollment's nonce was already
	// used to enroll a node. One enrollment enrolls once.
	ErrAttesterNonceUsed = errors.New("bootnode attester: enrollment nonce already used")
	// ErrSignedNonceUsed is returned when a signed request's nonce was already
	// consumed (a replay).
	ErrSignedNonceUsed = errors.New("signed request: nonce already consumed")
	// ErrSignedNonceShape is returned for an empty key set or a zero expiry.
	ErrSignedNonceShape = errors.New("signed request: nonce keys and expiry are required")
	// ErrAttesterRevoked is returned when a revoked boot node attests a ticket
	// request or tries to enroll again (T-354).
	ErrAttesterRevoked = errors.New("bootnode attester: revoked by the root")
	// ErrAttesterRevocation is returned for a revocation that is not a valid
	// root-signed message (forged, wrong signer, wrong chain, window, payload).
	ErrAttesterRevocation = errors.New("bootnode attester: revocation refused")
)

// BootnodeAttesterView is a read-only copy of one enrolled attester.
type BootnodeAttesterView struct {
	Address        string
	PublicKey      string
	Operator       string
	RegistrationID string
	EnrolledAtUnix uint64
}

// enrollmentClaim is the operator claim the SDK core wraps into a boot-node
// enrollment challenge payload ({operator, claims}).
type enrollmentClaim struct {
	Operator string          `json:"operator"`
	Claims   json.RawMessage `json:"claims"`
}

// registrationOf returns the registration id carried in the claim bytes, or ""
// when there is none. It is informational: the root's approval is the proof.
func registrationOf(raw json.RawMessage) string {
	if len(raw) == 0 || string(raw) == "null" {
		return ""
	}
	claimBytes := []byte(raw)
	var asBytes []byte
	if err := json.Unmarshal(raw, &asBytes); err == nil {
		claimBytes = asBytes
	}
	var c struct {
		RegistrationID string `json:"registration_id"`
	}
	if err := json.Unmarshal(claimBytes, &c); err != nil {
		return ""
	}
	return strings.TrimSpace(c.RegistrationID)
}

// captureNonce is a signing.NonceStore that records the nonce the SDK verifier
// would consume without consuming it, so the Oracle can consume it in the same
// ledger record that enrolls the node.
type captureNonce struct{ nonce string }

func (c *captureNonce) Consume(nonce string) (bool, error) {
	c.nonce = nonce
	return true, nil
}

// EnrollBootnodeAttester verifies a root-approved boot-node enrollment and
// records the node key as a relay-ticket attester. rootPublicKey is the
// compressed key of the Oracle's root signer; chainID is the Oracle's chain.
//
// Order (fail closed, nothing written until every check passed):
//  1. a root key and a chain id are configured;
//  2. the challenge parses, is for this chain, and names its operator;
//  3. the SDK verifies the challenge and the root's approval, in their window;
//  4. the enrollment nonce was never used;
//  5. one ledger record enrolls the node and burns the nonce.
//
// Re-enrolling an enrolled address with a NEW root-approved enrollment replaces
// its record. It returns the recorded attester.
func (n *NRN) EnrollBootnodeAttester(enrollment knirvsigning.BootnodeEnrollment, rootPublicKey []byte, chainID string, now time.Time) (BootnodeAttesterView, error) {
	var none BootnodeAttesterView
	if len(rootPublicKey) == 0 {
		return none, ErrAttesterRootUnset
	}
	if strings.TrimSpace(chainID) == "" {
		return none, fmt.Errorf("%w: chain id unset", ErrAttesterRootUnset)
	}
	challenge, err := knirvsigning.ParseMessageEnvelope(enrollment.Challenge.Envelope)
	if err != nil {
		return none, fmt.Errorf("%w: challenge: %v", ErrAttesterEnrollment, err)
	}
	if challenge.ChainID != chainID {
		return none, fmt.Errorf("%w: %q", ErrAttesterChain, challenge.ChainID)
	}
	var claim enrollmentClaim
	if err := json.Unmarshal(challenge.Payload, &claim); err != nil || strings.TrimSpace(claim.Operator) == "" {
		return none, fmt.Errorf("%w: challenge carries no operator claim", ErrAttesterEnrollment)
	}
	capture := &captureNonce{}
	valid, code, err := knirvsigning.VerifyBootnodeEnrollmentDetail(enrollment, base64.StdEncoding.EncodeToString(rootPublicKey), claim.Operator, capture, now)
	if err != nil {
		return none, fmt.Errorf("%w: %v", ErrAttesterEnrollment, err)
	}
	if !valid || capture.nonce == "" {
		return none, fmt.Errorf("%w: %s", ErrAttesterEnrollment, code)
	}
	address, err := knirvsigning.Address(enrollment.Challenge.PublicKey, knirvsigning.DefaultAddressPrefix)
	if err != nil {
		return none, fmt.Errorf("%w: node key: %v", ErrAttesterEnrollment, err)
	}
	rec := ledger.BootnodeAttester{
		Address:        address,
		PublicKey:      hex.EncodeToString(enrollment.Challenge.PublicKey),
		Operator:       claim.Operator,
		RegistrationID: registrationOf(claim.Claims),
		EnrollNonce:    capture.nonce,
		EnrolledAtUnix: uint64(now.Unix()),
	}

	n.mu.Lock()
	defer n.mu.Unlock()
	// T-354: a revoked key never enrolls again, whatever enrollment it shows
	// (an old one replayed inside its window, or a new root approval).
	if _, revoked := n.revokedAttesters[address]; revoked {
		return none, fmt.Errorf("%w: %s", ErrAttesterRevoked, address)
	}
	if n.attesterNonceUsedLocked(capture.nonce) {
		return none, ErrAttesterNonceUsed
	}
	if err := n.record(ledger.KindBootnodeAttester, rec); err != nil {
		return none, fmt.Errorf("bootnode attester: record: %w", err)
	}
	if n.attesters == nil {
		n.attesters = map[string]ledger.BootnodeAttester{}
	}
	n.attesters[address] = rec
	return attesterView(rec), nil
}

func (n *NRN) attesterNonceUsedLocked(nonce string) bool {
	for _, a := range n.attesters {
		if a.EnrollNonce == nonce {
			return true
		}
	}
	return false
}

func attesterView(a ledger.BootnodeAttester) BootnodeAttesterView {
	return BootnodeAttesterView{
		Address: a.Address, PublicKey: a.PublicKey, Operator: a.Operator,
		RegistrationID: a.RegistrationID, EnrolledAtUnix: a.EnrolledAtUnix,
	}
}

// IsBootnodeAttester reports whether address is an enrolled attester. It reads
// the live set on every call; a revocation removes the address from it in the
// same locked step that records it (T-354), so it takes effect on the next
// ticket check.
func (n *NRN) IsBootnodeAttester(address string) bool {
	n.mu.RLock()
	defer n.mu.RUnlock()
	_, ok := n.attesters[address]
	return ok
}

// BootnodeAttesters returns a copy of every enrolled attester.
func (n *NRN) BootnodeAttesters() []BootnodeAttesterView {
	n.mu.RLock()
	defer n.mu.RUnlock()
	out := make([]BootnodeAttesterView, 0, len(n.attesters))
	for _, a := range n.attesters {
		out = append(out, attesterView(a))
	}
	return out
}

// HydrateBootnodeAttesters replaces the in-memory attester set with the state
// replayed from the ledger. Call it right after Hydrate.
func (n *NRN) HydrateBootnodeAttesters(attesters map[string]ledger.BootnodeAttester) error {
	restored := make(map[string]ledger.BootnodeAttester, len(attesters))
	for addr, a := range attesters {
		if addr == "" || a.Address != addr || a.EnrollNonce == "" {
			return fmt.Errorf("hydrate bootnode attester %q: malformed record", addr)
		}
		restored[addr] = a
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	n.attesters = restored
	return nil
}

// ConsumeSignedNonces consumes every key in one durable record, or none. A key
// is "<purpose>|<signer address>|<nonce>". expiresAt is when the latest of the
// signed messages' windows closes: until then a replay is refused; after it
// the message itself is refused by its window, so the key may be dropped.
// Check and write happen under the token lock, so two concurrent requests with
// the same nonce cannot both pass.
func (n *NRN) ConsumeSignedNonces(keys []string, expiresAt, now time.Time) error {
	return n.consumeSignedNonces(keys, expiresAt, now, "")
}

// consumeSignedNonces is ConsumeSignedNonces with an optional attester guard.
// When attester is not empty, the revoked set is read under the same write lock
// as the nonce record, so a revocation that landed while the ticket was being
// signed refuses the ticket here (T-354 r2, n1 TOCTOU). The check and the consume
// are one decision: either the revocation is first (refused, nothing recorded)
// or the consume is first (the ticket is issued; see IssueRelayTicketSigned).
func (n *NRN) consumeSignedNonces(keys []string, expiresAt, now time.Time, attester string) error {
	if len(keys) == 0 || expiresAt.Unix() <= 0 {
		return ErrSignedNonceShape
	}
	seen := make(map[string]bool, len(keys))
	for _, k := range keys {
		if k == "" || seen[k] {
			return ErrSignedNonceShape
		}
		seen[k] = true
	}
	nowUnix := uint64(now.Unix())
	n.mu.Lock()
	defer n.mu.Unlock()
	if attester != "" {
		if _, revoked := n.revokedAttesters[attester]; revoked {
			return fmt.Errorf("%w: %s", ErrAttesterRevoked, attester)
		}
	}
	if n.signedNonces == nil {
		n.signedNonces = map[string]uint64{}
	}
	for _, k := range keys {
		if exp, used := n.signedNonces[k]; used && exp >= nowUnix {
			return fmt.Errorf("%w: %s", ErrSignedNonceUsed, k)
		}
	}
	if err := n.record(ledger.KindSignedNonce, ledger.SignedNonce{
		Keys: append([]string(nil), keys...), ExpiresAtUnix: uint64(expiresAt.Unix()), NowUnix: nowUnix,
	}); err != nil {
		return fmt.Errorf("signed request: record nonces: %w", err)
	}
	// Mirror the ledger apply: drop windows closed before now, then add.
	for k, exp := range n.signedNonces {
		if exp < nowUnix {
			delete(n.signedNonces, k)
		}
	}
	for _, k := range keys {
		n.signedNonces[k] = uint64(expiresAt.Unix())
	}
	return nil
}

// HydrateSignedNonces replaces the in-memory consumed-nonce set with the state
// replayed from the ledger. Call it right after Hydrate.
func (n *NRN) HydrateSignedNonces(nonces map[string]uint64) {
	restored := make(map[string]uint64, len(nonces))
	for k, v := range nonces {
		restored[k] = v
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	n.signedNonces = restored
}

// T-354 (T-232 I1a hold H3): revoking an enrolled boot-node attester.
//
// The root key signs the revocation, the same key that approves enrollments and
// signs tickets (OQ-37: no new key set). It is an SDK canonical message in the
// authority domain (the enrollment's domain), purpose "bootnode-revoke", with
// the strict payload BootnodeRevokeRequest. The Oracle checks the signature,
// that the signer IS its root key, the chain and the window, then writes one
// ledger record that drops the attester and keeps the address revoked for good.
// Revocation is permanent and idempotent: a node whose key leaked enrolls again
// only with a new key.

const (
	// PurposeBootnodeRevoke is the revocation message's purpose (authority domain).
	PurposeBootnodeRevoke = "bootnode-revoke"
	// BootnodeRevokeSchema is the revocation payload's schema.
	BootnodeRevokeSchema = "knirv.oracle.bootnode-revoke.v1"
	// BootnodeRevokeMaxWindow caps the revocation message window: the root may
	// sign it offline, and a replay only repeats a permanent revocation.
	BootnodeRevokeMaxWindow = 24 * time.Hour
	// bootnodeRevokeMaxReason caps the free-text reason.
	bootnodeRevokeMaxReason = 256
)

// BootnodeRevokeRequest is the signed revocation payload.
type BootnodeRevokeRequest struct {
	Schema  string `json:"schema"`
	Address string `json:"address"`
	Reason  string `json:"reason,omitempty"`
}

// BootnodeRevocationView is a read-only copy of one revocation.
type BootnodeRevocationView struct {
	Address       string
	Reason        string
	RevokedAtUnix uint64
}

// RevokeBootnodeAttester verifies a root-signed revocation and revokes the
// named boot node. rootPublicKey is the compressed key of the Oracle's root
// signer; chainID is the Oracle's chain. already is true when the address was
// already revoked (nothing is written then).
//
// Order (fail closed, nothing written until every check passed):
//  1. a root key and a chain id are configured;
//  2. the message verifies (authority domain, purpose, chain, window <= 24 h);
//  3. its signer is the root key, not any other key;
//  4. the payload is exactly a BootnodeRevokeRequest for a knirv address that
//     is not the root's own;
//  5. one ledger record drops the attester and marks the address revoked.
func (n *NRN) RevokeBootnodeAttester(revocation knirvsigning.SignedMessage, rootPublicKey []byte, chainID string, now time.Time) (view BootnodeRevocationView, already bool, err error) {
	if len(rootPublicKey) == 0 {
		return view, false, ErrAttesterRootUnset
	}
	if strings.TrimSpace(chainID) == "" {
		return view, false, fmt.Errorf("%w: chain id unset", ErrAttesterRootUnset)
	}
	env, _, err := verifiedMessage(revocation, knirvsigning.AuthorityDomain, PurposeBootnodeRevoke, chainID, BootnodeRevokeMaxWindow, now)
	if err != nil {
		return view, false, fmt.Errorf("%w: %v", ErrAttesterRevocation, err)
	}
	if !bytes.Equal(revocation.PublicKey, rootPublicKey) {
		return view, false, fmt.Errorf("%w: not signed by the root key", ErrAttesterRevocation)
	}
	var req BootnodeRevokeRequest
	if err := strictJSON(env.Payload, &req); err != nil {
		return view, false, fmt.Errorf("%w: payload: %v", ErrAttesterRevocation, err)
	}
	if req.Schema != BootnodeRevokeSchema {
		return view, false, fmt.Errorf("%w: schema %q", ErrAttesterRevocation, req.Schema)
	}
	if _, err := types.AddressFromString(req.Address); err != nil {
		return view, false, fmt.Errorf("%w: address: %v", ErrAttesterRevocation, err)
	}
	if len(req.Reason) > bootnodeRevokeMaxReason {
		return view, false, fmt.Errorf("%w: reason longer than %d bytes", ErrAttesterRevocation, bootnodeRevokeMaxReason)
	}
	rootAddress, err := knirvsigning.Address(rootPublicKey, knirvsigning.DefaultAddressPrefix)
	if err != nil || req.Address == rootAddress {
		return view, false, fmt.Errorf("%w: the root key cannot be revoked here", ErrAttesterRevocation)
	}
	rec := ledger.BootnodeRevocation{
		Address: req.Address, RevokeNonce: env.Nonce, Reason: req.Reason, RevokedAtUnix: uint64(now.Unix()),
	}

	n.mu.Lock()
	defer n.mu.Unlock()
	if have, revoked := n.revokedAttesters[req.Address]; revoked {
		return revocationView(have), true, nil
	}
	if err := n.record(ledger.KindBootnodeRevoke, rec); err != nil {
		return view, false, fmt.Errorf("bootnode attester: record revocation: %w", err)
	}
	if n.revokedAttesters == nil {
		n.revokedAttesters = map[string]ledger.BootnodeRevocation{}
	}
	delete(n.attesters, req.Address)
	n.revokedAttesters[req.Address] = rec
	return revocationView(rec), false, nil
}

func revocationView(r ledger.BootnodeRevocation) BootnodeRevocationView {
	return BootnodeRevocationView{Address: r.Address, Reason: r.Reason, RevokedAtUnix: r.RevokedAtUnix}
}

// IsRevokedBootnodeAttester reports whether the root revoked address.
func (n *NRN) IsRevokedBootnodeAttester(address string) bool {
	n.mu.RLock()
	defer n.mu.RUnlock()
	_, revoked := n.revokedAttesters[address]
	return revoked
}

// HydrateRevokedAttesters replaces the in-memory revoked set with the state
// replayed from the ledger and drops any revoked address from the attesters.
// Call it right after HydrateBootnodeAttesters.
func (n *NRN) HydrateRevokedAttesters(revoked map[string]ledger.BootnodeRevocation) error {
	restored := make(map[string]ledger.BootnodeRevocation, len(revoked))
	for addr, r := range revoked {
		if addr == "" || r.Address != addr || r.RevokeNonce == "" {
			return fmt.Errorf("hydrate revoked bootnode attester %q: malformed record", addr)
		}
		restored[addr] = r
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	n.revokedAttesters = restored
	for addr := range restored {
		delete(n.attesters, addr)
	}
	return nil
}
