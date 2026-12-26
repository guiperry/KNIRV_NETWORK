//go:build !cmdembed

package cmdcenter

// EmbeddedBackend returns nil in builds without the cmdembed tag (C3.2 stub).
// Service registration then fails with ErrNotEmbedded.
func EmbeddedBackend() []byte { return nil }
