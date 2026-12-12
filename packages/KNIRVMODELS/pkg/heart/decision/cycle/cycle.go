// Package cycle is stage 5 of the HASHER pipeline: it turns collected
// supervisor Bronze events into a candidate HEAD and offers it to the promotion
// gate.
//
//	Bronze JSONL --(Silver normalise + dedup)--> Gold episodes
//	  --(heart-decision-trainer convert)--> heart-decision-train/v1 --(heart-decision-trainer)--> <out>/head/ (gated)
//
// A cycle never changes the served model by itself: heart-decision-trainer publishes only
// when the candidate beats the current model on the same held-out set, and HEART
// hot-swaps whatever `model_latest` points at. Running a cycle is therefore
// always safe; at worst it ends "refused".
package cycle

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"knirvmodels/pkg/hashing/supervision/admission"
	"knirvmodels/pkg/hashing/supervision/pipeline"
)

// Outcomes recorded in State.Outcome.
const (
	Skipped  = "skipped"  // not enough new data, or too soon
	Promoted = "promoted" // trainer exit 0
	Refused  = "refused"  // trainer exit 3: trained, gate said no
	Failed   = "failed"
)

// Config is one cycle's inputs. Zero values take the defaults noted.
type Config struct {
	BronzeDir  string // *.jsonl Bronze events (required)
	WorkDir    string // scratch + state (required)
	OutDir     string // trainer --out; the model lands in OutDir/head (required)
	TrainerBin string // path to heart-decision-trainer (required)

	Preset      string        // default "small"
	Epochs      int           // default 20
	LR          float64       // default 3e-4
	Seed        uint64        // 0 (default) = vary per cycle: the cycle number, logged in metrics.json
	SanityEvery int           // every Nth cycle trains from random init instead of fine-tuning (default 5; <0 never)
	PolicyHash  string        // recorded in the model config
	SoftLabels  string        // optional teacher distributions (--soft); used only if the file exists
	MinNew      int           // new Gold episodes needed since the last cycle (default 200)
	MinGap      time.Duration // minimum time between cycles (default 6h)
	Force       bool          // ignore MinNew/MinGap

	// Sink receives newly admitted gold records through the outbox (G2). Nil:
	// records stay pending in feed_outbox.jsonl until a sink is configured.
	Sink AdmissionSink

	Log func(format string, args ...any)
}

// State is persisted to WorkDir/state.json after every cycle.
type State struct {
	At       time.Time `json:"at"`
	Outcome  string    `json:"outcome"`
	Reason   string    `json:"reason,omitempty"`
	Cycle    int       `json:"cycle"` // completed training cycles; seeds the next one
	Episodes int       `json:"episodes"`
	Trained  int       `json:"trained_on"` // episodes seen by the last cycle that actually trained
	Preset   string    `json:"preset,omitempty"`
	Metrics  string    `json:"metrics,omitempty"` // path to the trainer's metrics.json
	Output   string    `json:"output_tail,omitempty"`

	Published    int    `json:"published,omitempty"`     // outbox records the sink accepted this cycle
	PublishError string `json:"publish_error,omitempty"` // first sink/outbox error; retried next cycle
}

func (c *Config) defaults() {
	if c.Preset == "" {
		c.Preset = "small"
	}
	if c.Epochs == 0 {
		c.Epochs = 20
	}
	if c.LR == 0 {
		c.LR = 3e-4
	}
	if c.SanityEvery == 0 {
		c.SanityEvery = 5
	}
	if c.MinNew == 0 {
		c.MinNew = 200
	}
	if c.MinGap == 0 {
		c.MinGap = 6 * time.Hour
	}
	if c.Log == nil {
		c.Log = func(string, ...any) {}
	}
}

// LoadState returns the last recorded state; the zero State if none.
func LoadState(workDir string) State {
	var s State
	if b, err := os.ReadFile(filepath.Join(workDir, "state.json")); err == nil {
		_ = json.Unmarshal(b, &s)
	}
	return s
}

func saveState(workDir string, s State) {
	if b, err := json.MarshalIndent(s, "", "  "); err == nil {
		_ = os.WriteFile(filepath.Join(workDir, "state.json"), b, 0o640)
	}
}

// Run executes one cycle. The returned error is non-nil only for Failed.
func Run(ctx context.Context, cfg Config) (State, error) {
	cfg.defaults()
	for name, v := range map[string]string{"BronzeDir": cfg.BronzeDir, "WorkDir": cfg.WorkDir, "OutDir": cfg.OutDir, "TrainerBin": cfg.TrainerBin} {
		if v == "" {
			return State{}, fmt.Errorf("cycle: %s is required", name)
		}
	}
	if err := os.MkdirAll(cfg.WorkDir, 0o750); err != nil {
		return State{}, err
	}
	prev := LoadState(cfg.WorkDir)
	st := State{At: time.Now().UTC(), Preset: cfg.Preset, Trained: prev.Trained, Cycle: prev.Cycle}
	finish := func(outcome, reason string, err error) (State, error) {
		st.Outcome, st.Reason = outcome, reason
		// A skip must not erase the record of the last real cycle.
		if outcome != Skipped {
			saveState(cfg.WorkDir, st)
		}
		return st, err
	}

	if !cfg.Force && !prev.At.IsZero() && time.Since(prev.At) < cfg.MinGap {
		return finish(Skipped, fmt.Sprintf("last cycle %s ago (< %s)", time.Since(prev.At).Round(time.Second), cfg.MinGap), nil)
	}

	gold := filepath.Join(cfg.WorkDir, "gold.jsonl")
	n, err := materialize(cfg.BronzeDir, gold)
	// Publish what the ledger admitted (this cycle or earlier). A sink failure does
	// not fail the cycle: the records stay pending and are retried next cycle.
	if sent, perr := deliverOutbox(ctx, cfg.WorkDir, cfg.Sink); perr != nil {
		st.Published, st.PublishError = sent, perr.Error()
		cfg.Log("[head] feed: %d published, then: %v", sent, perr)
	} else {
		st.Published = sent
	}
	if err != nil {
		if errors.Is(err, errNoBronze) || errors.Is(err, errNoVerified) || errors.Is(err, errAllWithdrawn) {
			st.Episodes = 0
			return finish(Skipped, err.Error(), nil)
		}
		return finish(Failed, "gold: "+err.Error(), err)
	}
	st.Episodes = n
	if !cfg.Force && n-prev.Trained < cfg.MinNew {
		return finish(Skipped, fmt.Sprintf("%d new episodes (< %d)", n-prev.Trained, cfg.MinNew), nil)
	}

	train := filepath.Join(cfg.WorkDir, "train.jsonl")
	conv := []string{"convert", "--episodes", gold, "--out", train}
	if cfg.SoftLabels != "" {
		if _, err := os.Stat(cfg.SoftLabels); err == nil {
			conv = append(conv, "--soft", cfg.SoftLabels)
			cfg.Log("[head] using teacher labels %s", cfg.SoftLabels)
		}
	}
	if out, code, err := runTrainer(ctx, cfg.TrainerBin, conv); err != nil || code != 0 {
		return finish(Failed, "convert: "+tail(out), fmt.Errorf("heart-decision-trainer convert: exit %d: %v", code, err))
	}

	// H8: continue from the promoted model, with a seed that changes every cycle, and
	// every SanityEvery-th cycle train from scratch to check that fine-tuning has not
	// drifted into a corner random init would escape.
	st.Cycle = prev.Cycle + 1
	seed := cfg.Seed
	if seed == 0 {
		seed = uint64(st.Cycle)
	}
	initFrom := "auto"
	if cfg.SanityEvery > 0 && st.Cycle%cfg.SanityEvery == 0 {
		initFrom = "none"
	}
	cfg.Log("[head] cycle %d: seed %d, init-from %s", st.Cycle, seed, initFrom)
	args := []string{"--data", train, "--out", cfg.OutDir, "--preset", cfg.Preset,
		"--epochs", fmt.Sprint(cfg.Epochs), "--lr", fmt.Sprint(cfg.LR), "--seed", fmt.Sprint(seed), "--init-from", initFrom}
	if cfg.PolicyHash != "" {
		args = append(args, "--policy-bundle-hash", cfg.PolicyHash)
	}
	out, code, err := runTrainer(ctx, cfg.TrainerBin, args)
	st.Output = tail(out)
	st.Metrics = filepath.Join(cfg.OutDir, "head", "metrics.json")
	switch {
	case err != nil && code < 0:
		return finish(Failed, "trainer did not run", err)
	case code == 0:
		st.Trained = n
		return finish(Promoted, "", nil)
	case code == 3:
		st.Trained = n // the data was consumed; do not retrain on it until more arrives
		return finish(Refused, gateReason(st.Metrics), nil)
	default:
		return finish(Failed, fmt.Sprintf("trainer exit %d", code), fmt.Errorf("heart-decision-trainer: exit %d", code))
	}
}

// gateReason reads why the trainer's gate said no, from its metrics.json.
func gateReason(metricsPath string) string {
	b, err := os.ReadFile(metricsPath)
	if err != nil {
		return "candidate was not promoted"
	}
	var m struct {
		Gate struct {
			Reason string `json:"reason"`
		} `json:"gate"`
	}
	if json.Unmarshal(b, &m) != nil || m.Gate.Reason == "" {
		return "candidate was not promoted"
	}
	return m.Gate.Reason
}

var errNoBronze = errors.New("no Bronze events yet")

// errNoVerified means Bronze exists but no event carries a verified outcome yet.
var errNoVerified = errors.New("no verified outcomes yet")

// errAllWithdrawn means every admitted episode has a withdrawal tombstone.
var errAllWithdrawn = errors.New("every admitted outcome is withdrawn")

// admissionGate names the rule that admitted each episode (admission.Gate).
const admissionGate = admission.Gate

// materialize normalises every Bronze file under dir and writes Gold episodes.
// It returns the episode count.
func materialize(dir, goldPath string) (int, error) {
	files, _ := filepath.Glob(filepath.Join(dir, "*.jsonl"))
	sort.Strings(files)
	if len(files) == 0 {
		return 0, errNoBronze
	}
	cfg := pipeline.DefaultSilverConfig()
	var events []pipeline.SilverEvent
	for _, f := range files {
		fh, err := os.Open(f)
		if err != nil {
			return 0, err
		}
		s := bufio.NewScanner(fh)
		s.Buffer(make([]byte, 64<<10), 64<<20)
		for s.Scan() {
			if ev, ok := pipeline.NormalizeBronze(s.Bytes(), cfg); ok {
				events = append(events, ev)
			}
		}
		err = s.Err()
		fh.Close()
		if err != nil {
			return 0, err
		}
	}
	clean, _ := pipeline.DedupSilver(events)
	if len(clean) == 0 {
		return 0, errNoBronze
	}
	// M6 gate: only outcomes the admission rule accepts reach gold (verified, tests
	// passed, no human override). The rest stay in Bronze and are never materialized.
	admitted := make([]pipeline.SilverEvent, 0, len(clean))
	for _, ev := range clean {
		if admission.Admissible(ev.Outcome) {
			admitted = append(admitted, ev)
		}
	}
	if len(admitted) == 0 {
		return 0, errNoVerified
	}
	g := &pipeline.SplitGenerator{Splits: []pipeline.SplitSpec{{Name: "train"}}}
	eps, _, err := pipeline.Materialize(admitted, g, "deterministic-v1", "v1", "supervision-v1", 768)
	if err != nil {
		return 0, err
	}
	// G2: a withdrawn episode (tombstone, by id or content) leaves gold from the
	// next cycle on. The ledger itself is never rewritten.
	workDir := filepath.Dir(goldPath)
	if eps, err = withoutWithdrawn(workDir, eps); err != nil {
		return 0, err
	}
	if len(eps) == 0 {
		return 0, errAllWithdrawn
	}
	if err := pipeline.WriteJSONL(goldPath, eps); err != nil {
		return 0, err
	}
	// Record each admission in the ledger (once per episode) and queue it in the
	// feed outbox, so every gold episode is traceable to the flags that admitted it.
	if err := recordAdmissions(filepath.Join(workDir, LedgerFile), eps); err != nil {
		return 0, fmt.Errorf("record admissions: %w", err)
	}
	return len(eps), nil
}

// runTrainer returns combined output and the exit code (-1 if it could not start).
func runTrainer(ctx context.Context, bin string, args []string) (string, int, error) {
	cmd := exec.CommandContext(ctx, bin, args...)
	var buf bytes.Buffer
	cmd.Stdout, cmd.Stderr = &buf, &buf
	err := cmd.Run()
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return buf.String(), ee.ExitCode(), nil
	}
	if err != nil {
		return buf.String(), -1, err
	}
	return buf.String(), 0, nil
}

func tail(s string) string {
	s = strings.TrimSpace(s)
	if len(s) > 2000 {
		s = s[len(s)-2000:]
	}
	return s
}
