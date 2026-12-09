package gpt

import (
	"math"
	"testing"
)

// TG0-G2 tests: GPU-free, seed-independent numeric checks. The kernels in
// rmsadamw.go are verified against hand-computed values and, for RMSNorm's
// backward, against central finite differences. tinyGorgoniteConfig() comes
// from gpt_test.go; the tests never call rand.Seed, so they do not interact
// with golden_logits_test.go's //go:debug randseednop=0.

func g2Approx(got, want, tol float64) bool {
	return math.Abs(got-want) <= tol
}

// TestRMSNormForwardBackward checks the RMSNorm forward pass and its analytic
// backward against values computed by hand.
//
// Setup: Dim=4, Eps=0 (chosen so ms+eps is a perfect square and invRMS=1),
// Gain=[1,2,3,4], x=[1,1,1,1] (one row), dy=[1,1,1,1].
//
//	ms     = (1+1+1+1)/4 = 1
//	invRMS = 1/sqrt(1+0) = 1
//	y      = x*invRMS*Gain = [1,2,3,4]
//	s      = sum_d dy_d*x_d*Gain_d = 10
//	dx_d   = invRMS*Gain_d*dy_d - (invRMS^3/Dim)*x_d*s = Gain_d - 2.5
//	       = [-1.5,-0.5,0.5,1.5]
//	dGain_d= dy_d*x_d*invRMS = 1  ->  [1,1,1,1]
func TestRMSNormForwardBackward(t *testing.T) {
	norm := &RMSNorm{Dim: 4, Eps: 0, Gain: []float64{1, 2, 3, 4}}
	x := []float64{1, 1, 1, 1}
	dy := []float64{1, 1, 1, 1}

	y, invRMS, err := norm.Forward(x)
	if err != nil {
		t.Fatalf("Forward: %v", err)
	}
	wantY := []float64{1, 2, 3, 4}
	for i := range wantY {
		if !g2Approx(y[i], wantY[i], 1e-12) {
			t.Fatalf("Forward y[%d] = %v, want %v", i, y[i], wantY[i])
		}
	}
	if len(invRMS) != 1 || !g2Approx(invRMS[0], 1, 1e-12) {
		t.Fatalf("Forward invRMS = %v, want [1]", invRMS)
	}

	dx, dGain, err := norm.Backward(dy, x, invRMS)
	if err != nil {
		t.Fatalf("Backward: %v", err)
	}
	wantDX := []float64{-1.5, -0.5, 0.5, 1.5}
	wantDGain := []float64{1, 1, 1, 1}
	for i := range wantDX {
		if !g2Approx(dx[i], wantDX[i], 1e-12) {
			t.Fatalf("Backward dx[%d] = %v, want %v", i, dx[i], wantDX[i])
		}
	}
	for i := range wantDGain {
		if !g2Approx(dGain[i], wantDGain[i], 1e-12) {
			t.Fatalf("Backward dGain[%d] = %v, want %v", i, dGain[i], wantDGain[i])
		}
	}
}

// g2RMSNormLoss is a scalar loss L = sum_d y_d*dy_d, so dL/dy_d = dy_d.
func g2RMSNormLoss(norm *RMSNorm, x, dy []float64) float64 {
	y, _, _ := norm.Forward(x)
	var s float64
	for i := range y {
		s += y[i] * dy[i]
	}
	return s
}

// TestRMSNormBackwardFiniteDifference cross-checks the analytic backward
// against central differences on a non-trivial row with a positive epsilon.
func TestRMSNormBackwardFiniteDifference(t *testing.T) {
	norm := &RMSNorm{Dim: 3, Eps: 1e-6, Gain: []float64{0.5, 1.5, -0.7}}
	x := []float64{0.3, -1.2, 2.0}
	dy := []float64{0.7, -0.2, 0.4}

	_, invRMS, err := norm.Forward(x)
	if err != nil {
		t.Fatalf("Forward: %v", err)
	}
	dx, dGain, err := norm.Backward(dy, x, invRMS)
	if err != nil {
		t.Fatalf("Backward: %v", err)
	}

	const eps = 1e-6
	const tol = 1e-6
	for k := range x {
		plus := append([]float64(nil), x...)
		minus := append([]float64(nil), x...)
		plus[k] += eps
		minus[k] -= eps
		num := (g2RMSNormLoss(norm, plus, dy) - g2RMSNormLoss(norm, minus, dy)) / (2 * eps)
		if !g2Approx(dx[k], num, tol) {
			t.Fatalf("dx[%d] = %.9g, finite difference %.9g (tol %.1g)", k, dx[k], num, tol)
		}
	}
	for k := range norm.Gain {
		plus := append([]float64(nil), norm.Gain...)
		minus := append([]float64(nil), norm.Gain...)
		plus[k] += eps
		minus[k] -= eps
		gPlus := &RMSNorm{Dim: norm.Dim, Eps: norm.Eps, Gain: plus}
		gMinus := &RMSNorm{Dim: norm.Dim, Eps: norm.Eps, Gain: minus}
		num := (g2RMSNormLoss(gPlus, x, dy) - g2RMSNormLoss(gMinus, x, dy)) / (2 * eps)
		if !g2Approx(dGain[k], num, tol) {
			t.Fatalf("dGain[%d] = %.9g, finite difference %.9g (tol %.1g)", k, dGain[k], num, tol)
		}
	}
}

// TestAdamWOneStepHandComputed checks one AdamW step against hand-computed
// values, including the decoupled weight-decay term and moment state.
//
// Setup: Beta1=Beta2=0.9, Eps=0, WeightDecay=0.5, lr=0.1,
// param=2.0, grad=1.0, M=V=0, T=0.
//
//	T=1, bc1=bc2=1-0.9=0.1
//	m=0.9*0+0.1*1=0.1 ; v=0.9*0+0.1*1^2=0.1
//	mHat=0.1/0.1=1 ; vHat=0.1/0.1=1 ; sqrt(vHat)+Eps=1
//	param = 2 - 0.1*0.5*2 - 0.1*1/1 = 2 - 0.1 - 0.1 = 1.8
//	After: M=[0.1], V=[0.1], T=1.
func TestAdamWOneStepHandComputed(t *testing.T) {
	opt := &AdamW{
		Beta1: 0.9, Beta2: 0.9, Eps: 0, WeightDecay: 0.5,
		M: []float64{0}, V: []float64{0},
	}
	params := []float64{2.0}
	grads := []float64{1.0}
	if err := opt.Step(params, grads, 0.1); err != nil {
		t.Fatalf("Step: %v", err)
	}
	if !g2Approx(params[0], 1.8, 1e-9) {
		t.Fatalf("param after one AdamW step = %.12g, want 1.8", params[0])
	}
	if !g2Approx(opt.M[0], 0.1, 1e-9) {
		t.Fatalf("M[0] = %.12g, want 0.1", opt.M[0])
	}
	if !g2Approx(opt.V[0], 0.1, 1e-9) {
		t.Fatalf("V[0] = %.12g, want 0.1", opt.V[0])
	}
	if opt.T != 1 {
		t.Fatalf("T = %d, want 1", opt.T)
	}
}

// TestWarmupCosineSchedule checks the warmup/cosine LR curve at a few
// hand-computed points. warmup=2, total=6, maxLR=1, minLR=0:
//
//	step 0 -> 0.5 (warmup 1/2)
//	step 1 -> 1.0 (warmup 2/2)
//	step 2 -> 1.0 (cosine t=0)
//	step 4 -> 0.5 (cosine t=0.5)
//	step 6 -> 0.0 (cosine t=1, clamped at minLR)
func TestWarmupCosineSchedule(t *testing.T) {
	cases := []struct {
		step int
		want float64
	}{
		{0, 0.5},
		{1, 1.0},
		{2, 1.0},
		{4, 0.5},
		{6, 0.0},
		{9, 0.0}, // beyond totalSteps stays clamped at minLR
	}
	for _, c := range cases {
		got := WarmupCosineLR(c.step, 2, 6, 1.0, 0.0)
		if !g2Approx(got, c.want, 1e-9) {
			t.Fatalf("WarmupCosineLR(step=%d) = %.12g, want %.12g", c.step, got, c.want)
		}
	}
}

// TestScheduledLearningRateUsesConfig confirms the TrainConfig schedule
// wiring: GetPretrainingConfig() has WarmupSteps=1500, MaxLR=3e-4, so step 0
// is 3e-4/1500 = 2e-7; with MaxLR unset the LearningRate is used as maxLR.
func TestScheduledLearningRateUsesConfig(t *testing.T) {
	c := GetPretrainingConfig()
	got := c.ScheduledLearningRate(0, 10000)
	if !g2Approx(got, 2e-7, 1e-12) {
		t.Fatalf("ScheduledLearningRate(0) = %.12g, want 2e-7", got)
	}
	fallback := TrainConfig{LearningRate: 0.01, WarmupSteps: 10}
	got = fallback.ScheduledLearningRate(0, 100)
	if !g2Approx(got, 0.001, 1e-12) {
		t.Fatalf("ScheduledLearningRate fallback = %.12g, want 0.001", got)
	}
}

// TestRMSNormGatheredExercisesG1Stack confirms the G2 GPT entry point composes
// with G1's SparseEmbeddingGather: output has one normalised row per token
// and each row's RMS is (approximately) 1 because the kernel uses unit gain.
func TestRMSNormGatheredExercisesG1Stack(t *testing.T) {
	cfg := tinyGorgoniteConfig()
	model := NewGPT(cfg)
	tokens := []int{1, 3, 1, 5}

	out, err := model.RMSNormGathered(tokens)
	if err != nil {
		t.Fatalf("RMSNormGathered: %v", err)
	}
	if len(out) != len(tokens)*cfg.EmbedDim {
		t.Fatalf("RMSNormGathered returned %d values, want %d", len(out), len(tokens)*cfg.EmbedDim)
	}
	for row := 0; row < len(tokens); row++ {
		var ms float64
		for d := 0; d < cfg.EmbedDim; d++ {
			v := float64(out[row*cfg.EmbedDim+d])
			ms += v * v
		}
		rms := math.Sqrt(ms / float64(cfg.EmbedDim))
		if !g2Approx(rms, 1, 1e-2) {
			t.Fatalf("row %d RMS = %.6g, want ~1 (unit-gain RMSNorm)", row, rms)
		}
	}
}
