//go:build cmdembed && darwin && arm64

package cmdcenter

import _ "embed"

//go:embed bin/command-backend-darwin-arm64
var embeddedBackend []byte

// EmbeddedBackend returns the backend bytes for darwin/arm64 (C3.2).
func EmbeddedBackend() []byte { return embeddedBackend }
