package nrvtrainer

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

// activateOn gates candidate on dataset d1 using a fixed score map and fails the test on error.
func activateOn(t *testing.T, r *Registry, candidate string, scores map[string]float64) {
	t.Helper()
	_, ho := SplitHeldOut(mkRecords(100, "d1"), 0.2)
	if _, err := r.Gate("d1", candidate, ho, scoreMap(scores)); err != nil {
		t.Fatalf("gate %s: %v", candidate, err)
	}
}

func TestPersistentRegistrySurvivesReopen(t *testing.T) {
	dir := t.TempDir()
	r, err := NewPersistentRegistry(dir)
	if err != nil {
		t.Fatal(err)
	}
	_ = r.Register("d1", "a1")
	_ = r.Register("d1", "a2")
	activateOn(t, r, "a1", map[string]float64{"a1": 0.75})
	activateOn(t, r, "a2", map[string]float64{"a1": 0.75, "a2": 0.85})

	reopened, err := NewPersistentRegistry(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got := reopened.Active("d1"); got != "a2" {
		t.Fatalf("active after reopen = %q, want a2", got)
	}
	prev, err := reopened.Rollback("d1")
	if err != nil || prev != "a1" {
		t.Fatalf("rollback after reopen = %q, %v; want a1", prev, err)
	}
	if got := reopened.Active("d1"); got != "a1" {
		t.Fatalf("active after rollback = %q, want a1", got)
	}
	again, err := NewPersistentRegistry(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got := again.Active("d1"); got != "a1" {
		t.Fatalf("rollback not persisted: active = %q", got)
	}
	if _, err := again.Rollback("d1"); !errors.Is(err, ErrNoPreviousActive) {
		t.Fatalf("expected empty history after rollback, got %v", err)
	}
}

func TestPersistentRegistryDeletePersists(t *testing.T) {
	dir := t.TempDir()
	r, err := NewPersistentRegistry(dir)
	if err != nil {
		t.Fatal(err)
	}
	_ = r.Register("d1", "a1")
	activateOn(t, r, "a1", map[string]float64{"a1": 0.9})
	removed, err := r.DeleteDataset("d1")
	if err != nil || len(removed) != 1 {
		t.Fatalf("delete = %v, %v", removed, err)
	}
	reopened, err := NewPersistentRegistry(dir)
	if err != nil {
		t.Fatal(err)
	}
	if reopened.Active("d1") != "" {
		t.Fatalf("deleted dataset still active after reopen")
	}
	if _, err := reopened.Gate("d1", "a1", mkRecords(100, "d1"), scoreMap(map[string]float64{"a1": 0.9})); !errors.Is(err, ErrUnknownAdapter) {
		t.Fatalf("deleted adapter survived reopen: %v", err)
	}
}

func TestPersistentRegistryFileMode0600AndDirMode(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX file modes only")
	}
	dir := filepath.Join(t.TempDir(), "profile", "adapters")
	r, err := NewPersistentRegistry(dir)
	if err != nil {
		t.Fatal(err)
	}
	_ = r.Register("d1", "a1")
	info, err := os.Stat(filepath.Join(dir, registryFileName))
	if err != nil {
		t.Fatal(err)
	}
	if mode := info.Mode().Perm(); mode != 0o600 {
		t.Fatalf("registry file mode = %o, want 600", mode)
	}
	dinfo, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	if mode := dinfo.Mode().Perm(); mode&0o077 != 0 {
		t.Fatalf("registry dir mode = %o, group/other bits set", mode)
	}
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if filepath.Ext(e.Name()) == ".tmp" {
			t.Fatalf("temp file left behind: %s", e.Name())
		}
	}
}

func TestPersistentRegistryCorruptFileErrors(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, registryFileName), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := NewPersistentRegistry(dir); err == nil {
		t.Fatalf("corrupt registry must not open as empty (would drop rollback history)")
	}
}

func TestPersistentRegistryEmptyDirRefused(t *testing.T) {
	if _, err := NewPersistentRegistry(""); err == nil {
		t.Fatalf("empty dir must be refused")
	}
}

func TestPersistFailureRestoresMemory(t *testing.T) {
	dir := t.TempDir()
	r, err := NewPersistentRegistry(dir)
	if err != nil {
		t.Fatal(err)
	}
	_ = r.Register("d1", "a1")
	_ = r.Register("d1", "a2")
	activateOn(t, r, "a1", map[string]float64{"a1": 0.75})
	activateOn(t, r, "a2", map[string]float64{"a1": 0.75, "a2": 0.85})

	// Block the atomic rename: a directory at the state path makes rename fail.
	// Works for root too (no permission check involved).
	statePath := filepath.Join(dir, registryFileName)
	orig, err := os.ReadFile(statePath)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(statePath); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(statePath, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Rollback("d1"); err == nil {
		t.Fatalf("rollback must fail when state cannot be persisted")
	}
	if got := r.Active("d1"); got != "a2" {
		t.Fatalf("failed rollback changed memory: active = %q", got)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if filepath.Ext(e.Name()) == ".tmp" {
			t.Fatalf("failed persist left temp file %s", e.Name())
		}
	}
	// Restore the committed file, then confirm the on-disk state is still a2.
	if err := os.Remove(statePath); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(statePath, orig, 0o600); err != nil {
		t.Fatal(err)
	}
	reopened, err := NewPersistentRegistry(dir)
	if err != nil {
		t.Fatal(err)
	}
	if reopened.Active("d1") != "a2" {
		t.Fatalf("disk active changed by failed write")
	}
}

func TestGateRefusesWhenActiveMovedDuringEval(t *testing.T) {
	r := NewRegistry()
	_ = r.Register("d1", "a1")
	_ = r.Register("d1", "a2")
	_ = r.Register("d1", "a3")
	activateOn(t, r, "a1", map[string]float64{"a1": 0.75})
	_, ho := SplitHeldOut(mkRecords(100, "d1"), 0.2)
	// The evaluator of the candidate changes the active pointer mid-gate, as a
	// concurrent activation would.
	ev := func(id string, _ []Record) (float64, error) {
		if id == "a2" {
			if _, err := r.Rollback("d1"); err != nil && !errors.Is(err, ErrNoPreviousActive) {
				return 0, err
			}
			activateOn(t, r, "a3", map[string]float64{"a1": 0.75, "a3": 0.9})
			return 0.95, nil
		}
		return 0.75, nil
	}
	_, err := r.Gate("d1", "a2", ho, ev)
	if !errors.Is(err, ErrActiveChanged) {
		t.Fatalf("expected ErrActiveChanged, got %v", err)
	}
	if got := r.Active("d1"); got != "a3" {
		t.Fatalf("stale candidate overwrote active: %q", got)
	}
}

func TestRegistryStateIsValidJSON(t *testing.T) {
	dir := t.TempDir()
	r, _ := NewPersistentRegistry(dir)
	_ = r.Register("d1", "a1")
	data, err := os.ReadFile(filepath.Join(dir, registryFileName))
	if err != nil {
		t.Fatal(err)
	}
	var s registryState
	if err := json.Unmarshal(data, &s); err != nil {
		t.Fatalf("state not JSON: %v", err)
	}
	if s.Datasets["a1"] != "d1" {
		t.Fatalf("unexpected state: %+v", s)
	}
}
