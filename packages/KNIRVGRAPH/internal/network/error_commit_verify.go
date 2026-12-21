package network

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	knirvsigning "github.com/guiperry/knirv-sdk-go/signing"
)

// Interim local copies of the KNIRVSDK signing constants for error commits.
// The canonical values are KNIRVSDK go-package/signing/domains.go (knirv.dve /
// error-commit, D6A-1). knirv-sdk-go v0.1.1, which KNIRVGRAPH pins, does not
// carry them yet, so they are repeated here. Replace with the SDK constants
// when knirv-sdk-go is bumped (owner Q461, interim decision).
const (
	errorCommitSigningDomain  = "knirv.dve"
	errorCommitSigningPurpose = "error-commit"
)

// ErrorCommitSignerResolver maps a commit's signer_id to the bech32 address that
// must have signed it. ok is false when the signer is not registered. No
// production implementation is installed here: the trust store and key identity
// are an open owner decision (Q461).
type ErrorCommitSignerResolver interface {
	ResolveErrorCommitSigner(signerID string) (address string, ok bool)
}

// ErrorCommitVerifier checks an error-commit signature. The wire format is
// base64 of a JSON knirvsigning.SignedMessage. The message must carry domain
// knirv.dve and purpose error-commit, its payload must equal the commit's
// canonical signing payload, and it must be signed by the address the resolver
// gives for the signer. Every other input is refused: a placeholder such as the
// error root, an empty or malformed signature, an unregistered signer, a foreign
// key, or an expired or tampered message.
type ErrorCommitVerifier struct {
	resolver ErrorCommitSignerResolver
	chainID  string
	now      func() time.Time
	replays  *errorCommitReplayCache
}

// NewErrorCommitVerifier returns a verifier for chainID. LoadErrorCommitTrustStore
// builds one from the configured trust-store file and installs it on the server.
func NewErrorCommitVerifier(resolver ErrorCommitSignerResolver, chainID string) *ErrorCommitVerifier {
	return &ErrorCommitVerifier{resolver: resolver, chainID: chainID, now: time.Now, replays: newErrorCommitReplayCache(defaultErrorCommitReplayCap)}
}

// errorCommitSignerLookup is the optional error-returning form of the resolver
// (T-241 U0b): a Cortex source tells "not registered" from "throttled" and
// "unavailable", so the route can answer each with its reason.
type errorCommitSignerLookup interface {
	LookupErrorCommitSigner(signerID string) (address string, err error)
}

// lookupErrorCommitSigner prefers the error-returning lookup.
func lookupErrorCommitSigner(r ErrorCommitSignerResolver, signerID string) (string, error) {
	if l, ok := r.(errorCommitSignerLookup); ok {
		a, err := l.LookupErrorCommitSigner(signerID)
		if err != nil {
			return "", err
		}
		if a == "" {
			return "", ErrSignerNotRegistered
		}
		return a, nil
	}
	a, ok := r.ResolveErrorCommitSigner(signerID)
	if !ok || a == "" {
		return "", fmt.Errorf("signer %q is not registered", signerID)
	}
	return a, nil
}

// VerifyCommit has the ErrorCommitVerifyFunc shape, so it can be passed to
// RPCServer.SetErrorCommitVerifier. payload must be ErrorNodeCommitSigningPayload.
func (v *ErrorCommitVerifier) VerifyCommit(signerID string, payload []byte, signature string) error {
	if v == nil || v.resolver == nil {
		return errors.New("error commit verifier has no signer resolver")
	}
	if signature == "" {
		return errors.New("error commit signature is empty")
	}
	raw, err := base64.StdEncoding.DecodeString(signature)
	if err != nil {
		return fmt.Errorf("error commit signature is not base64: %w", err)
	}
	var msg knirvsigning.SignedMessage
	if err := json.Unmarshal(raw, &msg); err != nil {
		return fmt.Errorf("error commit signature is not a signed message: %w", err)
	}
	// T-241 U0b: the signature is verified BEFORE the signer lookup, so only a
	// well-formed, correctly signed message for this payload can cause a backend
	// fetch (design r2.2.5 "order").
	now := v.now()
	if err := knirvsigning.VerifyMessagePayload(msg, errorCommitSigningDomain, errorCommitSigningPurpose, v.chainID, payload, now); err != nil {
		return err
	}
	want, err := lookupErrorCommitSigner(v.resolver, signerID)
	if err != nil {
		return err
	}
	if msg.Address != want {
		return errors.New("error commit was not signed by the registered key for signer")
	}
	// Replay check runs only after the signature verifies, so unsigned input
	// cannot fill the cache. The nonce is recorded until the message expires.
	if v.replays == nil {
		return errors.New("error commit replay cache is not configured")
	}
	fields, err := knirvsigning.ParseMessageEnvelope(msg.Envelope)
	if err != nil {
		return fmt.Errorf("error commit envelope: %w", err)
	}
	return v.replays.admit(msg.Address, fields.Nonce, fields.ExpiresAtUnix, now.Unix())
}
