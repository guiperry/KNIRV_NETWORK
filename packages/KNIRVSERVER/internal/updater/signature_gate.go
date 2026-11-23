package updater

// Release-trust gates for the updater: signature verification, HTTP status
// checks and the single-flight lock. Every helper here is a small function so
// it can be tested without GitHub or a network.
//
// Signature format (fail closed):
//   - The release publishes <AssetName>.sig next to the binary.
//   - The .sig asset is the hex-encoded Ed25519 signature (64 bytes) over the
//     32-byte SHA-256 digest of the binary file.
//   - The verifier pins exactly one public key, Config.SigningPublicKey (hex,
//     32 bytes). A signature from any other key is an unknown signer and fails
//     the same way as a bad signature.
// Standard library crypto/ed25519 is used; no new crypto is introduced.

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"sync"
)

const (
	// gateSignatureSuffix is appended to AssetName to name the signature asset.
	gateSignatureSuffix = ".sig"
	// gateMaxSignatureBytes caps the .sig asset body. A hex Ed25519 signature
	// is 128 characters; the cap leaves room for whitespace.
	gateMaxSignatureBytes = 512
)

var (
	// ErrUpdateInProgress is returned when another checkAndApply holds the lock.
	ErrUpdateInProgress = errors.New("update already in progress")

	errSignatureMissing = errors.New("release has no signature asset")
	errNoTrustedSigner  = errors.New("no trusted signing key configured")
	errBadSignature     = errors.New("artifact signature does not verify")
	errHTTPStatus       = errors.New("unexpected HTTP status")
)

// gateParseSigningKey decodes the pinned Ed25519 public key. An empty,
// non-hex or wrong-length key returns errNoTrustedSigner.
func gateParseSigningKey(hexKey string) (ed25519.PublicKey, error) {
	s := strings.TrimSpace(hexKey)
	if s == "" {
		return nil, fmt.Errorf("%w: SigningPublicKey is empty", errNoTrustedSigner)
	}
	b, err := hex.DecodeString(s)
	if err != nil {
		return nil, fmt.Errorf("%w: SigningPublicKey is not hex", errNoTrustedSigner)
	}
	if len(b) != ed25519.PublicKeySize {
		return nil, fmt.Errorf("%w: SigningPublicKey is %d bytes, want %d",
			errNoTrustedSigner, len(b), ed25519.PublicKeySize)
	}
	return ed25519.PublicKey(b), nil
}

// gateVerifyFileSignature checks that sigHex is a valid signature by pub over
// the SHA-256 digest of the file at path. Every failure path returns an error;
// nothing is accepted by default.
func gateVerifyFileSignature(path, sigHex string, pub ed25519.PublicKey) error {
	if len(pub) != ed25519.PublicKeySize {
		return errNoTrustedSigner
	}
	trimmed := strings.TrimSpace(sigHex)
	if trimmed == "" {
		return errSignatureMissing
	}
	sig, err := hex.DecodeString(trimmed)
	if err != nil || len(sig) != ed25519.SignatureSize {
		return fmt.Errorf("%w: malformed signature", errBadSignature)
	}
	digest, err := gateFileSHA256(path)
	if err != nil {
		return err
	}
	if !ed25519.Verify(pub, digest, sig) {
		return errBadSignature
	}
	return nil
}

// gateFileSHA256 streams the file at path through SHA-256.
func gateFileSHA256(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return nil, err
	}
	return h.Sum(nil), nil
}

// gateRequireSuccess accepts only 2xx status codes. Anything else (404, 5xx,
// redirects that were not followed to success) is refused.
func gateRequireSuccess(code int, url string) error {
	if code < http.StatusOK || code > 299 {
		return fmt.Errorf("%w %d for %s", errHTTPStatus, code, url)
	}
	return nil
}

// gateFetchSignature downloads the .sig asset with a status check and a size cap.
func gateFetchSignature(client *http.Client, url string) (string, error) {
	resp, err := client.Get(url)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if err := gateRequireSuccess(resp.StatusCode, url); err != nil {
		return "", err
	}
	return gateReadSignature(resp.Body)
}

// gateReadSignature reads a bounded signature body and trims whitespace.
func gateReadSignature(r io.Reader) (string, error) {
	b, err := io.ReadAll(io.LimitReader(r, gateMaxSignatureBytes+1))
	if err != nil {
		return "", err
	}
	if len(b) > gateMaxSignatureBytes {
		return "", fmt.Errorf("signature asset larger than %d bytes", gateMaxSignatureBytes)
	}
	return strings.TrimSpace(string(b)), nil
}

// gateTryAcquire is the single-flight lock. It never blocks: a second caller
// gets ErrUpdateInProgress immediately. The returned func releases the lock.
func gateTryAcquire(mu *sync.Mutex) (func(), error) {
	if !mu.TryLock() {
		return nil, ErrUpdateInProgress
	}
	return mu.Unlock, nil
}
