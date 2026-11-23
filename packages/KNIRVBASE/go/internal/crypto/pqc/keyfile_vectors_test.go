package pqc_test

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/knirvcorp/knirvbase/internal/crypto/pqc"
)

// Shared key-file vectors (Rust core is the source of truth). Relative to this
// package directory: internal/crypto/pqc -> KNIRVBASE/testdata/keyfile.
const keyfileVectorDir = "../../../../testdata/keyfile"

// keyfileByteFields are the byte fields that must match across Rust, Go and TS.
var keyfileByteFields = []string{
	"kyber_public_key",
	"kyber_private_key",
	"mldsa_public_key",
	"mldsa_private_key",
}

func readKeyfileVector(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(keyfileVectorDir, name))
	if err != nil {
		t.Fatalf("read vector %s: %v", name, err)
	}
	return b
}

func decodeKeyfileObject(t *testing.T, raw []byte) map[string]json.RawMessage {
	t.Helper()
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(raw, &obj); err != nil {
		t.Fatalf("decode object: %v", err)
	}
	return obj
}

// TestKeyfileVectors_LegacyAndBase64DecodeIdentically: the legacy number-array
// vector and the base64 vector decode to the same byte fields.
func TestKeyfileVectors_LegacyAndBase64DecodeIdentically(t *testing.T) {
	var legacy, b64 pqc.PQCKeyPair
	if err := json.Unmarshal(readKeyfileVector(t, "pqc_key_legacy.json"), &legacy); err != nil {
		t.Fatalf("legacy vector: %v", err)
	}
	if err := json.Unmarshal(readKeyfileVector(t, "pqc_key_base64.json"), &b64); err != nil {
		t.Fatalf("base64 vector: %v", err)
	}
	if !bytes.Equal(legacy.KyberPublicKeyBytes, b64.KyberPublicKeyBytes) ||
		!bytes.Equal(legacy.KyberPrivateKeyBytes, b64.KyberPrivateKeyBytes) ||
		!bytes.Equal(legacy.DilithiumPublicKeyBytes, b64.DilithiumPublicKeyBytes) ||
		!bytes.Equal(legacy.DilithiumPrivateKeyBytes, b64.DilithiumPrivateKeyBytes) {
		t.Fatalf("legacy and base64 vectors decode to different byte fields")
	}
	if len(b64.KyberPublicKeyBytes) != 1184 || len(b64.DilithiumPrivateKeyBytes) != 32 {
		t.Fatalf("unexpected fixture lengths: kyber_pub=%d mldsa_priv=%d",
			len(b64.KyberPublicKeyBytes), len(b64.DilithiumPrivateKeyBytes))
	}
}

// TestKeyfileVectors_Base64RoundTripByteForByte: reading the base64 vector and
// writing it back produces the same base64 string for every byte field.
func TestKeyfileVectors_Base64RoundTripByteForByte(t *testing.T) {
	raw := readKeyfileVector(t, "pqc_key_base64.json")
	var kp pqc.PQCKeyPair
	if err := json.Unmarshal(raw, &kp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	out, err := kp.MarshalWithPrivateKeys()
	if err != nil {
		t.Fatalf("MarshalWithPrivateKeys: %v", err)
	}
	want := decodeKeyfileObject(t, raw)
	got := decodeKeyfileObject(t, out)
	for _, name := range keyfileByteFields {
		if !bytes.Equal(got[name], want[name]) {
			t.Errorf("%s: got %s want %s", name, got[name], want[name])
		}
	}
}

// TestKeyfileVectors_LegacyRewritesAsBase64: reading the legacy vector and
// writing it emits base64 strings identical to the base64 vector (never arrays).
func TestKeyfileVectors_LegacyRewritesAsBase64(t *testing.T) {
	var kp pqc.PQCKeyPair
	if err := json.Unmarshal(readKeyfileVector(t, "pqc_key_legacy.json"), &kp); err != nil {
		t.Fatalf("decode legacy: %v", err)
	}
	out, err := kp.MarshalWithPrivateKeys()
	if err != nil {
		t.Fatalf("MarshalWithPrivateKeys: %v", err)
	}
	want := decodeKeyfileObject(t, readKeyfileVector(t, "pqc_key_base64.json"))
	got := decodeKeyfileObject(t, out)
	for _, name := range keyfileByteFields {
		if len(got[name]) == 0 || got[name][0] != '"' {
			t.Errorf("%s must be written as a base64 string, got %s", name, got[name])
		}
		if !bytes.Equal(got[name], want[name]) {
			t.Errorf("%s: got %s want %s", name, got[name], want[name])
		}
	}
}
