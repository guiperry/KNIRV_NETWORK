// Package localdive runs the pinned localdive computer-use server as a stdio
// child of the client. It is never registered with MCPEngine or any agent
// config: the client is its only MCP client.
package localdive

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
)

// Pinned source. Taken from the T-651 spike (S1_02_t2j.md). Changing the
// commit requires re-running the spike and recording a new digest.
const (
	PinRepo   = "https://github.com/EschatiaLabs/localdive"
	PinCommit = "211dea4713642f70fa8ed3b1288966b5c63ea18e"
)

var (
	// ErrPinUnset means no artifact digest is recorded. The child refuses to
	// start: fail closed.
	ErrPinUnset = errors.New("localdive: artifact digest not pinned; refusing to start")
	// ErrPinMismatch means the artifact on disk does not match the pinned digest.
	ErrPinMismatch = errors.New("localdive: artifact checksum mismatch; refusing to start")
)

// Pin identifies the exact localdive artifact the client will launch.
type Pin struct {
	Repo    string
	Commit  string
	Version string
	// Digest is the lowercase hex sha256 of the pinned artifact (the locked
	// wheel or venv manifest). Empty means not yet pinned.
	Digest string
}

// pinnedDigest is the owner-confirmed sha256 of the localdive artifact (OQ-1362 A).
const pinnedDigest = "f15e2e44c557faecbe57b2b386fd609e2d44cd11c80bb905328428121ed80a21"

// DefaultPin returns the compiled-in pin. Start fails closed if Digest is empty.
func DefaultPin() Pin {
	return Pin{Repo: PinRepo, Commit: PinCommit, Version: "", Digest: pinnedDigest}
}

// VerifyArtifact checks the sha256 of the file at path against wantHex.
// Called before every launch.
func VerifyArtifact(path, wantHex string) error {
	if wantHex == "" {
		return ErrPinUnset
	}
	want, err := hex.DecodeString(wantHex)
	if err != nil || len(want) != sha256.Size {
		return fmt.Errorf("localdive: pin digest malformed")
	}
	f, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("localdive: open artifact: %w", err)
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return fmt.Errorf("localdive: hash artifact: %w", err)
	}
	if subtle.ConstantTimeCompare(h.Sum(nil), want) != 1 {
		return ErrPinMismatch
	}
	return nil
}
