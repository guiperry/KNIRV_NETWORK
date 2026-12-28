package ui

import (
	"bytes"
	"testing"
)

// T-679 test patch: the icon moved from assets/ to internal/ui/assets/ and is
// embedded with go:embed. A broken path or an empty file would still compile
// in some setups, so check the embedded bytes are a real PNG.
func TestEmbeddedIconIsPNG(t *testing.T) {
	sig := []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'}
	if len(iconBytes) < len(sig) || !bytes.Equal(iconBytes[:len(sig)], sig) {
		t.Fatalf("embedded icon is not a PNG: len=%d", len(iconBytes))
	}
}
