package hands

import (
	"bufio"
	"encoding/json"
	"math"
	"math/rand"
	"os"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"knirvmodels/pkg/hands/gpt"
)

// T-919 AT0.P1 baseline: tokens/s, per-step loss curve and peak memory for a
// fixed, seeded token sample. Skipped unless KNIRV_BASELINE_REPORT names the
// JSON report to write, so normal `go test` runs are unaffected. Nothing in the
// engine is changed; the test drives gpt.GPT.TrainStep directly.
//
// Env knobs (all optional): KNIRV_BASELINE_STEPS (default 200),
// KNIRV_BASELINE_WINDOWS (default 64), KNIRV_BASELINE_LR (default 1e-3).

type baselineReport struct {
	GOOS         string    `json:"goos"`
	GOARCH       string    `json:"goarch"`
	GoVersion    string    `json:"go_version"`
	NumCPU       int       `json:"num_cpu"`
	VocabSize    int       `json:"vocab_size"`
	EmbedDim     int       `json:"embed_dim"`
	NumHeads     int       `json:"num_heads"`
	NumLayers    int       `json:"num_layers"`
	ContextLen   int       `json:"context_len"`
	FFNHiddenDim int       `json:"ffn_hidden_dim"`
	DecayAlpha   float32   `json:"decay_alpha"`
	Seed         int64     `json:"seed"`
	Windows      int       `json:"windows"`
	WindowLen    int       `json:"window_len"`
	SampleMB     float64   `json:"sample_mb_int32"`
	LR           float64   `json:"learning_rate"`
	Steps        int       `json:"steps"`
	TrainTokens  int       `json:"train_tokens"`
	ElapsedSec   float64   `json:"elapsed_sec"`
	TokensPerSec float64   `json:"tokens_per_sec"`
	LossCurve    []float32 `json:"loss_curve"`
	FirstLoss    float32   `json:"first_loss"`
	LastLoss     float32   `json:"last_loss"`
	PeakRSSKB    int64     `json:"peak_rss_kb"`
	HeapSysMB    float64   `json:"heap_sys_mb"`
	// LossValid is false when baselineLossGuard rejects the curve. An invalid
	// loss column is recorded and must not be published (T-919 / T-1030).
	LossValid      bool   `json:"loss_valid"`
	LossInvalidWhy string `json:"loss_invalid_reason,omitempty"`
	// Host load at run time (SUP 2026-12-29 19:16): 1-minute load before and
	// after the timed loop, 5- and 15-minute averages at the end. Zero with
	// LoadAvailable false on hosts without /proc/loadavg.
	LoadAvailable bool    `json:"load_available"`
	Load1Before   float64 `json:"load_1m_before"`
	Load1After    float64 `json:"load_1m_after"`
	Load5After    float64 `json:"load_5m_after"`
	Load15After   float64 `json:"load_15m_after"`
	RunLabel      string  `json:"run_label"`
}

// readLoadAvg returns the 1, 5 and 15 minute load averages from /proc/loadavg.
// ok is false when the file is missing or unparseable.
func readLoadAvg() (l1, l5, l15 float64, ok bool) {
	b, err := os.ReadFile("/proc/loadavg")
	if err != nil {
		return 0, 0, 0, false
	}
	f := strings.Fields(string(b))
	if len(f) < 3 {
		return 0, 0, 0, false
	}
	var errs [3]error
	l1, errs[0] = strconv.ParseFloat(f[0], 64)
	l5, errs[1] = strconv.ParseFloat(f[1], 64)
	l15, errs[2] = strconv.ParseFloat(f[2], 64)
	return l1, l5, l15, errs[0] == nil && errs[1] == nil && errs[2] == nil
}

func envInt(name string, def int) int {
	if v, err := strconv.Atoi(os.Getenv(name)); err == nil && v > 0 {
		return v
	}
	return def
}

// peakRSSKB reads VmHWM (peak resident set) from /proc/self/status. Returns -1
// when the file is unavailable (non-Linux hosts).
func peakRSSKB() int64 {
	f, err := os.Open("/proc/self/status")
	if err != nil {
		return -1
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := sc.Text()
		if strings.HasPrefix(line, "VmHWM:") {
			fields := strings.Fields(line)
			if len(fields) >= 2 {
				if v, err := strconv.ParseInt(fields[1], 10, 64); err == nil {
					return v
				}
			}
		}
	}
	return -1
}

func TestBaselineTrainSpeedLossMemory(t *testing.T) {
	reportPath := os.Getenv("KNIRV_BASELINE_REPORT")
	if reportPath == "" {
		t.Skip("set KNIRV_BASELINE_REPORT to write the T-919 baseline report")
	}

	cfg := &gpt.Config{
		VocabSize: 512, EmbedDim: 64, NumHeads: 4, NumLayers: 2,
		ContextLen: 64, FFNHiddenDim: 256, DecayAlpha: 1.0,
	}
	const seed = int64(919)
	windowsN := envInt("KNIRV_BASELINE_WINDOWS", 64)
	steps := envInt("KNIRV_BASELINE_STEPS", 200)
	lr := 1e-3
	if v, err := strconv.ParseFloat(os.Getenv("KNIRV_BASELINE_LR"), 64); err == nil && v > 0 {
		lr = v
	}

	// Fixed sample: seeded windows of ContextLen+1 token IDs.
	rng := rand.New(rand.NewSource(seed))
	winLen := cfg.ContextLen + 1
	windows := make([][]int, windowsN)
	for i := range windows {
		w := make([]int, winLen)
		for j := range w {
			w[j] = rng.Intn(cfg.VocabSize)
		}
		windows[i] = w
	}

	model := gpt.NewGPT(cfg)
	losses := make([]float32, 0, steps)
	trainTokens := 0
	l1Before, _, _, _ := readLoadAvg()
	start := time.Now()
	for i := 0; i < steps; i++ {
		w := windows[i%windowsN]
		loss, err := model.TrainStep(w[:winLen-1], w[1:], float32(lr))
		if err != nil {
			t.Fatalf("step %d: TrainStep: %v", i, err)
		}
		if math.IsNaN(float64(loss)) || math.IsInf(float64(loss), 0) {
			t.Fatalf("step %d: non-finite loss %v", i, loss)
		}
		losses = append(losses, loss)
		trainTokens += winLen - 1
	}
	elapsed := time.Since(start).Seconds()

	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)

	var r baselineReport
	r.GOOS, r.GOARCH, r.GoVersion = runtime.GOOS, runtime.GOARCH, runtime.Version()
	r.NumCPU = runtime.NumCPU()
	r.VocabSize, r.EmbedDim, r.NumHeads = cfg.VocabSize, cfg.EmbedDim, cfg.NumHeads
	r.NumLayers, r.ContextLen, r.FFNHiddenDim = cfg.NumLayers, cfg.ContextLen, cfg.FFNHiddenDim
	r.DecayAlpha = cfg.DecayAlpha
	r.Seed, r.Windows, r.WindowLen = seed, windowsN, winLen
	r.SampleMB = float64(windowsN*winLen*4) / 1e6
	r.LR = lr
	r.Steps, r.TrainTokens, r.ElapsedSec = steps, trainTokens, elapsed
	if elapsed > 0 {
		r.TokensPerSec = float64(trainTokens) / elapsed
	}
	r.LossCurve = losses
	r.FirstLoss, r.LastLoss = losses[0], losses[len(losses)-1]
	r.PeakRSSKB = peakRSSKB()
	r.HeapSysMB = float64(ms.HeapSys) / 1e6
	l1, l5, l15, ok := readLoadAvg()
	r.LoadAvailable = ok
	r.Load1Before, r.Load1After, r.Load5After, r.Load15After = l1Before, l1, l5, l15
	r.RunLabel = "single run"
	if ok && l1 > 0.5*float64(r.NumCPU) {
		r.RunLabel = "single run, loaded host"
	}

	if err := baselineLossGuard(losses, cfg.VocabSize); err != nil {
		r.LossValid = false
		r.LossInvalidWhy = err.Error()
		t.Logf("T-919 loss column INVALID: %v", err)
	} else {
		r.LossValid = true
	}
	if r.TokensPerSec <= 0 {
		t.Fatalf("tokens_per_sec not positive: %v", r.TokensPerSec)
	}
	buf, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		t.Fatalf("marshal report: %v", err)
	}
	if err := os.WriteFile(reportPath, buf, 0o640); err != nil {
		t.Fatalf("write report: %v", err)
	}
	t.Logf("T-919 baseline: steps=%d tokens/s=%.1f first_loss=%.4f last_loss=%.4f peak_rss_kb=%d",
		steps, r.TokensPerSec, r.FirstLoss, r.LastLoss, r.PeakRSSKB)
}
