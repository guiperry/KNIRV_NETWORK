package cloudflare

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// wireCanary is a synthetic token. No test prints it, and every assertion that
// touches an error or warning checks that it is absent.
const wireCanary = "wire-canary-token-7731"

func TestResolveTunnelTokenSourcePrecedence(t *testing.T) {
	const file = "/abs/tunnel.token"
	tests := []struct {
		name     string
		env      string
		file     string
		want     TunnelTokenSource
		wantWarn bool
	}{
		{name: "neither set", want: TunnelTokenSource{}},
		{name: "env token only keeps today's behaviour", env: wireCanary, want: TunnelTokenSource{TunnelToken: wireCanary}},
		{name: "file only", file: file, want: TunnelTokenSource{TunnelTokenFile: file}},
		{name: "file wins over env token", env: wireCanary, file: file, want: TunnelTokenSource{TunnelTokenFile: file}, wantWarn: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, warn := ResolveTunnelTokenSource(tt.env, tt.file)
			if got != tt.want {
				t.Fatalf("ResolveTunnelTokenSource() = %+v, want %+v", got, tt.want)
			}
			if (warn != "") != tt.wantWarn {
				t.Fatalf("warning present = %v, want %v (%q)", warn != "", tt.wantWarn, warn)
			}
			if strings.Contains(warn, wireCanary) {
				t.Fatalf("warning contains a token value: %q", warn)
			}
		})
	}
}

// With TUNNEL_TOKEN_FILE unset the resolver must return the env token exactly
// as given, with no trimming or other change.
func TestResolveTunnelTokenSourceUnsetFileIsByteIdentical(t *testing.T) {
	for _, env := range []string{"", "tok", " tok\n", "a\tb"} {
		got, warn := ResolveTunnelTokenSource(env, "")
		if got.TunnelToken != env || got.TunnelTokenFile != "" || warn != "" {
			t.Fatalf("env %q: got %+v warn %q, want TunnelToken unchanged and no file or warning", env, got, warn)
		}
	}
}

// The resolver reads no file and sets no environment variable.
func TestResolveTunnelTokenSourceDoesNotTouchEnvironment(t *testing.T) {
	before := os.Environ()
	ResolveTunnelTokenSource(wireCanary, "/abs/tunnel.token")
	after := os.Environ()
	if len(before) != len(after) {
		t.Fatalf("environment size changed: %d -> %d", len(before), len(after))
	}
	for i := range before {
		if before[i] != after[i] {
			t.Fatalf("environment entry %d changed", i)
		}
	}
	if v, ok := os.LookupEnv("TUNNEL_TOKEN"); ok && v == wireCanary {
		t.Fatal("resolver put a token value into TUNNEL_TOKEN")
	}
}

// A file-sourced runner must refuse bad files before any child starts, and the
// refusal must not contain the token. Run would otherwise reach EnsureCloudflared,
// so each case here must fail in readTunnelTokenFile.
func TestTunnelRunnerRefusesBadTokenFileSecretFree(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX file modes")
	}
	dir := t.TempDir()
	wide := filepath.Join(dir, "wide.token")
	if err := os.WriteFile(wide, []byte(wireCanary+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cases := map[string]string{
		"relative path": "wire.token",
		"missing file":  filepath.Join(dir, "missing.token"),
		"mode 0644":     wide,
	}
	for name, path := range cases {
		t.Run(name, func(t *testing.T) {
			src, warn := ResolveTunnelTokenSource("", path)
			if warn != "" || src.TunnelTokenFile != path {
				t.Fatalf("resolve: got %+v warn %q", src, warn)
			}
			tr := NewTunnelRunner(TunnelRunnerConfig{TunnelTokenFile: src.TunnelTokenFile})
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			err := tr.Run(ctx)
			if err == nil {
				t.Fatal("Run succeeded; want a refusal")
			}
			if strings.Contains(err.Error(), wireCanary) {
				t.Fatalf("refusal contains a token value: %v", err)
			}
		})
	}
}

// A setuid bit on a 0600 file must show in the refusal, not be hidden by Perm().
func TestTokenFileModeMessageShowsSpecialBits(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX file modes")
	}
	cases := []struct {
		mode os.FileMode
		want string
	}{
		{os.ModeSetuid | 0o600, "setuid"},
		{os.ModeSetgid | 0o600, "setgid"},
		{os.ModeSticky | 0o600, "sticky"},
	}
	for _, tt := range cases {
		msg := describeTokenFileMode(tt.mode)
		if !strings.HasPrefix(msg, "0600") || !strings.Contains(msg, tt.want) {
			t.Fatalf("describeTokenFileMode(%v) = %q, want 0600 plus %q", tt.mode, msg, tt.want)
		}
	}
	if got := describeTokenFileMode(0o644); got != "0644" {
		t.Fatalf("describeTokenFileMode(0644) = %q, want 0644", got)
	}
}
