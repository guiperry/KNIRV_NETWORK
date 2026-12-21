package stemgrant

import (
	"crypto/rand"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/guiperry/knirv-sdk-go/signing"
)

// T-287 R0b: the record capability ids and the owner-signed record_writer.
// Writer keys are fresh crypto/rand keys; no key file, vault or issuer key is read.

// writerAddr returns the SDK account address of a fresh random secp256k1 key,
// with the given prefix.
func writerAddr(t *testing.T, prefix string) string {
	t.Helper()
	for i := 0; i < 8; i++ {
		priv := make([]byte, 32)
		if _, err := rand.Read(priv); err != nil {
			t.Fatal(err)
		}
		s, err := signing.NewLocalSigner(priv)
		if err != nil {
			continue // out-of-range scalar: draw again
		}
		addr, err := signing.Address(s.PublicKey(), prefix)
		if err != nil {
			t.Fatalf("address: %v", err)
		}
		return addr
	}
	t.Fatal("no usable random key in 8 draws")
	return ""
}

// signRaw signs the v2 canonical bytes of g directly through the SDK envelope,
// bypassing SignGrant's own checks, so the verifier is tested on its own.
func signRaw(t *testing.T, priv []byte, g Grant) Record {
	t.Helper()
	payload, err := CanonicalGrantV2(g)
	if err != nil {
		t.Fatal(err)
	}
	return signPayload(t, priv, g, payload)
}

func signPayload(t *testing.T, priv []byte, g Grant, payload []byte) Record {
	t.Helper()
	signed, err := signing.SignMessage(priv, signing.MessageEnvelope{
		SchemaVersion: signing.MessageSchemaVersion, Domain: GrantDomain, Purpose: GrantPurpose,
		ChainID: testChain, Nonce: "nonce-rw", IssuedAtUnix: base.Add(-time.Minute).Unix(),
		ExpiresAtUnix: base.Add(time.Hour).Unix(), Payload: payload,
	})
	if err != nil {
		t.Fatalf("SignMessage: %v", err)
	}
	return Record{Schema: RecordSchema, Grant: g, OwnerSignature: signed}
}

// goldenNoWriter is CanonicalGrant(sampleGrant()) as the pre-R0b code produced it.
const goldenNoWriter = `{"grant_id":"grant-1","cortex_id":"cortex-1","stem_id":"stem-1","device_id":"dev-0123456789abcdef0123456789abcdef","scopes":{"resource_pointers":["knirv://repo/main"],"record_types":["note"]},"capability_ids":["cap.test-runner"],"expires_at":1790003600,"spending_cap_nrn":500}`

// The canonical bytes of a grant without a writer are unchanged, and a grant with
// a writer adds exactly one trailing field.
func TestCanonicalGrantUnchangedWithoutWriter(t *testing.T) {
	got, err := CanonicalGrant(sampleGrant())
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != goldenNoWriter {
		t.Fatalf("canonical bytes changed for a grant without a writer:\n got %s\nwant %s", got, goldenNoWriter)
	}
	g := sampleGrant()
	g.RecordWriter = writerAddr(t, signing.DefaultAddressPrefix)
	with, err := CanonicalGrant(g)
	if err != nil {
		t.Fatal(err)
	}
	want := strings.TrimSuffix(goldenNoWriter, "}") + `,"record_writer":"` + g.RecordWriter + `"}`
	if string(with) != want {
		t.Fatalf("canonical bytes with a writer:\n got %s\nwant %s", with, want)
	}
}

// A v1 record (bare grant signed, schema v1) is refused: HEAD accepts only v2.
func TestV1SignedRecordRefused(t *testing.T) {
	g := sampleGrant()
	payload, err := CanonicalGrant(g)
	if err != nil {
		t.Fatal(err)
	}
	rec := signPayload(t, fixedKey(0x11), g, payload)
	rec.Schema = RecordSchemaV1
	if err := VerifyStoredGrant(rec, rec.OwnerSignature.PublicKey, testChain, base); !errors.Is(err, ErrV1Refused) {
		t.Fatalf("a v1 record must be ErrV1Refused: got %v", err)
	}
}

// A v2 grant without a record_writer (the pre-R0b signed shape) still verifies:
// the writer field is omitted from the bytes when empty.
func TestWriterlessV2GrantStillVerifies(t *testing.T) {
	g := sampleGrant()
	payload, err := CanonicalGrantV2(g)
	if err != nil {
		t.Fatal(err)
	}
	rec := signPayload(t, fixedKey(0x11), g, payload)
	if err := VerifyStoredGrant(rec, rec.OwnerSignature.PublicKey, testChain, base); err != nil {
		t.Fatalf("a writer-free v2 grant must still verify: %v", err)
	}
}

// record_writer must be a lower-case SDK address with the default prefix, at sign
// time and at verify time (a signed malformed writer is refused too).
func TestRecordWriterMustDecode(t *testing.T) {
	good := writerAddr(t, signing.DefaultAddressPrefix)
	bad := map[string]string{
		"hex address":    "0x" + strings.Repeat("ab", 20),
		"upper-case":     strings.ToUpper(good),
		"wrong prefix":   writerAddr(t, "cosmos"),
		"truncated":      good[:len(good)-3],
		"inner space":    good[:6] + " " + good[6:],
		"not an address": "stem-writer",
	}
	for name, w := range bad {
		g := sampleGrant()
		g.RecordWriter = w
		if _, err := SignGrant(fixedKey(0x11), testChain, "nonce-rw", g, base.Add(-time.Minute), base.Add(time.Hour)); !errors.Is(err, ErrRecordWriter) {
			t.Fatalf("%s: SignGrant signed a malformed writer: got %v", name, err)
		}
		rec := signRaw(t, fixedKey(0x11), g)
		if err := VerifyStoredGrant(rec, rec.OwnerSignature.PublicKey, testChain, base); !errors.Is(err, ErrRecordWriter) {
			t.Fatalf("%s: signed malformed writer accepted by the verifier: got %v", name, err)
		}
	}
	// Control: a lower-case default-prefix address signs and verifies.
	g := sampleGrant()
	g.RecordWriter = good
	rec, err := SignGrant(fixedKey(0x11), testChain, "nonce-rw", g, base.Add(-time.Minute), base.Add(time.Hour))
	if err != nil {
		t.Fatalf("a valid writer must sign: %v", err)
	}
	if err := VerifyStoredGrant(rec, rec.OwnerSignature.PublicKey, testChain, base); err != nil {
		t.Fatalf("a valid writer must verify: %v", err)
	}
	if rec.Grant.RecordWriter != good {
		t.Fatalf("writer changed: %q", rec.Grant.RecordWriter)
	}
}

// NormalizeRecordWriter lower-cases and validates; it refuses what cannot decode.
func TestNormalizeRecordWriter(t *testing.T) {
	good := writerAddr(t, signing.DefaultAddressPrefix)
	got, err := NormalizeRecordWriter("  " + strings.ToUpper(good) + " ")
	if err != nil || got != good {
		t.Fatalf("normalize upper-case: got %q, %v; want %q", got, err, good)
	}
	if _, err := NormalizeRecordWriter("0x" + strings.Repeat("cd", 20)); !errors.Is(err, ErrRecordWriter) {
		t.Fatalf("normalize hex: got %v, want ErrRecordWriter", err)
	}
	if got, err := NormalizeRecordWriter(""); err != nil || got != "" {
		t.Fatalf("empty writer means none: got %q, %v", got, err)
	}
}

// The writer is inside the owner's signature: a Stem cannot change, drop or add it.
func TestRecordWriterBoundBySignature(t *testing.T) {
	a := writerAddr(t, signing.DefaultAddressPrefix)
	b := writerAddr(t, signing.DefaultAddressPrefix)
	g := sampleGrant()
	g.RecordWriter = a
	rec, err := SignGrant(fixedKey(0x11), testChain, "nonce-rw", g, base.Add(-time.Minute), base.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	pin := rec.OwnerSignature.PublicKey
	for name, w := range map[string]string{"changed": b, "dropped": ""} {
		edited := rec
		edited.Grant.RecordWriter = w
		if err := VerifyStoredGrant(edited, pin, testChain, base); !errors.Is(err, ErrBadSignature) {
			t.Fatalf("%s: edited writer accepted: got %v, want ErrBadSignature", name, err)
		}
	}
	plain, _ := ownedRecord(t, fixedKey(0x11))
	plain.Grant.RecordWriter = a
	if err := VerifyStoredGrant(plain, pin, testChain, base); !errors.Is(err, ErrBadSignature) {
		t.Fatalf("added: edited writer accepted: got %v, want ErrBadSignature", err)
	}
}

// The record capability ids are fixed strings; HasCapability matches exactly.
func TestRecordCapabilityIDs(t *testing.T) {
	if CapabilityRecordWrite != "record:write" || CapabilityRecordRead != "record:read" {
		t.Fatalf("record capability ids changed: %q %q", CapabilityRecordWrite, CapabilityRecordRead)
	}
	g := sampleGrant()
	if g.HasCapability(CapabilityRecordWrite) || g.HasCapability(CapabilityRecordRead) {
		t.Fatal("sample grant has no record capability")
	}
	g.CapabilityIDs = append(g.CapabilityIDs, CapabilityRecordWrite, "record:read-all")
	if !g.HasCapability(CapabilityRecordWrite) {
		t.Fatal("HasCapability missed record:write")
	}
	if g.HasCapability(CapabilityRecordRead) {
		t.Fatal("HasCapability matched a prefix (record:read-all is not record:read)")
	}
}

// The proto mirror pins record_writer as field 9 of CapabilityGrant, and no
// field number in the message is used twice (spec §4.3: numbers never reused).
func TestProtoRecordWriterFieldPinned(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "..", "..", "shared-proto", "cortex", "v1", "cortex.proto"))
	if err != nil {
		t.Fatalf("read cortex.proto: %v", err)
	}
	src := string(data)
	start := strings.Index(src, "message CapabilityGrant {")
	if start < 0 {
		t.Fatal("cortex.proto has no CapabilityGrant message")
	}
	end := strings.Index(src[start:], "\n}")
	if end < 0 {
		t.Fatal("CapabilityGrant message not closed")
	}
	field := regexp.MustCompile(`(?m)^\s*(?:optional\s+|repeated\s+)?[A-Za-z0-9_.]+\s+([a-z0-9_]+)\s*=\s*([0-9]+)\s*;`)
	byNum := map[string]string{}
	for _, m := range field.FindAllStringSubmatch(src[start:start+end], -1) {
		if prev, dup := byNum[m[2]]; dup {
			t.Fatalf("CapabilityGrant field number %s used twice (%s, %s)", m[2], prev, m[1])
		}
		byNum[m[2]] = m[1]
	}
	if byNum["9"] != "record_writer" {
		t.Fatalf("CapabilityGrant field 9 = %q, want record_writer", byNum["9"])
	}
	if len(byNum) != 9 {
		t.Fatalf("CapabilityGrant has %d fields, want 9: %v", len(byNum), byNum)
	}
}
