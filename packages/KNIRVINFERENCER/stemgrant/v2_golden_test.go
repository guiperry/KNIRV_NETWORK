package stemgrant

// T-231 C0 rebase: the v2 payload is the schema tag plus the v1 grant fields.
// These tests pin the wire shape without a hard-coded hash, so they stay true
// if the sample fixture moves.

import (
	"bytes"
	"errors"
	"testing"
	"time"
)

// TestV2PayloadIsSchemaTagPlusGrant: v2 is the schema tag followed by exactly
// the v1 grant bytes (same field order, same values).
func TestV2PayloadIsSchemaTagPlusGrant(t *testing.T) {
	g := sampleGrant()
	v1, err := CanonicalGrant(g)
	if err != nil {
		t.Fatalf("CanonicalGrant: %v", err)
	}
	v2, err := CanonicalGrantV2(g)
	if err != nil {
		t.Fatalf("CanonicalGrantV2: %v", err)
	}
	want := append([]byte(`{"schema":"`+RecordSchemaV2+`",`), v1[1:]...)
	if !bytes.Equal(v2, want) {
		t.Fatalf("v2 payload = %s, want %s", v2, want)
	}
	if !bytes.Contains(v1, []byte(g.DeviceID)) {
		t.Fatal("v1 payload lost the device id")
	}
}

// TestV2DeviceIDIsSigned: editing the device id breaks the owner signature.
func TestV2DeviceIDIsSigned(t *testing.T) {
	g := sampleGrant()
	rec, err := SignGrant(fixedKey(0x11), testChain, "nonce-golden", g, base.Add(-time.Minute), base.Add(time.Hour))
	if err != nil {
		t.Fatalf("SignGrant: %v", err)
	}
	rec.Grant.DeviceID = "dev-fedcba9876543210fedcba9876543210"
	if err := VerifyStoredGrant(rec, rec.OwnerSignature.PublicKey, testChain, base); !errors.Is(err, ErrBadSignature) {
		t.Fatalf("edited device id: %v, want a signature failure", err)
	}
}

// TestV2SignGrantRequiresDeviceID: a missing or malformed device id is refused
// at write.
func TestV2SignGrantRequiresDeviceID(t *testing.T) {
	for _, id := range []string{"", "device-1", "dev-XYZ"} {
		g := sampleGrant()
		g.DeviceID = id
		if _, err := SignGrant(fixedKey(0x11), testChain, "nonce-golden", g, base.Add(-time.Minute), base.Add(time.Hour)); !errors.Is(err, ErrDeviceID) {
			t.Fatalf("device %q: %v, want ErrDeviceID", id, err)
		}
	}
}

// TestV1RecordRefused: v1 is verifiable in tests only; the stored-record
// verifier refuses it, and an unknown schema is a schema error.
func TestV1RecordRefused(t *testing.T) {
	g := sampleGrant()
	rec, err := SignGrant(fixedKey(0x11), testChain, "nonce-golden", g, base.Add(-time.Minute), base.Add(time.Hour))
	if err != nil {
		t.Fatalf("SignGrant: %v", err)
	}
	rec.Schema = RecordSchemaV1
	if err := VerifyStoredGrant(rec, rec.OwnerSignature.PublicKey, testChain, base); !errors.Is(err, ErrV1Refused) {
		t.Fatalf("v1 record: %v, want ErrV1Refused", err)
	}
	rec.Schema = "knirv.stem_grant.v9"
	if err := VerifyStoredGrant(rec, rec.OwnerSignature.PublicKey, testChain, base); !errors.Is(err, ErrSchema) {
		t.Fatalf("unknown schema: %v, want ErrSchema", err)
	}
}
