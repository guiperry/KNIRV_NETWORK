package launcher

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// Bounded registry-registration state (InitOps3, InitOps3b). Only
// configuration-permanent failures persist a terminal state, and a restart does
// not retry those: they stay failed until an operator fixes the configuration and
// clears the state. Transient failures (OpenBao not Ready, socket or transport
// errors, timeouts, registry 5xx) are never persisted and are retried at the next
// boot. The file contains no key material.
const (
	rootRegistryMaxAttempts     = 3
	rootRegistryStateVersion    = 1
	rootRegistryStateDegraded   = "degraded"
	rootRegistryDegradedInvalid = "registration failed: invalid signer"
)

var rootRegistryRetryBackoff = time.Second

var (
	rootRegistryStateMu    sync.Mutex
	rootRegistryStatePathF = defaultRootRegistryStatePath
)

type rootRegistryRegistrationState struct {
	Version      int    `json:"version"`
	State        string `json:"state"`
	Reason       string `json:"reason"`
	Attempts     int    `json:"attempts"`
	FailedAtUnix int64  `json:"failed_at_unix,omitempty"`
}

// registrySignerError reports that the mandatory signer is not usable. Permanent
// is set only for configuration-permanent conditions (OpenBao manager not
// configured or disabled, no launcher token, root-owner key mismatch). Those are
// the only signer failures persisted as terminal state. Every other signer failure
// (OpenBao not Ready, socket or transport errors, nil remote) is transient.
type registrySignerError struct {
	Reason    string
	Permanent bool
}

func (e *registrySignerError) Error() string {
	return "registry signer unavailable: " + e.Reason
}

// registryRejectionError keeps only the wire status and numeric code. The
// untrusted response body is never echoed into logs.
type registryRejectionError struct {
	StatusCode int
	Code       string
}

func (e *registryRejectionError) Error() string {
	if e.Code != "" {
		return fmt.Sprintf("registry rejected root record (%d): error code: %s", e.StatusCode, e.Code)
	}
	return fmt.Sprintf("registry rejected root record (%d)", e.StatusCode)
}

type registryFailureClass int

const (
	registryFailureTransient registryFailureClass = iota
	registryFailurePermanent
)

func classifyRegistryError(err error) registryFailureClass {
	var signerErr *registrySignerError
	if errors.As(err, &signerErr) {
		if signerErr.Permanent {
			return registryFailurePermanent
		}
		return registryFailureTransient
	}
	var rejection *registryRejectionError
	if errors.As(err, &rejection) && rejection.StatusCode == http.StatusInternalServerError && rejection.Code == "1101" {
		return registryFailurePermanent
	}
	return registryFailureTransient
}

func registryFailureReason(err error, class registryFailureClass) string {
	var signerErr *registrySignerError
	if errors.As(err, &signerErr) {
		return "registration failed: signer unavailable: " + signerErr.Reason
	}
	if class == registryFailurePermanent {
		return rootRegistryDegradedInvalid
	}
	return "registration failed: registry unavailable: " + err.Error()
}

// parseRegistryErrorCode extracts only the numeric code from a bounded Worker
// response body. A JSON object with a "code" field is authoritative: its value
// alone decides, so a note or message quoting "error code: 1101" cannot override
// it. Any other body falls back to text markers, tried in priority order so a
// "status_code" field cannot mask the "error code: 1101" classification text.
func parseRegistryErrorCode(body []byte) string {
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(body, &doc); err == nil {
		if raw, ok := doc["code"]; ok {
			return numericCode(strings.Trim(strings.TrimSpace(string(raw)), `"`))
		}
	}
	s := strings.ToLower(string(body))
	for _, marker := range []string{"error code:", "\"code\"", "code:"} {
		i := strings.Index(s, marker)
		if i < 0 {
			continue
		}
		rest := s[i+len(marker):]
		start := -1
		for j := 0; j < len(rest); j++ {
			if rest[j] >= '0' && rest[j] <= '9' {
				start = j
				break
			}
		}
		if start < 0 {
			continue
		}
		end := start
		for end < len(rest) && rest[end] >= '0' && rest[end] <= '9' {
			end++
		}
		return rest[start:end]
	}
	return ""
}

// numericCode returns s when it is a non-empty run of ASCII digits, else "".
func numericCode(s string) string {
	if s == "" {
		return ""
	}
	for _, c := range s {
		if c < '0' || c > '9' {
			return ""
		}
	}
	return s
}

// rootRegistryStatePathIn returns the state file path inside the app data dir.
// When the dir cannot be resolved it returns "" so every caller fails closed.
// There is no os.TempDir fallback: a predictable shared path would let another
// local user pre-create a state file and block registration.
func rootRegistryStatePathIn(dir string, err error) string {
	if err != nil || dir == "" {
		return ""
	}
	return filepath.Join(dir, "root_registry_registration.json")
}

func defaultRootRegistryStatePath() string {
	dir, err := getAppDataDir()
	return rootRegistryStatePathIn(dir, err)
}

// rootRegistryRegistrationStatus returns nil when no terminal state exists. A
// corrupt, symlinked, or relaxed-mode state file is an error: callers treat it
// as degraded and do not attempt registration.
func rootRegistryRegistrationStatus() (*rootRegistryRegistrationState, error) {
	path := rootRegistryStatePathF()
	if path == "" {
		return nil, fmt.Errorf("no root registry state path configured")
	}
	info, err := os.Lstat(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("stat root registry state: %w", err)
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return nil, fmt.Errorf("root registry state file is not a regular file")
	}
	if info.Mode().Perm() != 0o600 {
		return nil, fmt.Errorf("root registry state file has unsafe mode %v", info.Mode().Perm())
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read root registry state: %w", err)
	}
	var st rootRegistryRegistrationState
	if err := json.Unmarshal(data, &st); err != nil {
		return nil, fmt.Errorf("corrupt root registry state: %w", err)
	}
	if st.Version != rootRegistryStateVersion {
		return nil, fmt.Errorf("unsupported root registry state version %d", st.Version)
	}
	if st.State != "" && st.State != rootRegistryStateDegraded {
		return nil, fmt.Errorf("unsupported root registry state %q", st.State)
	}
	if st.State == rootRegistryStateDegraded && strings.TrimSpace(st.Reason) == "" {
		return nil, fmt.Errorf("degraded root registry state has no reason")
	}
	if st.State == "" {
		return nil, nil
	}
	return &st, nil
}

// recordRootRegistryDegraded atomically persists the terminal state at 0600.
func recordRootRegistryDegraded(reason string, attempts int) error {
	rootRegistryStateMu.Lock()
	defer rootRegistryStateMu.Unlock()
	path := rootRegistryStatePathF()
	if path == "" {
		return fmt.Errorf("no root registry state path configured")
	}
	st := rootRegistryRegistrationState{
		Version:      rootRegistryStateVersion,
		State:        rootRegistryStateDegraded,
		Reason:       strings.TrimSpace(reason),
		Attempts:     attempts,
		FailedAtUnix: time.Now().Unix(),
	}
	if st.Reason == "" {
		return fmt.Errorf("refusing to persist an empty degraded reason")
	}
	data, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return fmt.Errorf("encode root registry state: %w", err)
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("root registry state dir: %w", err)
	}
	nonce := make([]byte, 8)
	if _, err := rand.Read(nonce); err != nil {
		return fmt.Errorf("root registry state rand: %w", err)
	}
	tmp := filepath.Join(dir, fmt.Sprintf(".root-registry-state-%x.tmp", nonce))
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return fmt.Errorf("root registry state temp: %w", err)
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		os.Remove(tmp)
		return fmt.Errorf("root registry state write: %w", err)
	}
	if err := f.Sync(); err != nil {
		f.Close()
		os.Remove(tmp)
		return fmt.Errorf("root registry state fsync: %w", err)
	}
	if err := f.Close(); err != nil {
		os.Remove(tmp)
		return fmt.Errorf("root registry state close: %w", err)
	}
	if err := os.Rename(tmp, path); err != nil {
		os.Remove(tmp)
		return fmt.Errorf("root registry state persist: %w", err)
	}
	return nil
}

// clearRootRegistryDegradedState removes a known terminal marker only after
// re-validating its on-disk contents under the state lock. Callers use this for
// the narrowly-scoped case where the missing OpenBao manager has been repaired;
// it never clears another failure class by accident.
func clearRootRegistryDegradedState(expectedReason string) error {
	rootRegistryStateMu.Lock()
	defer rootRegistryStateMu.Unlock()
	path := rootRegistryStatePathF()
	if path == "" {
		return fmt.Errorf("no root registry state path configured")
	}
	info, err := os.Lstat(path)
	if err != nil {
		return fmt.Errorf("stat root registry state: %w", err)
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() || info.Mode().Perm() != 0o600 {
		return fmt.Errorf("root registry state file is unsafe")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("read root registry state: %w", err)
	}
	var state rootRegistryRegistrationState
	if err := json.Unmarshal(data, &state); err != nil {
		return fmt.Errorf("corrupt root registry state: %w", err)
	}
	if state.Version != rootRegistryStateVersion || state.State != rootRegistryStateDegraded || state.Reason != expectedReason {
		return fmt.Errorf("root registry state changed; refusing to clear it")
	}
	if err := os.Remove(path); err != nil {
		return fmt.Errorf("remove root registry state: %w", err)
	}
	return nil
}

// removeRootRegistryState removes the terminal state file and reports whether one
// was removed. Only a regular file is removed: a directory, a symlink or any other
// non-regular entry at the state path is refused and left in place.
func removeRootRegistryState(path string) (bool, error) {
	rootRegistryStateMu.Lock()
	defer rootRegistryStateMu.Unlock()
	info, err := os.Lstat(path)
	if err != nil {
		if os.IsNotExist(err) {
			return false, nil
		}
		return false, fmt.Errorf("stat root registry state: %w", err)
	}
	if !info.Mode().IsRegular() {
		return false, fmt.Errorf("refusing to remove root registry state path %q: not a regular file", path)
	}
	if err := os.Remove(path); err != nil {
		if os.IsNotExist(err) {
			return false, nil
		}
		return false, err
	}
	return true, nil
}

// resetRootRegistryRegistrationState is the explicit operator maintenance path
// for every terminal failure other than the narrowly detected repaired
// missing-OpenBao-manager marker handled by clearRootRegistryDegradedState.
func resetRootRegistryRegistrationState() error {
	path := rootRegistryStatePathF()
	if path == "" {
		return fmt.Errorf("no root registry state path configured")
	}
	_, err := removeRootRegistryState(path)
	return err
}

// RunResetRootRegistryRegistrationState clears only the terminal registration
// state after an operator has fixed its cause. The explicit confirmation keeps
// an ordinary server invocation from silently re-enabling registration. It returns
// a one-line status: "cleared ..." when a state file was removed, or "nothing to
// clear ..." when none existed (not an error).
func RunResetRootRegistryRegistrationState(args []string) (string, error) {
	fs := flag.NewFlagSet("registry-reset", flag.ContinueOnError)
	confirm := fs.Bool("confirm", false, "clear the root registry registration state")
	if err := fs.Parse(args); err != nil {
		return "", err
	}
	if fs.NArg() != 0 {
		return "", fmt.Errorf("registry-reset accepts no positional arguments")
	}
	if !*confirm {
		return "", fmt.Errorf("refusing to clear root registry state without --confirm")
	}
	path := rootRegistryStatePathF()
	if path == "" {
		return "", fmt.Errorf("no root registry state path configured")
	}
	removed, err := removeRootRegistryState(path)
	if err != nil {
		return "", fmt.Errorf("clear root registry state: %w", err)
	}
	if !removed {
		return fmt.Sprintf("nothing to clear: no root registry registration state at %s", path), nil
	}
	return fmt.Sprintf("cleared root registry registration state at %s", path), nil
}
