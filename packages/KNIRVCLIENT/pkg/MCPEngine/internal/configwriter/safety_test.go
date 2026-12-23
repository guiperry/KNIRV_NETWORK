package configwriter

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func writeAgentConfig(t *testing.T, dir, body string) AgentConfigLocation {
	t.Helper()
	p := filepath.Join(dir, "config.json")
	if err := os.WriteFile(p, []byte(body), 0644); err != nil {
		t.Fatal(err)
	}
	return AgentConfigLocation{
		AgentName:  "claude-code",
		ConfigPath: p,
		Format:     "json",
		MCPKey:     "mcpServers",
		Found:      true,
	}
}

// E5: a config that fails to parse aborts and is left untouched.
func TestParseFailureAbortsWithoutOverwrite(t *testing.T) {
	dir := t.TempDir()
	agent := writeAgentConfig(t, dir, `{not json`)
	w := NewConfigWriterService(NewAgentDiscoveryService(), filepath.Join(dir, "data"))

	res := w.writeToAgentConfig(agent, "srv", nil, nil)
	if res.Success {
		t.Fatal("write reported success for an unparseable config")
	}
	got, _ := os.ReadFile(agent.ConfigPath)
	if string(got) != `{not json` {
		t.Fatalf("unparseable config was overwritten: %q", got)
	}
	if _, err := os.Stat(agent.ConfigPath + ".tmp"); err == nil {
		t.Fatal("temp file left behind after abort")
	}
}

// E5: a backup holding the exact prior bytes is taken before every write.
func TestBackupTakenBeforeWrite(t *testing.T) {
	dir := t.TempDir()
	data := filepath.Join(dir, "data")
	orig := `{"mcpServers":{"keep":{"command":"x"}}}`
	agent := writeAgentConfig(t, dir, orig)
	w := NewConfigWriterService(NewAgentDiscoveryService(), data)

	if res := w.writeToAgentConfig(agent, "srv", nil, nil); !res.Success {
		t.Fatalf("write failed: %s", res.Error)
	}
	matches, _ := filepath.Glob(filepath.Join(data, "config_backups", "claude-code_*"))
	if len(matches) != 1 {
		t.Fatalf("want exactly one backup, got %d", len(matches))
	}
	b, _ := os.ReadFile(matches[0])
	if string(b) != orig {
		t.Fatalf("backup does not hold the prior bytes: %q", b)
	}
}

// E5: when the backup cannot be taken, the write is refused.
func TestBackupFailureAbortsWrite(t *testing.T) {
	dir := t.TempDir()
	orig := `{"mcpServers":{}}`
	agent := writeAgentConfig(t, dir, orig)
	blocker := filepath.Join(dir, "data")
	if err := os.WriteFile(blocker, []byte("a file, not a dir"), 0644); err != nil {
		t.Fatal(err)
	}
	w := NewConfigWriterService(NewAgentDiscoveryService(), blocker)

	if res := w.writeToAgentConfig(agent, "srv", nil, nil); res.Success {
		t.Fatal("write succeeded although no backup could be taken")
	}
	got, _ := os.ReadFile(agent.ConfigPath)
	if string(got) != orig {
		t.Fatalf("config changed without a backup: %q", got)
	}
}

// E6: a real JSONC pass: inline and block comments, trailing commas, and
// comment-like text inside strings must survive.
func TestJSONCParsing(t *testing.T) {
	src := []byte("{\n // head\n \"a\": \"x//y\", /* block\n spans */ \"b\": [1, 2,], // tail\n \"c\": \"/* not a comment */\",\n}\n")
	var out map[string]interface{}
	if err := json.Unmarshal(stripJSONCComments(src), &out); err != nil {
		t.Fatalf("JSONC not parsed: %v", err)
	}
	if out["a"] != "x//y" {
		t.Fatalf("a = %v", out["a"])
	}
	if out["c"] != "/* not a comment */" {
		t.Fatalf("c = %v", out["c"])
	}
}

// E8: backups go to the data dir, never to the working directory.
func TestNoWorkingDirectoryWrites(t *testing.T) {
	cwd := t.TempDir()
	t.Chdir(cwd)
	data := t.TempDir()

	w := NewConfigWriterService(NewAgentDiscoveryService(), data)
	if _, err := os.Stat(filepath.Join(cwd, "config_backups")); err == nil {
		t.Fatal("config_backups created in the working directory")
	}
	if want := filepath.Join(data, "config_backups"); w.backupDir != want {
		t.Fatalf("backupDir = %q, want %q", w.backupDir, want)
	}
}
