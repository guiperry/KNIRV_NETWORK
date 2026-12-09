package gpt

import (
	"fmt"
	"math"
)

// ---- TG0-G2: RMSNorm, AdamW, and warmup/cosine LR schedule -----------------
//
// GPU-free, dependency-free numeric kernels and optimiser state over flat
// float64 slices. Keeping them standalone (rather than editing the gorgonia
// graph or TrainModel) leaves the fixed-seed golden-logits fixture and the
// default SGD TrainStep byte-identical. The opt-in TrainConfig fields added
// in gpt.go, ScheduledLearningRate and NewAdamWFromConfig below are the
// wiring an applying pane can enable once TG0-G1 is in place. float64 is
// used so forward/backward and the AdamW update can be checked exactly
// against hand-computed values in rmsadamw_test.go.

// RMSNorm applies root-mean-square layer normalisation independently to each
// row of a [n, Dim] row-major tensor:
//
//	ms       = (1/Dim) * sum_d x[row,d]^2
//	invRMS   = 1 / sqrt(ms + Eps)
//	y[row,d] = x[row,d] * invRMS * Gain[d]
//
// Gain is a learnable per-channel scale. The returned invRMS (one value per
// row) is reused by Backward. Eps may be zero for exact hand checks when no
// row is all-zero; production callers should pass a small positive value.
type RMSNorm struct {
	Dim  int
	Eps  float64
	Gain []float64
}

// NewRMSNorm builds an RMSNorm with unit gain and a safe default epsilon.
func NewRMSNorm(dim int, eps float64) *RMSNorm {
	if eps <= 0 {
		eps = 1e-8
	}
	gain := make([]float64, dim)
	for i := range gain {
		gain[i] = 1
	}
	return &RMSNorm{Dim: dim, Eps: eps, Gain: gain}
}

// Forward normalises x ([n, Dim] flattened, n = len(x)/Dim) and returns y and
// the per-row invRMS values needed by Backward.
func (r *RMSNorm) Forward(x []float64) (y, invRMS []float64, err error) {
	if r.Dim <= 0 || len(x) == 0 || len(x)%r.Dim != 0 {
		return nil, nil, fmt.Errorf("RMSNorm.Forward: %d values not a positive multiple of Dim %d", len(x), r.Dim)
	}
	if len(r.Gain) != r.Dim {
		return nil, nil, fmt.Errorf("RMSNorm.Forward: Gain has %d values, want %d", len(r.Gain), r.Dim)
	}
	rows := len(x) / r.Dim
	y = make([]float64, len(x))
	invRMS = make([]float64, rows)
	for row := 0; row < rows; row++ {
		base := row * r.Dim
		var ms float64
		for d := 0; d < r.Dim; d++ {
			v := x[base+d]
			ms += v * v
		}
		ms /= float64(r.Dim)
		invR := 1.0 / math.Sqrt(ms+r.Eps)
		invRMS[row] = invR
		for d := 0; d < r.Dim; d++ {
			y[base+d] = x[base+d] * invR * r.Gain[d]
		}
	}
	return y, invRMS, nil
}

// Backward computes dL/dx and dL/dGain for a loss whose upstream gradient is
// dy (same [n, Dim] layout as x). invRMS must be the per-row values returned
// by Forward. For one row with invRMS r:
//
//	s     = sum_d dy_d * x_d * Gain_d
//	dx_d  = r * Gain_d * dy_d - (r^3/Dim) * x_d * s
//	dGain_d (accumulated over rows) += dy_d * x_d * r
func (r *RMSNorm) Backward(dy, x, invRMS []float64) (dx, dGain []float64, err error) {
	if r.Dim <= 0 || len(x) == 0 || len(x)%r.Dim != 0 {
		return nil, nil, fmt.Errorf("RMSNorm.Backward: %d values not a positive multiple of Dim %d", len(x), r.Dim)
	}
	if len(dy) != len(x) {
		return nil, nil, fmt.Errorf("RMSNorm.Backward: dy has %d values, want %d", len(dy), len(x))
	}
	rows := len(x) / r.Dim
	if len(invRMS) != rows {
		return nil, nil, fmt.Errorf("RMSNorm.Backward: invRMS has %d values, want %d rows", len(invRMS), rows)
	}
	if len(r.Gain) != r.Dim {
		return nil, nil, fmt.Errorf("RMSNorm.Backward: Gain has %d values, want %d", len(r.Gain), r.Dim)
	}
	dx = make([]float64, len(x))
	dGain = make([]float64, r.Dim)
	for row := 0; row < rows; row++ {
		base := row * r.Dim
		r3 := invRMS[row] * invRMS[row] * invRMS[row]
		var s float64
		for d := 0; d < r.Dim; d++ {
			s += dy[base+d] * x[base+d] * r.Gain[d]
		}
		coef := r3 / float64(r.Dim)
		for d := 0; d < r.Dim; d++ {
			dx[base+d] = invRMS[row]*r.Gain[d]*dy[base+d] - coef*x[base+d]*s
			dGain[d] += dy[base+d] * x[base+d] * invRMS[row]
		}
	}
	return dx, dGain, nil
}

// AdamW is a stateful Adam optimiser with decoupled weight decay (Loshchilov
// & Hutter). One M/V slot per parameter; T counts steps for bias correction.
// The update, applied in place to params, is the standard AdamW step:
//
//	T++
//	m = Beta1*m + (1-Beta1)*g
//	v = Beta2*v + (1-Beta2)*g^2
//	mHat = m / (1 - Beta1^T)
//	vHat = v / (1 - Beta2^T)
//	param = param - lr*WeightDecay*param - lr*mHat/(sqrt(vHat)+Eps)
//
// The weight-decay term uses the parameter value from the start of the step,
// so it is decoupled from the gradient (it is never added to g or m).
type AdamW struct {
	Beta1       float64
	Beta2       float64
	Eps         float64
	WeightDecay float64
	M           []float64
	V           []float64
	T           int
}

// NewAdamW builds state for n parameters with Adam defaults.
func NewAdamW(n int, beta1, beta2, eps, weightDecay float64) *AdamW {
	if beta1 <= 0 || beta1 >= 1 {
		beta1 = 0.9
	}
	if beta2 <= 0 || beta2 >= 1 {
		beta2 = 0.999
	}
	if eps <= 0 {
		eps = 1e-8
	}
	return &AdamW{
		Beta1: beta1, Beta2: beta2, Eps: eps, WeightDecay: weightDecay,
		M: make([]float64, n), V: make([]float64, n),
	}
}

// Step applies one AdamW update to params (in place) using grads.
func (o *AdamW) Step(params, grads []float64, lr float64) error {
	if len(params) != len(grads) || len(params) != len(o.M) || len(params) != len(o.V) {
		return fmt.Errorf("AdamW.Step: len mismatch params=%d grads=%d m=%d v=%d", len(params), len(grads), len(o.M), len(o.V))
	}
	o.T++
	bc1 := 1 - math.Pow(o.Beta1, float64(o.T))
	bc2 := 1 - math.Pow(o.Beta2, float64(o.T))
	if bc1 == 0 || bc2 == 0 {
		return fmt.Errorf("AdamW.Step: degenerate bias correction at step %d", o.T)
	}
	for i := range params {
		o.M[i] = o.Beta1*o.M[i] + (1-o.Beta1)*grads[i]
		o.V[i] = o.Beta2*o.V[i] + (1-o.Beta2)*grads[i]*grads[i]
		mHat := o.M[i] / bc1
		vHat := o.V[i] / bc2
		old := params[i]
		params[i] = old - lr*o.WeightDecay*old - lr*mHat/(math.Sqrt(vHat)+o.Eps)
	}
	return nil
}

// WarmupCosineLR returns the learning rate at a zero-based step: a linear
// warmup from 0 to maxLR over the first warmupSteps steps, then a cosine
// decay from maxLR to minLR over the remaining (totalSteps-warmupSteps)
// steps, clamped at minLR afterwards.
func WarmupCosineLR(step, warmupSteps, totalSteps int, maxLR, minLR float64) float64 {
	if warmupSteps > 0 && step < warmupSteps {
		return maxLR * float64(step+1) / float64(warmupSteps)
	}
	decaySteps := totalSteps - warmupSteps
	if decaySteps <= 0 {
		return minLR
	}
	t := float64(step-warmupSteps) / float64(decaySteps)
	if t < 0 {
		t = 0
	}
	if t > 1 {
		t = 1
	}
	cos := 0.5 * (1 + math.Cos(math.Pi*t))
	return minLR + (maxLR-minLR)*cos
}

// ScheduledLearningRate wires TrainConfig's warmup/cosine fields (already
// present in HEAD) to WarmupCosineLR. MaxLR/MinLR fall back to LearningRate/0
// when unset, matching GetPretrainingConfig's values.
func (c TrainConfig) ScheduledLearningRate(step, totalSteps int) float64 {
	maxLR := c.MaxLR
	if maxLR <= 0 {
		maxLR = c.LearningRate
	}
	minLR := c.MinLR
	if minLR < 0 {
		minLR = 0
	}
	warmup := c.WarmupSteps
	if warmup < 0 {
		warmup = 0
	}
	return WarmupCosineLR(step, warmup, totalSteps, maxLR, minLR)
}

// NewAdamWFromConfig builds AdamW state for n parameters from the TG0-G2
// TrainConfig fields; NewAdamW applies Adam defaults for any unset field.
func NewAdamWFromConfig(c TrainConfig, n int) *AdamW {
	return NewAdamW(n, c.AdamBeta1, c.AdamBeta2, c.AdamEps, c.WeightDecay)
}

// RMSNormGathered composes TG0-G1's SparseEmbeddingGather with the TG0-G2
// RMSNorm kernel. It is the concrete GPT entry point that ties the two units
// together: this file does not compile unless the TG0-G1 diff is applied
// first, because SparseEmbeddingGather is defined there. It is opt-in and does
// not touch buildGraph / Forward / TrainStep / TrainModel, so the
// golden-logits fixture and the default SGD training path stay unchanged.
func (gpt *GPT) RMSNormGathered(tokenIDs []int) ([]float32, error) {
	rows, err := gpt.SparseEmbeddingGather(tokenIDs)
	if err != nil {
		return nil, err
	}
	x := make([]float64, len(rows))
	for i, v := range rows {
		x[i] = float64(v)
	}
	norm := NewRMSNorm(gpt.config.EmbedDim, 1e-8)
	y, _, err := norm.Forward(x)
	if err != nil {
		return nil, err
	}
	out := make([]float32, len(y))
	for i, v := range y {
		out[i] = float32(v)
	}
	return out, nil
}
