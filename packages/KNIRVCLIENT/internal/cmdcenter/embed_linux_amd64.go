//go:build cmdembed && linux && amd64

package cmdcenter

import _ "embed"

//go:embed bin/command-backend-linux-amd64
var embeddedBackend []byte

// EmbeddedBackend returns the backend bytes for linux/amd64 (C3.2).
func EmbeddedBackend() []byte { return embeddedBackend }
