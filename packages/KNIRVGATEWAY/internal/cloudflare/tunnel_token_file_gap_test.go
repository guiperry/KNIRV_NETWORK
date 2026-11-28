package cloudflare

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// The tests in this file call readTunnelTokenFile and readTunnelTokenFileChecked
// directly. The runner-level tests in tunnel_token_file_test.go can pass for the
// wrong reason, because spawnCloudflared has its own empty-token guard. These
// tests fail if the file reader itself stops refusing.

// TestTokenFileReaderRefusesWhitespaceOnly checks that a file holding only
// spaces, tabs or line breaks is refused by the file reader, with no token
// returned.
func TestTokenFileReaderRefusesWhitespaceOnly(t *testing.T) {
	contents := []string{
		" \t\r\n",
		"   \n",
		"\t\n",
		" \r\n",
		"\r\n\r\n",
		"\r",
		"  ",
	}
	for _, content := range contents {
		p := writeTokenFile(t, content, 0o600)
		tok, err := readTunnelTokenFile(p)
		if err == nil {
			t.Fatalf("whitespace-only content %q was accepted as token %q", content, tok)
		}
		if tok != "" {
			t.Fatalf("whitespace-only content %q returned a non-empty token", content)
		}
		if !strings.Contains(err.Error(), "is empty") {
			t.Fatalf("whitespace-only content %q: error = %v, want an 'is empty' refusal", content, err)
		}
	}
}

// TestTokenFileReaderRefusesRelativePaths checks that the file reader refuses
// any path that is not absolute, including ones that climb with "..".
func TestTokenFileReaderRefusesRelativePaths(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "tok"), []byte(fileTokenValue+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	sub := filepath.Join(dir, "sub")
	if err := os.Mkdir(sub, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Chdir(sub)

	for _, p := range []string{"tok", "./tok", "../tok", "sub/../tok"} {
		tok, err := readTunnelTokenFile(p)
		if err == nil {
			t.Fatalf("relative path %q was accepted", p)
		}
		if tok != "" {
			t.Fatalf("relative path %q returned a token", p)
		}
		if !strings.Contains(err.Error(), "absolute path") {
			t.Fatalf("relative path %q: error = %v, want an absolute-path refusal", p, err)
		}
		if strings.Contains(err.Error(), fileTokenValue) {
			t.Fatalf("relative path %q: error contains the token", p)
		}
	}
}

// TestTokenFilePostOpenModeWidenedIsRefused takes the Lstat at mode 0600, widens
// the same inode to 0644, and expects the post-open recheck to refuse it.
func TestTokenFilePostOpenModeWidenedIsRefused(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX file modes are not enforced on Windows")
	}
	p := writeTokenFile(t, fileTokenValue+"\n", 0o600)
	fi, err := os.Lstat(p)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(p, 0o644); err != nil {
		t.Fatal(err)
	}
	tok, err := readTunnelTokenFileChecked(p, fi)
	if err == nil {
		t.Fatal("mode widened after Lstat was accepted")
	}
	if tok != "" {
		t.Fatal("widened-mode refusal returned a token")
	}
	if !strings.Contains(err.Error(), "has mode") {
		t.Fatalf("error = %v, want a mode refusal", err)
	}
	if strings.Contains(err.Error(), fileTokenValue) {
		t.Fatal("error contains the token")
	}
}
