package localdive

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// T-1010 test patch (t39). Covers the fail-closed and mismatch paths of
// VerifyArtifact and Start in pin.go. These are the failure paths the T-1010
// digest gate depends on: with no digest recorded the child must never spawn.

func pinDigestOf(content string) string {
	sum := sha256.Sum256([]byte(content))
	return hex.EncodeToString(sum[:])
}

func pinWriteFile(t *testing.T, name, content string, mode os.FileMode) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, []byte(content), mode); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestDefaultPinFailsClosed(t *testing.T) {
	path := pinWriteFile(t, "localdive.bin", "anything", 0o600)
	if err := VerifyArtifact(path, ""); !errors.Is(err, ErrPinUnset) {
		t.Fatalf("VerifyArtifact with empty digest: err=%v, want ErrPinUnset", err)
	}
}

func TestVerifyArtifactMatch(t *testing.T) {
	const content = "pinned-localdive-artifact"
	path := pinWriteFile(t, "localdive.bin", content, 0o600)
	if err := VerifyArtifact(path, pinDigestOf(content)); err != nil {
		t.Fatalf("VerifyArtifact on matching digest: %v", err)
	}
}

func TestVerifyArtifactMismatch(t *testing.T) {
	path := pinWriteFile(t, "localdive.bin", "tampered-artifact", 0o600)
	wrong := pinDigestOf("the-pinned-artifact")
	if err := VerifyArtifact(path, wrong); !errors.Is(err, ErrPinMismatch) {
		t.Fatalf("VerifyArtifact on wrong digest: err=%v, want ErrPinMismatch", err)
	}
}

func TestVerifyArtifactMalformedDigest(t *testing.T) {
	path := pinWriteFile(t, "localdive.bin", "x", 0o600)
	for _, bad := range []string{"zz", "abcd", pinDigestOf("x") + "00", "not-hex-at-all"} {
		err := VerifyArtifact(path, bad)
		if err == nil {
			t.Errorf("VerifyArtifact digest %q: want error, got nil", bad)
			continue
		}
		if errors.Is(err, ErrPinUnset) || errors.Is(err, ErrPinMismatch) {
			t.Errorf("VerifyArtifact digest %q: got %v, want a malformed-digest error", bad, err)
		}
	}
}

func TestVerifyArtifactMissingFile(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "does-not-exist.bin")
	if err := VerifyArtifact(missing, pinDigestOf("x")); err == nil {
		t.Fatal("VerifyArtifact on missing file: want error, got nil")
	}
}

// Hex decoding accepts upper-case digests. Pinned here so a change is deliberate.
func TestVerifyArtifactUppercaseDigestAccepted(t *testing.T) {
	const content = "case-insensitive-digest"
	path := pinWriteFile(t, "localdive.bin", content, 0o600)
	upper := []byte(pinDigestOf(content))
	for i, c := range upper {
		if c >= 'a' && c <= 'f' {
			upper[i] = c - 32
		}
	}
	if err := VerifyArtifact(path, string(upper)); err != nil {
		t.Fatalf("VerifyArtifact with upper-case digest: %v", err)
	}
}

// Start must refuse before spawning. The artifact is a real executable that
// would create a marker file if it ran, so a missing marker proves no spawn.
func TestStartRefusesUnpinnedWithoutSpawning(t *testing.T) {
	dir := t.TempDir()
	marker := filepath.Join(dir, "spawned.marker")
	script := "#!/bin/sh\ntouch " + marker + "\n"
	path := filepath.Join(dir, "localdive.sh")
	if err := os.WriteFile(path, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	unset := Pin{Repo: PinRepo, Commit: PinCommit}
	_, err := Start(context.Background(), unset, path, nil)
	if !errors.Is(err, ErrPinUnset) {
		t.Fatalf("Start with unpinned default: err=%v, want ErrPinUnset", err)
	}
	if _, statErr := os.Stat(marker); statErr == nil {
		t.Fatal("artifact ran despite an unset pin (fail-open)")
	}
}

func TestStartRefusesMismatchWithoutSpawning(t *testing.T) {
	dir := t.TempDir()
	marker := filepath.Join(dir, "spawned.marker")
	script := "#!/bin/sh\ntouch " + marker + "\n"
	path := filepath.Join(dir, "localdive.sh")
	if err := os.WriteFile(path, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	pin := Pin{Repo: PinRepo, Commit: PinCommit, Digest: pinDigestOf("some other artifact")}
	_, err := Start(context.Background(), pin, path, nil)
	if !errors.Is(err, ErrPinMismatch) {
		t.Fatalf("Start with wrong digest: err=%v, want ErrPinMismatch", err)
	}
	if _, statErr := os.Stat(marker); statErr == nil {
		t.Fatal("artifact ran despite a digest mismatch")
	}
}
