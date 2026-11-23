package blockchain

import (
	"errors"
	"fmt"
	"strings"
	"time"

	knirvsigning "github.com/guiperry/knirv-sdk-go/signing"
)

// StageB1 (inert): proposer-signature helpers. Nothing in consensus calls these
// yet. verifyProposerSignature is pure: it reads only the block it is given.
// The authority-set check and the activation gate are added in a later stage.
//
// Signing and verification go ONLY through the KNIRVSDK signing API (the Rust
// core is the single implementation). The proposer signs a domain-framed
// message envelope whose payload is Block.Hash(). The envelope's domain,
// purpose, chain id and nonce are fixed constants, and its validity window is
// fixed (issued at proposerSigIssuedAt, expiring far in the future), so a
// verifier rebuilds the exact signed bytes from the block alone and no extra
// block fields are needed. The verifier does not read the wall clock.

const (
	proposerPubKeyLen = 33 // compressed secp256k1 public key
	proposerSigLen    = 64 // compact ECDSA signature R||S over the envelope digest

	// proposerSigDomain and proposerSigPurpose are the SDK-reserved chain
	// domain and block-proposer purpose (knirvsigning.ChainDomain and
	// knirvsigning.PurposeBlockProposer, mirroring core/src/signing.rs). A
	// signature made under any other domain, purpose, chain id or nonce is
	// rejected. The earlier temporary domain "knirv:block-proposer:v1" is not
	// accepted.
	proposerSigDomain  = knirvsigning.ChainDomain
	proposerSigPurpose = knirvsigning.PurposeBlockProposer
	proposerSigChainID = "knirvchain"
	proposerSigNonce   = "block-proposer:v1"

	// proposerSigIssuedAt and proposerSigExpires form a fixed window that
	// contains every verification time. Block validity is not time-bounded.
	proposerSigIssuedAt = int64(1)
	proposerSigExpires  = int64(1) << 62
)

// proposerEnvelope builds the envelope a proposer signs for a block hash.
func proposerEnvelope(blockHash []byte) knirvsigning.MessageEnvelope {
	return knirvsigning.MessageEnvelope{
		Domain:        proposerSigDomain,
		Purpose:       proposerSigPurpose,
		ChainID:       proposerSigChainID,
		Nonce:         proposerSigNonce,
		IssuedAtUnix:  proposerSigIssuedAt,
		ExpiresAtUnix: proposerSigExpires,
		Payload:       blockHash,
	}
}

var (
	ErrProposerPubKeyInvalid       = errors.New("proposer public key is not a compressed secp256k1 key")
	ErrProposerAddressMismatch     = errors.New("proposer address does not match the proposer public key")
	ErrProposerSigMissing          = errors.New("proposer signature is missing")
	ErrProposerSigInvalidLength    = errors.New("proposer signature must be 64 bytes (compact R||S)")
	ErrProposerSignatureUnverified = errors.New("proposer signature does not verify over the block hash")
)

// verifyProposerSignature checks that b was signed by the key that its
// ProposerAddress derives from:
//  1. ProposerPubKey is a compressed secp256k1 key that the SDK can derive an
//     address from;
//  2. knirvsigning.Address(ProposerPubKey) equals ProposerAddress, compared with
//     the same normalisation BlockAuthorDigest uses (trim, lower-case);
//  3. ProposerSig is a valid SDK signature (SHA-256 over the canonical
//     envelope, low-level R||S) over the envelope whose payload is b.Hash(),
//     under ProposerPubKey, with the proposer domain, purpose, chain id and nonce.
//
// Because Hash() commits to the transactions, PrevHash, Nonce, number and
// proposer address, a signature cannot be moved to a different block.
func verifyProposerSignature(b *Block) error {
	if b == nil {
		return errors.New("proposer signature: nil block")
	}
	if len(b.ProposerPubKey) != proposerPubKeyLen {
		return fmt.Errorf("%w: got %d bytes", ErrProposerPubKeyInvalid, len(b.ProposerPubKey))
	}

	derived, err := knirvsigning.Address(b.ProposerPubKey, knirvsigning.DefaultAddressPrefix)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrProposerPubKeyInvalid, err)
	}
	if normalizeAuthor(derived) != normalizeAuthor(b.ProposerAddress) {
		return fmt.Errorf("%w: derived %q, block says %q", ErrProposerAddressMismatch, derived, b.ProposerAddress)
	}

	if len(b.ProposerSig) == 0 {
		return ErrProposerSigMissing
	}
	if len(b.ProposerSig) != proposerSigLen {
		return fmt.Errorf("%w: got %d bytes", ErrProposerSigInvalidLength, len(b.ProposerSig))
	}

	hash := b.Hash()
	envelope, err := knirvsigning.MarshalMessageEnvelope(proposerEnvelope(hash))
	if err != nil {
		return fmt.Errorf("%w: encode envelope: %v", ErrProposerSignatureUnverified, err)
	}
	signed := knirvsigning.SignedMessage{
		Envelope:  envelope,
		Signature: b.ProposerSig,
		PublicKey: b.ProposerPubKey,
		Address:   derived,
	}
	if err := knirvsigning.VerifyMessagePayload(
		signed, proposerSigDomain, proposerSigPurpose, proposerSigChainID, hash,
		time.Unix(proposerSigIssuedAt, 0),
	); err != nil {
		return fmt.Errorf("%w: %v", ErrProposerSignatureUnverified, err)
	}
	return nil
}

// proposerAuthEnforcedAt reports whether proposer signatures are required at
// the given height. It returns false for every height. The activation height
// (or its mechanism) is an OWNER DECISION (see reports/DIRECT_StageB.md Q3).
// Do not read an environment variable here: a consensus parameter from the
// environment forks nodes that set it differently.
func proposerAuthEnforcedAt(height uint64) bool {
	_ = height
	return false
}

// normalizeAuthor applies the same normalisation as BlockAuthorDigest.
func normalizeAuthor(author string) string {
	return strings.ToLower(strings.TrimSpace(author))
}

// copyBytesOrNil returns a copy of in, or nil when in is nil, so that empty
// optional fields keep their omitempty JSON form after DeepCopy.
func copyBytesOrNil(in []byte) []byte {
	if in == nil {
		return nil
	}
	out := make([]byte, len(in))
	copy(out, in)
	return out
}
