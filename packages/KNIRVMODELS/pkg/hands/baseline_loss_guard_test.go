package hands

// T-919 tests (author t37, sub-piece per router fallback 2026-12-29).
// Adds the loss-validity guard the baseline test is missing, plus its
// failure-path tests. Guard is a pure function so it runs without training.
// Recorded invalid run (card T-919, rev1-7): first_loss 1964.29 at V=512,
// where a correct random-init mean CE is ln(512) ~= 6.24.

import (
	"errors"
	"fmt"
	"math"
	"testing"
)

// baselineLossGuard returns an error when a recorded loss curve is not a
// plausible cross-entropy curve for vocabulary size vocab.
//   - empty curve, NaN or Inf anywhere -> error
//   - first loss outside [0.5, 2] x ln(vocab) -> error (random init must sit near ln V)
//   - last loss above 1.5 x first loss -> error (training must not diverge)
func baselineLossGuard(losses []float32, vocab int) error {
	if len(losses) == 0 {
		return errors.New("empty loss curve")
	}
	if vocab < 2 {
		return fmt.Errorf("vocab %d too small", vocab)
	}
	for i, l := range losses {
		f := float64(l)
		if math.IsNaN(f) || math.IsInf(f, 0) {
			return fmt.Errorf("step %d: non-finite loss %v", i, l)
		}
	}
	lnV := math.Log(float64(vocab))
	first := float64(losses[0])
	if first < 0.5*lnV || first > 2*lnV {
		return fmt.Errorf("first loss %.4f outside [%.2f, %.2f] (ln V=%.4f): CE defect", first, 0.5*lnV, 2*lnV, lnV)
	}
	last := float64(losses[len(losses)-1])
	if last > 1.5*first {
		return fmt.Errorf("last loss %.4f above 1.5 x first %.4f: diverging", last, first)
	}
	return nil
}

func TestBaselineLossGuardAcceptsPlausibleCurve(t *testing.T) {
	lnV := float32(math.Log(512))
	curve := []float32{lnV + 0.05, lnV, lnV - 0.1, lnV - 0.3}
	if err := baselineLossGuard(curve, 512); err != nil {
		t.Fatalf("plausible curve rejected: %v", err)
	}
}

func TestBaselineLossGuardRejectsRecordedInvalidRun(t *testing.T) {
	// Numbers recorded on T-919 rev1-7: first 1964.29, last 1568.12, V=512.
	curve := []float32{1964.29, 1800, 1700, 1568.12}
	if err := baselineLossGuard(curve, 512); err == nil {
		t.Fatal("recorded invalid run (first_loss 1964.29, V=512) accepted")
	}
}

func TestBaselineLossGuardFailurePaths(t *testing.T) {
	lnV := float32(math.Log(512))
	cases := []struct {
		name  string
		curve []float32
		vocab int
	}{
		{"empty curve", nil, 512},
		{"vocab too small", []float32{lnV}, 1},
		{"NaN first step", []float32{float32(math.NaN()), lnV}, 512},
		{"Inf mid step", []float32{lnV, float32(math.Inf(1)), lnV}, 512},
		{"first loss far too high", []float32{lnV * 300, lnV}, 512},
		{"first loss near zero", []float32{0.01, 0.005}, 512},
		{"diverging curve", []float32{lnV, lnV * 2, lnV * 3}, 512},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if err := baselineLossGuard(c.curve, c.vocab); err == nil {
				t.Fatalf("%s accepted", c.name)
			}
		})
	}
}

// Guard must be applied to the baseline run. Wiring point: right before the
// report is written in TestBaselineTrainSpeedLossMemory:
//
//	if err := baselineLossGuard(losses, cfg.VocabSize); err != nil {
//		t.Fatalf("loss column invalid: %v", err)
//	}
//
// Until that line exists in the author's patch, a red loss guard only shows
// in this file's unit tests, not in the baseline run.
