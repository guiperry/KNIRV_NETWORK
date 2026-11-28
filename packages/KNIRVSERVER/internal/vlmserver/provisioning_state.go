package vlmserver

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

const maxProvisionAttempts = 3
const provisioningStateVersion = 1

// ProvisioningState persists the result of explicit artifact provisioning. It is
// intentionally separate from the artifact record: normal boot only reads it and
// falls back to CPU for invalid or deferred CUDA state; only the explicit command
// writes it. New state directories are private, but existing directories are not
// tightened. Concurrent explicit commands are last-writer-wins; there is no lock.
type ProvisioningState struct {
	Version   int       `json:"version"`
	Key       string    `json:"key"`
	State     string    `json:"state"`
	Attempts  int       `json:"attempts"`
	LastError string    `json:"last_error,omitempty"`
	FailedAt  time.Time `json:"failed_at,omitempty"`
	RetryAt   time.Time `json:"retry_at,omitempty"`
}

func provisioningStatePath(dataDir string) string {
	return filepath.Join(dataDir, "bin", "provisioning-state.json")
}

func readProvisioningState(dataDir string) (ProvisioningState, error) {
	b, err := os.ReadFile(provisioningStatePath(dataDir))
	if os.IsNotExist(err) {
		return ProvisioningState{}, nil
	}
	if err != nil {
		return ProvisioningState{}, err
	}
	var state ProvisioningState
	if err := json.Unmarshal(b, &state); err != nil {
		return ProvisioningState{}, fmt.Errorf("read provisioning state: %w", err)
	}
	// Version zero was written before versioning existed. Treat a legacy failure
	// as persistent so normal startup defers CUDA until explicit reprovision.
	if state.Version == 0 && state.State == "failed" && state.Key != "" {
		state.Version = provisioningStateVersion
		state.State = "cpu-fallback-persistent"
		state.RetryAt = time.Time{}
		return state, nil
	}
	if state.Version != provisioningStateVersion {
		return ProvisioningState{}, fmt.Errorf("read provisioning state: unsupported version %d", state.Version)
	}
	if state.State != "failed" && state.State != "cpu-fallback-persistent" {
		return ProvisioningState{}, fmt.Errorf("read provisioning state: unknown state %q", state.State)
	}
	return state, nil
}

func writeProvisioningState(dataDir string, state ProvisioningState) error {
	path := provisioningStatePath(dataDir)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	b, err := json.Marshal(state)
	if err != nil {
		return err
	}
	return writeAtomic(path, b, 0o600)
}

func writeAtomic(path string, b []byte, mode os.FileMode) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".knirv-tmp-")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if err := tmp.Chmod(mode); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(b); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		return err
	}
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}

func provisionBackoff(attempt int, base, cap time.Duration) time.Duration {
	if attempt < 1 {
		attempt = 1
	}
	for i := 1; i < attempt && base < cap; i++ {
		base *= 2
	}
	if base > cap {
		return cap
	}
	return base
}

// RecordProvisionFailure stores the exact explicit-command error and bounded retry
// window. A corrupt state is intentionally overwritten by the new failure record.
// After the final failure, CPU fallback is persistent until Reprovision is called.
func RecordProvisionFailure(dataDir, key string, now time.Time, failure error, base, cap time.Duration) (ProvisioningState, error) {
	state, err := readProvisioningState(dataDir)
	if err != nil {
		state = ProvisioningState{}
	}
	return recordProvisionFailure(dataDir, key, now, failure, base, cap, state)
}

// recordProvisionFailure records a failure after explicit reprovision cleared the
// on-disk state, preserving a matching prior attempt count.
func recordProvisionFailure(dataDir, key string, now time.Time, failure error, base, cap time.Duration, state ProvisioningState) (ProvisioningState, error) {
	if state.Key != key {
		state = ProvisioningState{Version: provisioningStateVersion, Key: key}
	}
	state.Attempts++
	state.LastError, state.FailedAt = failure.Error(), now.UTC()
	if state.Attempts >= maxProvisionAttempts {
		state.State, state.RetryAt = "cpu-fallback-persistent", time.Time{}
	} else {
		state.State = "failed"
		state.RetryAt = now.Add(provisionBackoff(state.Attempts, base, cap)).UTC()
	}
	return state, writeProvisioningState(dataDir, state)
}

// Reprovision explicitly clears a persistent fallback. This is for maintenance
// tooling; normal startup must not call it.
func Reprovision(dataDir string) error {
	err := os.Remove(provisioningStatePath(dataDir))
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	if err := ClearDegraded(dataDir); err != nil {
		return err
	}
	return clearBackendChoice(dataDir)
}

func mayProvision(state ProvisioningState, now time.Time) bool {
	return state.Version == provisioningStateVersion && state.State == "failed" && !now.Before(state.RetryAt)
}
