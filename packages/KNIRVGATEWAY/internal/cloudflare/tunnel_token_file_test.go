package cloudflare

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// fileTokenValue is a synthetic token for the TUNNEL_TOKEN_FILE tests. No test
// prints it; the refusal tests check that errors do not contain it.
const fileTokenValue = "fake-file-token-5566778899.qwerty"

// writeTokenFile writes content to a new file under t.TempDir and sets its mode
// exactly (WriteFile is subject to the umask).
func writeTokenFile(t *testing.T, content string, mode os.FileMode) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "tunnel.token")
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(p, mode); err != nil {
		t.Fatal(err)
	}
	return p
}

// runTokenFileRunner builds a runner for TUNNEL_TOKEN_FILE=path and calls Run.
// It returns the Run error and the recorded spawns. A child is spawned only
// when Run returns nil. Callers that get nil must call tr.Wait themselves,
// which is why the runner is returned too.
func runTokenFileRunner(t *testing.T, cfg TunnelRunnerConfig) (*TunnelRunner, error, *[]recordedSpawn) {
	t.Helper()
	fakeCloudflaredPath(t)
	spawns := recordCloudflared(t)
	cfg.Protocol = "http2"
	tr := NewTunnelRunner(cfg)
	err := tr.Run(context.Background())
	return tr, err, spawns
}

func TestTokenFileHappyPath(t *testing.T) {
	for _, mode := range []os.FileMode{0o600, 0o400} {
		for _, content := range []string{fileTokenValue, fileTokenValue + "\n", fileTokenValue + "\r\n"} {
			p := writeTokenFile(t, content, mode)
			buf := captureLog(t)
			tr, err, spawns := runTokenFileRunner(t, TunnelRunnerConfig{TunnelTokenFile: p})
			if err != nil {
				t.Fatalf("mode %o: Run: %v", mode, err)
			}
			tr.Wait()
			if len(*spawns) != 1 {
				t.Fatalf("mode %o: spawns = %d, want 1", mode, len(*spawns))
			}
			s := (*spawns)[0]
			if strings.Join(s.args, " ") != "tunnel --protocol http2 run" {
				t.Fatalf("argv = %q", s.args)
			}
			for _, a := range s.cmd.Args {
				if strings.Contains(a, fileTokenValue) {
					t.Fatal("token on argv")
				}
			}
			got := envValues(s.cmd.Env, "TUNNEL_TOKEN")
			if len(got) != 1 || got[0] != fileTokenValue {
				t.Fatalf("TUNNEL_TOKEN entries = %d, want one exact value", len(got))
			}
			if _, ok := os.LookupEnv("TUNNEL_TOKEN"); ok {
				t.Fatal("parent process env gained TUNNEL_TOKEN")
			}
			if strings.Contains(buf.String(), fileTokenValue) {
				t.Fatal("token in logs")
			}
		}
	}
}

// refusedCase is one way a TUNNEL_TOKEN_FILE must be refused before any child
// starts.
type refusedCase struct {
	name string
	path func(t *testing.T) string
}

func TestTokenFileRefusedBeforeSpawn(t *testing.T) {
	const inherited = "inherited-env-value-must-not-leak"
	t.Setenv("TUNNEL_TOKEN", inherited)

	cases := []refusedCase{
		{"relative path", func(t *testing.T) string {
			p := writeTokenFile(t, fileTokenValue, 0o600)
			t.Chdir(filepath.Dir(p))
			return filepath.Base(p)
		}},
		{"missing file", func(t *testing.T) string {
			return filepath.Join(t.TempDir(), "does-not-exist.token")
		}},
		{"symlink to 0600 file", func(t *testing.T) string {
			target := writeTokenFile(t, fileTokenValue, 0o600)
			link := filepath.Join(t.TempDir(), "link.token")
			if err := os.Symlink(target, link); err != nil {
				t.Fatal(err)
			}
			return link
		}},
		{"directory", func(t *testing.T) string { return t.TempDir() }},
		{"mode 0644", func(t *testing.T) string { return writeTokenFile(t, fileTokenValue, 0o644) }},
		{"mode 0640", func(t *testing.T) string { return writeTokenFile(t, fileTokenValue, 0o640) }},
		{"mode 0604", func(t *testing.T) string { return writeTokenFile(t, fileTokenValue, 0o604) }},
		{"mode 0660", func(t *testing.T) string { return writeTokenFile(t, fileTokenValue, 0o660) }},
		{"setuid bit on 0600", func(t *testing.T) string {
			return writeTokenFile(t, fileTokenValue, 0o600|os.ModeSetuid)
		}},
		{"setgid bit on 0600", func(t *testing.T) string {
			return writeTokenFile(t, fileTokenValue, 0o600|os.ModeSetgid)
		}},
		{"sticky bit on 0600", func(t *testing.T) string {
			return writeTokenFile(t, fileTokenValue, 0o600|os.ModeSticky)
		}},
		{"one byte over the size cap", func(t *testing.T) string {
			return writeTokenFile(t, strings.Repeat("A", maxTunnelTokenFileBytes+1)+"\n", 0o600)
		}},
		{"empty file", func(t *testing.T) string { return writeTokenFile(t, "", 0o600) }},
		{"newline only", func(t *testing.T) string { return writeTokenFile(t, "\n", 0o600) }},
		{"whitespace only", func(t *testing.T) string { return writeTokenFile(t, " \t\r\n", 0o600) }},
		{"two lines", func(t *testing.T) string {
			return writeTokenFile(t, fileTokenValue+"\nsecond-line\n", 0o600)
		}},
		{"NUL byte", func(t *testing.T) string { return writeTokenFile(t, fileTokenValue+"\x00\n", 0o600) }},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			p := c.path(t)
			_, err, spawns := runTokenFileRunner(t, TunnelRunnerConfig{TunnelTokenFile: p})
			if err == nil {
				t.Fatal("expected refusal, got nil")
			}
			if len(*spawns) != 0 {
				t.Fatalf("spawned %d child(ren) for a refused token file", len(*spawns))
			}
			for _, secret := range []string{fileTokenValue, inherited, "AAAAAAAAAAAAAAAA"} {
				if strings.Contains(err.Error(), secret) {
					t.Fatalf("refusal error contains secret material: %v", err)
				}
			}
		})
	}
}

func TestTokenFileAtSizeCapIsAccepted(t *testing.T) {
	// The cap counts the whole file, newline included: this file is exactly the cap.
	token := strings.Repeat("A", maxTunnelTokenFileBytes-1)
	p := writeTokenFile(t, token+"\n", 0o600)
	tr, err, spawns := runTokenFileRunner(t, TunnelRunnerConfig{TunnelTokenFile: p})
	if err != nil {
		t.Fatalf("Run at the size cap: %v", err)
	}
	tr.Wait()
	if got := envValues((*spawns)[0].cmd.Env, "TUNNEL_TOKEN"); len(got) != 1 || got[0] != token {
		t.Fatal("token at the size cap not passed through")
	}
}

func TestTokenFileAndTokenBothSetIsRefused(t *testing.T) {
	p := writeTokenFile(t, fileTokenValue, 0o600)
	_, err, spawns := runTokenFileRunner(t, TunnelRunnerConfig{TunnelToken: testTunnelToken, TunnelTokenFile: p})
	if err == nil {
		t.Fatal("expected refusal when both sources are set")
	}
	if len(*spawns) != 0 {
		t.Fatal("spawned a child when both sources were set")
	}
	if strings.Contains(err.Error(), testTunnelToken) || strings.Contains(err.Error(), fileTokenValue) {
		t.Fatalf("error contains a token value: %v", err)
	}
}

// TestTokenFileChangedBetweenStatAndOpenIsRefused drives the stat-to-open check
// directly: the stat is taken on one file and the check is run on another.
func TestTokenFileChangedBetweenStatAndOpenIsRefused(t *testing.T) {
	p := writeTokenFile(t, fileTokenValue, 0o600)
	other := writeTokenFile(t, "unrelated", 0o600)
	fi, err := os.Lstat(other)
	if err != nil {
		t.Fatal(err)
	}
	_, err = readTunnelTokenFileChecked(p, fi)
	if err == nil || !strings.Contains(err.Error(), "changed") {
		t.Fatalf("expected a changed-file refusal, got %v", err)
	}
	if strings.Contains(err.Error(), fileTokenValue) {
		t.Fatal("error contains the token")
	}
}

// TestTokenFileSecretsNotForwarded checks that the gateway's own settings for
// the token file, and the XDG and TMPDIR variables, do not reach cloudflared.
func TestTokenFileSecretsNotForwarded(t *testing.T) {
	p := writeTokenFile(t, fileTokenValue, 0o600)
	t.Setenv("TUNNEL_TOKEN_FILE", p)
	t.Setenv("TMPDIR", "/home/gperry/t/s832")
	t.Setenv("XDG_CONFIG_HOME", "/home/gperry/.config")
	t.Setenv("XDG_RUNTIME_DIR", "/run/user/1000")
	t.Setenv("XDG_DATA_HOME", "/home/gperry/.local/share")
	tr, err, spawns := runTokenFileRunner(t, TunnelRunnerConfig{TunnelTokenFile: p})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	tr.Wait()
	for _, kv := range (*spawns)[0].cmd.Env {
		name, val, _ := strings.Cut(kv, "=")
		switch {
		case name == "TUNNEL_TOKEN_FILE", name == "TMPDIR",
			strings.HasPrefix(name, "XDG_"):
			t.Fatalf("%s reached cloudflared", name)
		}
		if strings.Contains(val, p) {
			t.Fatalf("token file path reached cloudflared under %s", name)
		}
	}
}
