package stemgrant

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"testing"
	"time"

	"github.com/guiperry/knirv-sdk-go/signing"
)

// T-231 C0: stem grant v2 (device_id, signed schema tag). Synthetic keys only.

// goldenGrant is fixed: its canonical bytes are pinned below (computed
// independently of this package from the documented field order).
func goldenGrant() Grant {
	limit := uint64(500)
	return Grant{
		GrantID:        "grant-golden-1",
		CortexID:       "cortex-golden",
		StemID:         "stem-golden",
		DeviceID:       "dev-0123456789abcdef0123456789abcdef",
		Scopes:         Scope{ResourcePointers: []string{"knirv://repo/main"}, RecordTypes: []string{"note"}},
		CapabilityIDs:  []string{"cap.test-runner"},
		ExpiresAtUnix:  1790003600,
		SpendingCapNRN: &limit,
	}
}

const (
	goldenV2Canonical = `{"schema":"knirv.stem_grant.v2","grant_id":"grant-golden-1","cortex_id":"cortex-golden","stem_id":"stem-golden","device_id":"dev-0123456789abcdef0123456789abcdef","scopes":{"resource_pointers":["knirv://repo/main"],"record_types":["note"]},"capability_ids":["cap.test-runner"],"expires_at":1790003600,"spending_cap_nrn":500}`
	goldenV2SHA256    = "0144e670b37426091825845b307282704edda1dac9e1688008ef1cfc28f67b84"
	// goldenV1SHA256 is the same grant without device_id under the v1 rule (bare
	// grant): v1 bytes are unchanged by C0.
	goldenV1SHA256 = "d2cec6f11ef42c721a621d87aae6a20b3dee582bcb961622794b13a6d08fb986"
)

// signGrantV1 is the TEST-ONLY v1 writer (no production v1 writer exists after C0).
func signGrantV1(t *testing.T, ownerPriv []byte, g Grant) Record {
	t.Helper()
	payload, err := CanonicalGrant(g)
	if err != nil {
		t.Fatal(err)
	}
	signed, err := signing.SignMessage(ownerPriv, signing.MessageEnvelope{
		SchemaVersion: signing.MessageSchemaVersion, Domain: GrantDomain, Purpose: GrantPurpose,
		ChainID: testChain, Nonce: "nonce-v1", IssuedAtUnix: base.Add(-time.Minute).Unix(),
		ExpiresAtUnix: base.Add(time.Hour).Unix(), Payload: payload,
	})
	if err != nil {
		t.Fatal(err)
	}
	return Record{Schema: RecordSchemaV1, Grant: g, OwnerSignature: signed}
}

// verifyStoredGrantV1 is the TEST-ONLY v1 check: the v1 payload rule (bare grant,
// no device_id) through the same SDK verifier.
func verifyStoredGrantV1(rec Record, ownerPub []byte, now time.Time) error {
	if rec.Schema != RecordSchemaV1 || rec.Grant.DeviceID != "" {
		return ErrSchema
	}
	payload, err := CanonicalGrant(rec.Grant)
	if err != nil {
		return err
	}
	if string(rec.OwnerSignature.PublicKey) != string(ownerPub) {
		return ErrWrongSigner
	}
	return signing.VerifyMessagePayload(rec.OwnerSignature, GrantDomain, GrantPurpose, testChain, payload, now)
}

func TestStemGrantV2GoldenCanonical(t *testing.T) {
	b, err := CanonicalGrantV2(goldenGrant())
	if err != nil {
		t.Fatal(err)
	}
	if string(b) != goldenV2Canonical {
		t.Fatalf("v2 canonical bytes changed:\n got %s\nwant %s", b, goldenV2Canonical)
	}
	if s := sha256.Sum256(b); hex.EncodeToString(s[:]) != goldenV2SHA256 {
		t.Fatalf("v2 canonical sha256 = %x, want %s", s, goldenV2SHA256)
	}
	g := goldenGrant()
	g.DeviceID = ""
	b1, err := CanonicalGrant(g)
	if err != nil {
		t.Fatal(err)
	}
	if s := sha256.Sum256(b1); hex.EncodeToString(s[:]) != goldenV1SHA256 {
		t.Fatalf("v1 canonical sha256 = %x, want %s (v1 bytes must not change)", s, goldenV1SHA256)
	}
	// The signature over the golden grant is deterministic and verifies; its sha is
	// printed so the first gate run can pin it (the signer cannot be run outside a gate).
	rec1, err := SignGrant(fixedKey(0x11), testChain, "nonce-golden", goldenGrant(), base.Add(-time.Minute), base.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	rec2, err := SignGrant(fixedKey(0x11), testChain, "nonce-golden", goldenGrant(), base.Add(-time.Minute), base.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if string(rec1.OwnerSignature.Signature) != string(rec2.OwnerSignature.Signature) {
		t.Fatal("v2 golden signature is not deterministic")
	}
	if err := VerifyStoredGrant(rec1, rec1.OwnerSignature.PublicKey, testChain, base); err != nil {
		t.Fatalf("golden v2 record must verify: %v", err)
	}
	ss := sha256.Sum256(rec1.OwnerSignature.Signature)
	t.Logf("T295_GOLDEN_SIG_SHA256=%x", ss)
}

func TestDeviceIDSigned(t *testing.T) {
	rec, err := SignGrant(fixedKey(0x11), testChain, "nonce-dev", goldenGrant(), base.Add(-time.Minute), base.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	pin := rec.OwnerSignature.PublicKey
	rec.Grant.DeviceID = "dev-ffffffffffffffffffffffffffffffff"
	if err := VerifyStoredGrant(rec, pin, testChain, base); !errors.Is(err, ErrBadSignature) {
		t.Fatalf("an edited device_id must break the signature: got %v", err)
	}
}

func TestStemGrantV2RequiresDeviceID(t *testing.T) {
	rec, err := SignGrant(fixedKey(0x11), testChain, "nonce-req", goldenGrant(), base.Add(-time.Minute), base.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	pin := rec.OwnerSignature.PublicKey
	rec.Grant.DeviceID = ""
	if err := VerifyStoredGrant(rec, pin, testChain, base); !errors.Is(err, ErrDeviceID) {
		t.Fatalf("a v2 record without device_id must be ErrDeviceID: got %v", err)
	}
}

func TestStemGrantV2DeviceIDShape(t *testing.T) {
	for _, bad := range []string{"dev-XYZ", "dev-0123456789ABCDEF0123456789ABCDEF", "0123456789abcdef0123456789abcdef", "dev-0123456789abcdef0123456789abcde", "dev-0123456789abcdef0123456789abcdef0", " dev-0123456789abcdef0123456789abcdef"} {
		g := goldenGrant()
		g.DeviceID = bad
		if _, err := SignGrant(fixedKey(0x11), testChain, "nonce-shape", g, base.Add(-time.Minute), base.Add(time.Hour)); !errors.Is(err, ErrDeviceID) {
			t.Fatalf("SignGrant must refuse device_id %q: got %v", bad, err)
		}
		rec, err := SignGrant(fixedKey(0x11), testChain, "nonce-shape-ok", goldenGrant(), base.Add(-time.Minute), base.Add(time.Hour))
		if err != nil {
			t.Fatal(err)
		}
		rec.Grant.DeviceID = bad
		if err := VerifyStoredGrant(rec, rec.OwnerSignature.PublicKey, testChain, base); !errors.Is(err, ErrDeviceID) {
			t.Fatalf("VerifyStoredGrant must refuse device_id %q as ErrDeviceID: got %v", bad, err)
		}
	}
}

func TestSignGrantRefusesMissingDeviceID(t *testing.T) {
	g := goldenGrant()
	g.DeviceID = ""
	if _, err := SignGrant(fixedKey(0x11), testChain, "nonce-missing", g, base.Add(-time.Minute), base.Add(time.Hour)); !errors.Is(err, ErrDeviceID) {
		t.Fatalf("SignGrant must refuse a grant without device_id: got %v", err)
	}
	rec, err := SignGrant(fixedKey(0x11), testChain, "nonce-ok", goldenGrant(), base.Add(-time.Minute), base.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if rec.Schema != RecordSchemaV2 || RecordSchema != RecordSchemaV2 {
		t.Fatalf("writers must produce %s, got record %q / RecordSchema %q", RecordSchemaV2, rec.Schema, RecordSchema)
	}
}

func TestStemGrantV1StillVerifies(t *testing.T) {
	g := goldenGrant()
	g.DeviceID = ""
	rec := signGrantV1(t, fixedKey(0x11), g)
	if err := verifyStoredGrantV1(rec, rec.OwnerSignature.PublicKey, base); err != nil {
		t.Fatalf("a v1 record must still verify under the test-only v1 rule: %v", err)
	}
}

func TestStemGrantV1RefusedByVerifyStoredGrant(t *testing.T) {
	g := goldenGrant()
	g.DeviceID = ""
	rec := signGrantV1(t, fixedKey(0x11), g)
	if err := VerifyStoredGrant(rec, rec.OwnerSignature.PublicKey, testChain, base); !errors.Is(err, ErrV1Refused) {
		t.Fatalf("VerifyStoredGrant must refuse v1 with ErrV1Refused: got %v", err)
	}
	// Relabelled across versions: neither direction verifies.
	v2, err := SignGrant(fixedKey(0x11), testChain, "nonce-relabel", goldenGrant(), base.Add(-time.Minute), base.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	v2.Schema = RecordSchemaV1
	if err := verifyStoredGrantV1(v2, v2.OwnerSignature.PublicKey, base); err == nil {
		t.Fatal("a v2 record relabelled v1 must not verify under the v1 rule")
	}
	gv1 := goldenGrant()
	rec1 := signGrantV1(t, fixedKey(0x11), gv1) // v1 bytes that happen to include a device_id
	rec1.Schema = RecordSchemaV2
	if err := VerifyStoredGrant(rec1, rec1.OwnerSignature.PublicKey, testChain, base); !errors.Is(err, ErrBadSignature) {
		t.Fatalf("v1-rule bytes relabelled v2 must fail the v2 signature check (signed schema tag): got %v", err)
	}
}

func TestWriteOwnerGrantRefusesV1(t *testing.T) {
	g := goldenGrant()
	g.DeviceID = ""
	rec := signGrantV1(t, fixedKey(0x11), g)
	dir := t.TempDir()
	if err := WriteOwnerGrant(dir, rec, rec.OwnerSignature.PublicKey, testChain, base); !errors.Is(err, ErrV1Refused) {
		t.Fatalf("a v1 record must not be written: got %v", err)
	}
}
