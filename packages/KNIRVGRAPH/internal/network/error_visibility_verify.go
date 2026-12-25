package network

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/KNIRV/KNIRV_NETWORK/KNIRVGRAPH/internal/locator"
	knirvsigning "github.com/guiperry/knirv-sdk-go/signing"
)

// errorVisibilitySigningPurpose is the SDK purpose an owner's visibility change
// is signed under, in the same knirv.dve domain as error commits (design
// DESIGN_T241_VISIBILITY_t20.md §2.4). It is a new label; the SDK core does not
// gate verification on the reserved purpose table (OQ-28 governs registering it).
const errorVisibilitySigningPurpose = "error-visibility-change"

// VerifyVisibilityChange checks a NEW visibility change: a fresh SDK canonical
// signature (now inside its window) over payload by the key registered for
// signerID. It has the locator.VisibilityVerifier shape. Replay is stopped by
// the payload itself (seq, from and prev_hash bind the chain position).
func (v *ErrorCommitVerifier) VerifyVisibilityChange(signerID string, payload []byte, signature string) error {
	_, err := v.verifyVisibility(signerID, payload, signature, false)
	return err
}

// VerifyVisibilityHistory checks a STORED chain entry on reload: the same
// domain, purpose, chain and payload, judged at the signature's own issue time
// (a stored change is not refused because its signing window has passed). It
// returns that issue time (unix seconds), the value it judged the entry at, so
// the chain reader can hold a node's entries non-decreasing (T-353).
//
// Revocation never un-publishes (SUP 09:55, OQ-23 = A, spec 14.1.5: a revoke
// stops future releases and cannot recall). A Cortex ID is self-certifying
// ("cortex-" + hex(sha256(compressed public key)[:16]), the CLI's cortexID), so
// an entry whose signing key hashes to signerID was signed by that Cortex's own
// key whatever the registry says now: it is accepted without a registry lookup.
// Only an entry whose key does not certify signerID falls back to the registry.
// New changes (VerifyVisibilityChange) always need the registered key, so a
// revoked key can make no new change. It has the
// locator.VisibilityHistoryVerifier shape.
func (v *ErrorCommitVerifier) VerifyVisibilityHistory(signerID string, payload []byte, signature string) (int64, error) {
	return v.verifyVisibility(signerID, payload, signature, true)
}

func (v *ErrorCommitVerifier) verifyVisibility(signerID string, payload []byte, signature string, atIssue bool) (int64, error) {
	if v == nil || v.resolver == nil {
		return 0, fmt.Errorf("%w: no signer resolver", locator.ErrVisibilityVerifyUnavailable)
	}
	if signature == "" {
		return 0, errors.New("visibility change signature is empty")
	}
	raw, err := base64.StdEncoding.DecodeString(signature)
	if err != nil {
		return 0, fmt.Errorf("visibility change signature is not base64: %w", err)
	}
	var msg knirvsigning.SignedMessage
	if err := json.Unmarshal(raw, &msg); err != nil {
		return 0, fmt.Errorf("visibility change signature is not a signed message: %w", err)
	}
	issuedAt := int64(0)
	now := v.now()
	if atIssue {
		fields, err := knirvsigning.ParseMessageEnvelope(msg.Envelope)
		if err != nil {
			return 0, fmt.Errorf("visibility change envelope: %w", err)
		}
		now = time.Unix(fields.IssuedAtUnix, 0)
		issuedAt = fields.IssuedAtUnix
	}
	// The signature is verified before the signer lookup, as for error commits
	// (T-241 U0b), so only a well-formed signed message can cause a fetch.
	if err := knirvsigning.VerifyMessagePayload(msg, errorCommitSigningDomain, errorVisibilitySigningPurpose, v.chainID, payload, now); err != nil {
		return 0, err
	}
	if atIssue {
		// T-353: the signed issue time decides against the signer's revocation
		// date. This runs before the self-certifying shortcut: a revoked key can
		// certify its own Cortex ID, which is exactly the store-writer case.
		if err := checkSignerNotRevokedAt(v.resolver, signerID, now); err != nil {
			return 0, err
		}
	}
	if atIssue && cortexIDCertifiedBy(msg.PublicKey, signerID) {
		return issuedAt, nil
	}
	want, err := visibilitySignerAddress(v.resolver, signerID)
	if err != nil {
		return 0, err
	}
	if msg.Address != want {
		return 0, errors.New("visibility change was not signed by the registered key for signer")
	}
	return issuedAt, nil
}

// visibilityRevocationResolver is a signer resolver that also reports a
// Cortex's revocation date from the backend registry (T-353).
type visibilityRevocationResolver interface {
	LookupRevocation(signerID string) (revokedAt int64, revoked bool, err error)
}

// checkSignerNotRevokedAt refuses a stored entry whose signed issue time is
// after its signer's revocation (T-353, SUP 10:10). A key revoked later keeps
// every entry it signed before the revocation public (OQ-23 A, spec 14.1.5).
// An unreachable registry is "unavailable now" (not tampering): the node is
// hidden for this read and retried, never cached as broken.
func checkSignerNotRevokedAt(r ErrorCommitSignerResolver, signerID string, at time.Time) error {
	l, ok := r.(visibilityRevocationResolver)
	if !ok {
		return nil // no revocation source: nothing to date the entry against
	}
	revokedAt, revoked, err := l.LookupRevocation(signerID)
	if err != nil {
		return fmt.Errorf("%w: revocation date of %s: %w", locator.ErrVisibilityVerifyUnavailable, signerID, err)
	}
	// F2 (OQ-518): a revoked signer with no date (revokedAt 0) is "revoked,
	// date unknown": its entries stay public and no date is backfilled.
	if revoked && revokedAt > 0 && at.Unix() > revokedAt {
		return fmt.Errorf("visibility entry is dated %s, after the revocation of %s at %s",
			at.UTC().Format(time.RFC3339), signerID, time.Unix(revokedAt, 0).UTC().Format(time.RFC3339))
	}
	return nil
}

// cortexIDCertifiedBy reports whether signerID is the self-certifying Cortex ID
// of the compressed secp256k1 key pubKey (the CLI's cortexID derivation). The
// SDK verification before it has already proved the signature is by pubKey.
func cortexIDCertifiedBy(pubKey []byte, signerID string) bool {
	if len(pubKey) != 33 {
		return false
	}
	sum := sha256.Sum256(pubKey)
	return signerID == "cortex-"+hex.EncodeToString(sum[:16])
}

// visibilitySignerAddress resolves signerID's registered address and sorts a
// failure for the visibility chain reader (T304 V R1): an unreachable or
// throttled source is "unavailable now"; a signer with no registered key (the
// Cortex source's ErrSignerNotRegistered, or the static trust store's only
// failure, an absent entry) is "not registered now". Neither is a bad
// signature, so neither may mark a stored chain as tampered.
func visibilitySignerAddress(r ErrorCommitSignerResolver, signerID string) (string, error) {
	addr, err := lookupErrorCommitSigner(r, signerID)
	switch {
	case err == nil:
		return addr, nil
	case errors.Is(err, ErrSignerSourceUnavailable), errors.Is(err, ErrSignerLookupThrottled):
		return "", fmt.Errorf("%w: %w", locator.ErrVisibilityVerifyUnavailable, err)
	case errors.Is(err, ErrSignerNotRegistered):
		return "", fmt.Errorf("%w: %w", locator.ErrVisibilitySignerNotRegistered, err)
	}
	if _, isLookup := r.(errorCommitSignerLookup); !isLookup {
		return "", fmt.Errorf("%w: %w", locator.ErrVisibilitySignerNotRegistered, err)
	}
	return "", err
}

// installErrorCommitVerifier installs v for error commits and, with the same
// trust store, for visibility changes and stored visibility chain entries
// (T-241 U1). It is the only place a production verifier is installed.
func (rpc *RPCServer) installErrorCommitVerifier(v *ErrorCommitVerifier) {
	rpc.SetErrorCommitVerifier(v.VerifyCommit)
	if rpc.nrvSystem != nil {
		rpc.nrvSystem.SetVisibilityVerifiers(v.VerifyVisibilityChange, v.VerifyVisibilityHistory)
	}
}
