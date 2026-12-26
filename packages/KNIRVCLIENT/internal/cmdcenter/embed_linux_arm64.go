//go:build cmdembed && linux && arm64

package cmdcenter

import _ "embed"

//go:embed bin/command-backend-linux-arm64
var embeddedBackend []byte

// EmbeddedBackend returns the backend bytes for linux/arm64 (C3.2).
func EmbeddedBackend() []byte { return embeddedBackend }
