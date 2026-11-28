package cloudflare

import (
	"os"
	"strings"
	"testing"
)

// TestTokenFileOwnerRuleThroughWrapper drives the owner rule through
// checkTunnelTokenOwner and readTunnelTokenFile, with the file owner and the
// gateway uid both stood in by seams. It runs the same way as root or as a
// normal user.
func TestTokenFileOwnerRuleThroughWrapper(t *testing.T) {
	if !tunnelTokenOwnerCheckSupported {
		t.Skip("owner check not supported on this platform")
	}
	cases := []struct {
		name       string
		fileUID    int
		euid       int
		wantAccept bool
	}{
		{"root-owned file, non-root gateway", 0, 1000, true},
		{"gateway-owned file", 1000, 1000, true},
		{"other user's file, non-root gateway", 1001, 1000, false},
		{"user's file, root gateway", 1000, 0, false},
		{"root-owned file, root gateway", 0, 0, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			path := writeTokenFile(t, canaryOwnerContent+"\n", 0o600)
			stubFileUID(t, c.fileUID)
			stubEffectiveUID(t, c.euid)

			got, err := readTunnelTokenFile(path)
			if c.wantAccept {
				if err != nil {
					t.Fatalf("want accept, got %v", err)
				}
				if got != canaryOwnerContent {
					t.Fatal("token mismatch")
				}
				return
			}
			if err == nil {
				t.Fatal("want refusal")
			}
			if strings.Contains(err.Error(), canaryOwnerContent) {
				t.Fatalf("refusal leaks token content: %q", err)
			}
		})
	}
}

// noStatFileInfo wraps a real FileInfo but reports no unix stat data, so the
// owner cannot be read from it.
type noStatFileInfo struct{ os.FileInfo }

func (noStatFileInfo) Sys() any { return "not a unix stat" }

// TestTokenFileOwnerUnknownIsRefused covers the fail-closed branch: when the
// owner uid cannot be read from the file info, the file is refused.
func TestTokenFileOwnerUnknownIsRefused(t *testing.T) {
	if !tunnelTokenOwnerCheckSupported {
		t.Skip("owner check not supported on this platform")
	}
	path := writeTokenFile(t, canaryOwnerContent+"\n", 0o600)
	fi, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	err = checkTunnelTokenOwner(path, noStatFileInfo{fi})
	if err == nil {
		t.Fatal("owner that cannot be determined must be refused")
	}
	if !strings.Contains(err.Error(), path) || !strings.Contains(err.Error(), "owner cannot be determined") {
		t.Fatalf("refusal should name the path and the reason: %q", err)
	}
	if strings.Contains(err.Error(), canaryOwnerContent) {
		t.Fatalf("refusal leaks token content: %q", err)
	}
}
