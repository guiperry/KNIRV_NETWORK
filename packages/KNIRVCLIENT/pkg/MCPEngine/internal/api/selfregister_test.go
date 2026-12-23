package api

import (
	"os"
	"path/filepath"
	"testing"
)

// E4: a first HTTP run must not write itself into other agents' configs.
// configWriter is nil on purpose: if SelfRegister reaches the writer it panics.
func TestSelfRegisterOffByDefault(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("XDG_CACHE_HOME", filepath.Join(home, ".cache"))

	cfg := filepath.Join(home, ".claude", "claude_desktop_config.json")
	if err := os.MkdirAll(filepath.Dir(cfg), 0755); err != nil {
		t.Fatal(err)
	}
	orig := `{"mcpServers":{}}`
	if err := os.WriteFile(cfg, []byte(orig), 0644); err != nil {
		t.Fatal(err)
	}

	s := &Server{binaryPath: "/usr/bin/mcpengine"}
	s.SelfRegister()

	got, err := os.ReadFile(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != orig {
		t.Fatalf("agent config changed without an explicit action: %q", got)
	}
}
