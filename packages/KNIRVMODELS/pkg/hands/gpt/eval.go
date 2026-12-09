package gpt

import "math"

// ---- TG0-G5: validation loss in bits-per-byte on held-out data ----
//
// GPU-free, dependency-free numeric helpers. These do not run the gorgonia
// graph: the caller supplies, for each held-out token, the probability the
// model assigns to the true next token (the softmax probability behind
// crossEntropyLoss at gpt.go:434). The metrics are therefore deterministic and
// unit-testable without a model/VM run. The held-out split itself lives in
// 4_DATA_TRAINER/internal/loader (TG0-G3), and the firing cadence is TG0-G4's
// batch/step cadence (StepEvaluator below).

// MeanCrossEntropyNats is the mean next-token cross-entropy in nats over a
// held-out set: the mean of -ln(p_true) over all held-out tokens. This is the
// "held-out next-token loss" of R-3 (three_layer_inference.md:296). An empty
// set returns 0.
func MeanCrossEntropyNats(probs []float64) float64 {
	if len(probs) == 0 {
		return 0
	}
	var sum float64
	for _, p := range probs {
		sum -= math.Log(p)
	}
	return sum / float64(len(probs))
}

// BitsPerByte converts a mean per-token loss in nats to bits-per-byte:
//
//	bpb = nats / ln(2) / bytesPerToken
//
// (nats -> bits via /ln2; bits-per-token -> bits-per-byte via /bytesPerToken).
// bytesPerToken is the mean number of source bytes each token represents; it
// is 1 for a byte-level tokenizer. A non-positive bytesPerToken is clamped to
// 1 (defensive), so the metric stays finite for every fixture.
func BitsPerByte(meanNats, bytesPerToken float64) float64 {
	if bytesPerToken <= 0 {
		bytesPerToken = 1
	}
	return meanNats / (math.Ln2 * bytesPerToken)
}

// HeldOutLoss returns both views of the held-out loss in one pass.
func HeldOutLoss(probs []float64, bytesPerToken float64) (nats, bpb float64) {
	nats = MeanCrossEntropyNats(probs)
	bpb = BitsPerByte(nats, bytesPerToken)
	return nats, bpb
}

// EvalResult is one validation measurement on the training step cadence.
type EvalResult struct {
	Step   int
	Tokens int
	Nats   float64
	BPB    float64
}

// StepEvaluator fires held-out validation on TrainConfig.EvalFreq cadence.
// It exists to make the previously dead TrainConfig.EvalFreq field live
// (PREP12 TG0-G5): the trainer calls Due/DueBatch on each TG0-G4 step and,
// when true, Evaluate over the held-out probabilities.
type StepEvaluator struct {
	EvalFreq      int
	BytesPerToken float64
}

// NewStepEvaluator builds an evaluator from a TrainConfig. EvalFreq is read
// directly from the config (the field is no longer dead config).
func NewStepEvaluator(cfg TrainConfig) *StepEvaluator {
	return &StepEvaluator{EvalFreq: cfg.EvalFreq, BytesPerToken: 1}
}

// Due reports whether validation runs at the given 1-based completed step.
func (e *StepEvaluator) Due(step int) bool {
	return e.EvalFreq > 0 && step > 0 && step%e.EvalFreq == 0
}

// DueBatch reports whether validation runs after TG0-G4 batch b: the cadence
// is keyed on the 1-based completed step (b.Step+1), matching G4's step-level
// checkpoint/resume cadence. It references G4's Batch type, so eval.go does
// not compile unless the TG0-G4 diff is in place (genuine stack dependency).
func (e *StepEvaluator) DueBatch(b Batch) bool {
	return e.Due(b.Step + 1)
}

// Evaluate measures the held-out loss at step. probs are the per-token true
// next-token probabilities from the held-out split.
func (e *StepEvaluator) Evaluate(step int, probs []float64) EvalResult {
	nats, bpb := HeldOutLoss(probs, e.BytesPerToken)
	return EvalResult{Step: step, Tokens: len(probs), Nats: nats, BPB: bpb}
}
