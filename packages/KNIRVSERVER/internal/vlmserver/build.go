package vlmserver

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"
)

// LlamaCppRepo and LlamaCppCommit pin the llama.cpp source the launcher builds. The commit
// is the one the MiniCPM model and the CUDA build were verified against.
const (
	LlamaCppRepo   = "https://github.com/ggml-org/llama.cpp.git"
	LlamaCppCommit = "785322d17f2d51e5185cf996a1f4e46d87640841"
	// buildRecipe is bumped when the common CMake configuration changes. It
	// makes an older successful build refresh once, then keeps every following
	// start on the cached binary.
	buildRecipe = "v3-no-runtime-ui-or-ccache"
)

var commonCMakeArgs = []string{
	"-DCMAKE_BUILD_TYPE=Release",
	"-DLLAMA_CURL=OFF",
	"-DLLAMA_BUILD_TESTS=OFF",
	// The VLM uses only the OpenAI-compatible API over loopback. llama.cpp's
	// optional Web UI is not served or needed here; its asset provisioning
	// downloads at build time and has been the reason a valid CUDA build never
	// reached the cache record.
	"-DLLAMA_BUILD_UI=OFF",
	"-DLLAMA_USE_PREBUILT_UI=OFF",
	// ccache is a build-machine optimization only. Runtime must not install
	// packages just to satisfy an optional compiler probe.
	"-DGGML_CCACHE=OFF",
}

// BuildSpec is one llama-server build, chosen from the host.
type BuildSpec struct {
	Variant   string   // directory name under <data>/vlm/bin: cuda-sm86, cpu-*, cpu-generic
	CMakeArgs []string // flags beyond the common set
	CUDA      bool
	CUDAHome  string // nvcc's installation directory when CUDA is set
	Reason    string
	CPUFlags  []string
}

// cudaGlob locates CUDA toolkit installs (a variable so tests can point it elsewhere).
var cudaGlob = "/usr/local/cuda-*"

// preferredCUDAMajor is the CUDA toolkit series the pinned build is verified with.
const preferredCUDAMajor = 12

// nvccPattern matches the version directory of a CUDA toolkit install.
var nvccPattern = regexp.MustCompile(`^cuda-(\d+)\.(\d+)$`)

// FindNVCC returns the nvcc to build CUDA with. Order: CUDACXX; then the newest CUDA 12
// toolkit install (see preferredCUDAMajor); then nvcc on PATH; then any other toolkit
// install. It returns "" when none exists.
func FindNVCC() string {
	if p := strings.TrimSpace(os.Getenv("CUDACXX")); p != "" {
		if st, err := os.Stat(p); err == nil && !st.IsDir() {
			return p
		}
	}
	type cand struct {
		path         string
		major, minor int
	}
	var cands []cand
	dirs, _ := filepath.Glob(cudaGlob)
	for _, d := range dirs {
		m := nvccPattern.FindStringSubmatch(filepath.Base(d))
		if m == nil {
			continue
		}
		var maj, min int
		fmt.Sscanf(m[1]+" "+m[2], "%d %d", &maj, &min)
		cands = append(cands, cand{filepath.Join(d, "bin", "nvcc"), maj, min})
	}
	sort.Slice(cands, func(i, j int) bool {
		pi, pj := cands[i].major == preferredCUDAMajor, cands[j].major == preferredCUDAMajor
		if pi != pj {
			return pi
		}
		if cands[i].major != cands[j].major {
			return cands[i].major > cands[j].major
		}
		return cands[i].minor > cands[j].minor
	})
	if len(cands) > 0 && cands[0].major == preferredCUDAMajor {
		if st, err := os.Stat(cands[0].path); err == nil && !st.IsDir() {
			return cands[0].path
		}
	}
	if p, err := exec.LookPath("nvcc"); err == nil {
		return p
	}
	for _, c := range cands {
		if st, err := os.Stat(c.path); err == nil && !st.IsDir() {
			return c.path
		}
	}
	if st, err := os.Stat("/usr/local/cuda/bin/nvcc"); err == nil && !st.IsDir() {
		return "/usr/local/cuda/bin/nvcc"
	}
	return ""
}

// ChooseBuild picks the build for this host. CUDA needs a GPU that reports its compute
// capability and an nvcc to compile with. Without them the CPU build is used, and the
// reason is recorded so the operator can see what was missing.
func ChooseBuild(h Host, nvcc string) BuildSpec {
	if h.VRAMTotal > 0 && h.GPUComputeCap != "" {
		sm := strings.ReplaceAll(h.GPUComputeCap, ".", "")
		spec := BuildSpec{
			Variant: "cuda-sm" + sm,
			CUDA:    true,
			CMakeArgs: []string{
				"-DGGML_CUDA=ON",
				"-DCMAKE_CUDA_ARCHITECTURES=" + sm,
			},
		}
		if nvcc != "" {
			spec.CUDAHome = filepath.Dir(filepath.Dir(nvcc))
			spec.Reason = fmt.Sprintf("%s (sm_%s) with nvcc %s", h.GPUName, sm, nvcc)
		} else {
			// No toolkit here (a container with only the CUDA runtime, for example). The
			// spec is kept so a prebuilt CUDA build for this variant is still used; without
			// one, EnsureBuild fails and the caller falls back to the CPU build.
			spec.Reason = fmt.Sprintf("%s (sm_%s) without nvcc: needs a prebuilt %s build", h.GPUName, sm, spec.Variant)
		}
		return spec
	}
	return ChooseCPU(h)
}

// ChooseCPU picks a CPU-only build even when a CUDA-capable GPU is present. This is
// deliberately separate from ChooseBuild: callers use it after a CUDA build fails.
// Passing an empty nvcc to ChooseBuild does not mean CPU-only, because that function
// must still be able to reuse a prebuilt CUDA variant on a runtime-only host.
func ChooseCPU(h Host) BuildSpec {
	if len(h.CPUFlags) == 0 {
		if h.HasAVX2 {
			return BuildSpec{
				Variant:   "cpu-native",
				CMakeArgs: []string{"-DGGML_NATIVE=ON"},
				Reason:    "CPU with AVX2 (no flag detail detected)",
			}
		}
		// Generic CPU: no SIMD flags beyond the x86-64 baseline, so the binary runs on any
		// host of this architecture.
		return BuildSpec{
			Variant:   "cpu-generic",
			CMakeArgs: []string{"-DGGML_NATIVE=OFF", "-DGGML_AVX=OFF", "-DGGML_AVX2=OFF", "-DGGML_FMA=OFF", "-DGGML_F16C=OFF", "-DGGML_BMI2=OFF"},
			Reason:    "CPU without AVX2 (or not detected)",
		}
	}
	args := []string{"-DGGML_NATIVE=OFF"}
	for _, flag := range supportedCPUFlags {
		state := "OFF"
		if hasCPUFlag(h.CPUFlags, flag) {
			state = "ON"
		}
		args = append(args, "-DGGML_"+strings.ToUpper(flag)+"="+state)
	}
	return BuildSpec{
		Variant:   "cpu-" + strings.Join(h.CPUFlags, "-"),
		CMakeArgs: args,
		CPUFlags:  append([]string(nil), h.CPUFlags...),
		Reason:    "CPU with detected flags " + strings.Join(h.CPUFlags, ","),
	}
}

// buildRecord is written beside a finished build. A build is reused only while the
// commit, the variant and the flags match it.
type buildRecord struct {
	Variant        string   `json:"variant"`
	Commit         string   `json:"commit"`
	CMakeArgs      []string `json:"cmake_args"`
	Recipe         string   `json:"recipe"`
	CacheKey       string   `json:"cache_key"`
	ArtifactSHA256 string   `json:"artifact_sha256"`
	BuiltAt        string   `json:"built_at"`
}

// ReprovisionOptions describes an explicit, operator-invoked artifact build. It is
// deliberately not used by normal startup.
type ReprovisionOptions struct {
	Spec BuildSpec
	Logf func(string, ...any)
}

// CacheKey identifies an install-time artifact. It deliberately includes every
// host-dependent input so a normal start can only reuse, never rebuild, it.
func CacheKey(spec BuildSpec) string {
	toolkit := "none"
	if spec.CUDAHome != "" {
		toolkit = filepath.Base(spec.CUDAHome)
	}
	parts := []string{LlamaCppCommit, toolkit, spec.Variant, strings.Join(spec.CMakeArgs, ",")}
	// A spec without detected flags keeps the pre-upgrade key byte-for-byte, so an
	// artifact built before CPUFlags existed is still recognised by hasBuild.
	if len(spec.CPUFlags) > 0 {
		parts = append(parts, strings.Join(spec.CPUFlags, ","))
	}
	return strings.Join(append(parts, buildRecipe), "|")
}

func artifactDigest(path string) (string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:]), nil
}

// BinDirFor is where a variant's build lives.
func BinDirFor(dataDir string, spec BuildSpec) string {
	return filepath.Join(dataDir, "bin", spec.Variant)
}

// hasBuild reports whether bin for spec already exists and matches the pinned source.
func hasBuild(dataDir string, spec BuildSpec) bool {
	dir := BinDirFor(dataDir, spec)
	if _, err := os.Stat(filepath.Join(dir, "llama-server")); err != nil {
		return false
	}
	b, err := os.ReadFile(filepath.Join(dir, "knirv-build.json"))
	if err != nil {
		return false
	}
	var rec buildRecord
	if json.Unmarshal(b, &rec) != nil {
		return false
	}
	digest, err := artifactDigest(filepath.Join(dir, "llama-server"))
	return err == nil && rec.Commit == LlamaCppCommit && rec.Variant == spec.Variant && rec.Recipe == buildRecipe && rec.CacheKey == CacheKey(spec) && rec.ArtifactSHA256 == digest && equalArgs(rec.CMakeArgs, spec.CMakeArgs)
}

func equalArgs(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// EnsureBuild returns a verified install-time artifact. Normal startup never clones,
// configures, compiles, or downloads llama.cpp/CUDA dependencies.
func EnsureBuild(ctx context.Context, dataDir string, spec BuildSpec, logf func(string, ...any)) (string, error) {
	if logf == nil {
		logf = func(string, ...any) {}
	}
	if hasBuild(dataDir, spec) {
		return BinDirFor(dataDir, spec), nil
	}
	return "", &ArtifactMissingError{Variants: []string{spec.Variant}, CacheKeys: []string{CacheKey(spec)}}
}

// ReprovisionLlama builds a verified llama-server artifact only when an operator calls
// it explicitly. The record is corruption detection only: it is unsigned and shares
// the data directory with the executable, so it is not a defense against a writer of
// that directory. The check/exec TOCTOU is accepted pending a separately designed,
// SDK-canonical signed record.
func ReprovisionLlama(ctx context.Context, dataDir string, opts ReprovisionOptions) (string, error) {
	spec, logf := opts.Spec, opts.Logf
	if logf == nil {
		logf = func(string, ...any) {}
	}
	// Explicit provisioning is the sole state repair path, including when a
	// verified artifact already exists.
	prior, priorErr := readProvisioningState(dataDir)
	if priorErr != nil {
		prior = ProvisioningState{}
	}
	if err := Reprovision(dataDir); err != nil {
		return "", err
	}
	fail := func(err error) (string, error) {
		if _, stateErr := recordProvisionFailure(dataDir, CacheKey(spec), time.Now(), err, 10*time.Second, 5*time.Minute, prior); stateErr != nil {
			return "", fmt.Errorf("%w (record provisioning failure: %v)", err, stateErr)
		}
		return "", err
	}
	if hasBuild(dataDir, spec) {
		return BinDirFor(dataDir, spec), nil
	}
	if err := requireTools(spec); err != nil {
		return fail(err)
	}
	srcDir := filepath.Join(dataDir, "src", "llama.cpp")
	if err := ensureSource(ctx, srcDir, logf); err != nil {
		return fail(err)
	}
	buildDir := filepath.Join(srcDir, "build-"+spec.Variant)
	if err := os.RemoveAll(buildDir); err != nil {
		return "", err
	}
	configure := cmakeConfigureArgs(srcDir, buildDir, spec)
	env := os.Environ()
	if spec.CUDA {
		nvcc := filepath.Join(spec.CUDAHome, "bin", "nvcc")
		env = withEnv(env, "CUDACXX", nvcc)
		env = withEnv(env, "CUDA_PATH", spec.CUDAHome)
		env = withEnv(env, "PATH", filepath.Join(spec.CUDAHome, "bin")+string(os.PathListSeparator)+os.Getenv("PATH"))
	}
	logf("[vlm] building llama-server (%s): %s", spec.Variant, spec.Reason)
	if err := commandRunner(ctx, env, logf, "cmake", configure...); err != nil {
		return fail(fmt.Errorf("cmake configure: %w", err))
	}
	if err := commandRunner(ctx, env, logf, "cmake", "--build", buildDir, "--config", "Release", "-j", fmt.Sprint(buildJobs(spec)), "--target", "llama-server"); err != nil {
		return fail(fmt.Errorf("cmake build: %w", err))
	}
	out := BinDirFor(dataDir, spec)
	if err := os.RemoveAll(out); err != nil {
		return "", err
	}
	if err := os.MkdirAll(out, 0o700); err != nil {
		return "", err
	}
	bins, _ := filepath.Glob(filepath.Join(buildDir, "bin", "*"))
	for _, src := range bins {
		st, err := os.Stat(src)
		if err != nil || st.IsDir() {
			continue
		}
		if err := copyFile(src, filepath.Join(out, filepath.Base(src))); err != nil {
			return "", err
		}
	}
	digest, err := artifactDigest(filepath.Join(out, "llama-server"))
	if err != nil {
		return "", fmt.Errorf("built llama-server: %w", err)
	}
	b, err := json.Marshal(buildRecord{Variant: spec.Variant, Commit: LlamaCppCommit, CMakeArgs: spec.CMakeArgs, Recipe: buildRecipe, CacheKey: CacheKey(spec), ArtifactSHA256: digest, BuiltAt: time.Now().UTC().Format(time.RFC3339)})
	if err != nil {
		return "", err
	}
	if err := writeAtomic(filepath.Join(out, "knirv-build.json"), b, 0o600); err != nil {
		return "", err
	}
	logf("[vlm] llama-server provisioned into %s", out)
	return out, nil
}

func cmakeConfigureArgs(srcDir, buildDir string, spec BuildSpec) []string {
	configure := append([]string{"-S", srcDir, "-B", buildDir}, commonCMakeArgs...)
	configure = append(configure, spec.CMakeArgs...)
	if spec.CUDA {
		configure = append(configure, "-DCMAKE_CUDA_COMPILER="+filepath.Join(spec.CUDAHome, "bin", "nvcc"), "-DCUDAToolkit_ROOT="+spec.CUDAHome)
	}
	return configure
}

// buildJobs bounds CUDA compilation on desktop hosts. nvcc and the C++ compiler
// both consume substantial memory; using every logical CPU makes an otherwise valid
// build fail at the final llama-server target under memory pressure. Operators may
// override the conservative default with KNIRV_VLM_BUILD_JOBS.
func buildJobs(spec BuildSpec) int {
	if raw := strings.TrimSpace(os.Getenv("KNIRV_VLM_BUILD_JOBS")); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 {
			return n
		}
	}
	jobs := runtime.NumCPU()
	if jobs < 1 {
		jobs = 1
	}
	if spec.CUDA && jobs > 2 {
		return 2
	}
	return jobs
}

// withEnv sets key=value in env, replacing every existing entry for key. Some runtimes
// keep the first duplicate rather than the last, so duplicates are removed explicitly.
func withEnv(env []string, key, value string) []string {
	out := make([]string, 0, len(env)+1)
	for _, kv := range env {
		if k, _, ok := strings.Cut(kv, "="); ok && k == key {
			continue
		}
		out = append(out, kv)
	}
	return append(out, key+"="+value)
}

// requireTools checks what a build needs before anything is downloaded.
func requireTools(spec BuildSpec) error {
	for _, t := range []string{"git", "cmake", "c++"} {
		if _, err := exec.LookPath(t); err != nil {
			return fmt.Errorf("building llama-server needs %s on PATH", t)
		}
	}
	if spec.CUDA {
		if _, err := os.Stat(filepath.Join(spec.CUDAHome, "bin", "nvcc")); err != nil {
			return fmt.Errorf("CUDA build needs nvcc under %s", spec.CUDAHome)
		}
	}
	return nil
}

// ensureSource clones the pinned llama.cpp commit into srcDir, or does nothing when it is
// already there at that commit.
func ensureSource(ctx context.Context, srcDir string, logf func(string, ...any)) error {
	if out, err := commandOutputRunner(ctx, os.Environ(), "git", "-C", srcDir, "rev-parse", "HEAD"); err == nil &&
		strings.TrimSpace(string(out)) == LlamaCppCommit {
		return nil
	}
	if err := os.MkdirAll(srcDir, 0o755); err != nil {
		return err
	}
	logf("[vlm] fetching llama.cpp %s", LlamaCppCommit[:12])
	steps := [][]string{
		{"-C", srcDir, "init", "-q"},
		{"-C", srcDir, "remote", "add", "origin", LlamaCppRepo},
		{"-C", srcDir, "fetch", "--depth", "1", "origin", LlamaCppCommit},
		{"-C", srcDir, "checkout", "-q", "FETCH_HEAD"},
	}
	for _, args := range steps {
		if err := commandRunner(ctx, os.Environ(), nil, "git", args...); err != nil {
			// A remote already added on an earlier attempt is not an error.
			if args[2] == "remote" {
				continue
			}
			return fmt.Errorf("git %s: %w", strings.Join(args[2:], " "), err)
		}
	}
	return nil
}

var commandRunner = runCmd
var commandOutputRunner = runCmdOutput

func runCmdOutput(ctx context.Context, env []string, name string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Env = env
	return cmd.Output()
}

// runCmd runs a command and streams its output to logf (when set) and to the log file.
func runCmd(ctx context.Context, env []string, logf func(string, ...any), name string, args ...string) error {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Env = env
	var w io.Writer = io.Discard
	if logf != nil {
		w = lineWriter{logf}
	}
	cmd.Stdout, cmd.Stderr = w, w
	return cmd.Run()
}

type lineWriter struct{ logf func(string, ...any) }

func (l lineWriter) Write(p []byte) (int, error) {
	for _, line := range strings.Split(strings.TrimRight(string(p), "\n"), "\n") {
		if strings.TrimSpace(line) != "" {
			l.logf("%s", line)
		}
	}
	return len(p), nil
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	st, err := in.Stat()
	if err != nil {
		return err
	}
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, st.Mode().Perm()|0o600)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}
