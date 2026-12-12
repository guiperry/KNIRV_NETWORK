// Package decision runs the knirv-heart-decision Hierarchical Reasoning Model
// server-side for HEART (/models/heart/decide).
//
// The model is the same Rust crate the arena runs in the browser, compiled to
// WASI (heart-decision-wasi.wasm, built by `make build-heart-decision-wasi`) and executed under
// wazero, so server and browser answers agree to float tolerance. The module
// speaks one JSON object per line over stdin/stdout.
package decision

import (
	"bufio"
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sync"
	"time"

	"github.com/tetratelabs/wazero"
	"github.com/tetratelabs/wazero/imports/wasi_snapshot_preview1"
)

//go:embed heart-decision-wasi.wasm
var wasiModule []byte

// All runners use the same immutable embedded module. Sharing its compilation
// cache avoids recompiling it when a timed-out runner is replaced.
var compilationCache = wazero.NewCompilationCache()

// Info describes the loaded model.
type Info struct {
	Loaded          bool            `json:"loaded"`
	TotalParameters int             `json:"total_parameters"`
	LModules        int             `json:"l_modules"`
	HModules        int             `json:"h_modules"`
	MaxInputLen     int             `json:"max_input_len"`
	Tokenizer       string          `json:"tokenizer"`
	ModelVersion    string          `json:"model_version"`
	VocabSize       int             `json:"vocab_size"`
	Adapter         *AppliedAdapter `json:"adapter,omitempty"`
}

// AppliedAdapter describes the KNIRVULORA adapter merged into the loaded model.
type AppliedAdapter struct {
	ContentHash    string   `json:"content_hash"`
	TensorsChanged int      `json:"tensors_changed"`
	RolesApplied   []string `json:"roles_applied"`
	RolesSkipped   []string `json:"roles_skipped"`
}

// ErrRunnerDead marks a runner whose module exited, broke its pipe or timed out.
// Such a runner is unusable and must be replaced; model-level errors (a bad
// input) do not wrap it.
var ErrRunnerDead = errors.New("decision module unavailable")

// DefaultCallTimeout bounds one request to the module.
const DefaultCallTimeout = 30 * time.Second

// Runner owns one WASI instance. Calls are serialised: the module is single-threaded.
//
// Lifecycle (KR T-261): the module runs in its own goroutine (started by
// NewRunner) and may be inside a WASI call (a stdin read, a stdout write) at
// any time. Tearing the runtime down while it is there races with wazero's
// resource cleanup. So Close and kill first make the module leave (stop), then
// wait until its goroutine has returned (exited), and only then close the
// runtime, once (closeRuntime). No lock is held across that wait.
type Runner struct {
	// Timeout bounds each call; zero means DefaultCallTimeout.
	Timeout time.Duration

	mu      sync.Mutex
	rt      wazero.Runtime
	in      *io.PipeWriter
	out     *bufio.Reader
	outPipe *io.PipeReader
	dead    error

	// modCancel cancels the module's own context. The runtime is built with
	// WithCloseOnContextDone, so a module busy computing also stops.
	modCancel context.CancelFunc
	// exited is done when the module goroutine has returned (markExited);
	// exitErr is its result, written before markExited. Contexts serve as
	// one-shot signals: this package declares its own close().
	exited     <-chan struct{}
	markExited context.CancelFunc
	exitErr    error
	// rtOnce closes the runtime exactly once, and only after exited.
	rtOnce       sync.Once
	rtErr        error
	rtClosed     <-chan struct{}
	markRTClosed context.CancelFunc
}

type response struct {
	OK     bool            `json:"ok"`
	Result json.RawMessage `json:"result"`
	Error  string          `json:"error"`
}

// NewRunner starts the module with modelDir mounted read-only at /m.
func NewRunner(ctx context.Context, modelDir string) (*Runner, error) {
	rt := wazero.NewRuntimeWithConfig(ctx, wazero.NewRuntimeConfig().WithCompilationCache(compilationCache).WithCloseOnContextDone(true))
	if _, err := wasi_snapshot_preview1.Instantiate(ctx, rt); err != nil {
		rt.Close(ctx)
		return nil, err
	}
	compiled, err := rt.CompileModule(ctx, wasiModule)
	if err != nil {
		rt.Close(ctx)
		return nil, fmt.Errorf("compile heart-decision-wasi: %w", err)
	}
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	cfg := wazero.NewModuleConfig().
		WithStdin(inR).WithStdout(outW).WithStderr(io.Discard).
		WithFSConfig(wazero.NewFSConfig().WithReadOnlyDirMount(modelDir, "/m")).
		WithStartFunctions("_start")
	// The module's context keeps the caller's values but not its cancellation:
	// only stop (Close/kill) ends the module, as before.
	modCtx, modCancel := context.WithCancel(context.WithoutCancel(ctx))
	exitCtx, markExited := context.WithCancel(context.Background())
	rtCtx, markRTClosed := context.WithCancel(context.Background())
	r := &Runner{rt: rt, in: inW, out: bufio.NewReader(outR), outPipe: outR,
		modCancel: modCancel,
		exited:    exitCtx.Done(), markExited: markExited,
		rtClosed: rtCtx.Done(), markRTClosed: markRTClosed}
	go func() {
		_, err := rt.InstantiateModule(modCtx, compiled, cfg)
		outW.CloseWithError(errors.New("decision module exited"))
		r.exitErr = err
		r.markExited()
	}()
	return r, nil
}

// stop makes the module goroutine leave the module: stdin gets EOF (a blocked
// read returns), stdout breaks (a blocked write returns) and the module context
// is cancelled (a busy module stops at its next check). It does not wait.
func (r *Runner) stop() {
	r.in.Close()
	r.outPipe.Close()
	r.modCancel()
}

// closeRuntime closes the wazero runtime once. Callers must have received from
// r.exited first: the module goroutine is then out of every WASI call.
func (r *Runner) closeRuntime(ctx context.Context) error {
	r.rtOnce.Do(func() {
		r.rtErr = r.rt.Close(ctx)
		r.markRTClosed()
	})
	return r.rtErr
}

// closeAfterExit closes the runtime once the module goroutine has returned.
func (r *Runner) closeAfterExit() {
	<-r.exited
	r.closeRuntime(context.Background())
}

// Dead reports why the runner can no longer serve, or nil.
func (r *Runner) Dead() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.dead
}

// kill marks the runner dead and tears the instance down. stop unblocks any
// goroutine stuck in a read or write; the runtime is closed in the background
// after the module goroutine has returned, so r.mu is never held across that
// wait. Caller holds r.mu.
func (r *Runner) kill(cause error) {
	if r.dead != nil {
		return
	}
	r.dead = fmt.Errorf("%w: %v", ErrRunnerDead, cause)
	r.stop()
	go r.closeAfterExit()
}

func (r *Runner) call(ctx context.Context, req any, into any) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.dead != nil {
		return r.dead
	}
	b, err := json.Marshal(req)
	if err != nil {
		return err
	}
	type reply struct {
		line []byte
		err  error
	}
	ch := make(chan reply, 1)
	go func() {
		if _, err := r.in.Write(append(b, '\n')); err != nil {
			ch <- reply{err: err}
			return
		}
		line, err := r.out.ReadBytes('\n')
		ch <- reply{line, err}
	}()
	timeout := r.Timeout
	if timeout <= 0 {
		timeout = DefaultCallTimeout
	}
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	var rep reply
	select {
	case rep = <-ch:
	case <-timer.C:
		r.kill(fmt.Errorf("no response within %s", timeout))
		return r.dead
	case <-ctx.Done():
		r.kill(ctx.Err())
		return r.dead
	}
	if rep.err != nil {
		r.kill(rep.err)
		return r.dead
	}
	var resp response
	if err := json.Unmarshal(bytes.TrimSpace(rep.line), &resp); err != nil {
		return fmt.Errorf("bad decision response: %w", err)
	}
	if !resp.OK {
		return errors.New(resp.Error)
	}
	if into != nil {
		return json.Unmarshal(resp.Result, into)
	}
	return nil
}

// Load reads config and weights (file names relative to the model dir). An
// optional KNIRVULORA adapter is merged into the base weights before the model
// becomes live; the adapter is the JSON returned by POST /ulora/v1/bind.
func (r *Runner) Load(configFile, weightsFile string, adapter ...json.RawMessage) (Info, error) {
	return r.LoadCtx(context.Background(), configFile, weightsFile, adapter...)
}

func (r *Runner) LoadCtx(ctx context.Context, configFile, weightsFile string, adapter ...json.RawMessage) (Info, error) {
	req := map[string]any{"op": "load", "config_path": "/m/" + configFile, "weights_path": "/m/" + weightsFile}
	if len(adapter) > 0 && len(adapter[0]) > 0 {
		if !json.Valid(adapter[0]) {
			return Info{}, errors.New("adapter: invalid JSON")
		}
		req["adapter"] = adapter[0]
	}
	var info Info
	err := r.call(ctx, req, &info)
	return info, err
}

// Reason returns the raw Reasoning JSON for a token sequence.
func (r *Runner) Reason(tokens []uint32) (json.RawMessage, error) {
	return r.ReasonCtx(context.Background(), tokens)
}

func (r *Runner) ReasonCtx(ctx context.Context, tokens []uint32) (json.RawMessage, error) {
	var raw json.RawMessage
	err := r.call(ctx, map[string]any{"op": "reason", "tokens": tokens}, &raw)
	return raw, err
}

// ReasonSets returns the raw Reasoning JSON for choice-set questions (a v2 model).
// `questions` is the JSON array of SetQuestion; the module rejects a v1 model with
// "this model has no choice-set heads", which the service maps to HTTP 400 so all
// runtimes agree on the contract (see PendingImplementations 4.7).
func (r *Runner) ReasonSets(questions json.RawMessage) (json.RawMessage, error) {
	return r.ReasonSetsCtx(context.Background(), questions)
}

func (r *Runner) ReasonSetsCtx(ctx context.Context, questions json.RawMessage) (json.RawMessage, error) {
	var raw json.RawMessage
	err := r.call(ctx, map[string]any{"op": "reason_sets", "questions": questions}, &raw)
	return raw, err
}

// Close stops the module, waits for its goroutine to return and then closes the
// runtime. If ctx ends first, Close returns ctx.Err() and the runtime is closed
// in the background as soon as the module has returned.
func (r *Runner) Close(ctx context.Context) error {
	r.stop()
	select {
	case <-r.exited:
		return r.closeRuntime(ctx)
	case <-ctx.Done():
		go r.closeAfterExit()
		return ctx.Err()
	}
}
