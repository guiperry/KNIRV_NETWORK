package launcher

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"time"
)

// Startup comparison of the root operator public key held by the launcher
// (root.key) with the key KNIRVORACLE trusts. Only fingerprints are ever logged:
// the first rootKeyFingerprintHexLen hex characters of SHA-256 over the PUBLIC
// key. Key bytes, private material and file contents never reach a log line.
//
// Status is OK only when both fingerprints are present and equal. Every other
// outcome (mismatch, a side that could not be read, or a check that could not
// run) is DEGRADED, so an unknown result is never reported as OK.

// rootKeyFingerprintHexLen is the logged fingerprint length (32 bits of SHA-256).
const rootKeyFingerprintHexLen = 8

// rootKeyFingerprintOracleWait bounds how long the check waits for KNIRVORACLE health.
const rootKeyFingerprintOracleWait = 5 * time.Minute

// rootKeyFingerprintBodyLimit caps the oracle health body read by the check.
const rootKeyFingerprintBodyLimit = 4096

type rootKeyFingerprintStatus string

const (
	rootKeyFingerprintOK       rootKeyFingerprintStatus = "OK"
	rootKeyFingerprintDegraded rootKeyFingerprintStatus = "DEGRADED"
)

// publicKeyFingerprint returns the first rootKeyFingerprintHexLen lowercase hex
// characters of SHA-256 over the public key bytes.
func publicKeyFingerprint(pub []byte) (string, error) {
	if len(pub) == 0 {
		return "", fmt.Errorf("empty public key")
	}
	sum := sha256.Sum256(pub)
	return hex.EncodeToString(sum[:])[:rootKeyFingerprintHexLen], nil
}

// launcherRootKeyFingerprint derives the fingerprint of the root.key public key
// from the decrypted root private key (SDK canonical derivation, the same path
// used for the root registry id). The error text is generic on purpose: it never
// carries key material.
func launcherRootKeyFingerprint(rootPrivKeyHex string) (string, error) {
	if rootPrivKeyHex == "" {
		return "", fmt.Errorf("root.key is not unlocked")
	}
	pub, err := rootPublicKeyFromHex(rootPrivKeyHex)
	if err != nil {
		return "", fmt.Errorf("root.key public key could not be derived")
	}
	return publicKeyFingerprint(pub)
}

// isRootKeyFingerprint reports whether s is exactly rootKeyFingerprintHexLen
// lowercase hex characters.
func isRootKeyFingerprint(s string) bool {
	if len(s) != rootKeyFingerprintHexLen {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

// compareRootKeyFingerprints returns OK only for two valid, equal fingerprints.
// The returned reason is a fixed phrase, safe to log.
func compareRootKeyFingerprints(launcherFP, oracleFP string) (rootKeyFingerprintStatus, string) {
	if !isRootKeyFingerprint(launcherFP) {
		return rootKeyFingerprintDegraded, "launcher fingerprint unavailable"
	}
	if !isRootKeyFingerprint(oracleFP) {
		return rootKeyFingerprintDegraded, "oracle fingerprint unavailable"
	}
	if launcherFP != oracleFP {
		return rootKeyFingerprintDegraded, "MISMATCH: KNIRVORACLE trusts a different root operator key than root.key"
	}
	return rootKeyFingerprintOK, "root operator keys match"
}

// fetchOracleRootKeyFingerprint reads the optional root_key_fingerprint field from
// KNIRVORACLE's health response. An absent field returns "" (unknown), not an error
// on its own; the caller treats "" as unavailable.
func fetchOracleRootKeyFingerprint(ctx context.Context, oracleURL string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, oracleURL+"/oracle/v3/health", nil)
	if err != nil {
		return "", fmt.Errorf("build oracle health request")
	}
	client := &http.Client{Timeout: 10 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return "", fmt.Errorf("oracle health unreachable")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("oracle health returned %d", resp.StatusCode)
	}
	var body struct {
		RootKeyFingerprint string `json:"root_key_fingerprint"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, rootKeyFingerprintBodyLimit)).Decode(&body); err != nil {
		return "", fmt.Errorf("oracle health response is not valid JSON")
	}
	return body.RootKeyFingerprint, nil
}

// displayRootKeyFingerprint renders a fingerprint for a log line.
func displayRootKeyFingerprint(fp string) string {
	if !isRootKeyFingerprint(fp) {
		return "unknown"
	}
	return fp
}

// checkRootKeyFingerprintWhenReady runs the startup comparison in the background.
// It logs one [KEY] line with the status and the two 8-hex fingerprints. It never
// blocks or fails startup. With no unlocked root key it logs DEGRADED at once and
// does not contact KNIRVORACLE.
func checkRootKeyFingerprintWhenReady(ctx context.Context, oracleURL string, rootPrivKeyHex string) {
	launcherFP, lerr := launcherRootKeyFingerprint(rootPrivKeyHex)
	if lerr != nil {
		log.Printf("[KEY] root key fingerprint check: %s launcher=unknown oracle=unknown (%s)", rootKeyFingerprintDegraded, lerr.Error())
		return
	}
	if !waitForOracleHealth(ctx, rootKeyFingerprintOracleWait, oracleURL, nil) {
		log.Printf("[KEY] root key fingerprint check: %s launcher=%s oracle=unknown (KNIRVORACLE did not become healthy)", rootKeyFingerprintDegraded, displayRootKeyFingerprint(launcherFP))
		return
	}
	oracleFP, oerr := fetchOracleRootKeyFingerprint(ctx, oracleURL)
	if oerr != nil {
		log.Printf("[KEY] root key fingerprint check: %s launcher=%s oracle=unknown (%s)", rootKeyFingerprintDegraded, displayRootKeyFingerprint(launcherFP), oerr.Error())
		return
	}
	status, reason := compareRootKeyFingerprints(launcherFP, oracleFP)
	log.Printf("[KEY] root key fingerprint check: %s launcher=%s oracle=%s (%s)", status, displayRootKeyFingerprint(launcherFP), displayRootKeyFingerprint(oracleFP), reason)
}
