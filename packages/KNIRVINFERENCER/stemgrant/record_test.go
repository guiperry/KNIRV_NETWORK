package stemgrant

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/guiperry/knirv-sdk-go/signing"
)

// TestMain seeds the SDK WASM core from the repo's pinned dist (0.2.2, digest
// matches the SDK stamp), the same way pkg/models does, unless the caller set it.
func TestMain(m *testing.M) {
	cleanup := func() {}
	if os.Getenv("KNIRV_SDK_DATA_DIR") == "" {
		src := filepath.Join("..", "..", "KNIRVSDK", "dist", "0.2.2", "knirv_core.wasm")
		if data, err := os.ReadFile(src); err == nil {
			if dir, err := os.MkdirTemp("", "stemgrant-core-"); err == nil &&
				os.MkdirAll(filepath.Join(dir, "0.2.2"), 0o700) == nil &&
				os.WriteFile(filepath.Join(dir, "0.2.2", "knirv_core.wasm"), data, 0o600) == nil {
				os.Setenv("KNIRV_SDK_DATA_DIR", dir)
				cleanup = func() { os.RemoveAll(dir) }
			}
		}
	}
	code := m.Run()
	cleanup()
	os.Exit(code)
}

const testChain = "knirv-test-1"

// testDeviceID is a well-formed synthetic T-226 device id (no real device).
const testDeviceID = "dev-0123456789abcdef0123456789abcdef"

var base = time.Unix(1790000000, 0).UTC()

// fixedKey returns a 32-byte secp256k1 scalar filled with b (well below the curve order).
func fixedKey(b byte) []byte {
	k := make([]byte, 32)
	for i := range k {
		k[i] = b
	}
	return k
}

func sampleGrant() Grant {
	limit := uint64(500)
	return Grant{
		GrantID:        "grant-1",
		CortexID:       "cortex-1",
		StemID:         "stem-1",
		DeviceID:       testDeviceID,
		Scopes:         Scope{ResourcePointers: []string{"knirv://repo/main"}, RecordTypes: []string{"note"}},
		CapabilityIDs:  []string{"cap.test-runner"},
		ExpiresAtUnix:  uint64(base.Add(time.Hour).Unix()),
		SpendingCapNRN: &limit,
	}
}

// ownedRecord signs sampleGrant with priv and returns the record plus the
// owner public key that a verifier would pin for it.
func ownedRecord(t *testing.T, priv []byte) (Record, []byte) {
	t.Helper()
	rec, err := SignGrant(priv, testChain, "nonce-1", sampleGrant(), base.Add(-time.Minute), base.Add(time.Hour))
	if err != nil {
		t.Fatalf("SignGrant: %v", err)
	}
	return rec, rec.OwnerSignature.PublicKey
}

func TestValidOwnerSignatureAccepted(t *testing.T) {
	rec, pin := ownedRecord(t, fixedKey(0x11))
	if err := VerifyStoredGrant(rec, pin, testChain, base); err != nil {
		t.Fatalf("valid owner signature rejected: %v", err)
	}
}

func TestUnsignedRejected(t *testing.T) {
	rec, pin := ownedRecord(t, fixedKey(0x11))
	rec.OwnerSignature = signing.SignedMessage{}
	if err := VerifyStoredGrant(rec, pin, testChain, base); !errors.Is(err, ErrUnsigned) {
		t.Fatalf("unsigned record: want ErrUnsigned, got %v", err)
	}
}

func TestStemEditedCopyRejected(t *testing.T) {
	rec, pin := ownedRecord(t, fixedKey(0x11))
	// The Stem widens the grant after the owner signed it.
	rec.Grant.CapabilityIDs = append(rec.Grant.CapabilityIDs, "cap.deploy")
	if err := VerifyStoredGrant(rec, pin, testChain, base); !errors.Is(err, ErrBadSignature) {
		t.Fatalf("Stem-edited copy: want ErrBadSignature, got %v", err)
	}
}

func TestWrongSignerRejected(t *testing.T) {
	// Signed by a different key than the pinned owner (e.g. a Stem re-signing).
	rec, _ := ownedRecord(t, fixedKey(0x22))
	_, ownerPin := ownedRecord(t, fixedKey(0x11))
	if err := VerifyStoredGrant(rec, ownerPin, testChain, base); !errors.Is(err, ErrWrongSigner) {
		t.Fatalf("wrong signer: want ErrWrongSigner, got %v", err)
	}
}

// expiringRecord signs sampleGrant with the grant-level ExpiresAtUnix set to
// grantExpiry. The envelope expiry equals it (C0 r1: the two must be equal).
func expiringRecord(t *testing.T, grantExpiry uint64) (Record, []byte) {
	t.Helper()
	g := sampleGrant()
	g.ExpiresAtUnix = grantExpiry
	rec, err := SignGrant(fixedKey(0x11), testChain, "nonce-grant-expiry", g, base.Add(-time.Minute), time.Unix(int64(grantExpiry), 0))
	if err != nil {
		t.Fatalf("SignGrant: %v", err)
	}
	return rec, rec.OwnerSignature.PublicKey
}

// (e) Forged or corrupted signature bytes are rejected.
func TestForgedSignatureBytesRejected(t *testing.T) {
	cases := map[string]func(sig []byte) []byte{
		"flipped-bit": func(sig []byte) []byte {
			out := append([]byte(nil), sig...)
			out[len(out)/2] ^= 0x01
			return out
		},
		"truncated": func(sig []byte) []byte { return append([]byte(nil), sig[:len(sig)/2]...) },
		"zeroed":    func(sig []byte) []byte { return make([]byte, len(sig)) },
	}
	for name, corrupt := range cases {
		t.Run(name, func(t *testing.T) {
			rec, pin := ownedRecord(t, fixedKey(0x11))
			rec.OwnerSignature.Signature = corrupt(rec.OwnerSignature.Signature)
			if err := VerifyStoredGrant(rec, pin, testChain, base); !errors.Is(err, ErrBadSignature) {
				t.Fatalf("%s signature: want ErrBadSignature, got %v", name, err)
			}
		})
	}
}

// (e) Tampered envelope fields are rejected: the grant fields the envelope
// signs (scope, SpendingCapNRN, CapabilityIDs), the envelope bytes, and the
// chain ID the verifier checks against.
func TestTamperedEnvelopeFieldsRejected(t *testing.T) {
	otherCap := uint64(9999)
	cases := map[string]func(r *Record){
		"scope-resource-pointers": func(r *Record) { r.Grant.Scopes.ResourcePointers = []string{"knirv://repo/other"} },
		"scope-record-types":      func(r *Record) { r.Grant.Scopes.RecordTypes = []string{"secret"} },
		"spending-cap-nrn":        func(r *Record) { r.Grant.SpendingCapNRN = &otherCap },
		"spending-cap-removed":    func(r *Record) { r.Grant.SpendingCapNRN = nil },
		"capability-ids":          func(r *Record) { r.Grant.CapabilityIDs = []string{"cap.deploy"} },
		"envelope-bytes": func(r *Record) {
			env := append([]byte(nil), r.OwnerSignature.Envelope...)
			env[len(env)-2] ^= 0x01
			r.OwnerSignature.Envelope = env
		},
	}
	for name, tamper := range cases {
		t.Run(name, func(t *testing.T) {
			rec, pin := ownedRecord(t, fixedKey(0x11))
			tamper(&rec)
			if err := VerifyStoredGrant(rec, pin, testChain, base); !errors.Is(err, ErrBadSignature) {
				t.Fatalf("%s tampered: want ErrBadSignature, got %v", name, err)
			}
		})
	}

	t.Run("chain-id", func(t *testing.T) {
		rec, pin := ownedRecord(t, fixedKey(0x11))
		if err := VerifyStoredGrant(rec, pin, "knirv-other-1", base); !errors.Is(err, ErrBadSignature) {
			t.Fatalf("chain-id mismatch: want ErrBadSignature, got %v", err)
		}
	})
}

// (f) Grant-level expiry (C0 r1): a grant without expires_at cannot be signed
// (its envelope always expires), and a grant at or past its expires_at is
// refused, including exactly now (boundary). The envelope expires at the same
// second; the grant check runs before the SDK signature, so the refusal is
// ErrExpired exactly.
func TestGrantExpiryVerify(t *testing.T) {
	g := sampleGrant()
	g.ExpiresAtUnix = 0
	if _, err := SignGrant(fixedKey(0x11), testChain, "nonce-zero", g, base.Add(-time.Minute), base.Add(time.Hour)); !errors.Is(err, ErrEnvelopeExpiry) {
		t.Fatalf("zero grant expiry: want ErrEnvelopeExpiry at write, got %v", err)
	}

	exp := uint64(base.Add(time.Hour).Unix())
	rec, pin := expiringRecord(t, exp)
	if err := VerifyStoredGrant(rec, pin, testChain, base); err != nil {
		t.Fatalf("control: unexpired grant rejected: %v", err)
	}
	if err := VerifyStoredGrant(rec, pin, testChain, base.Add(time.Hour-time.Second)); err != nil {
		t.Fatalf("one second before expiry: want accepted, got %v", err)
	}
	if err := VerifyStoredGrant(rec, pin, testChain, base.Add(time.Hour)); !errors.Is(err, ErrExpired) {
		t.Fatalf("expires == now: want ErrExpired, got %v", err)
	}
	if err := VerifyStoredGrant(rec, pin, testChain, base.Add(2*time.Hour)); !errors.Is(err, ErrExpired) {
		t.Fatalf("expired grant: want ErrExpired, got %v", err)
	}
}
