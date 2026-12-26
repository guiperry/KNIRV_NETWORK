//go:build cmdembed && darwin && amd64

package cmdcenter

import _ "embed"

//go:embed bin/command-backend-darwin-amd64
var embeddedBackend []byte

// EmbeddedBackend returns the backend bytes for darwin/amd64 (C3.2).
func EmbeddedBackend() []byte { return embeddedBackend }
