package gpt

import (
	"math"
	"testing"
)

// TG0-G5 deterministic tests. Seed-independent and GPU-free: they exercise the
// pure bits-per-byte / nats kernels and the EvalFreq step cadence only.
// WalkBatches/Batch/DataCursor come from TG0-G4's checkpoint.go (same package),
// which is the stack dependency this unit is authored on.

func g5Approx(got, want, tol float64) bool {
	return math.Abs(got-want) <= tol
}

// TestBitsPerByteHandComputed — REQUIRED. Hand-computed bits-per-byte on a tiny
// fixture. probs = {0.5, 0.25} mean -ln(p) per token = {1, 2} bits:
//
//	total nats = -ln(0.5) - ln(0.25) = ln2 + 2*ln2 = 3*ln2
//	mean nats  = 3*ln2 / 2 = 1.5*ln2
//	bytesPerToken = 1 (byte-level tokens)
//	bpb = mean nats / ln2 / 1 = 1.5 bits/byte
//
// Cross-check the formula: BitsPerByte(ln2, 1) == 1 and
// BitsPerByte(2*ln2, 2) == 1.
func TestBitsPerByteHandComputed(t *testing.T) {
	probs := []float64{0.5, 0.25}
	nats, bpb := HeldOutLoss(probs, 1)
	if !g5Approx(nats, 1.5*math.Ln2, 1e-12) {
		t.Fatalf("MeanCrossEntropyNats = %.12g, want 1.5*ln2", nats)
	}
	if !g5Approx(bpb, 1.5, 1e-12) {
		t.Fatalf("BitsPerByte = %.12g, want 1.5", bpb)
	}
	if !g5Approx(BitsPerByte(math.Ln2, 1), 1, 1e-12) {
		t.Fatalf("BitsPerByte(ln2, 1) must be 1 bit/byte")
	}
	if !g5Approx(BitsPerByte(2*math.Ln2, 2), 1, 1e-12) {
		t.Fatalf("BitsPerByte(2*ln2, 2) must be 1 bit/byte")
	}
	// A non-positive bytesPerToken must clamp to 1, not divide by zero.
	if !g5Approx(BitsPerByte(math.Ln2, 0), 1, 1e-12) {
		t.Fatalf("BitsPerByte(ln2, 0) must clamp bytesPerToken to 1")
	}
}

// TestMeanCrossEntropyNatsHandComputed — mean -ln(p) over a tiny fixture.
func TestMeanCrossEntropyNatsHandComputed(t *testing.T) {
	probs := []float64{1, 0.5, 0.5}
	// -ln(1) = 0; -ln(0.5) = ln2 (twice); mean = 2*ln2 / 3.
	want := 2 * math.Ln2 / 3
	if !g5Approx(MeanCrossEntropyNats(probs), want, 1e-12) {
		t.Fatalf("MeanCrossEntropyNats = %.12g, want 2*ln2/3", MeanCrossEntropyNats(probs))
	}
	if MeanCrossEntropyNats(nil) != 0 {
		t.Fatalf("empty held-out set must yield 0 nats")
	}
}

// TestHeldOutLossDeterministic — the metric is a pure function (no RNG): the
// same fixture yields identical results on repeated calls, and p=1/2 yields
// exactly 1 bit/byte regardless of the number of held-out tokens.
func TestHeldOutLossDeterministic(t *testing.T) {
	probs := []float64{0.5, 0.25, 0.125, 0.9, 0.4}
	n1, b1 := HeldOutLoss(probs, 1.3)
	n2, b2 := HeldOutLoss(probs, 1.3)
	if n1 != n2 || b1 != b2 {
		t.Fatalf("non-deterministic: (%v,%v) vs (%v,%v)", n1, b1, n2, b2)
	}
	for _, n := range []int{1, 2, 5, 17} {
		p := make([]float64, n)
		for i := range p {
			p[i] = 0.5
		}
		if _, b := HeldOutLoss(p, 1); !g5Approx(b, 1, 1e-12) {
			t.Fatalf("N=%d: bpb = %.12g, want 1", n, b)
		}
	}
}

// TestStepEvaluatorEvalFreqCadence — TrainConfig.EvalFreq is now live: the
// evaluator reads it from the config and fires exactly on the G4 step cadence.
func TestStepEvaluatorEvalFreqCadence(t *testing.T) {
	cfg := TrainConfig{EvalFreq: 2}
	ev := NewStepEvaluator(cfg)
	if ev.EvalFreq != 2 {
		t.Fatalf("EvalFreq not read from TrainConfig: %d", ev.EvalFreq)
	}
	if NewStepEvaluator(TrainConfig{}).Due(4) {
		t.Fatalf("zero EvalFreq must disable evaluation")
	}
	heldProbs := []float64{0.5, 0.5, 0.5, 0.5} // 1 bit/byte, hand-computed
	zero := DataCursor{BatchSize: 2, NumExamples: 4, NumEpochs: 1}
	var steps []int
	WalkBatches(zero, func(b Batch, next DataCursor) bool {
		if ev.DueBatch(b) {
			r := ev.Evaluate(next.Step, heldProbs)
			if !g5Approx(r.BPB, 1, 1e-12) {
				t.Fatalf("step %d: bpb = %.12g, want 1", r.Step, r.BPB)
			}
			if r.Tokens != len(heldProbs) {
				t.Fatalf("step %d: Tokens = %d, want %d", r.Step, r.Tokens, len(heldProbs))
			}
			steps = append(steps, r.Step)
		}
		return true
	})
	// 4 examples / batch 2 / 1 epoch -> completed steps 1,2; EvalFreq=2 fires at 2.
	if len(steps) != 1 || steps[0] != 2 {
		t.Fatalf("fired at %v, want [2]", steps)
	}
}
