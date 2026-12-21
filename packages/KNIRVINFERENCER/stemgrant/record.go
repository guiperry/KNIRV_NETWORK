// Package stemgrant holds the owner-signed F4 capability grant that is stored in
// a Stem's DVE metadata (Q423). The Broker, the Proctor and the SDK core verify
// it with VerifyStoredGrant. An unsigned, Stem-edited or wrong-signer copy is
// refused. Signing and verification use the SDK's canonical secp256k1 message
// envelope (signing.SignMessage / signing.VerifyMessagePayload).
//
// Schema v2 (T-231 C0, T-226 R3): a grant names the enrolled DEVICE that holds it
// (device_id, the T-226 D1 id "dev-" + 32 hex). The v2 signed payload is the
// grant with the schema tag first, so both the version and the device are
// signed. Writers produce only v2 and VerifyStoredGrant accepts only v2; a v1
// record (no device_id) is refused with ErrV1Refused. v1 stays verifiable in
// tests only (the v1 payload is the bare grant, unchanged).
package stemgrant

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"strings"
	"time"

	"github.com/guiperry/knirv-sdk-go/signing"
)

const (
	// RecordSchemaV1 is the legacy schema: no device_id, the bare grant signed.
	// Refused by VerifyStoredGrant; kept so tests can still verify v1 bytes.
	RecordSchemaV1 = "knirv.stem_grant.v1"
	// RecordSchemaV2 adds the signed device_id and signs the schema tag.
	RecordSchemaV2 = "knirv.stem_grant.v2"
	// RecordSchema is the schema every writer produces.
	RecordSchema = RecordSchemaV2
	// GrantDomain and GrantPurpose are the envelope labels for owner grants.
	// GrantDomain is the SDK's existing chain domain; GrantPurpose is new and
	// needs owner confirmation.
	GrantDomain  = signing.ChainDomain
	GrantPurpose = "stem-grant"

	// CapabilityRecordWrite and CapabilityRecordRead are the capability ids that
	// let a Stem write records into, and read records from, the owner's Cortex
	// (T-287 F2). They are named here so every checker uses the same strings. No
	// owner grant UI offers them yet, so until one does every Stem record path
	// fails closed.
	CapabilityRecordWrite = "record:write"
	CapabilityRecordRead  = "record:read"
)

var (
	ErrSchema       = errors.New("stemgrant: unknown record schema")
	ErrUnsigned     = errors.New("stemgrant: grant has no owner signature")
	ErrWrongSigner  = errors.New("stemgrant: signer is not the pinned owner key")
	ErrBadSignature = errors.New("stemgrant: owner signature does not verify over this grant")
	ErrExpired      = errors.New("stemgrant: grant expired (expires_at is at or before now)")
	// ErrDeviceID: a v2 grant without a well-formed device_id (dev-<32 lowercase hex>).
	ErrDeviceID = errors.New("stemgrant: v2 grant needs a device_id of the form dev-<32 hex>")
	// ErrV1Refused: a v1 record (no device_id) is refused; v1 is verifiable in tests only.
	ErrV1Refused = errors.New("stemgrant: v1 grant (no device_id) refused; re-issue as v2")
	// ErrEnvelopeExpiry: the signed envelope's expiry differs from the grant's
	// expires_at, or the grant has none. The two must be equal (T-231 C0 r1,
	// SUP 10:33 X-3): a shorter envelope would stop a still-valid Connection from
	// verifying, a longer one would outlive the grant.
	ErrEnvelopeExpiry = errors.New("stemgrant: the signed envelope's expiry must equal the grant's expires_at")
	// ErrExpiryWindow: the grant window (expires_at - issued_at) must be in (0, 30 days] (OQ-32).
	ErrExpiryWindow = errors.New("stemgrant: the grant window must be in (0, 30 days] (OQ-32)")
	// ErrRecordWriter is returned for a record_writer that is not a lower-case
	// SDK bech32 account address with the default prefix.
	ErrRecordWriter = errors.New("stemgrant: record_writer is not a lower-case SDK account address")
)

// reasonLog records why a STORED record was refused for an expiry mismatch. The
// record is never rewritten: the owner re-issues it. Replaced in tests.
var reasonLog = func(msg string, args ...any) { slog.Warn(msg, args...) }

// deviceIDPattern is the T-226 D1 device id ("dev-" + hex(sha256(pub)[:16]),
// backend_server internal/cortex device.go DeviceIDFromPublicKey).
var deviceIDPattern = regexp.MustCompile(`^dev-[0-9a-f]{32}$`)

// Scope mirrors the F4 scopes: resource pointers and record types.
type Scope struct {
	ResourcePointers []string `json:"resource_pointers"`
	RecordTypes      []string `json:"record_types"`
}

// Grant mirrors CapabilityGrant in cortex.proto (grant_id, cortex_id, stem_id,
// scopes, capability_ids, expires_at, spending_cap_nrn) plus the v2 device_id
// and record_writer.
// device_id is omitempty so a v1 grant's canonical bytes are unchanged.
type Grant struct {
	GrantID        string   `json:"grant_id"`
	CortexID       string   `json:"cortex_id"`
	StemID         string   `json:"stem_id"`
	DeviceID       string   `json:"device_id,omitempty"`
	Scopes         Scope    `json:"scopes"`
	CapabilityIDs  []string `json:"capability_ids"`
	ExpiresAtUnix  uint64   `json:"expires_at"`
	SpendingCapNRN *uint64  `json:"spending_cap_nrn,omitempty"`
	// RecordWriter is the SDK account address (signing.Address, default prefix,
	// lower-case bech32) of the per-Connection key the Stem signs records with
	// (T-287 v2.1). The owner signs it inside the grant; the private key never
	// leaves the Stem. omitempty keeps CanonicalGrant and CanonicalGrantV2
	// byte-identical for every grant without a writer, so existing signatures
	// still verify. Empty means the Stem may not write records.
	RecordWriter string `json:"record_writer,omitempty"`
}

// HasCapability reports whether the grant lists the capability id exactly.
func (g Grant) HasCapability(id string) bool {
	for _, c := range g.CapabilityIDs {
		if c == id {
			return true
		}
	}
	return false
}

// NormalizeRecordWriter returns the form of a writer address the owner signs:
// lower-case, and decoding as an SDK account address with the default prefix.
// Use it before SignGrant; VerifyStoredGrant refuses any other form, because the
// signed bytes cannot be normalised after signing. It is for UI and Stem input:
// a MIXED-case address (which BIP-173 decoding refuses) is accepted here after
// lower-casing, and the owner then signs the lower-case form.
func NormalizeRecordWriter(addr string) (string, error) {
	lower := strings.ToLower(strings.TrimSpace(addr))
	if err := validateRecordWriter(lower); err != nil {
		return "", err
	}
	return lower, nil
}

// validateRecordWriter accepts "" (no writer) or a lower-case address that
// decodes with the SDK default prefix.
func validateRecordWriter(w string) error {
	if w == "" {
		return nil
	}
	if w != strings.ToLower(w) {
		return fmt.Errorf("%w: not lower-case", ErrRecordWriter)
	}
	if _, err := signing.DecodeAddress(w, signing.DefaultAddressPrefix); err != nil {
		return fmt.Errorf("%w: %v", ErrRecordWriter, err)
	}
	return nil
}

// Record is the stored form: the grant plus the owner's signed envelope. The
// signed envelope's payload is the canonical grant, so a Stem that edits Grant
// breaks the signature.
type Record struct {
	Schema         string                `json:"schema"`
	Grant          Grant                 `json:"grant"`
	OwnerSignature signing.SignedMessage `json:"owner_signature"`
}

// CanonicalGrant is the v1 byte payload: the bare grant. encoding/json over these
// fixed structs (no maps) is deterministic, so signer and verifier derive the
// same bytes.
func CanonicalGrant(g Grant) ([]byte, error) {
	return json.Marshal(g)
}

// canonicalV2 is the v2 payload shape: the schema tag first, then the grant's
// fields (Grant is embedded, so encoding/json inlines them in declaration order).
type canonicalV2 struct {
	Schema string `json:"schema"`
	Grant
}

// CanonicalGrantV2 is the v2 byte payload the owner signs: the schema tag and the
// grant, device_id included. Signing the tag binds the version: a v2 signature
// never verifies as v1 bytes and the reverse.
func CanonicalGrantV2(g Grant) ([]byte, error) {
	return json.Marshal(canonicalV2{Schema: RecordSchemaV2, Grant: g})
}

// MaxGrantWindowSeconds caps a grant's validity window (OQ-32: 30 days).
const MaxGrantWindowSeconds int64 = 30 * 24 * 60 * 60

// SignGrant is the owner-side step: the owner's secp256k1 key signs the canonical
// v2 grant through the SDK envelope, and the result is the stored v2 record. A
// grant without a well-formed device_id is refused (ErrDeviceID). The envelope
// expiry must equal the grant's expires_at, which must be set
// (ErrEnvelopeExpiry): a shorter or a longer envelope is refused at write.
func SignGrant(ownerPriv []byte, chainID, nonce string, g Grant, issuedAt, expiresAt time.Time) (Record, error) {
	if err := validateRecordWriter(g.RecordWriter); err != nil {
		return Record{}, err
	}
	if !deviceIDPattern.MatchString(g.DeviceID) {
		return Record{}, ErrDeviceID
	}
	if exp := expiresAt.Unix(); g.ExpiresAtUnix == 0 || exp <= 0 || uint64(exp) != g.ExpiresAtUnix {
		return Record{}, fmt.Errorf("%w (envelope %d, grant %d)", ErrEnvelopeExpiry, exp, g.ExpiresAtUnix)
	}
	if w := expiresAt.Unix() - issuedAt.Unix(); w <= 0 || w > MaxGrantWindowSeconds {
		return Record{}, fmt.Errorf("%w (window %ds)", ErrExpiryWindow, w)
	}
	payload, err := CanonicalGrantV2(g)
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

// VerifyStoredGrant accepts only a v2 record signed by the pinned owner key over
// exactly the grant the record carries. The record's own copy of the grant is
// not trusted on its own: its canonical bytes must match the signed payload. A v1
// record is ErrV1Refused; a v2 record without a well-formed device_id is
// ErrDeviceID. A record whose envelope expiry differs from the grant's
// expires_at (or whose grant has none) fails closed with ErrEnvelopeExpiry and a
// logged reason; it is not rewritten.
func VerifyStoredGrant(rec Record, ownerPub []byte, chainID string, now time.Time) error {
	switch rec.Schema {
	case RecordSchemaV2:
	case RecordSchemaV1:
		return ErrV1Refused
	default:
		return ErrSchema
	}
	if !deviceIDPattern.MatchString(rec.Grant.DeviceID) {
		return ErrDeviceID
	}
	if len(rec.OwnerSignature.Signature) == 0 || len(rec.OwnerSignature.Envelope) == 0 {
		return ErrUnsigned
	}
	if !bytes.Equal(rec.OwnerSignature.PublicKey, ownerPub) {
		return ErrWrongSigner
	}
	env, err := signing.ParseMessageEnvelope(rec.OwnerSignature.Envelope)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrBadSignature, err)
	}
	if env.ExpiresAtUnix <= 0 || rec.Grant.ExpiresAtUnix == 0 || uint64(env.ExpiresAtUnix) != rec.Grant.ExpiresAtUnix {
		reasonLog("stemgrant: stored grant refused: envelope expiry differs from grant expiry",
			"reason", "envelope_expiry_mismatch", "grant_id", rec.Grant.GrantID, "stem_id", rec.Grant.StemID,
			"envelope_expires_at", env.ExpiresAtUnix, "grant_expires_at", rec.Grant.ExpiresAtUnix)
		return fmt.Errorf("%w (envelope %d, grant %d)", ErrEnvelopeExpiry, env.ExpiresAtUnix, rec.Grant.ExpiresAtUnix)
	}
	if w := env.ExpiresAtUnix - env.IssuedAtUnix; w <= 0 || w > MaxGrantWindowSeconds {
		return fmt.Errorf("%w (window %ds)", ErrExpiryWindow, w)
	}
	// Grant-level expiry is checked before the SDK window check: with the
	// envelope expiry equal to the grant expiry, an expired grant would
	// otherwise fail as a window error and never reach ErrExpired. A grant with
	// expires_at <= now is refused (expires_at == now is already expired).
	// The pre-1970 guard keeps a negative now on the signature path.
	if exp := rec.Grant.ExpiresAtUnix; now.Unix() >= 0 && exp <= uint64(now.Unix()) {
		return ErrExpired
	}
	payload, err := CanonicalGrantV2(rec.Grant)
	if err != nil {
		return err
	}
	if err := signing.VerifyMessagePayload(rec.OwnerSignature, GrantDomain, GrantPurpose, chainID, payload, now); err != nil {
		return fmt.Errorf("%w: %v", ErrBadSignature, err)
	}
	// A signed but malformed writer is refused too: no checker may compare a
	// record signature against an address that cannot be an SDK signer.
	if err := validateRecordWriter(rec.Grant.RecordWriter); err != nil {
		return err
	}
	return nil
}
