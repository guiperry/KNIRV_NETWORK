package cloudflare

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// canaryOwnerContent is a synthetic token written to test files. No error may
// contain it.
const canaryOwnerContent = "synthetic-canary-owner-token-2d8e"

func TestCheckOwnerRule(t *testing.T) {
	cases := []struct {
		name      string
		uid, euid int
		wantErr   bool
	}{
		{"owned by gateway euid", 1000, 1000, false},
		{"owned by root, gateway is not root", 0, 1000, false},
		{"root owns, gateway is root", 0, 0, false},
		{"owned by another user", 1001, 1000, true},
		{"gateway is root, file owned by user", 1000, 0, true},
	}
	for _, c := range cases {
		err := checkOwner("/synthetic/tunnel.token", c.uid, c.euid)
		if (err != nil) != c.wantErr {
			t.Errorf("%s: err=%v wantErr=%v", c.name, err, c.wantErr)
		}
	}
}

func TestCheckOwnerErrorNamesPathAndUIDsOnly(t *testing.T) {
	err := checkOwner("/synthetic/tunnel.token", 1001, 1000)
	if err == nil {
		t.Fatal("want refusal")
	}
	msg := err.Error()
	for _, want := range []string{"/synthetic/tunnel.token", "1001", "1000"} {
		if !strings.Contains(msg, want) {
			t.Errorf("error %q lacks %q", msg, want)
		}
	}
}

// TestTokenFileOwnerRefusedWithFakeEUID stands in for a file owned by another
// uid and a gateway uid that differs from it, by replacing tunnelTokenFileUID and
// tunnelTokenEffectiveUID. Both are fake and non-zero, so the test runs the same
// way as root or as a normal user.
func TestTokenFileOwnerRefusedWithFakeEUID(t *testing.T) {
	if !tunnelTokenOwnerCheckSupported {
		t.Skip("owner check not supported on this platform")
	}
	path := writeTokenFile(t, canaryOwnerContent+"\n", 0o600)
	stubFileUID(t, 1001)
	stubEffectiveUID(t, 1000)

	_, err := readTunnelTokenFile(path)
	if err == nil {
		t.Fatal("file owned by another uid must be refused")
	}
	msg := err.Error()
	if strings.Contains(msg, canaryOwnerContent) {
		t.Fatalf("owner refusal leaks token content: %q", msg)
	}
	if !strings.Contains(msg, path) || !strings.Contains(msg, "owned by uid") {
		t.Fatalf("owner refusal should name the path and uids: %q", msg)
	}
}

func TestTokenFileOwnerAcceptedWhenEUIDMatches(t *testing.T) {
	if !tunnelTokenOwnerCheckSupported {
		t.Skip("owner check not supported on this platform")
	}
	path := writeTokenFile(t, canaryOwnerContent+"\n", 0o600)
	stubEffectiveUID(t, os.Getuid())

	got, err := readTunnelTokenFile(path)
	if err != nil {
		t.Fatalf("file owned by the gateway uid must be accepted: %v", err)
	}
	if got != canaryOwnerContent {
		t.Fatalf("token mismatch")
	}
}

// TestTokenFileChownToOtherUID changes the real owner. It needs chown rights,
// which an unprivileged user does not have; then the test is skipped with the
// reason.
func TestTokenFileChownToOtherUID(t *testing.T) {
	if !tunnelTokenOwnerCheckSupported {
		t.Skip("owner check not supported on this platform")
	}
	const otherUID = 65534
	if os.Getuid() == otherUID {
		t.Skipf("test process already runs as uid %d", otherUID)
	}
	path := writeTokenFile(t, canaryOwnerContent+"\n", 0o600)
	if err := os.Chown(path, otherUID, -1); err != nil {
		t.Skipf("chown to uid %d not permitted here (needs root): %v", otherUID, err)
	}
	_, err := readTunnelTokenFile(path)
	if err == nil {
		t.Fatalf("file owned by uid %d must be refused for gateway uid %d", otherUID, os.Geteuid())
	}
	if strings.Contains(err.Error(), canaryOwnerContent) {
		t.Fatalf("owner refusal leaks token content")
	}
}

// TestTunnelTokenOwnerCheckSupportedOnUnix pins the platform guard: on unix the
// owner check is on, so the refusals above are real.
func TestTunnelTokenOwnerCheckSupportedOnUnix(t *testing.T) {
	if filepath.Separator != '/' {
		t.Skip("non-unix platform")
	}
	if !tunnelTokenOwnerCheckSupported {
		t.Fatal("owner check must be enabled on unix")
	}
}

// The uid seams (tunnelTokenFileUID, tunnelTokenEffectiveUID) are package-level
// variables, so a test that swaps one is not safe to run in parallel with any
// other test that reads it. Tests here must not call t.Parallel. stubFileUID and
// stubEffectiveUID swap the seam and register the restore with t.Cleanup, so the
// previous value comes back even if the test fails or calls t.Fatal.

// stubFileUID makes the file owner uid read by checkTunnelTokenOwner be uid.
func stubFileUID(t *testing.T, uid int) {
	t.Helper()
	orig := tunnelTokenFileUID
	tunnelTokenFileUID = func(os.FileInfo) (int, bool) { return uid, true }
	t.Cleanup(func() { tunnelTokenFileUID = orig })
}

// stubEffectiveUID makes the gateway's effective uid be euid.
func stubEffectiveUID(t *testing.T, euid int) {
	t.Helper()
	orig := tunnelTokenEffectiveUID
	tunnelTokenEffectiveUID = func() int { return euid }
	t.Cleanup(func() { tunnelTokenEffectiveUID = orig })
}
