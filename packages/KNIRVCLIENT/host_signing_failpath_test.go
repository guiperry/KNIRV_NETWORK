package main

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	knirvsigning "github.com/guiperry/knirv-sdk-go/signing"
)

// T-788 acceptance/failure-path tests for host relay response signing (S-1/19).

func t788Request(t *testing.T) (knirvsigning.RelayEnvelope, []byte) {
	t.Helper()
	payload := []byte(`{"ok":true}`)
	digest := sha256.Sum256(payload)
	now := time.Now().Unix()
	return knirvsigning.RelayEnvelope{
		SchemaVersion: knirvsigning.RelayEnvelopeSchemaVersion,
		RequestID:     "request-788",
		UserSubject:   "user-1",
		DeviceID:      "device-1",
		TargetType:    knirvsigning.RelayTargetCliSupervisor,
		TargetID:      "pairing-1",
		Capability:    "supervisor.status",
		Sequence:      1,
		LeaseEpoch:    1,
		IssuedAtUnix:  now,
		ExpiresAtUnix: now + 30,
		PayloadDigest: "sha256:" + hex.EncodeToString(digest[:]),
	}, payload
}

func t788Verify(t *testing.T, messageEnvelope, signature, publicKey, nonce string) error {
	t.Helper()
	message, err := base64.StdEncoding.DecodeString(messageEnvelope)
	if err != nil {
		t.Fatal(err)
	}
	pub, err := base64.StdEncoding.DecodeString(publicKey)
	if err != nil {
		t.Fatal(err)
	}
	sig, err := base64.StdEncoding.DecodeString(signature)
	if err != nil {
		t.Fatal(err)
	}
	return knirvsigning.VerifyMessage(knirvsigning.SignedMessage{Envelope: message, Signature: sig, PublicKey: pub},
		knirvsigning.ControllerDomain, knirvsigning.PurposeRelayResponse, hostChainID(), nonce, time.Now())
}

// Failure path: a signature over one envelope must not verify once the envelope bytes change.
func TestT788TamperedEnvelopeIsRefused(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	req, payload := t788Request(t)
	_, msg, sig, pub := signHostRelayResponse(req, payload)
	if msg == "" {
		t.Fatal("signing failed")
	}
	raw, _ := base64.StdEncoding.DecodeString(msg)
	raw[len(raw)-2] ^= 0x01
	tampered := base64.StdEncoding.EncodeToString(raw)
	if err := t788Verify(t, tampered, sig, pub, req.RequestID); err == nil {
		t.Fatal("tampered envelope verified")
	}
}

// Failure path: wrong request nonce (replay against another request) is refused.
func TestT788WrongNonceIsRefused(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	req, payload := t788Request(t)
	_, msg, sig, pub := signHostRelayResponse(req, payload)
	if err := t788Verify(t, msg, sig, pub, "other-request"); err == nil {
		t.Fatal("response verified against a different request id")
	}
}

// Failure path: a corrupted stored response key must fail closed (no signature emitted).
func TestT788CorruptStoredKeyFailsClosed(t *testing.T) {
	cfg := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", cfg)
	t.Setenv("HOME", cfg)
	path, err := hostStatePath("response-secp256k1.key")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("not-base64-!!\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	req, payload := t788Request(t)
	env, msg, sig, pub := signHostRelayResponse(req, payload)
	if env != "" || msg != "" || sig != "" || pub != "" {
		t.Fatal("signHostRelayResponse emitted output with a corrupt key")
	}
}

// Acceptance: the key file is the secp256k1 one, created 0600, and no ed25519 key file is written.
func TestT788KeyFileIsSecp256k1Mode0600(t *testing.T) {
	cfg := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", cfg)
	t.Setenv("HOME", cfg)
	req, payload := t788Request(t)
	if _, msg, _, _ := signHostRelayResponse(req, payload); msg == "" {
		t.Fatal("signing failed on first use")
	}
	path, err := hostStatePath("response-secp256k1.key")
	if err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("secp256k1 key not created: %v", err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("key mode = %o, want 0600", info.Mode().Perm())
	}
	legacy, err := hostStatePath("response-ed25519.key")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(legacy); !os.IsNotExist(err) {
		t.Fatalf("legacy ed25519 key present or unexpected error: %v", err)
	}
	if strings.Contains(path, "ed25519") {
		t.Fatal("key path still names ed25519")
	}
}
