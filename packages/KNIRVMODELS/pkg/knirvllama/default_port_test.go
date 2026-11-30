package knirvllama

import "testing"

// The KNIRVLLAMA wrapper fallback must not collide with IPFS on 127.0.0.1:8081.
// Asserts the constant only: DefaultManagerConfig would create the system app data dir.
func TestDefaultListenAddrIsLoopback8085(t *testing.T) {
	if DefaultListenAddr != "127.0.0.1:8085" {
		t.Fatalf("DefaultListenAddr = %q, want %q", DefaultListenAddr, "127.0.0.1:8085")
	}
}
