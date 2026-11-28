package vlmserver

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

var unexpectedCommandRunnerCall bool

func TestMain(m *testing.M) {
	commandRunner = func(context.Context, []string, func(string, ...any), string, ...string) error {
		unexpectedCommandRunnerCall = true
		return errors.New("commandRunner called without an explicit test opt-in")
	}
	commandOutputRunner = func(context.Context, []string, string, ...string) ([]byte, error) {
		unexpectedCommandRunnerCall = true
		return nil, errors.New("commandOutputRunner called without an explicit test opt-in")
	}
	os.Exit(finalExitCode(m.Run()))
}

// finalExitCode turns a passing run into a failure when a test reached a default
// command runner without an opt-in. TestMain uses it as the process exit code.
func finalExitCode(code int) int {
	if unexpectedCommandRunnerCall {
		return 1
	}
	return code
}

// The default runners must refuse to run, record the call, and escalate the exit
// code. Without this the loud-fail in TestMain has no test that proves it.
func TestDefaultCommandRunnersEscalateToFailure(t *testing.T) {
	prev := unexpectedCommandRunnerCall
	t.Cleanup(func() { unexpectedCommandRunnerCall = prev })

	unexpectedCommandRunnerCall = false
	if err := commandRunner(context.Background(), nil, nil, "git", "status"); err == nil {
		t.Fatal("default commandRunner must refuse to run")
	}
	if !unexpectedCommandRunnerCall || finalExitCode(0) != 1 {
		t.Fatal("a default commandRunner call must make the test process exit nonzero")
	}

	unexpectedCommandRunnerCall = false
	if _, err := commandOutputRunner(context.Background(), nil, "git", "status"); err == nil {
		t.Fatal("default commandOutputRunner must refuse to run")
	}
	if !unexpectedCommandRunnerCall || finalExitCode(0) != 1 {
		t.Fatal("a default commandOutputRunner call must make the test process exit nonzero")
	}

	unexpectedCommandRunnerCall = false
	if finalExitCode(0) != 0 || finalExitCode(3) != 3 {
		t.Fatal("a clean run must keep its exit code")
	}
}

// ensureSource must probe the checkout through commandOutputRunner (the seam tests
// stub) and never spawn git directly.
func TestEnsureSourceProbesThroughCommandOutputRunner(t *testing.T) {
	oldRun, oldOutput := commandRunner, commandOutputRunner
	t.Cleanup(func() { commandRunner, commandOutputRunner = oldRun, oldOutput })

	var probes []string
	var clones []string
	commandOutputRunner = func(_ context.Context, _ []string, name string, args ...string) ([]byte, error) {
		probes = append(probes, name+" "+strings.Join(args, " "))
		return []byte(LlamaCppCommit + "\n"), nil
	}
	commandRunner = func(_ context.Context, _ []string, _ func(string, ...any), name string, args ...string) error {
		clones = append(clones, name+" "+strings.Join(args, " "))
		return nil
	}

	dir := filepath.Join(t.TempDir(), "llama.cpp")
	if err := ensureSource(context.Background(), dir, func(string, ...any) {}); err != nil {
		t.Fatal(err)
	}
	if len(probes) != 1 || !strings.HasPrefix(probes[0], "git -C "+dir+" rev-parse HEAD") {
		t.Fatalf("ensureSource must probe the checkout via commandOutputRunner, got %q", probes)
	}
	if len(clones) != 0 {
		t.Fatalf("a checkout already at the pinned commit must not be fetched again: %q", clones)
	}

	// A probe that fails leads to a fetch, still routed through commandRunner.
	commandOutputRunner = func(_ context.Context, _ []string, name string, args ...string) ([]byte, error) {
		probes = append(probes, name+" "+strings.Join(args, " "))
		return nil, errors.New("not a checkout")
	}
	probes, clones = nil, nil
	dir2 := filepath.Join(t.TempDir(), "llama.cpp")
	if err := ensureSource(context.Background(), dir2, func(string, ...any) {}); err != nil {
		t.Fatal(err)
	}
	if len(probes) != 1 || len(clones) == 0 || !strings.Contains(clones[0], "-C "+dir2+" init") {
		t.Fatalf("a failed probe must fetch through commandRunner: probes=%q clones=%q", probes, clones)
	}
}

func TestChooseBuildRTX3060IsCUDAForItsComputeCapability(t *testing.T) {
	h := Host{GPUName: "NVIDIA GeForce RTX 3060", GPUComputeCap: "8.6", VRAMTotal: 12288 * mib, HasAVX2: false}
	spec := ChooseBuild(h, "/usr/local/cuda-12.6/bin/nvcc")
	if !spec.CUDA || spec.Variant != "cuda-sm86" {
		t.Fatalf("variant=%s cuda=%v", spec.Variant, spec.CUDA)
	}
	args := strings.Join(spec.CMakeArgs, " ")
	if !strings.Contains(args, "-DGGML_CUDA=ON") || !strings.Contains(args, "-DCMAKE_CUDA_ARCHITECTURES=86") {
		t.Fatalf("cmake args %q", args)
	}
	if spec.CUDAHome != "/usr/local/cuda-12.6" {
		t.Fatalf("cuda home %q", spec.CUDAHome)
	}
}

// Without a toolkit the CUDA variant is still selected, so a prebuilt CUDA binary is found.
func TestChooseBuildWithoutNVCCKeepsCUDAVariantForPrebuilt(t *testing.T) {
	h := Host{GPUName: "NVIDIA GeForce RTX 3060", GPUComputeCap: "8.6", VRAMTotal: 12288 * mib, HasAVX2: true}
	spec := ChooseBuild(h, "")
	if !spec.CUDA || spec.Variant != "cuda-sm86" || spec.CUDAHome != "" {
		t.Fatalf("no nvcc must keep the CUDA variant (for a prebuilt): %+v", spec)
	}
}

// A prebuilt CUDA build that matches is used without any toolkit present.
func TestEnsureBuildReusesPrebuiltCUDAWithoutNVCC(t *testing.T) {
	dir := t.TempDir()
	h := Host{GPUName: "NVIDIA GeForce RTX 3060", GPUComputeCap: "8.6", VRAMTotal: 12288 * mib}
	spec := ChooseBuild(h, "")
	out := BinDirFor(dir, spec)
	os.MkdirAll(out, 0o755)
	os.WriteFile(filepath.Join(out, "llama-server"), []byte("x"), 0o755)
	digest, _ := artifactDigest(filepath.Join(out, "llama-server"))
	rec := `{"variant":"cuda-sm86","commit":"` + LlamaCppCommit + `","cmake_args":["-DGGML_CUDA=ON","-DCMAKE_CUDA_ARCHITECTURES=86"],"recipe":"` + buildRecipe + `","cache_key":"` + CacheKey(spec) + `","artifact_sha256":"` + digest + `"}`
	os.WriteFile(filepath.Join(out, "knirv-build.json"), []byte(rec), 0o644)
	got, err := EnsureBuild(context.Background(), dir, spec, nil)
	if err != nil || got != out {
		t.Fatalf("prebuilt must be used without nvcc: dir=%q err=%v", got, err)
	}
}

// Without a matching prebuilt and without nvcc, the build fails before any download.
func TestEnsureBuildWithoutPrebuiltOrNVCCFailsFast(t *testing.T) {
	h := Host{GPUName: "NVIDIA GeForce RTX 3060", GPUComputeCap: "8.6", VRAMTotal: 12288 * mib}
	spec := ChooseBuild(h, "")
	if _, err := EnsureBuild(context.Background(), t.TempDir(), spec, nil); err == nil {
		t.Fatal("expected an error: no prebuilt and no nvcc")
	}
}

func TestChooseBuildWithoutComputeCapIsCPU(t *testing.T) {
	h := Host{GPUName: "old driver", VRAMTotal: 4096 * mib}
	if spec := ChooseBuild(h, "/usr/local/cuda/bin/nvcc"); spec.CUDA {
		t.Fatal("a GPU whose compute capability is unknown must not get a CUDA build")
	}
}

func TestChooseCPUDoesNotRetryCUDAAfterCUDAFailure(t *testing.T) {
	h := Host{GPUName: "NVIDIA GeForce RTX 3060", GPUComputeCap: "8.6", VRAMTotal: 12288 * mib, HasAVX2: true}
	spec := ChooseCPU(h)
	if spec.CUDA || spec.Variant != "cpu-native" {
		t.Fatalf("CPU fallback = %+v, want cpu-native without CUDA", spec)
	}
}

func TestBuildJobsAllowsOperatorOverride(t *testing.T) {
	t.Setenv("KNIRV_VLM_BUILD_JOBS", "1")
	if got := buildJobs(BuildSpec{CUDA: true}); got != 1 {
		t.Fatalf("override jobs=%d, want 1", got)
	}
}

func TestCommonCMakeArgsDisableUnusedRuntimeUI(t *testing.T) {
	args := strings.Join(cmakeConfigureArgs("/src", "/build", ChooseBuild(Host{HasAVX2: true}, "")), " ")
	if !strings.Contains(args, "-DLLAMA_BUILD_UI=OFF") || !strings.Contains(args, "-DLLAMA_USE_PREBUILT_UI=OFF") || !strings.Contains(args, "-DGGML_CCACHE=OFF") {
		t.Fatalf("VLM CMake arguments must disable runtime UI provisioning and ccache probing: %q", args)
	}
}

func TestChooseBuildGenericCPUDisablesSIMD(t *testing.T) {
	spec := ChooseBuild(Host{CPUCores: 4}, "")
	if spec.Variant != "cpu-generic" {
		t.Fatalf("variant %s", spec.Variant)
	}
	args := strings.Join(spec.CMakeArgs, " ")
	if !strings.Contains(args, "-DGGML_NATIVE=OFF") || !strings.Contains(args, "-DGGML_AVX2=OFF") {
		t.Fatalf("generic build must not use host SIMD: %q", args)
	}
}

// A build is reused only when the variant, the flags and the pinned commit match.
func TestHasBuildReusesOnlyAMatchingRecord(t *testing.T) {
	dir := t.TempDir()
	spec := ChooseBuild(Host{HasAVX2: true}, "")
	out := BinDirFor(dir, spec)
	if err := os.MkdirAll(out, 0o755); err != nil {
		t.Fatal(err)
	}
	if hasBuild(dir, spec) {
		t.Fatal("no binary yet: must not be reused")
	}
	os.WriteFile(filepath.Join(out, "llama-server"), []byte("x"), 0o755)
	digest, _ := artifactDigest(filepath.Join(out, "llama-server"))
	rec := `{"variant":"cpu-native","commit":"` + LlamaCppCommit + `","cmake_args":["-DGGML_NATIVE=ON"],"recipe":"` + buildRecipe + `","cache_key":"` + CacheKey(spec) + `","artifact_sha256":"` + digest + `"}`
	os.WriteFile(filepath.Join(out, "knirv-build.json"), []byte(rec), 0o644)
	if !hasBuild(dir, spec) {
		t.Fatal("matching build must be reused")
	}
	badDigest := strings.Replace(rec, digest, strings.Repeat("0", len(digest)), 1)
	os.WriteFile(filepath.Join(out, "knirv-build.json"), []byte(badDigest), 0o644)
	if hasBuild(dir, spec) {
		t.Fatal("a build with a mismatched digest must not be reused")
	}
	badKey := strings.Replace(rec, CacheKey(spec), "wrong-cache-key", 1)
	os.WriteFile(filepath.Join(out, "knirv-build.json"), []byte(badKey), 0o644)
	if hasBuild(dir, spec) {
		t.Fatal("a build with a mismatched cache key must not be reused")
	}
	os.WriteFile(filepath.Join(out, "knirv-build.json"), []byte(rec), 0o644)
	stale := strings.Replace(rec, LlamaCppCommit, "0000000000000000000000000000000000000000", 1)
	os.WriteFile(filepath.Join(out, "knirv-build.json"), []byte(stale), 0o644)
	if hasBuild(dir, spec) {
		t.Fatal("a build from another commit must not be reused")
	}
	os.WriteFile(filepath.Join(out, "knirv-build.json"), []byte(rec), 0o644)
	staleRecipe := strings.Replace(rec, buildRecipe, "v1", 1)
	os.WriteFile(filepath.Join(out, "knirv-build.json"), []byte(staleRecipe), 0o644)
	if hasBuild(dir, spec) {
		t.Fatal("a build from an older recipe must not be reused")
	}
}

func TestProvisioningFailureIsBoundedAndExplicit(t *testing.T) {
	dir, now := t.TempDir(), time.Date(2026, 11, 26, 12, 0, 0, 0, time.UTC)
	key := CacheKey(ChooseBuild(Host{HasAVX2: true}, ""))
	for i := 1; i <= maxProvisionAttempts; i++ {
		state, err := RecordProvisionFailure(dir, key, now, errors.New("cmake: CUDA compiler unavailable"), time.Second, 4*time.Second)
		if err != nil {
			t.Fatal(err)
		}
		if state.Attempts != i || state.LastError != "cmake: CUDA compiler unavailable" {
			t.Fatalf("state=%+v", state)
		}
		if i < maxProvisionAttempts && (!state.RetryAt.Equal(now.Add(provisionBackoff(i, time.Second, 4*time.Second))) || mayProvision(state, now)) {
			t.Fatalf("backoff state=%+v", state)
		}
	}
	state, err := readProvisioningState(dir)
	if err != nil || state.State != "cpu-fallback-persistent" || mayProvision(state, now.Add(time.Hour)) {
		t.Fatalf("persistent fallback=%+v err=%v", state, err)
	}
	if err := Reprovision(dir); err != nil {
		t.Fatal(err)
	}
	state, err = readProvisioningState(dir)
	if err != nil || state != (ProvisioningState{}) {
		t.Fatalf("explicit reprovision must clear fallback: %+v %v", state, err)
	}
	if err := Reprovision(dir); err != nil {
		t.Fatalf("reprovision must be idempotent: %v", err)
	}
}

func TestEnsureBuildNeverRunsNormalStartupCommands(t *testing.T) {
	old := commandRunner
	var calls int
	commandRunner = func(context.Context, []string, func(string, ...any), string, ...string) error {
		calls++
		return errors.New("must not run")
	}
	t.Cleanup(func() { commandRunner = old })
	if _, err := EnsureBuild(context.Background(), t.TempDir(), ChooseBuild(Host{HasAVX2: true}, ""), nil); err == nil || !strings.Contains(err.Error(), "explicit VLM reprovision") {
		t.Fatalf("missing artifact must not trigger a runtime build: %v", err)
	}
	if calls != 0 {
		t.Fatalf("normal startup ran %d command(s)", calls)
	}
}

func TestProvisioningStateRejectsUnknownStateAndVersion(t *testing.T) {
	dir := t.TempDir()
	path := provisioningStatePath(dir)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(`{"version":1,"state":"unknown"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := readProvisioningState(dir); err == nil {
		t.Fatal("unknown state must fail closed")
	}
	if err := os.WriteFile(path, []byte(`{"version":2,"state":"failed"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := readProvisioningState(dir); err == nil {
		t.Fatal("unknown version must fail closed")
	}
}

func TestLegacyProvisioningStateMigratesInMemory(t *testing.T) {
	dir := t.TempDir()
	path := provisioningStatePath(dir)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(`{"key":"legacy","state":"failed"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	state, err := readProvisioningState(dir)
	if err != nil || state.Version != provisioningStateVersion || state.State != "cpu-fallback-persistent" || mayProvision(state, time.Now()) {
		t.Fatalf("state=%+v err=%v", state, err)
	}
}

func TestProvisioningStateWriteIsPrivateAndRepairsCorruption(t *testing.T) {
	dir := t.TempDir()
	path := provisioningStatePath(dir)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("bad"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := RecordProvisionFailure(dir, "key", time.Now(), errors.New("failed"), time.Second, time.Minute); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode().Perm() != 0o600 {
		t.Fatalf("state mode = %o, want 600", st.Mode().Perm())
	}
	state, err := readProvisioningState(dir)
	if err != nil || state.Version != provisioningStateVersion {
		t.Fatalf("state=%+v err=%v", state, err)
	}
}

func TestExplicitReprovisionRecordsFailureAndRepairsCorruptState(t *testing.T) {
	oldRun, oldOutput := commandRunner, commandOutputRunner
	commandRunner = func(context.Context, []string, func(string, ...any), string, ...string) error {
		return errors.New("test command failure")
	}
	commandOutputRunner = func(context.Context, []string, string, ...string) ([]byte, error) {
		return nil, errors.New("test command failure")
	}
	t.Cleanup(func() { commandRunner, commandOutputRunner = oldRun, oldOutput })
	dir := t.TempDir()
	path := provisioningStatePath(dir)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("corrupt"), 0o600); err != nil {
		t.Fatal(err)
	}
	spec := ChooseCPU(Host{HasAVX2: true})
	if _, err := ReprovisionLlama(context.Background(), dir, ReprovisionOptions{Spec: spec}); err == nil {
		t.Fatal("explicit reprovision must record a command failure")
	}
	state, err := readProvisioningState(dir)
	if err != nil || state.Version != provisioningStateVersion || state.Key != CacheKey(spec) || state.State != "failed" {
		t.Fatalf("failure must replace corrupt state: %+v err=%v", state, err)
	}
}

func TestExplicitReprovisionFailureReachesPersistentFallback(t *testing.T) {
	oldRun, oldOutput := commandRunner, commandOutputRunner
	commandRunner = func(context.Context, []string, func(string, ...any), string, ...string) error {
		return errors.New("test command failure")
	}
	commandOutputRunner = func(context.Context, []string, string, ...string) ([]byte, error) {
		return nil, errors.New("test command failure")
	}
	t.Cleanup(func() { commandRunner, commandOutputRunner = oldRun, oldOutput })
	dir := t.TempDir()
	spec := ChooseCPU(Host{HasAVX2: true})
	for attempt := 1; attempt <= maxProvisionAttempts; attempt++ {
		if _, err := ReprovisionLlama(context.Background(), dir, ReprovisionOptions{Spec: spec}); err == nil {
			t.Fatal("explicit reprovision must return the command failure")
		}
		state, err := readProvisioningState(dir)
		if err != nil || state.Attempts != attempt {
			t.Fatalf("attempt %d: state=%+v err=%v", attempt, state, err)
		}
	}
	state, err := readProvisioningState(dir)
	if err != nil || state.State != "cpu-fallback-persistent" || mayProvision(state, time.Now()) {
		t.Fatalf("persistent fallback=%+v err=%v", state, err)
	}
}

func TestExplicitReprovisionClearsStateWhenArtifactExists(t *testing.T) {
	dir := t.TempDir()
	spec := ChooseCPU(Host{HasAVX2: true})
	out := BinDirFor(dir, spec)
	if err := os.MkdirAll(out, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(out, "llama-server"), []byte("x"), 0o755); err != nil {
		t.Fatal(err)
	}
	digest, err := artifactDigest(filepath.Join(out, "llama-server"))
	if err != nil {
		t.Fatal(err)
	}
	record := `{"variant":"` + spec.Variant + `","commit":"` + LlamaCppCommit + `","cmake_args":["-DGGML_NATIVE=ON"],"recipe":"` + buildRecipe + `","cache_key":"` + CacheKey(spec) + `","artifact_sha256":"` + digest + `"}`
	if err := os.WriteFile(filepath.Join(out, "knirv-build.json"), []byte(record), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := RecordProvisionFailure(dir, CacheKey(spec), time.Now(), errors.New("old failure"), time.Hour, time.Hour); err != nil {
		t.Fatal(err)
	}
	if _, err := ReprovisionLlama(context.Background(), dir, ReprovisionOptions{Spec: spec}); err != nil {
		t.Fatal(err)
	}
	state, err := readProvisioningState(dir)
	if err != nil || state != (ProvisioningState{}) {
		t.Fatalf("explicit reprovision must clear state before early return: %+v err=%v", state, err)
	}
}

func TestDeferredCUDAProvisioningUsesVerifiedCPUArtifact(t *testing.T) {
	dir := t.TempDir()
	host := Host{GPUName: "GPU", GPUComputeCap: "8.6", VRAMTotal: 1, HasAVX2: true}
	cuda := ChooseBuild(host, FindNVCC())
	if _, err := RecordProvisionFailure(dir, CacheKey(cuda), time.Now(), errors.New("unavailable"), time.Hour, time.Hour); err != nil {
		t.Fatal(err)
	}
	cpu := ChooseCPU(host)
	out := BinDirFor(dir, cpu)
	if err := os.MkdirAll(out, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(out, "llama-server"), []byte("cpu"), 0o755); err != nil {
		t.Fatal(err)
	}
	digest, err := artifactDigest(filepath.Join(out, "llama-server"))
	if err != nil {
		t.Fatal(err)
	}
	rec := `{"variant":"` + cpu.Variant + `","commit":"` + LlamaCppCommit + `","cmake_args":["-DGGML_NATIVE=ON"],"recipe":"` + buildRecipe + `","cache_key":"` + CacheKey(cpu) + `","artifact_sha256":"` + digest + `"}`
	if err := os.WriteFile(filepath.Join(out, "knirv-build.json"), []byte(rec), 0o600); err != nil {
		t.Fatal(err)
	}
	cudaOut := BinDirFor(dir, cuda)
	if err := os.MkdirAll(cudaOut, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cudaOut, "llama-server"), []byte("cuda"), 0o755); err != nil {
		t.Fatal(err)
	}
	cudaDigest, err := artifactDigest(filepath.Join(cudaOut, "llama-server"))
	if err != nil {
		t.Fatal(err)
	}
	cudaRec := `{"variant":"` + cuda.Variant + `","commit":"` + LlamaCppCommit + `","cmake_args":["-DGGML_CUDA=ON","-DCMAKE_CUDA_ARCHITECTURES=86"],"recipe":"` + buildRecipe + `","cache_key":"` + CacheKey(cuda) + `","artifact_sha256":"` + cudaDigest + `"}`
	if err := os.WriteFile(filepath.Join(cudaOut, "knirv-build.json"), []byte(cudaRec), 0o600); err != nil {
		t.Fatal(err)
	}
	s := New(Config{DataDir: dir})
	got, err := s.resolveServer(context.Background(), host)
	if err != nil || got != filepath.Join(out, "llama-server") {
		t.Fatalf("deferred CUDA must use CPU artifact: got=%q err=%v", got, err)
	}
}

func TestCorruptProvisioningStateUsesVerifiedCPUArtifact(t *testing.T) {
	dir := t.TempDir()
	host := Host{GPUName: "GPU", GPUComputeCap: "8.6", VRAMTotal: 1, HasAVX2: true}
	path := provisioningStatePath(dir)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("corrupt"), 0o600); err != nil {
		t.Fatal(err)
	}
	cpu := ChooseCPU(host)
	out := BinDirFor(dir, cpu)
	if err := os.MkdirAll(out, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(out, "llama-server"), []byte("cpu"), 0o755); err != nil {
		t.Fatal(err)
	}
	digest, err := artifactDigest(filepath.Join(out, "llama-server"))
	if err != nil {
		t.Fatal(err)
	}
	rec := `{"variant":"` + cpu.Variant + `","commit":"` + LlamaCppCommit + `","cmake_args":["-DGGML_NATIVE=ON"],"recipe":"` + buildRecipe + `","cache_key":"` + CacheKey(cpu) + `","artifact_sha256":"` + digest + `"}`
	if err := os.WriteFile(filepath.Join(out, "knirv-build.json"), []byte(rec), 0o600); err != nil {
		t.Fatal(err)
	}
	cuda := ChooseBuild(host, FindNVCC())
	cudaOut := BinDirFor(dir, cuda)
	if err := os.MkdirAll(cudaOut, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cudaOut, "llama-server"), []byte("cuda"), 0o755); err != nil {
		t.Fatal(err)
	}
	cudaDigest, err := artifactDigest(filepath.Join(cudaOut, "llama-server"))
	if err != nil {
		t.Fatal(err)
	}
	cudaRec := `{"variant":"` + cuda.Variant + `","commit":"` + LlamaCppCommit + `","cmake_args":["-DGGML_CUDA=ON","-DCMAKE_CUDA_ARCHITECTURES=86"],"recipe":"` + buildRecipe + `","cache_key":"` + CacheKey(cuda) + `","artifact_sha256":"` + cudaDigest + `"}`
	if err := os.WriteFile(filepath.Join(cudaOut, "knirv-build.json"), []byte(cudaRec), 0o600); err != nil {
		t.Fatal(err)
	}
	s := New(Config{DataDir: dir})
	got, err := s.resolveServer(context.Background(), host)
	if err != nil || got != filepath.Join(out, "llama-server") {
		t.Fatalf("corrupt provisioning state must use CPU artifact: got=%q err=%v", got, err)
	}
}

func TestFindNVCCPrefersCUDACXX(t *testing.T) {
	fake := filepath.Join(t.TempDir(), "nvcc")
	os.WriteFile(fake, []byte("#!/bin/sh\n"), 0o755)
	t.Setenv("CUDACXX", fake)
	if got := FindNVCC(); got != fake {
		t.Fatalf("FindNVCC = %q, want %q", got, fake)
	}
}

func TestFindNVCCPrefersCUDA12OverNewerToolkit(t *testing.T) {
	root := t.TempDir()
	for _, v := range []string{"cuda-13.4", "cuda-12.6", "cuda-11.4"} {
		os.MkdirAll(filepath.Join(root, v, "bin"), 0o755)
		os.WriteFile(filepath.Join(root, v, "bin", "nvcc"), []byte("x"), 0o755)
	}
	old := cudaGlob
	cudaGlob = filepath.Join(root, "cuda-*")
	t.Cleanup(func() { cudaGlob = old })
	t.Setenv("CUDACXX", "")
	t.Setenv("PATH", "")
	if got := FindNVCC(); got != filepath.Join(root, "cuda-12.6", "bin", "nvcc") {
		t.Fatalf("FindNVCC = %q, want the CUDA 12.6 toolkit", got)
	}
}

func TestFindNVCCPrefers12OverNVCCOnPATH(t *testing.T) {
	root := t.TempDir()
	for _, v := range []string{"cuda-13.4", "cuda-12.6"} {
		os.MkdirAll(filepath.Join(root, v, "bin"), 0o755)
		os.WriteFile(filepath.Join(root, v, "bin", "nvcc"), []byte("x"), 0o755)
	}
	pathDir := t.TempDir()
	os.WriteFile(filepath.Join(pathDir, "nvcc"), []byte("x"), 0o755)
	old := cudaGlob
	cudaGlob = filepath.Join(root, "cuda-*")
	t.Cleanup(func() { cudaGlob = old })
	t.Setenv("CUDACXX", "")
	t.Setenv("PATH", pathDir)
	if got := FindNVCC(); got != filepath.Join(root, "cuda-12.6", "bin", "nvcc") {
		t.Fatalf("FindNVCC = %q, want the CUDA 12.6 toolkit over PATH", got)
	}
}

func TestWithEnvReplacesEveryEntry(t *testing.T) {
	env := withEnv([]string{"CUDACXX=", "A=1", "CUDACXX=old"}, "CUDACXX", "/new/nvcc")
	count := 0
	for _, kv := range env {
		if strings.HasPrefix(kv, "CUDACXX=") {
			count++
			if kv != "CUDACXX=/new/nvcc" {
				t.Fatalf("stale entry %q", kv)
			}
		}
	}
	if count != 1 {
		t.Fatalf("CUDACXX appears %d times", count)
	}
}

func TestEnsureSourceRejectsWrongCommit(t *testing.T) {
	oldRun, oldOutput := commandRunner, commandOutputRunner
	t.Cleanup(func() { commandRunner, commandOutputRunner = oldRun, oldOutput })
	commandOutputRunner = func(_ context.Context, _ []string, _ string, _ ...string) ([]byte, error) {
		return []byte("deadbeef\n"), nil
	}
	var clones []string
	commandRunner = func(_ context.Context, _ []string, _ func(string, ...any), name string, args ...string) error {
		clones = append(clones, name+" "+strings.Join(args, " "))
		return nil
	}
	dir := filepath.Join(t.TempDir(), "llama.cpp")
	if err := ensureSource(context.Background(), dir, func(string, ...any) {}); err != nil {
		t.Fatal(err)
	}
	if len(clones) == 0 {
		t.Fatal("a checkout at the wrong commit must be fetched again")
	}
}

func TestEnsureSourceToleratesExistingRemote(t *testing.T) {
	oldRun, oldOutput := commandRunner, commandOutputRunner
	t.Cleanup(func() { commandRunner, commandOutputRunner = oldRun, oldOutput })
	commandOutputRunner = func(_ context.Context, _ []string, _ string, _ ...string) ([]byte, error) {
		return nil, errors.New("not a checkout")
	}
	var steps []string
	commandRunner = func(_ context.Context, _ []string, _ func(string, ...any), name string, args ...string) error {
		steps = append(steps, strings.Join(args, " "))
		if len(args) > 2 && args[2] == "remote" {
			return errors.New("remote origin already exists")
		}
		return nil
	}
	dir := filepath.Join(t.TempDir(), "llama.cpp")
	if err := ensureSource(context.Background(), dir, func(string, ...any) {}); err != nil {
		t.Fatalf("an existing remote must not fail ensureSource: %v", err)
	}
	if len(steps) < 4 {
		t.Fatalf("fetch must continue past the remote step: %q", steps)
	}
}
