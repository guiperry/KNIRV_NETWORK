package pqc_test

import (
	"bytes"
	"encoding/json"
	"testing"

	"github.com/knirvcorp/knirvbase/internal/crypto/pqc"
)

// rustSignatureVector is the ML-DSA-65 signature the Rust core made from the seed
// in rust_mldsa_seed_v2.json. Fake fixture; see testdata/keyfile.
type rustSignatureVector struct {
	Message   []byte `json:"message"`
	Signature []byte `json:"signature"`
}

// loadRustSeedVector loads the Rust-written key file and returns it with its raw bytes.
func loadRustSeedVector(t *testing.T) (*pqc.PQCKeyPair, []byte) {
	t.Helper()
	raw := readKeyfileVector(t, "rust_mldsa_seed_v2.json")
	kp, err := pqc.LoadPQCKeyPair(raw)
	if err != nil {
		t.Fatalf("LoadPQCKeyPair(rust seed vector): %v", err)
	}
	return kp, raw
}

// TestRustSeedVector_LoadsExpandsAndVerifies: the Rust-written file (32-byte seed in
// mldsa_private_key) loads, the seed expands to the full ML-DSA-65 secret key, the
// derived public key equals the mldsa_public_key Rust wrote, and the Rust signature
// verifies. Go also signs with the expanded key and verifies its own signature.
func TestRustSeedVector_LoadsExpandsAndVerifies(t *testing.T) {
	kp, raw := loadRustSeedVector(t)

	var fixture pqc.PQCKeyPair
	if err := json.Unmarshal(raw, &fixture); err != nil {
		t.Fatalf("decode fixture: %v", err)
	}
	if len(fixture.DilithiumPrivateKeyBytes) != 32 {
		t.Fatalf("fixture mldsa_private_key is %d bytes, want the 32-byte seed", len(fixture.DilithiumPrivateKeyBytes))
	}
	if len(kp.DilithiumPrivateKeyBytes) != 4032 {
		t.Fatalf("expanded ML-DSA-65 secret key is %d bytes, want 4032", len(kp.DilithiumPrivateKeyBytes))
	}
	if !bytes.Equal(kp.DilithiumPublicKeyBytes, fixture.DilithiumPublicKeyBytes) {
		t.Fatalf("public key derived from the seed differs from the Rust-written mldsa_public_key")
	}

	var vec rustSignatureVector
	if err := json.Unmarshal(readKeyfileVector(t, "rust_mldsa_seed_v2.signature.json"), &vec); err != nil {
		t.Fatalf("decode signature vector: %v", err)
	}
	if !kp.Verify(vec.Message, vec.Signature) {
		t.Fatalf("Rust-made signature does not verify under the Go binding")
	}
	sig, err := kp.Sign(vec.Message)
	if err != nil {
		t.Fatalf("Sign with expanded seed key: %v", err)
	}
	if !kp.Verify(vec.Message, sig) {
		t.Fatalf("Go signature with the expanded seed key does not verify")
	}

	// A loaded seed file rewrites (in this binding's form) and loads again.
	rewritten, err := kp.MarshalWithPrivateKeys()
	if err != nil {
		t.Fatalf("MarshalWithPrivateKeys: %v", err)
	}
	again, err := pqc.LoadPQCKeyPair(rewritten)
	if err != nil {
		t.Fatalf("reload of rewritten key file: %v", err)
	}
	if !again.Verify(vec.Message, sig) {
		t.Fatalf("reloaded key file no longer verifies its signature")
	}
}

// TestRustSeedVector_MismatchedPublicKeyRefused: a seed whose derived public key does
// not match the stored mldsa_public_key is refused, not guessed at.
func TestRustSeedVector_MismatchedPublicKeyRefused(t *testing.T) {
	_, raw := loadRustSeedVector(t)
	other, err := pqc.GeneratePQCKeyPair("other", "signature")
	if err != nil {
		t.Fatalf("GeneratePQCKeyPair: %v", err)
	}
	obj := decodeKeyfileObject(t, raw)
	if obj["mldsa_public_key"], err = json.Marshal(other.DilithiumPublicKeyBytes); err != nil {
		t.Fatalf("marshal replacement public key: %v", err)
	}
	mutated, err := json.Marshal(obj)
	if err != nil {
		t.Fatalf("marshal mutated key file: %v", err)
	}
	if _, err := pqc.LoadPQCKeyPair(mutated); err == nil {
		t.Fatalf("key file with a public key that does not match the seed loaded; want refusal")
	}
}

// TestRustSeedVector_WrongHeaderRefused: a wrong format string, or the legacy
// algorithm name under the v2 format, is refused.
func TestRustSeedVector_WrongHeaderRefused(t *testing.T) {
	_, raw := loadRustSeedVector(t)
	cases := map[string]func(map[string]json.RawMessage){
		"format knirv-pqc-key/v1": func(o map[string]json.RawMessage) { o["format"] = json.RawMessage(`"knirv-pqc-key/v1"`) },
		"empty format":            func(o map[string]json.RawMessage) { o["format"] = json.RawMessage(`""`) },
		"missing format":          func(o map[string]json.RawMessage) { delete(o, "format") },
		"legacy algorithm name":   func(o map[string]json.RawMessage) { o["algorithm"] = json.RawMessage(`"Kyber-768+ML-DSA-65"`) },
	}
	for name, edit := range cases {
		obj := decodeKeyfileObject(t, raw)
		edit(obj)
		mutated, err := json.Marshal(obj)
		if err != nil {
			t.Fatalf("%s: marshal: %v", name, err)
		}
		if _, err := pqc.LoadPQCKeyPair(mutated); err == nil {
			t.Fatalf("%s: key file loaded; want refusal", name)
		}
	}
}

// TestGoWrittenFullKeyFile_StillLoads: a key file this binding writes (full
// ML-DSA-65 secret key in mldsa_private_key) still loads, signs and verifies.
func TestGoWrittenFullKeyFile_StillLoads(t *testing.T) {
	kp, err := pqc.GeneratePQCKeyPair("go-full", "signature")
	if err != nil {
		t.Fatalf("GeneratePQCKeyPair: %v", err)
	}
	raw, err := kp.MarshalWithPrivateKeys()
	if err != nil {
		t.Fatalf("MarshalWithPrivateKeys: %v", err)
	}
	loaded, err := pqc.LoadPQCKeyPair(raw)
	if err != nil {
		t.Fatalf("LoadPQCKeyPair(go-written): %v", err)
	}
	if len(loaded.DilithiumPrivateKeyBytes) != 4032 {
		t.Fatalf("loaded secret key is %d bytes, want 4032", len(loaded.DilithiumPrivateKeyBytes))
	}
	msg := []byte("go-written full-key file")
	sig, err := loaded.Sign(msg)
	if err != nil {
		t.Fatalf("Sign: %v", err)
	}
	if !loaded.Verify(msg, sig) {
		t.Fatalf("signature from loaded go-written key does not verify")
	}
}
