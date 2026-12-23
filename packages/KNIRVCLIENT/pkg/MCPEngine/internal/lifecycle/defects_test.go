package lifecycle

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"mcp_engine/internal/installation"
	"mcp_engine/internal/paths"
	"mcp_engine/internal/registry"
)

// memStore is an in-memory state.Store for tests.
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

// E10: a stdio server gets a stdin pipe that stays open, so SendStdin reaches it.
func TestStdioServerReceivesStdin(t *testing.T) {
	if _, err := exec.LookPath("cat"); err != nil {
		t.Skip("cat not available")
	}
	paths.SetDataDirOverride(t.TempDir())
	reg := registry.NewMCPRegistryService()
	inst := installation.NewMCPInstallationService(reg)
	svc := NewMCPLifecycleService(reg, inst)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	svc.SetLifetime(ctx)

	srv := &registry.MCPServer{ID: "stdin-test", Type: "custom", RunCommand: "cat"}
	installDir, _ := paths.GetMCPServersDir()
	if err := os.MkdirAll(filepath.Join(installDir, srv.ID), 0755); err != nil {
		t.Fatal(err)
	}
	proc := &MCPServerProcess{
		ServerID:    srv.ID,
		Status:      "starting",
		Environment: map[string]string{},
		LogFile:     filepath.Join(svc.logDir, srv.ID+".log"),
	}
	svc.mutex.Lock()
	svc.processes[srv.ID] = proc
	svc.mutex.Unlock()

	go svc.startServerProcess(ctx, srv, proc)
	waitFor(t, 5*time.Second, func() bool {
		svc.mutex.RLock()
		defer svc.mutex.RUnlock()
		return proc.Status == "running"
	})

	if err := svc.SendStdin(srv.ID, []byte("ping\n")); err != nil {
		t.Fatalf("SendStdin: %v", err)
	}
	waitFor(t, 5*time.Second, func() bool {
		b, _ := os.ReadFile(proc.LogFile)
		return strings.Contains(string(b), "ping")
	})
}

// E11: a run recorded as running cannot still run after a restart.
func TestRunStateReconciledOnRestart(t *testing.T) {
	paths.SetDataDirOverride(t.TempDir())
	reg := registry.NewMCPRegistryService()
	inst := installation.NewMCPInstallationService(reg)
	svc := NewMCPLifecycleService(reg, inst)

	store := &memStore{m: map[string]string{
		"run:old": `{"server_id":"old","pid":1234,"status":"running"}`,
	}}
	if err := svc.SetStateStore(store); err != nil {
		t.Fatal(err)
	}
	p, err := svc.GetServerProcess("old")
	if err != nil {
		t.Fatalf("persisted run record not loaded: %v", err)
	}
	if p.Status != "stopped" || p.PID != 0 {
		t.Fatalf("want stopped with no PID, got status=%q pid=%d", p.Status, p.PID)
	}
}

// E11: a run change is written to the store.
func TestRunStatePersisted(t *testing.T) {
	paths.SetDataDirOverride(t.TempDir())
	reg := registry.NewMCPRegistryService()
	inst := installation.NewMCPInstallationService(reg)
	svc := NewMCPLifecycleService(reg, inst)
	store := &memStore{m: map[string]string{}}
	svc.SetStateStore(store)

	p := &MCPServerProcess{ServerID: "p1", Status: "error", ErrorMsg: "boom"}
	svc.updateProcessError(p, "boom")
	if _, ok := store.m["run:p1"]; !ok {
		t.Fatal("run record not persisted")
	}
}

func waitFor(t *testing.T, d time.Duration, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("condition not met before timeout")
}
