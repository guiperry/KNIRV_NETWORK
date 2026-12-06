// Package stemgrant holds the owner-signed F4 capability grant that is stored in
// a Stem's DVE metadata (Q423). The Broker, the Proctor and the SDK core verify
// it with VerifyStoredGrant. An unsigned, Stem-edited or wrong-signer copy is
// refused. Signing and verification use the SDK's canonical secp256k1 message
// envelope (signing.SignMessage / signing.VerifyMessagePayload).
package stemgrant

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/guiperry/knirv-sdk-go/signing"
)

const (
	// RecordSchema tags the stored record.
	RecordSchema = "knirv.stem_grant.v1"
	// GrantDomain and GrantPurpose are the envelope labels for owner grants.
	// GrantDomain is the SDK's existing chain domain; GrantPurpose is new and
	// needs owner confirmation.
	GrantDomain  = signing.ChainDomain
	GrantPurpose = "stem-grant"
)

var (
	ErrSchema       = errors.New("stemgrant: unknown record schema")
	ErrUnsigned     = errors.New("stemgrant: grant has no owner signature")
	ErrWrongSigner  = errors.New("stemgrant: signer is not the pinned owner key")
	ErrBadSignature = errors.New("stemgrant: owner signature does not verify over this grant")
	ErrExpired      = errors.New("stemgrant: grant expired (expires_at is at or before now)")
)

// Scope mirrors the F4 scopes: resource pointers and record types.
type Scope struct {
	ResourcePointers []string `json:"resource_pointers"`
	RecordTypes      []string `json:"record_types"`
}

// Grant mirrors CapabilityGrant in cortex.proto (grant_id, cortex_id, stem_id,
// scopes, capability_ids, expires_at, spending_cap_nrn).
type Grant struct {
	GrantID        string   `json:"grant_id"`
	CortexID       string   `json:"cortex_id"`
	StemID         string   `json:"stem_id"`
	Scopes         Scope    `json:"scopes"`
	CapabilityIDs  []string `json:"capability_ids"`
	ExpiresAtUnix  uint64   `json:"expires_at"`
	SpendingCapNRN *uint64  `json:"spending_cap_nrn,omitempty"`
}

// Record is the stored form: the grant plus the owner's signed envelope. The
// signed envelope's payload is the canonical grant, so a Stem that edits Grant
// breaks the signature.
type Record struct {
	Schema         string                `json:"schema"`
	Grant          Grant                 `json:"grant"`
	OwnerSignature signing.SignedMessage `json:"owner_signature"`
}

// CanonicalGrant is the byte payload the owner signs. encoding/json over these
// fixed structs (no maps) is deterministic, so signer and verifier derive the
// same bytes.
func CanonicalGrant(g Grant) ([]byte, error) {
	return json.Marshal(g)
}

// SignGrant is the owner-side step: the owner's secp256k1 key signs the canonical
// grant through the SDK envelope, and the result is the stored record.
func SignGrant(ownerPriv []byte, chainID, nonce string, g Grant, issuedAt, expiresAt time.Time) (Record, error) {
	payload, err := CanonicalGrant(g)
	if err != nil {
		return Record{}, err
	}
	env := signing.MessageEnvelope{
		SchemaVersion: signing.MessageSchemaVersion,
		Domain:        GrantDomain,
		Purpose:       GrantPurpose,
		ChainID:       chainID,
		Nonce:         nonce,
		IssuedAtUnix:  issuedAt.Unix(),
		ExpiresAtUnix: expiresAt.Unix(),
		Payload:       payload,
	}
	signed, err := signing.SignMessage(ownerPriv, env)
	if err != nil {
		return Record{}, fmt.Errorf("stemgrant: sign: %w", err)
	}
	return Record{Schema: RecordSchema, Grant: g, OwnerSignature: signed}, nil
}

// VerifyStoredGrant accepts only a record signed by the pinned owner key over
// exactly the grant the record carries. The record's own copy of the grant is
// not trusted on its own: its canonical bytes must match the signed payload.
func VerifyStoredGrant(rec Record, ownerPub []byte, chainID string, now time.Time) error {
	if rec.Schema != RecordSchema {
		return ErrSchema
	}
	if len(rec.OwnerSignature.Signature) == 0 || len(rec.OwnerSignature.Envelope) == 0 {
		return ErrUnsigned
	}
	if !bytes.Equal(rec.OwnerSignature.PublicKey, ownerPub) {
		return ErrWrongSigner
	}
	payload, err := CanonicalGrant(rec.Grant)
	if err != nil {
		return err
	}
	if err := signing.VerifyMessagePayload(rec.OwnerSignature, GrantDomain, GrantPurpose, chainID, payload, now); err != nil {
		return fmt.Errorf("%w: %v", ErrBadSignature, err)
	}
	// Grant-level expiry: 0 means no expiry; otherwise expires_at == now is already expired.
	if exp := rec.Grant.ExpiresAtUnix; exp != 0 && now.Unix() >= 0 && exp <= uint64(now.Unix()) {
		return ErrExpired
	}
	return nil
}
