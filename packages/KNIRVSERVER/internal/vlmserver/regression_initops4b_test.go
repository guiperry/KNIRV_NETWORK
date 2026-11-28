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

// legacyCacheKey is the key format written before CPUFlags existed: no flags segment.
func legacyCacheKey(spec BuildSpec) string {
	toolkit := "none"
	if spec.CUDAHome != "" {
		toolkit = filepath.Base(spec.CUDAHome)
	}
	return strings.Join([]string{LlamaCppCommit, toolkit, spec.Variant, strings.Join(spec.CMakeArgs, ","), buildRecipe}, "|")
}

// writeLegacyBuild lays out a build exactly as a pre-upgrade install left it on disk.
func writeLegacyBuild(t *testing.T, dataDir string, spec BuildSpec) {
	t.Helper()
	dir := BinDirFor(dataDir, spec)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(dir, "llama-server")
	if err := os.WriteFile(bin, []byte("legacy-"+spec.Variant), 0o755); err != nil {
		t.Fatal(err)
	}
	digest, err := artifactDigest(bin)
	if err != nil {
		t.Fatal(err)
	}
	rec, err := json.Marshal(buildRecord{
		Variant:        spec.Variant,
		Commit:         LlamaCppCommit,
		CMakeArgs:      spec.CMakeArgs,
		Recipe:         buildRecipe,
		CacheKey:       legacyCacheKey(spec),
		ArtifactSHA256: digest,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "knirv-build.json"), rec, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestPreUpgradeArtifactsAreRecognised(t *testing.T) {
	cases := map[string]BuildSpec{
		"cpu-generic": ChooseCPU(Host{}),
		"cpu-native":  ChooseCPU(Host{HasAVX2: true}),
		"cuda-sm86": ChooseBuild(Host{VRAMTotal: 8 << 30, GPUComputeCap: "8.6"},
			filepath.Join(t.TempDir(), "cuda-12.4", "bin", "nvcc")),
	}
	for name, spec := range cases {
		t.Run(name, func(t *testing.T) {
			dataDir := t.TempDir()
			writeLegacyBuild(t, dataDir, spec)
			if CacheKey(spec) != legacyCacheKey(spec) {
				t.Fatalf("CacheKey %q is not the pre-upgrade key %q", CacheKey(spec), legacyCacheKey(spec))
			}
			if !hasBuild(dataDir, spec) {
				t.Fatalf("pre-upgrade artifact for %s rejected", spec.Variant)
			}
		})
	}
}

func TestFlaggedCPUSpecGetsDistinctCacheKey(t *testing.T) {
	spec := ChooseCPU(Host{CPUFlags: []string{"avx", "avx2"}})
	if CacheKey(spec) == legacyCacheKey(spec) {
		t.Fatalf("flagged spec must not share the legacy key: %q", CacheKey(spec))
	}
	if !strings.Contains(CacheKey(spec), "|avx,avx2|") {
		t.Fatalf("flagged key %q lacks its flags segment", CacheKey(spec))
	}
	// A legacy record must not satisfy a flagged spec even when the variant name matches.
	dataDir := t.TempDir()
	legacy := BuildSpec{Variant: spec.Variant, CMakeArgs: spec.CMakeArgs}
	writeLegacyBuild(t, dataDir, legacy)
	if hasBuild(dataDir, spec) {
		t.Fatal("legacy record accepted for a flagged spec")
	}
}

func TestDegradedStateVersionRejected(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(stateDir(dir), 0o700); err != nil {
		t.Fatal(err)
	}
	bad := []byte(`{"version":0,"state":"degraded","reason":"vlm: artifact missing for cpu; run vlm-provision","attempts":13}`)
	if err := os.WriteFile(degradedStatePath(dir), bad, 0o600); err != nil {
		t.Fatal(err)
	}
	if st := ReadStartupStatus(dir); st.State != "" {
		t.Fatalf("unversioned degraded state accepted: %+v", st)
	}
}

func TestDegradedStateFileIsOwnerOnly(t *testing.T) {
	dir := t.TempDir()
	if err := persistDegraded(dir, degradedState{Version: degradedStateVersion, State: StateDegraded, Reason: "r", Attempts: 1, ObservedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(degradedStatePath(dir))
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm()&0o077 != 0 {
		t.Fatalf("degraded state mode %v exposes it beyond the owner", fi.Mode().Perm())
	}
}

func TestBackendChoiceVersionAndReasonRequired(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(stateDir(dir), 0o700); err != nil {
		t.Fatal(err)
	}
	cases := map[string]string{
		"unversioned": `{"variant":"cpu-generic","cuda":false,"reason":"r"}`,
		"future":      `{"version":2,"variant":"cpu-generic","cuda":false,"reason":"r"}`,
		"no reason":   `{"version":1,"variant":"cpu-generic","cuda":false}`,
	}
	for name, body := range cases {
		if err := os.WriteFile(backendStatePath(dir), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := loadBackendChoice(dir); err == nil {
			t.Fatalf("%s backend state accepted", name)
		}
		if got := ReadStartupStatus(dir).Backend; got != "" {
			t.Fatalf("%s backend state surfaced as %q", name, got)
		}
	}
	valid := `{"version":1,"variant":"cpu-generic","cuda":false,"reason":"r"}`
	if err := os.WriteFile(backendStatePath(dir), []byte(valid), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := loadBackendChoice(dir); err != nil {
		t.Fatalf("valid backend state rejected: %v", err)
	}
}

func TestStableRunResetsArtifactCount(t *testing.T) {
	s := New(Config{DataDir: t.TempDir(), MaxArtifactFailures: 3, StableAfter: time.Second, Logf: quietLogf})
	s.now = func() time.Time { return time.Unix(0, 0) }
	s.sleep = func(context.Context, time.Duration) bool { return true }
	seq := []time.Duration{0, 0, 2 * time.Second, 0, 0}
	calls := 0
	s.runOnceFn = func(context.Context) (time.Duration, error) {
		i := calls
		calls++
		if i >= len(seq) {
			t.Fatalf("terminal state not reached after %d calls", calls)
		}
		return seq[i], &ArtifactMissingError{Variants: []string{"cpu-generic"}}
	}
	if err := s.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if calls != 5 {
		t.Fatalf("calls = %d, want 5 (a stable run must reset the artifact counter)", calls)
	}
}

// cudaHostForTest is a host the planner sends to CUDA; nvcc comes from CUDACXX.
func cudaHostForTest(t *testing.T) (Host, string) {
	t.Helper()
	nvcc := filepath.Join(t.TempDir(), "cuda", "bin", "nvcc")
	if err := os.MkdirAll(filepath.Dir(nvcc), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(nvcc, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CUDACXX", nvcc)
	t.Setenv("KNIRV_VLM_LLAMA_SERVER", "")
	t.Setenv("PATH", t.TempDir()) // no llama-server or nvcc on PATH
	return Host{VRAMTotal: 8 << 30, GPUComputeCap: "8.6", GPUName: "test-gpu", HasAVX2: true, CPUFlags: []string{"avx2"}}, nvcc
}

func TestRecordedCPUChoiceStaysStickyWhileCUDAArtifactAbsent(t *testing.T) {
	host, _ := cudaHostForTest(t)
	dir := t.TempDir()
	cpu := ChooseCPU(host)
	if err := recordBackendChoice(dir, cpu, time.Now()); err != nil {
		t.Fatal(err)
	}
	writeVerifiedBuild(t, dir, cpu, "cpu")
	var logs []string
	s := New(Config{DataDir: dir, Logf: func(f string, a ...any) { logs = append(logs, f) }})
	path, err := s.resolveServer(context.Background(), host)
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(BinDirFor(dir, cpu), "llama-server"); path != want {
		t.Fatalf("path = %q, want CPU build %q", path, want)
	}
	joined := strings.Join(logs, "\n")
	if !strings.Contains(joined, "using recorded CPU backend") {
		t.Fatalf("sticky CPU choice not applied; logs: %s", joined)
	}
	if strings.Contains(joined, "CUDA artifact unavailable") {
		t.Fatalf("sticky CPU choice retried CUDA; logs: %s", joined)
	}
}

func TestRecordedCPUChoiceReevaluatedWhenCUDAArtifactPresent(t *testing.T) {
	host, nvcc := cudaHostForTest(t)
	dir := t.TempDir()
	cpu := ChooseCPU(host)
	if err := recordBackendChoice(dir, cpu, time.Now()); err != nil {
		t.Fatal(err)
	}
	writeVerifiedBuild(t, dir, cpu, "cpu")
	cuda := ChooseBuild(host, nvcc)
	bin := writeVerifiedBuild(t, dir, cuda, "cuda")
	s := New(Config{DataDir: dir, Logf: quietLogf})
	path, err := s.resolveServer(context.Background(), host)
	if err != nil {
		t.Fatal(err)
	}
	if path != bin {
		t.Fatalf("path = %q, want verified CUDA build %q", path, bin)
	}
	rec, err := loadBackendChoice(dir)
	if err != nil || !rec.CUDA || rec.Variant != cuda.Variant {
		t.Fatalf("backend choice not updated to CUDA: %+v, %v", rec, err)
	}
}

func TestCUDAAndCPUMissingReturnsBothVariants(t *testing.T) {
	host, nvcc := cudaHostForTest(t)
	cuda := ChooseBuild(host, nvcc)
	cpu := ChooseCPU(host)
	s := New(Config{DataDir: t.TempDir(), Logf: quietLogf})
	_, err := s.resolveServer(context.Background(), host)
	var missing *ArtifactMissingError
	if !errors.As(err, &missing) {
		t.Fatalf("err = %v, want *ArtifactMissingError", err)
	}
	if len(missing.Variants) != 2 || missing.Variants[0] != cuda.Variant || missing.Variants[1] != cpu.Variant {
		t.Fatalf("variants = %v, want [%s %s]", missing.Variants, cuda.Variant, cpu.Variant)
	}
	if len(missing.CacheKeys) != 2 || missing.CacheKeys[0] != CacheKey(cuda) || missing.CacheKeys[1] != CacheKey(cpu) {
		t.Fatalf("cache keys = %v", missing.CacheKeys)
	}
}
