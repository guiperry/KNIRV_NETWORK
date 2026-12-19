package models

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"knirvmodels/internal/policy"
	"knirvmodels/pkg/hands"
	"knirvmodels/pkg/hands/gpt"
	"knirvmodels/pkg/heartqwen"
	"knirvmodels/pkg/training/nrvtrainer"

	sdk "github.com/guiperry/knirv-sdk-go/models"
	"github.com/guiperry/knirv-sdk-go/models/frame"
)

// Hands is the registry facade over the HANDS inner GPT. Like HEART it is built
// on first use; health/status requests never trigger the build. It is entirely
// gated by KNIRV_HANDS_ENABLED (see flags.go): when disabled it reports a
// "disabled" status and mounts no routes, so the rest of the daemon is
// unaffected by the migration in progress.
//
// The gate, audit, executor and frame registry are still injected by the daemon
// (NewHands/NewHandsWith keep their signatures). No HTTP route runs the
// policy-gated tool loop any more (/plan and /act were removed, Q169).
type Hands struct {
	build func() (generator, error)

	gate  *policy.Gate
	audit *policy.Audit
	exec  heartqwen.Executor
	reg   *frame.Registry

	mu     sync.Mutex
	eng    generator
	failed error
	failAt time.Time
	start  time.Time
	job    *TrainJob

	// runMu serialises training against generation. Training mutates the model's
	// persisted tensors in place; a concurrent Forward would observe a
	// half-updated weight set. Generation takes a read lock and returns 503 if
	// training holds the write lock.
	runMu sync.RWMutex
}

// generator is the HANDS model surface the handlers drive. *hands.Engine
// satisfies it; tests inject a scripted stand-in.
type generator interface {
	IsReady() bool
	Path() string
	Progress() float64
	GenerateText(prompt string, n int, temperature float32, topK int) (string, error)
}

// Generator is the exported alias of generator so callers outside the package
// (the headless daemon) can inject a scripted stand-in for HANDS in tests.
type Generator = generator

// maxBodyBytes bounds a hands request body so a hostile or buggy caller cannot
// exhaust memory before the JSON decodes.
const maxBodyBytes = 64 << 10

// maxOutputTokens is the ceiling on the number of tokens a single generation may
// ask for; it matches the frame default and the hands.* stages.
const maxOutputTokens = 512

// Training ceilings. /models/hands/train is reachable by the backend over the
// daemon's Unix socket, so every bound is enforced here rather than trusted to
// the caller.
const (
	maxTrainFrames  = 50_000
	maxTrainWindows = 200_000
	maxTrainEpochs  = 100
	maxTrainSteps   = 10_000
	maxTrainContext = 4096
)

// TrainJob is the observable state of one /models/hands/train request.
type TrainJob struct {
	ID         string     `json:"id"`
	State      string     `json:"state"`
	Input      string     `json:"input"`
	StartedAt  time.Time  `json:"startedAt"`
	FinishedAt *time.Time `json:"finishedAt,omitempty"`
	Frames     int        `json:"frames,omitempty"`
	Windows    int        `json:"windows,omitempty"`
	Steps      int        `json:"steps,omitempty"`
	Checkpoint string     `json:"checkpoint,omitempty"`
	Error      string     `json:"error,omitempty"`
}

// trainable is the optional surface a HANDS engine exposes for the trainer.
// Test stand-ins that only generate simply do not implement it.
type trainable interface {
	TrainWindows(windows [][]int, opts hands.TrainOptions) (hands.TrainResult, error)
}

// NewHands wires the HANDS facade with the same concrete executor, gate, audit
// and frame registry the daemon's HEART path uses, so a real core-authorized T0
// tool actually executes (instead of hitting the empty ops.New executor) and
// every decision lands in the audit chain. build returns the (possibly untrained)
// HANDS engine; tests use NewHandsWith directly to inject a scripted generator.
func NewHands(build func() (*hands.Engine, error), g *policy.Gate, a *policy.Audit, ex heartqwen.Executor, reg *frame.Registry) *Hands {
	return NewHandsWith(
		func() (generator, error) { return build() },
		g,
		a,
		ex,
		reg,
	)
}

// NewHandsWith injects the policy gate, audit log, tool executor and frame
// registry the framed handlers run against. The production daemon passes the
// same gate/audit/executor it gives HEART.
func NewHandsWith(build func() (generator, error), g *policy.Gate, a *policy.Audit, ex heartqwen.Executor, reg *frame.Registry) *Hands {
	return &Hands{build: build, gate: g, audit: a, exec: ex, reg: reg}
}

func (h *Hands) Name() string { return "hands" }

func (h *Hands) loaded() generator {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.eng
}

// Status is cheap and never builds the model.
func (h *Hands) Status() sdk.ModelStatus {
	if !HandsEnabled() {
		return sdk.ModelStatus{
			Name:    "hands",
			Role:    sdk.RoleHands,
			Ready:   false,
			Loaded:  false,
			Backend: "disabled",
			Error:   "HANDS disabled (set KNIRV_HANDS_ENABLED=1 to enable)",
		}
	}
	h.mu.Lock()
	eng, failed, failAt, start := h.eng, h.failed, h.failAt, h.start
	h.mu.Unlock()

	out := sdk.ModelStatus{
		Name:    "hands",
		Role:    sdk.RoleHands,
		Version: "gorgonite",
		Backend: "software",
	}
	if eng != nil {
		out.Loaded = true
		out.Ready = eng.IsReady()
		out.Trained = eng.IsReady()
		out.Since = since(start)
	} else if failed != nil {
		if time.Since(failAt) < retryAfterFailure {
			out.Error = failed.Error()
		}
	}
	return out
}

// Mount registers the HANDS routes under prefix. When HANDS is disabled nothing
// is mounted. The mux carries exactly two routes:
//
//   - /generate: bare model completion (503 while untrained).
//   - /train: operator-only bounded training. It is served only on the daemon's
//     Unix socket (see socketOnly); on any other listener it answers 404.
//
// Every other HANDS route (status, health, models, weights, plan, act) is
// removed (owner decision Q169). Nothing here opens a listener, and the gateway
// has no /models/hands/* route (KNIRVGATEWAY registers a 404 for it).
func (h *Hands) Mount(mux *http.ServeMux, prefix string) {
	if !HandsEnabled() {
		return
	}
	mux.HandleFunc(prefix+"/generate", h.handleGenerate)
	mux.HandleFunc(prefix+"/train", socketOnly(h.handleTrain))
}

// socketOnly admits a request only when it arrived on a Unix-domain listener.
// The daemon serves its mux on a Unix socket; a handler mounted on a TCP
// listener (or any other non-socket listener) is refused with 404 so training
// is never reachable over TCP or through a proxy that speaks TCP.
func socketOnly(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if _, ok := r.Context().Value(http.LocalAddrContextKey).(*net.UnixAddr); !ok {
			http.NotFound(w, r)
			return
		}
		next(w, r)
	}
}

func (h *Hands) trainingSnapshot() *TrainJob {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.job == nil {
		return nil
	}
	copy := *h.job
	return &copy
}

// decodeHandsBody reads a bounded request body and returns the generation
// parameters. N is capped at maxOutputTokens; larger values are rejected so a
// caller cannot drive one-token-per-loop generation to an unbounded length.
func decodeHandsBody(r *http.Request) (prompt string, n int, temperature float32, topK int, err error) {
	var req struct {
		Prompt      string  `json:"prompt"`
		N           int     `json:"n"`
		Temperature float32 `json:"temperature"`
		TopK        int     `json:"topK"`
	}
	if derr := json.NewDecoder(r.Body).Decode(&req); derr != nil {
		return "", 0, 0, 0, fmt.Errorf("bad request body: %w", derr)
	}
	if req.N <= 0 {
		req.N = 32
	}
	if req.N > maxOutputTokens {
		return "", 0, 0, 0, fmt.Errorf("n %d exceeds max output tokens %d", req.N, maxOutputTokens)
	}
	return req.Prompt, req.N, req.Temperature, req.TopK, nil
}

// handleGenerate runs the bare HANDS model with no role frame. N is capped at the
// stage ceiling. Untrained HANDS returns 503.
func (h *Hands) handleGenerate(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		WriteJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxBodyBytes)
	prompt, n, temperature, topK, err := decodeHandsBody(r)
	if err != nil {
		WriteJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	eng, err := h.engine()
	if err != nil || eng == nil || !eng.IsReady() {
		WriteJSON(w, http.StatusServiceUnavailable, map[string]string{
			"error": "HANDS untrained (set KNIRV_HANDS_ENABLED=1 and provide a checkpoint)",
		})
		return
	}
	if !h.runMu.TryRLock() {
		WriteJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "HANDS training in progress"})
		return
	}
	text, err := eng.GenerateText(prompt, n, temperature, topK)
	h.runMu.RUnlock()
	if err != nil {
		WriteJSON(w, http.StatusServiceUnavailable, map[string]string{"error": err.Error()})
		return
	}
	WriteJSON(w, http.StatusOK, map[string]any{"text": text})
}

// engine builds (once) and returns the HANDS engine, honouring the same
// failure-remembered-for-retryAfterFailure contract as HEART. It is only called
// by the generation/weights routes; Status never builds.
func (h *Hands) engine() (generator, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.eng != nil {
		return h.eng, nil
	}
	if h.failed != nil && time.Since(h.failAt) < retryAfterFailure {
		return nil, h.failed
	}
	h.start = time.Now()
	eng, err := h.build()
	if err != nil {
		h.failed = err
		h.failAt = time.Now()
		return nil, err
	}
	h.eng = eng
	return eng, nil
}

type trainRequest struct {
	Input        string  `json:"input"`
	Epochs       int     `json:"epochs"`
	LearningRate float64 `json:"learningRate"`
	MaxSteps     int     `json:"maxSteps"`
	ContextLen   int     `json:"contextLength"`
	Stride       int     `json:"stride"`
}

// handleTrain starts one bounded training pass over a signed .nrv corpus. It is
// POST-only, returns 202 with a job id, and refuses (409) while a job is already
// running. The 202 body carries the job id, and there is no HTTP read route for
// job state. The route is served only on the daemon's Unix socket (socketOnly),
// never over TCP or through KNIRVGATEWAY. The public HANDS surface is
// /models/hands/generate alone.
func (h *Hands) handleTrain(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		WriteJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxBodyBytes)
	var req trainRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		WriteJSON(w, http.StatusBadRequest, map[string]string{"error": fmt.Sprintf("bad request body: %v", err)})
		return
	}

	input := filepath.Clean(strings.TrimSpace(req.Input))
	if input == "" || input == "." {
		WriteJSON(w, http.StatusBadRequest, map[string]string{"error": "input .nrv path is required"})
		return
	}
	if !filepath.IsAbs(input) {
		WriteJSON(w, http.StatusBadRequest, map[string]string{"error": "input must be an absolute path"})
		return
	}
	if !strings.EqualFold(filepath.Ext(input), ".nrv") {
		WriteJSON(w, http.StatusBadRequest, map[string]string{"error": "input must be a .nrv asset"})
		return
	}
	info, err := os.Stat(input)
	if err != nil {
		if os.IsNotExist(err) {
			WriteJSON(w, http.StatusNotFound, map[string]string{"error": "input asset not found"})
			return
		}
		WriteJSON(w, http.StatusBadRequest, map[string]string{"error": fmt.Sprintf("stat input: %v", err)})
		return
	}
	if !info.Mode().IsRegular() || info.Size() == 0 {
		WriteJSON(w, http.StatusBadRequest, map[string]string{"error": "input must be a non-empty regular file"})
		return
	}

	epochs := req.Epochs
	if epochs <= 0 {
		epochs = 1
	}
	if epochs > maxTrainEpochs {
		WriteJSON(w, http.StatusBadRequest, map[string]string{"error": fmt.Sprintf("epochs %d exceeds limit %d", epochs, maxTrainEpochs)})
		return
	}
	learningRate := req.LearningRate
	if learningRate <= 0 {
		learningRate = 3e-4
	}
	if learningRate > 1 {
		WriteJSON(w, http.StatusBadRequest, map[string]string{"error": "learningRate must be <= 1"})
		return
	}
	maxSteps := req.MaxSteps
	if maxSteps <= 0 {
		maxSteps = 128
	}
	if maxSteps > maxTrainSteps {
		WriteJSON(w, http.StatusBadRequest, map[string]string{"error": fmt.Sprintf("maxSteps %d exceeds limit %d", maxSteps, maxTrainSteps)})
		return
	}
	contextLen := req.ContextLen
	if contextLen <= 0 {
		contextLen = 64
	}
	if contextLen < 2 || contextLen > maxTrainContext {
		WriteJSON(w, http.StatusBadRequest, map[string]string{"error": fmt.Sprintf("contextLength must be in [2,%d]", maxTrainContext)})
		return
	}
	stride := req.Stride
	if stride <= 0 {
		stride = contextLen
	}
	if stride > contextLen {
		WriteJSON(w, http.StatusBadRequest, map[string]string{"error": "stride must be <= contextLength"})
		return
	}

	asset, err := nrvtrainer.LoadAsset(input)
	if err != nil {
		WriteJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	if len(asset.Frames) > maxTrainFrames {
		WriteJSON(w, http.StatusRequestEntityTooLarge, map[string]string{
			"error": fmt.Sprintf("asset has %d frames, exceeds limit %d", len(asset.Frames), maxTrainFrames),
		})
		return
	}
	windows := asset.TokenWindows(contextLen, stride)
	if len(windows) == 0 {
		WriteJSON(w, http.StatusUnprocessableEntity, map[string]string{
			"error": "asset has no Z3-valid token_window payloads usable for HANDS training",
		})
		return
	}
	if len(windows) > maxTrainWindows {
		WriteJSON(w, http.StatusRequestEntityTooLarge, map[string]string{
			"error": fmt.Sprintf("asset yields %d windows, exceeds limit %d", len(windows), maxTrainWindows),
		})
		return
	}

	eng, err := h.engine()
	if err != nil || eng == nil {
		WriteJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "HANDS engine unavailable"})
		return
	}
	trainer, ok := eng.(trainable)
	if !ok {
		WriteJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "HANDS engine does not support training"})
		return
	}
	// Reject out-of-vocabulary tokens here rather than letting GPT wrap them
	// modulo VocabSize; the JSONL path and the .nrv batch trainer reject them too.
	if cfgr, ok := eng.(interface{ Config() *gpt.Config }); ok {
		if cfg := cfgr.Config(); cfg != nil && cfg.VocabSize > 0 {
			if err := asset.CheckTokenRange(cfg.VocabSize); err != nil {
				WriteJSON(w, http.StatusUnprocessableEntity, map[string]string{"error": err.Error()})
				return
			}
		}
	}

	job := &TrainJob{
		ID:        fmt.Sprintf("hands-%d", time.Now().UnixNano()),
		State:     "running",
		Input:     input,
		StartedAt: time.Now(),
		Frames:    len(asset.Frames),
		Windows:   len(windows),
	}
	if !h.beginTrain(job) {
		WriteJSON(w, http.StatusConflict, map[string]string{"error": "a HANDS training job is already running"})
		return
	}

	savePath := ""
	if dir := HandsDir(); dir != "" {
		savePath = filepath.Join(dir, "model-latest")
	}
	opts := hands.TrainOptions{
		Epochs:       epochs,
		LearningRate: learningRate,
		MaxSteps:     maxSteps,
		SavePath:     savePath,
	}
	// Snapshot the job before the training goroutine can mutate it under h.mu.
	h.mu.Lock()
	accepted := *job
	h.mu.Unlock()
	hopts := nrvtrainer.HandsOptions{
		Epochs:       epochs,
		LearningRate: learningRate,
		MaxSteps:     maxSteps,
		ContextLen:   contextLen,
		Stride:       stride,
	}
	go h.runTrain(job, trainer, input, hopts, opts)
	WriteJSON(w, http.StatusAccepted, &accepted)
}

func (h *Hands) beginTrain(job *TrainJob) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.job != nil && h.job.State == "running" {
		return false
	}
	h.job = job
	return true
}

func (h *Hands) runTrain(job *TrainJob, trainer trainable, input string, hopts nrvtrainer.HandsOptions, opts hands.TrainOptions) {
	var (
		result hands.TrainResult
		err    error
	)
	func() {
		defer func() {
			if recovered := recover(); recovered != nil {
				err = fmt.Errorf("training panicked: %v", recovered)
			}
		}()
		h.runMu.Lock()
		defer h.runMu.Unlock()
		// Route through the unified dispatcher (models_migration.md §7.7.3), the
		// same entry point 6_HANDS_TRAINER uses, so the endpoint and the batch
		// trainer read the .nrv asset the same way and share its bounds.
		handsTrainer := &nrvtrainer.HandsTrainer{Fn: func(_ context.Context, windows [][]int, _ nrvtrainer.HandsOptions) (nrvtrainer.HandsStats, error) {
			r, e := trainer.TrainWindows(windows, opts)
			result = r
			return nrvtrainer.HandsStats{Windows: r.Windows, Steps: r.Steps, Checkpoint: r.Checkpoint}, e
		}}
		_, err = nrvtrainer.Default(handsTrainer, nil).Train(context.Background(), input, nrvtrainer.Options{
			Targets: []nrvtrainer.Target{nrvtrainer.TargetHANDS},
			Hands:   hopts,
		})
	}()

	h.mu.Lock()
	defer h.mu.Unlock()
	finished := time.Now()
	job.FinishedAt = &finished
	job.Windows = result.Windows
	job.Steps = result.Steps
	job.Checkpoint = result.Checkpoint
	if err != nil {
		job.State = "failed"
		job.Error = err.Error()
		return
	}
	job.State = "succeeded"
}
