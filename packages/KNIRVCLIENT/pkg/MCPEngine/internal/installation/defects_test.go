package installation

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"mcp_engine/internal/paths"
	"mcp_engine/internal/registry"
	"mcp_engine/internal/terminal"
)

type memStore struct {
	mu sync.Mutex
	m  map[string]string
}

func (s *memStore) SetState(k, v string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.m[k] = v
	return nil
}

func (s *memStore) ListState(prefix string) (map[string]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := map[string]string{}
	for k, v := range s.m {
		if strings.HasPrefix(k, prefix) {
			out[k] = v
		}
	}
	return out, nil
}

// E13: when npx cannot verify the package, the install fails; it is not reported installed.
func TestNpxCheckFailureFailsInstall(t *testing.T) {
	bin := t.TempDir()
	fake := filepath.Join(bin, "npx")
	if err := os.WriteFile(fake, []byte("#!/bin/sh\necho boom >&2\nexit 1\n"), 0755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	paths.SetDataDirOverride(t.TempDir())

	reg := registry.NewMCPRegistryService()
	svc := NewMCPInstallationService(reg)
	srv := &registry.MCPServer{ID: "npx-test", Name: "npxtest", Type: "typescript", InstallCommand: "npx -y @x/npxtest"}
	status := &MCPInstallationStatus{ServerID: srv.ID, Status: "installing"}

	err := svc.installTypescriptServer(context.Background(), srv, status, t.TempDir())
	if err == nil {
		t.Fatal("npx check failure reported as success")
	}
	if !strings.Contains(err.Error(), "npx check failed") {
		t.Fatalf("error does not name the failed check: %v", err)
	}
}

// E11: an install still running when the process died is reconciled to failed.
func TestInstallStateRestoredAndReconciled(t *testing.T) {
	paths.SetDataDirOverride(t.TempDir())
	reg := registry.NewMCPRegistryService()
	svc := NewMCPInstallationService(reg)
	store := &memStore{m: map[string]string{
		"install:abc": `{"server_id":"abc","status":"installing","progress":40}`,
	}}
	if err := svc.SetStateStore(store); err != nil {
		t.Fatal(err)
	}
	st, err := svc.GetInstallationStatus("abc")
	if err != nil {
		t.Fatalf("persisted install record not loaded: %v", err)
	}
	if st.Status != "failed" || st.Error == "" {
		t.Fatalf("want failed with error, got status=%q error=%q", st.Status, st.Error)
	}
}

// E17: install progress is published to the terminal sink.
type recordingSink struct {
	mu   sync.Mutex
	msgs []terminal.TerminalMessage
}

func (r *recordingSink) Publish(serverID string, msg terminal.TerminalMessage) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.msgs = append(r.msgs, msg)
}

func TestProgressReachesSink(t *testing.T) {
	paths.SetDataDirOverride(t.TempDir())
	reg := registry.NewMCPRegistryService()
	svc := NewMCPInstallationService(reg)
	sink := &recordingSink{}
	svc.SetProgressSink(sink)

	status := &MCPInstallationStatus{ServerID: "s1", Status: "installing"}
	svc.updateStatus(status, "installing", 30, "Installing Node.js dependencies...")
	svc.addLogOutput(status, "npm notice")

	if len(sink.msgs) != 2 {
		t.Fatalf("want 2 published messages, got %d", len(sink.msgs))
	}
	if !strings.Contains(sink.msgs[1].Data, "npm notice") {
		t.Fatalf("log line not published: %+v", sink.msgs[1])
	}
}
