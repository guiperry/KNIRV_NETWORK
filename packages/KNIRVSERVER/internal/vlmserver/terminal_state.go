package vlmserver

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const (
	StateDegraded              = "degraded"
	MaxArtifactMissingFailures = 13
	degradedStateVersion       = 1
	backendStateVersion        = 1
	degradedStateFile          = "vlm-degraded-state.json"
	backendStateFile           = "vlm-backend-state.json"
)

type ArtifactMissingError struct {
	Variants  []string
	CacheKeys []string
}

func (e *ArtifactMissingError) Error() string {
	if len(e.Variants) == 0 {
		return "verified llama-server artifact missing: provision it with the explicit VLM reprovision command"
	}
	if len(e.Variants) == 1 {
		key := ""
		if len(e.CacheKeys) > 0 {
			key = e.CacheKeys[0]
		}
		return fmt.Sprintf("verified llama-server artifact missing for %s (cache key %q): provision it with the explicit VLM reprovision command", e.Variants[0], key)
	}
	return fmt.Sprintf("verified llama-server artifact missing for %s: provision it with the explicit VLM reprovision command", strings.Join(e.Variants, " and "))
}

func degradedReason(variants []string) string {
	labels := make([]string, 0, len(variants))
	for _, v := range variants {
		if strings.HasPrefix(v, "cpu") {
			labels = append(labels, "cpu")
			continue
		}
		labels = append(labels, v)
	}
	if len(labels) == 0 {
		labels = append(labels, "unknown backend")
	}
	return "vlm: artifact missing for " + strings.Join(labels, " and ") + "; run vlm-provision"
}

type degradedState struct {
	Version    int       `json:"version"`
	State      string    `json:"state"`
	Reason     string    `json:"reason"`
	Variants   []string  `json:"variants,omitempty"`
	Attempts   int       `json:"attempts"`
	ObservedAt time.Time `json:"observed_at"`
}

type backendState struct {
	Version    int       `json:"version"`
	Variant    string    `json:"variant"`
	CUDA       bool      `json:"cuda"`
	Reason     string    `json:"reason"`
	SelectedAt time.Time `json:"selected_at"`
}

type StartupStatus struct {
	State         string `json:"state,omitempty"`
	Reason        string `json:"reason,omitempty"`
	Backend       string `json:"backend,omitempty"`
	BackendReason string `json:"backend_reason,omitempty"`
	Attempts      int    `json:"attempts,omitempty"`
	Persistent    bool   `json:"persistent"`
}

func stateDir(dataDir string) string { return filepath.Join(dataDir, "bin") }

func degradedStatePath(dataDir string) string {
	return filepath.Join(stateDir(dataDir), degradedStateFile)
}
func backendStatePath(dataDir string) string {
	return filepath.Join(stateDir(dataDir), backendStateFile)
}

func persistDegraded(dataDir string, st degradedState) error {
	if err := os.MkdirAll(stateDir(dataDir), 0o700); err != nil {
		return err
	}
	b, err := json.Marshal(st)
	if err != nil {
		return err
	}
	return writeAtomic(degradedStatePath(dataDir), b, 0o600)
}

func loadDegraded(dataDir string) (degradedState, error) {
	b, err := os.ReadFile(degradedStatePath(dataDir))
	if err != nil {
		return degradedState{}, err
	}
	var st degradedState
	if err := json.Unmarshal(b, &st); err != nil {
		return degradedState{}, fmt.Errorf("read degraded state: %w", err)
	}
	if st.Version != degradedStateVersion || st.State != StateDegraded || st.Reason == "" {
		return degradedState{}, fmt.Errorf("read degraded state: invalid version %d or state %q", st.Version, st.State)
	}
	return st, nil
}

func ClearDegraded(dataDir string) error { return removeStateFile(degradedStatePath(dataDir)) }

func recordBackendChoice(dataDir string, spec BuildSpec, now time.Time) error {
	if err := os.MkdirAll(stateDir(dataDir), 0o700); err != nil {
		return err
	}
	b, err := json.Marshal(backendState{
		Version:    backendStateVersion,
		Variant:    spec.Variant,
		CUDA:       spec.CUDA,
		Reason:     spec.Reason,
		SelectedAt: now.UTC(),
	})
	if err != nil {
		return err
	}
	return writeAtomic(backendStatePath(dataDir), b, 0o600)
}

func loadBackendChoice(dataDir string) (backendState, error) {
	b, err := os.ReadFile(backendStatePath(dataDir))
	if err != nil {
		return backendState{}, err
	}
	var st backendState
	if err := json.Unmarshal(b, &st); err != nil {
		return backendState{}, fmt.Errorf("read backend state: %w", err)
	}
	if st.Version != backendStateVersion || st.Variant == "" || st.Reason == "" {
		return backendState{}, fmt.Errorf("read backend state: invalid version %d or variant %q", st.Version, st.Variant)
	}
	return st, nil
}

func clearBackendChoice(dataDir string) error { return removeStateFile(backendStatePath(dataDir)) }

func removeStateFile(path string) error {
	err := os.Remove(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

func ReadStartupStatus(dataDir string) StartupStatus {
	var out StartupStatus
	if d, err := loadDegraded(dataDir); err == nil {
		out.State = StateDegraded
		out.Reason = d.Reason
		out.Attempts = d.Attempts
		out.Persistent = true
	}
	if b, err := loadBackendChoice(dataDir); err == nil {
		out.Backend = b.Variant
		out.BackendReason = b.Reason
	}
	return out
}
