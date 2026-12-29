package admission

// T-881 AT1.1 (owner decision A-1; SUP ruling OQ-1349 C-modified, 2026-12-28).
// The owner-confirmation path that can produce a Valid Confirmation for a contrast.
// The signature check is INJECTED: the canonical KNIRVSDK verifier is not part of this
// package yet (card T-1009, parked). Until a verifier is configured every call fails
// closed: no Confirmation, so an override never trains as owner-confirmed.

import (
	"errors"
	"time"

	"knirvmodels/pkg/hashing/schema"
)

var (
	// ErrNoOwnerVerifier: no verifier was injected. Fail closed.
	ErrNoOwnerVerifier = errors.New("admission: no owner confirmation verifier configured")
	// ErrOwnerOverrideInvalid: the override is not a valid correction (bad id, not validate-able, nil).
	ErrOwnerOverrideInvalid = errors.New("admission: owner override is not a valid correction")
	// ErrOwnerSignatureRejected: the injected verifier refused the signature.
	ErrOwnerSignatureRejected = errors.New("admission: owner signature rejected")
)

// OwnerSignature is an owner's signature over one override. Its bytes are opaque here;
// only the injected verifier reads them.
type OwnerSignature struct {
	Signer    string
	Signature []byte
}

// OwnerConfirmationVerifier checks an owner signature over one override at time now. An
// implementation must bind the signature to override_id (it covers the note, the choice,
// the anchor episode and the review) and return an error for every failure.
type OwnerConfirmationVerifier interface {
	VerifyOwnerSignature(ov *schema.OwnerOverride, sig OwnerSignature, now time.Time) error
}

// VerifyOwnerConfirmation is the only producer of a Valid contrast Confirmation. It checks,
// in order: a verifier is configured; the override is non-nil, its override_id matches its
// content, and it validates (approved review, not stop or abort, a real change); then the
// injected verifier accepts the signature. Every failure returns a zero Confirmation (Valid
// false) and an error. A success is always class contrast: an owner signature cannot make a
// gold confirmation (Classify also checks the class).
func VerifyOwnerConfirmation(v OwnerConfirmationVerifier, ov *schema.OwnerOverride, sig OwnerSignature, now time.Time) (Confirmation, error) {
	if v == nil {
		return Confirmation{}, ErrNoOwnerVerifier
	}
	if ov == nil {
		return Confirmation{}, ErrOwnerOverrideInvalid
	}
	if err := ov.VerifyOwnerOverrideID(); err != nil {
		return Confirmation{}, errors.Join(ErrOwnerOverrideInvalid, err)
	}
	if err := ov.Validate(); err != nil {
		return Confirmation{}, errors.Join(ErrOwnerOverrideInvalid, err)
	}
	if err := v.VerifyOwnerSignature(ov, sig, now); err != nil {
		return Confirmation{}, errors.Join(ErrOwnerSignatureRejected, err)
	}
	return Confirmation{Valid: true, Class: ClassContrast}, nil
}
