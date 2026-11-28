package vlmserver

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func quietLogf(string, ...any) {}

func writeVerifiedBuild(t *testing.T, dataDir string, spec BuildSpec, content string) string {
	t.Helper()
	out := BinDirFor(dataDir, spec)
	if err := os.MkdirAll(out, 0o700); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(out, "llama-server")
	if err := os.WriteFile(bin, []byte(content), 0o755); err != nil {
		t.Fatal(err)
	}
	digest, err := artifactDigest(bin)
	if err != nil {
		t.Fatal(err)
	}
	rec, err := json.Marshal(map[string]any{
		"variant":         spec.Variant,
		"commit":          LlamaCppCommit,
		"cmake_args":      spec.CMakeArgs,
		"recipe":          buildRecipe,
		"cache_key":       CacheKey(spec),
		"artifact_sha256": digest,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(out, "knirv-build.json"), rec, 0o600); err != nil {
		t.Fatal(err)
	}
	return bin
}

func TestSupervisorReachesTerminalDegradedAfterMaxArtifactMissingFailures(t *testing.T) {
	dir := t.TempDir()
	s := New(Config{DataDir: dir, MaxArtifactFailures: 5, Logf: quietLogf})
	stamp := time.Date(2026, 11, 27, 1, 46, 0, 0, time.UTC)
	s.now = func() time.Time { return stamp }
	var waits []time.Duration
	s.sleep = func(_ context.Context, d time.Duration) bool {
		waits = append(waits, d)
		return len(waits) < 10
	}
	calls := 0
	s.runOnceFn = func(context.Context) (time.Duration, error) {
		calls++
		return 0, &ArtifactMissingError{
			Variants:  []string{"cuda-sm86", "cpu-generic"},
			CacheKeys: []string{"cuda-key", "cpu-key"},
		}
	}
	if err := s.Run(context.Background()); err != nil {
		t.Fatalf("terminal degraded must return nil, got %v", err)
	}
	if calls != 5 {
		t.Fatalf("runOnce calls = %d, want 5", calls)
	}
	if len(waits) != 4 {
		t.Fatalf("backoff waits = %v, want 4 before the 5th failure", waits)
	}
	wantReason := "vlm: artifact missing for cuda-sm86 and cpu; run vlm-provision"
	status := s.Status()
	if status["state"] != StateDegraded || status["note"] != wantReason {
		t.Fatalf("status = %+v, want degraded reason %q", status, wantReason)
	}
	stored, err := loadDegraded(dir)
	if err != nil {
		t.Fatal(err)
	}
	if stored.Reason != wantReason || stored.Attempts != 5 || !stored.ObservedAt.Equal(stamp) {
		t.Fatalf("persisted degraded state = %+v", stored)
	}
	startup := ReadStartupStatus(dir)
	if startup.State != StateDegraded || startup.Reason != wantReason || startup.Attempts != 5 || !startup.Persistent {
		t.Fatalf("startup status = %+v", startup)
	}
	if got := s.StartupStatus(); got.Reason != wantReason || got.State != StateDegraded {
		t.Fatalf("supervisor startup status = %+v", got)
	}
}

func TestTerminalDegradedSurvivesNewSupervisorAndLaterTicks(t *testing.T) {
	dir := t.TempDir()
	first := New(Config{DataDir: dir, MaxArtifactFailures: 1, Logf: quietLogf})
	first.runOnceFn = func(context.Context) (time.Duration, error) {
		return 0, &ArtifactMissingError{Variants: []string{"cpu-generic"}}
	}
	if err := first.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		again := New(Config{DataDir: dir, Logf: quietLogf})
		called := false
		again.runOnceFn = func(context.Context) (time.Duration, error) {
			called = true
			return time.Hour, nil
		}
		again.sleep = func(context.Context, time.Duration) bool { return false }
		if err := again.Run(context.Background()); err != nil {
			t.Fatalf("run %d: %v", i, err)
		}
		if called {
			t.Fatalf("run %d re-entered the restart loop after persistent degraded state", i)
		}
		if again.Status()["state"] != StateDegraded {
			t.Fatalf("run %d state = %v", i, again.Status()["state"])
		}
	}
}

func TestExplicitClearReenablesAfterTerminalDegraded(t *testing.T) {
	dir := t.TempDir()
	if err := persistDegraded(dir, degradedState{
		Version:  degradedStateVersion,
		State:    StateDegraded,
		Reason:   "vlm: artifact missing for cpu; run vlm-provision",
		Attempts: 13,
	}); err != nil {
		t.Fatal(err)
	}
	if err := ClearDegraded(dir); err != nil {
		t.Fatal(err)
	}
	if _, err := loadDegraded(dir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("clear must remove degraded state, got %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s := New(Config{DataDir: dir, Logf: quietLogf})
	calls := 0
	s.runOnceFn = func(context.Context) (time.Duration, error) {
		calls++
		return time.Hour, nil
	}
	s.sleep = func(context.Context, time.Duration) bool {
		cancel()
		return false
	}
	if err := s.Run(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("after clear the loop must start, got err=%v", err)
	}
	if calls != 1 {
		t.Fatalf("calls after clear = %d, want 1", calls)
	}
	if s.Status()["state"] == StateDegraded {
		t.Fatal("a cleared supervisor must not report degraded")
	}

	stamp := time.Date(2026, 11, 27, 1, 47, 0, 0, time.UTC)
	if err := persistDegraded(dir, degradedState{Version: degradedStateVersion, State: StateDegraded, Reason: "again", ObservedAt: stamp}); err != nil {
		t.Fatal(err)
	}
	spec := ChooseCPU(Host{CPUFlags: []string{"avx", "avx2"}})
	if err := recordBackendChoice(dir, spec, stamp); err != nil {
		t.Fatal(err)
	}
	if err := Reprovision(dir); err != nil {
		t.Fatal(err)
	}
	if _, err := loadDegraded(dir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("reprovision must clear degraded state, got %v", err)
	}
	if _, err := loadBackendChoice(dir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("reprovision must clear backend choice, got %v", err)
	}
}

func TestArtifactMissingCountDoesNotIncludeOtherFailures(t *testing.T) {
	dir := t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s := New(Config{DataDir: dir, MaxArtifactFailures: 2, Logf: quietLogf})
	calls := 0
	s.runOnceFn = func(context.Context) (time.Duration, error) {
		calls++
		return 0, errors.New("llama-server exited with a config error")
	}
	s.sleep = func(context.Context, time.Duration) bool {
		if calls >= 4 {
			cancel()
			return false
		}
		return true
	}
	if err := s.Run(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected cancellation, got %v", err)
	}
	if calls != 4 {
		t.Fatalf("calls = %d, want 4", calls)
	}
	if _, err := loadDegraded(dir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("ordinary failures must not create degraded state, got %v", err)
	}
}

func TestBackendChoiceIsPersistedAndSticky(t *testing.T) {
	dir := t.TempDir()
	host := Host{GPUName: "NVIDIA GeForce RTX 3060", GPUComputeCap: "8.6", VRAMTotal: 12288 * mib, HasAVX2: true, CPUFlags: []string{"avx", "avx2", "fma", "f16c", "bmi2"}}
	cpu := ChooseCPU(host)
	want := writeVerifiedBuild(t, dir, cpu, "cpu")
	stamp := time.Date(2026, 11, 27, 1, 48, 0, 0, time.UTC)
	if err := recordBackendChoice(dir, cpu, stamp); err != nil {
		t.Fatal(err)
	}
	s := New(Config{DataDir: dir, Logf: quietLogf})
	s.now = func() time.Time { return stamp }
	got, err := s.resolveServer(context.Background(), host)
	if err != nil || got != want {
		t.Fatalf("recorded CPU backend must be reused: got=%q want=%q err=%v", got, want, err)
	}
	stored, err := loadBackendChoice(dir)
	if err != nil {
		t.Fatal(err)
	}
	if stored.Variant != cpu.Variant || stored.CUDA || stored.Reason == "" || !stored.SelectedAt.Equal(stamp) {
		t.Fatalf("backend state = %+v", stored)
	}
	if err := Reprovision(dir); err != nil {
		t.Fatal(err)
	}
	if _, err := loadBackendChoice(dir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("reprovision must clear backend choice, got %v", err)
	}
	if _, err := s.resolveServer(context.Background(), host); err != nil {
		t.Fatal(err)
	}
	stored, err = loadBackendChoice(dir)
	if err != nil || stored.Variant != cpu.Variant {
		t.Fatalf("resolveServer must record the backend after reprovision: %+v %v", stored, err)
	}
}

func TestDetectedCPUFlagsSelectOnlyAdvertisedSIMDAndChangeCacheKey(t *testing.T) {
	flags := parseCPUFlags("processor\t: 0\nflags\t\t: fpu sse4_2 avx avx2 fma f16c bmi2\nprocessor\t: 1\nflags\t\t: fpu sse4_2 avx avx2 fma f16c bmi2\n")
	wantFlags := []string{"avx", "avx2", "fma", "f16c", "bmi2"}
	if strings.Join(flags, ",") != strings.Join(wantFlags, ",") {
		t.Fatalf("parseCPUFlags = %v, want %v", flags, wantFlags)
	}
	strong := ChooseCPU(Host{CPUFlags: flags})
	weak := ChooseCPU(Host{CPUFlags: []string{"avx"}})
	if strong.Variant == weak.Variant || CacheKey(strong) == CacheKey(weak) {
		t.Fatalf("different SIMD sets must have different variants and cache keys: %+v %+v", strong, weak)
	}
	args := strings.Join(strong.CMakeArgs, " ")
	for _, want := range []string{"-DGGML_AVX=ON", "-DGGML_AVX2=ON", "-DGGML_FMA=ON", "-DGGML_F16C=ON", "-DGGML_BMI2=ON"} {
		if !strings.Contains(args, want) {
			t.Fatalf("CMake args %q missing %s", args, want)
		}
	}
	for _, disabled := range []string{"-DGGML_AVX=OFF", "-DGGML_AVX2=OFF", "-DGGML_FMA=OFF", "-DGGML_F16C=OFF", "-DGGML_BMI2=OFF"} {
		if strings.Contains(args, disabled) {
			t.Fatalf("a fully detected host must not disable advertised SIMD (%s): %q", disabled, args)
		}
	}
	withoutFlags := strong
	withoutFlags.CPUFlags = nil
	if CacheKey(strong) == CacheKey(withoutFlags) {
		t.Fatal("CacheKey must include the detected CPU flag set")
	}
	dir := t.TempDir()
	writeVerifiedBuild(t, dir, strong, "strong")
	if !hasBuild(dir, strong) {
		t.Fatal("a verified strong-host build must be reusable by the same host")
	}
	if hasBuild(dir, weak) {
		t.Fatal("a strong-host build must not be reused by a weak host")
	}
}
