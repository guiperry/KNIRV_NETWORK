//go:build cmdembed && windows && amd64

package cmdcenter

import _ "embed"

//go:embed bin/command-backend-windows-amd64
var embeddedBackend []byte

// EmbeddedBackend returns the backend bytes for windows/amd64 (C3.2).
func EmbeddedBackend() []byte { return embeddedBackend }
