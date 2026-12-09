package network

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"testing"
	"time"

	knirvsigning "github.com/guiperry/knirv-sdk-go/signing"
)

// testCommitSignature is the only signature acceptTestCommitSignature accepts.
const testCommitSignature = "test-verified-commit"

// acceptTestCommitSignature is a stand-in verifier for router tests that are not
// about signatures. It accepts testCommitSignature and nothing else. Tests install
// it per router; production never does.
func acceptTestCommitSignature(signer string, payload []byte, sig string) error {
	if sig == testCommitSignature {
		return nil
	}
	return errors.New("test verifier: signature does not verify")
}

const (
	testRegisteredSigner   = "cortex-a"
	testErrorCommitChainID = "knirv-test-chain"
)

// errorCommitTestKey returns a fixed 32-byte secp256k1 private key. fill keeps the
// scalar small and nonzero, so the key is valid.
func errorCommitTestKey(fill byte) []byte {
	k := make([]byte, 32)
	for i := range k {
		k[i] = fill + byte(i)
	}
	return k
}

// fixedSignerResolver is a test ErrorCommitSignerResolver.
type fixedSignerResolver map[string]string

func (r fixedSignerResolver) ResolveErrorCommitSigner(signerID string) (string, bool) {
	a, ok := r[signerID]
	return a, ok
}

func errorCommitTestPayload(t *testing.T) []byte {
	t.Helper()
	p, err := ErrorNodeCommitSigningPayload(ErrorNodeCommit{
		SchemaVersion: ErrorNodeCommitSchema, ErrorType: "crash", ErrorRoot: "sha256:00",
		SignerID: testRegisteredSigner, SigningKeyID: testRegisteredSigner,
	})
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// signErrorCommitForTest signs payload with key as an SDK SignedMessage and
// returns the wire signature (base64 of its JSON) and the signer's address.
func signErrorCommitForTest(t *testing.T, key []byte, domain, purpose string, payload []byte, issued, expires time.Time) (string, string) {
	t.Helper()
	msg, err := knirvsigning.SignMessage(key, knirvsigning.MessageEnvelope{
		SchemaVersion: knirvsigning.MessageSchemaVersion, // the SDK core accepts only knirv.message.v1
		Domain:        domain,
		Purpose:       purpose,
		ChainID:       testErrorCommitChainID,
		Nonce:         "commit-nonce-1",
		IssuedAtUnix:  issued.Unix(),
		ExpiresAtUnix: expires.Unix(),
		Payload:       payload,
	})
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(msg)
	if err != nil {
		t.Fatal(err)
	}
	return base64.StdEncoding.EncodeToString(raw), msg.Address
}

// tamperErrorCommitSignature flips one byte of the signature inside the message.
func tamperErrorCommitSignature(t *testing.T, sig string) string {
	t.Helper()
	raw, err := base64.StdEncoding.DecodeString(sig)
	if err != nil {
		t.Fatal(err)
	}
	var msg knirvsigning.SignedMessage
	if err := json.Unmarshal(raw, &msg); err != nil {
		t.Fatal(err)
	}
	msg.Signature[0] ^= 0xff
	out, err := json.Marshal(msg)
	if err != nil {
		t.Fatal(err)
	}
	return base64.StdEncoding.EncodeToString(out)
}

func TestErrorCommitVerifierAcceptsRegisteredSignedCommit(t *testing.T) {
	now := time.Now()
	payload := errorCommitTestPayload(t)
	sig, addr := signErrorCommitForTest(t, errorCommitTestKey(1), errorCommitSigningDomain, errorCommitSigningPurpose, payload, now.Add(-time.Minute), now.Add(time.Hour))
	v := NewErrorCommitVerifier(fixedSignerResolver{testRegisteredSigner: addr}, testErrorCommitChainID)
	if err := v.VerifyCommit(testRegisteredSigner, payload, sig); err != nil {
		t.Fatalf("registered signed commit refused: %v", err)
	}
}

// Each case is a commit the verifier must refuse. The control above shows the
// same inputs succeed when correct, so a refusal here is caused by the one thing
// that differs.
func TestErrorCommitVerifierRefusesUnverifiableCommits(t *testing.T) {
	now := time.Now()
	issued, expires := now.Add(-time.Minute), now.Add(time.Hour)
	key := errorCommitTestKey(1)
	payload := errorCommitTestPayload(t)
	dom, purp := errorCommitSigningDomain, errorCommitSigningPurpose

	sig, addr := signErrorCommitForTest(t, key, dom, purp, payload, issued, expires)
	_, otherAddr := signErrorCommitForTest(t, errorCommitTestKey(101), dom, purp, payload, issued, expires)
	wrongDomain, _ := signErrorCommitForTest(t, key, "knirv.cortex", purp, payload, issued, expires)
	wrongPurpose, _ := signErrorCommitForTest(t, key, dom, "visibility-change", payload, issued, expires)
	wrongPayload, _ := signErrorCommitForTest(t, key, dom, purp, append(append([]byte(nil), payload...), ' '), issued, expires)
	expired, _ := signErrorCommitForTest(t, key, dom, purp, payload, now.Add(-2*time.Hour), now.Add(-time.Hour))
	tampered := tamperErrorCommitSignature(t, sig)

	good := fixedSignerResolver{testRegisteredSigner: addr}
	cases := []struct {
		name     string
		resolver ErrorCommitSignerResolver
		signer   string
		payload  []byte
		sig      string
		at       time.Time
	}{
		{"placeholder error root", good, testRegisteredSigner, payload, "sha256:00", now},
		{"empty signature", good, testRegisteredSigner, payload, "", now},
		{"not base64", good, testRegisteredSigner, payload, "not-base64!!", now},
		{"unregistered signer", good, "cortex-b", payload, sig, now},
		{"signed by a different registered key", fixedSignerResolver{testRegisteredSigner: otherAddr}, testRegisteredSigner, payload, sig, now},
		{"wrong domain", good, testRegisteredSigner, payload, wrongDomain, now},
		{"wrong purpose", good, testRegisteredSigner, payload, wrongPurpose, now},
		{"payload does not match the commit", good, testRegisteredSigner, payload, wrongPayload, now},
		{"expired message", good, testRegisteredSigner, payload, expired, now},
		{"tampered signature", good, testRegisteredSigner, payload, tampered, now},
		{"no resolver", nil, testRegisteredSigner, payload, sig, now},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			v := NewErrorCommitVerifier(c.resolver, testErrorCommitChainID)
			v.now = func() time.Time { return c.at }
			if err := v.VerifyCommit(c.signer, c.payload, c.sig); err == nil {
				t.Fatalf("%s: commit accepted, want refused", c.name)
			}
		})
	}
}
