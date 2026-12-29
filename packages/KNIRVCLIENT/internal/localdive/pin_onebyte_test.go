package localdive

import (
	"errors"
	"testing"
)

// T-1017 test patch (t37, sub-piece). The brief requires the digest check to
// FAIL when one byte of the artifact changes. pin_test.go only covers a whole
// different content; these tests flip exactly one byte at each position, plus
// an appended byte. Fixture is hashed in the test, not the real wheel.

func TestVerifyArtifactEveryOneByteFlipFails(t *testing.T) {
	const content = "pinned-localdive-artifact"
	digest := pinDigestOf(content)
	if err := VerifyArtifact(pinWriteFile(t, "localdive.bin", content, 0o600), digest); err != nil {
		t.Fatalf("unmodified fixture must match: %v", err)
	}
	for i := 0; i < len(content); i++ {
		b := []byte(content)
		b[i] ^= 0x01
		path := pinWriteFile(t, "localdive.bin", string(b), 0o600)
		if err := VerifyArtifact(path, digest); !errors.Is(err, ErrPinMismatch) {
			t.Fatalf("one-byte flip at offset %d: err=%v, want ErrPinMismatch", i, err)
		}
	}
}

func TestVerifyArtifactAppendedByteFails(t *testing.T) {
	const content = "pinned-localdive-artifact"
	path := pinWriteFile(t, "localdive.bin", content+"\x00", 0o600)
	if err := VerifyArtifact(path, pinDigestOf(content)); !errors.Is(err, ErrPinMismatch) {
		t.Fatalf("appended byte: err=%v, want ErrPinMismatch", err)
	}
}
