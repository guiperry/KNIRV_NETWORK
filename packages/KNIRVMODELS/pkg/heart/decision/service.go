package decision

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
)

// ErrNoModel means the trainer has not promoted a model yet.
var ErrNoModel = errors.New("no HEAD model has been promoted")

// ErrNoPreviousAdapter means there is no SetAdapter call to roll back.
var ErrNoPreviousAdapter = errors.New("no previous adapter to restore")

var versionRE = regexp.MustCompile(`^v[0-9]+-[0-9a-f]{8}$`)

// Manifest is what clients fetch before downloading weights.
type Manifest struct {
	Version   string          `json:"version"`
	Config    json.RawMessage `json:"config"`
	SHA256    string          `json:"sha256"`
	Size      int64           `json:"size"`
	Signature string          `json:"signature,omitempty"`
}

// Service serves the model the trainer last promoted into Dir
// (layout written by 5_HEAD_TRAINER: head_config.json, model_latest -> model-<v>.safetensors).
type Service struct {
	Dir string
	// CallTimeout bounds one request to the module; zero means DefaultCallTimeout.
	CallTimeout time.Duration
	// Attempts is how many times Reason builds a fresh runner after the module
	// dies (default 3), waiting 50ms, 100ms, ... between them.
	Attempts int

	// rmu serialises the runner's lifecycle and calls, so the length check, the
	// (re)load and the call always see one consistent (runner, version, info).
	rmu sync.Mutex

	mu          sync.Mutex
	runner      *Runner
	loaded      string // load key (version, optionally @adapter-hash) currently in the runner
	info        Info
	adapter     json.RawMessage
	adapterHash string
	// prevAdapter is what was serving before the most recent SetAdapter call. It
	// is the single-level rollback target (see RestorePreviousAdapter).
	prevAdapter     json.RawMessage
	prevAdapterHash string
	hasPrev         bool
	loads           int // successful (re)loads of the live model; a cache hit does not increment
	hashes          map[string]string
	hashSize        map[string]int64
}

func NewService(dir string) *Service {
	return &Service{Dir: dir, hashes: map[string]string{}, hashSize: map[string]int64{}}
}

// SetAdapter installs a KNIRVULORA adapter (the JSON returned by
// POST /ulora/v1/bind), or clears it with nil. The next request reloads the
// model and merges the adapter; a rejected adapter leaves the previous model
// serving. The merged weights are cached in the live runner under
// version@adapter-hash, so repeating the same adapter is a cache hit.
func (s *Service) SetAdapter(adapter []byte) error {
	var raw json.RawMessage
	var hash string
	if len(adapter) > 0 {
		var probe map[string]json.RawMessage
		if err := json.Unmarshal(adapter, &probe); err != nil {
			return fmt.Errorf("adapter: %w", err)
		}
		// null decodes to a nil map without error, and a non-adapter object would
		// only fail at the next request. Refuse both here.
		if probe == nil {
			return fmt.Errorf("adapter must be a JSON object, not null")
		}
		if layers, ok := probe["layers"]; !ok || string(layers) == "null" {
			return fmt.Errorf("adapter has no layers; expected the JSON returned by POST /ulora/v1/bind")
		}
		raw = append(json.RawMessage(nil), adapter...)
		sum := sha256.Sum256(adapter)
		hash = hex.EncodeToString(sum[:])
	}
	s.mu.Lock()
	s.prevAdapter, s.prevAdapterHash, s.hasPrev = s.adapter, s.adapterHash, true
	s.adapter, s.adapterHash = raw, hash
	s.mu.Unlock()
	return nil
}

// RestorePreviousAdapter rolls back the most recent SetAdapter call: the adapter
// that was serving before it is reinstalled (nil means no adapter). The next
// request uses it; merged weights are cached by adapter hash, so a restore to a
// previously-served adapter is a cache hit. Rollback is single-level: after a
// restore there is nothing further to undo, and a second call returns
// ErrNoPreviousAdapter until the next SetAdapter.
func (s *Service) RestorePreviousAdapter() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.hasPrev {
		return ErrNoPreviousAdapter
	}
	s.adapter, s.adapterHash = s.prevAdapter, s.prevAdapterHash
	s.prevAdapter, s.prevAdapterHash, s.hasPrev = nil, "", false
	return nil
}

// AdapterHash returns the sha256 (hex) of the adapter currently installed, or ""
// when the service runs on the base model.
func (s *Service) AdapterHash() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.adapterHash
}

func loadKey(version, adapterHash string) string {
	if adapterHash == "" {
		return version
	}
	return version + "@" + adapterHash
}

func (s *Service) latestVersion() (string, error) {
	target, err := os.Readlink(filepath.Join(s.Dir, "model_latest"))
	if err != nil {
		return "", ErrNoModel
	}
	name := filepath.Base(target)
	v := strings.TrimSuffix(strings.TrimPrefix(name, "model-"), ".safetensors")
	if !strings.HasPrefix(name, "model-") || !versionRE.MatchString(v) {
		return "", fmt.Errorf("model_latest points at unexpected file %q", name)
	}
	return v, nil
}

func (s *Service) hashOf(version string) (string, int64, error) {
	if h, ok := s.hashes[version]; ok { // weight files are immutable per version
		return h, s.hashSize[version], nil
	}
	f, err := os.Open(filepath.Join(s.Dir, "model-"+version+".safetensors"))
	if err != nil {
		return "", 0, err
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, f)
	if err != nil {
		return "", 0, err
	}
	sum := hex.EncodeToString(h.Sum(nil))
	s.hashes[version], s.hashSize[version] = sum, n
	return sum, n, nil
}

// Manifest describes the promoted model.
func (s *Service) Manifest() (*Manifest, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	v, err := s.latestVersion()
	if err != nil {
		return nil, err
	}
	cfg, err := os.ReadFile(filepath.Join(s.Dir, "head_config.json"))
	if err != nil {
		return nil, err
	}
	var probe struct {
		ModelVersion string `json:"model_version"`
	}
	if json.Unmarshal(cfg, &probe) != nil || probe.ModelVersion != v {
		return nil, fmt.Errorf("head_config.json (%q) does not match model_latest (%q)", probe.ModelVersion, v)
	}
	sum, size, err := s.hashOf(v)
	if err != nil {
		return nil, err
	}
	return &Manifest{Version: v, Config: cfg, SHA256: sum, Size: size}, nil
}

// WeightsPath returns the file for a promoted or kept version. The version is
// validated against a strict pattern: it is user-supplied.
func (s *Service) WeightsPath(version string) (string, error) {
	if !versionRE.MatchString(version) {
		return "", errors.New("invalid version")
	}
	p := filepath.Join(s.Dir, "model-"+version+".safetensors")
	if _, err := os.Stat(p); err != nil {
		return "", err
	}
	return p, nil
}

// ETag is the SHA-256 of a version's weights (immutable per version).
func (s *Service) ETag(version string) (string, error) {
	if !versionRE.MatchString(version) {
		return "", errors.New("invalid version")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	h, _, err := s.hashOf(version)
	return h, err
}

// Reason runs the promoted model, (re)loading it when the trainer promotes a new
// version. If the module has died or hung, the runner is torn down and rebuilt,
// a bounded number of times with back-off; model-level errors are returned as is.
func (s *Service) Reason(ctx context.Context, tokens []uint32) (json.RawMessage, error) {
	s.rmu.Lock()
	defer s.rmu.Unlock()
	attempts := s.Attempts
	if attempts <= 0 {
		attempts = 3
	}
	var last error
	for i := 0; i < attempts; i++ {
		if i > 0 {
			select {
			case <-time.After(50 * time.Millisecond << (i - 1)):
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		raw, err := s.reasonOnce(ctx, tokens)
		if err == nil || !errors.Is(err, ErrRunnerDead) {
			return raw, err
		}
		last = err
		s.dropRunner()
		if ctx.Err() != nil {
			break
		}
	}
	return nil, last
}

// ReasonSets runs choice-set questions (a v2 model), with the same reload/retry
// discipline as Reason. A v1 model cannot answer set questions: the module
// returns "this model has no choice-set heads (format knirv-heart/v1)" and the
// route maps it to HTTP 400 so every runtime rejects the request identically.
func (s *Service) ReasonSets(ctx context.Context, questions json.RawMessage) (json.RawMessage, error) {
	s.rmu.Lock()
	defer s.rmu.Unlock()
	attempts := s.Attempts
	if attempts <= 0 {
		attempts = 3
	}
	var last error
	for i := 0; i < attempts; i++ {
		if i > 0 {
			select {
			case <-time.After(50 * time.Millisecond << (i - 1)):
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		raw, err := s.reasonSetsOnce(ctx, questions)
		if err == nil || !errors.Is(err, ErrRunnerDead) {
			return raw, err
		}
		last = err
		s.dropRunner()
		if ctx.Err() != nil {
			break
		}
	}
	return nil, last
}

// reasonSetsOnce is one attempt. Caller holds rmu.
func (s *Service) reasonSetsOnce(ctx context.Context, questions json.RawMessage) (json.RawMessage, error) {
	v, err := s.latestVersion()
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	runner, loaded, info := s.runner, s.loaded, s.info
	adapter, adapterHash := s.adapter, s.adapterHash
	s.mu.Unlock()
	want := loadKey(v, adapterHash)
	if runner == nil {
		if runner, err = NewRunner(context.Background(), s.Dir); err != nil {
			return nil, err
		}
		runner.Timeout = s.CallTimeout
		loaded = ""
		s.mu.Lock()
		s.runner, s.loaded = runner, ""
		s.mu.Unlock()
	}
	if loaded != want {
		info, err = runner.LoadCtx(ctx, "head_config.json", "model-"+v+".safetensors", adapter)
		if err != nil {
			if errors.Is(err, ErrRunnerDead) {
				return nil, err
			}
			return nil, fmt.Errorf("load %s: %w", v, err)
		}
		s.mu.Lock()
		s.loaded, s.info = want, info
		s.loads++
		s.mu.Unlock()
	}
	if len(questions) == 0 {
		return nil, fmt.Errorf("reason_sets needs at least one question")
	}
	return runner.ReasonSetsCtx(ctx, questions)
}

// dropRunner discards the current runner. Caller holds rmu.
func (s *Service) dropRunner() {
	s.mu.Lock()
	r := s.runner
	s.runner, s.loaded = nil, ""
	s.mu.Unlock()
	if r != nil {
		go r.Close(context.Background())
	}
}

// reasonOnce is one attempt. Caller holds rmu.
func (s *Service) reasonOnce(ctx context.Context, tokens []uint32) (json.RawMessage, error) {
	v, err := s.latestVersion()
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	runner, loaded, info := s.runner, s.loaded, s.info
	adapter, adapterHash := s.adapter, s.adapterHash
	s.mu.Unlock()
	want := loadKey(v, adapterHash)
	if runner == nil {
		if runner, err = NewRunner(context.Background(), s.Dir); err != nil {
			return nil, err
		}
		runner.Timeout = s.CallTimeout
		loaded = ""
		s.mu.Lock()
		s.runner, s.loaded = runner, ""
		s.mu.Unlock()
	}
	if loaded != want {
		info, err = runner.LoadCtx(ctx, "head_config.json", "model-"+v+".safetensors", adapter)
		if err != nil {
			if errors.Is(err, ErrRunnerDead) {
				return nil, err
			}
			return nil, fmt.Errorf("load %s: %w", v, err)
		}
		s.mu.Lock()
		s.loaded, s.info = want, info
		s.loads++
		s.mu.Unlock()
	}
	if len(tokens) == 0 || len(tokens) > info.MaxInputLen {
		return nil, fmt.Errorf("input must be 1..%d tokens", info.MaxInputLen)
	}
	return runner.ReasonCtx(ctx, tokens)
}

// Status is reported by the registry (/models/registry) and HEART's health.
func (s *Service) Status() map[string]any {
	s.mu.Lock()
	defer s.mu.Unlock()
	v, err := s.latestVersion()
	if err != nil {
		return map[string]any{"ready": false, "reason": err.Error()}
	}
	st := map[string]any{"ready": true, "version": v, "loaded": s.loaded == loadKey(v, s.adapterHash)}
	if s.adapterHash != "" {
		st["adapter"] = s.adapterHash
	}
	return st
}

func (s *Service) Close(ctx context.Context) {
	s.rmu.Lock()
	defer s.rmu.Unlock()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.runner != nil {
		s.runner.Close(ctx)
		s.runner = nil
		s.loaded = ""
	}
}
