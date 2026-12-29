package gpt

import (
	"encoding/gob"
	"fmt"
	"io"
	"log"
	"math"
	"math/rand"
	"os"
	"sort"
	"sync/atomic"

	"gorgonia.org/gorgonia"
	"gorgonia.org/tensor"
	"knirvmodels/pkg/hands/tokenizer"
)

// ---- Real backprop-trained LM (Phase 4) ----
//
// This replaces a previous Gorgonia scaffold that looked complete (real
// matmuls, real softmax, real gradient calls) but was not: EmbeddingLayer
// ignored token IDs entirely and returned a fixed (seqLen x embedDim) matrix
// regardless of input; GPT.loss was mean(logits) with no dependency on any
// target token; TrainModel's inner loop never read dataset.inputs/targets
// into the forward pass. The graph was, in effect, the same for every input
// and never learned anything — the same "real ops, disconnected from real
// data" failure pattern found elsewhere in this package before this session's
// fixes. See docs/hasher_validation_patch.md Phase 4.
//
// Design: GPT owns its learnable weights as plain *tensor.Dense values (not
// permanently-bound gorgonia nodes). Each Forward/TrainStep call builds a
// fresh gorgonia graph sized to the actual input, binds fresh nodes to the
// current weight values via gorgonia.WithValue, runs it, and — for
// TrainStep — writes the post-gradient-step values back into the persisted
// tensors. This mirrors the "rebuild the graph, carry the values" pattern
// DynamicGraph already used elsewhere in this package, applied directly so
// the full attention/FFN math (which needs ops DynamicGraph doesn't wrap —
// SoftMax, Transpose, HadamardProd) can be expressed with plain Gorgonia
// calls instead of extending that wrapper's limited op set.

// Config defines architecture for the real, backprop-trained LM.
type Config struct {
	VocabSize    int
	EmbedDim     int
	NumHeads     int
	NumLayers    int
	ContextLen   int
	DropoutRate  float64 // reserved; dropout is not applied in this pass
	FFNHiddenDim int
	// DecayAlpha is the FoX temporal-decay rate applied per position step
	// (see foxAttention below), in (0, 1]. 1.0 disables decay entirely.
	DecayAlpha float32
}

func DefaultConfig() *Config {
	return &Config{
		VocabSize:    100277,
		EmbedDim:     768,
		NumHeads:     12,
		NumLayers:    12,
		ContextLen:   2048,
		DropoutRate:  0.1,
		FFNHiddenDim: 3072,
		DecayAlpha:   0.95,
	}
}

// layerParams holds one transformer block's learnable weights as plain
// tensors. No biases, matching the prior scaffold's shape (a bias-free
// transformer still trains; adding biases is a reasonable future increment,
// not required for the forward/backward path to be real and correct).
type layerParams struct {
	wQuery  []*tensor.Dense // one per head, each [EmbedDim, HeadDim]
	wKey    []*tensor.Dense
	wValue  []*tensor.Dense
	wOutput *tensor.Dense // [EmbedDim, EmbedDim]
	w1      *tensor.Dense // [EmbedDim, FFNHiddenDim]
	w2      *tensor.Dense // [FFNHiddenDim, EmbedDim]
}

// GPT is a small, real, backprop-trained transformer language model.
type GPT struct {
	config     *Config
	embeddings *tensor.Dense // [VocabSize, EmbedDim]
	outputProj *tensor.Dense // [EmbedDim, VocabSize]
	layers     []*layerParams

	trained          atomic.Bool
	trainingProgress atomic.Uint64
}

// NewGPT creates a GPT with freshly (Glorot-style) initialized weights.
func NewGPT(config *Config) *GPT {
	if config == nil {
		config = DefaultConfig()
	}
	headDim := config.EmbedDim / config.NumHeads

	gpt := &GPT{
		config:     config,
		embeddings: randDense(config.VocabSize, config.EmbedDim),
		outputProj: randDense(config.EmbedDim, config.VocabSize),
		layers:     make([]*layerParams, config.NumLayers),
	}
	for l := 0; l < config.NumLayers; l++ {
		lp := &layerParams{
			wQuery:  make([]*tensor.Dense, config.NumHeads),
			wKey:    make([]*tensor.Dense, config.NumHeads),
			wValue:  make([]*tensor.Dense, config.NumHeads),
			wOutput: randDense(config.EmbedDim, config.EmbedDim),
			w1:      randDense(config.EmbedDim, config.FFNHiddenDim),
			w2:      randDense(config.FFNHiddenDim, config.EmbedDim),
		}
		for h := 0; h < config.NumHeads; h++ {
			lp.wQuery[h] = randDense(config.EmbedDim, headDim)
			lp.wKey[h] = randDense(config.EmbedDim, headDim)
			lp.wValue[h] = randDense(config.EmbedDim, headDim)
		}
		gpt.layers[l] = lp
	}
	return gpt
}

// randDense creates a [rows, cols] tensor with small Gaussian-ish random
// init (Box-Muller), scaled like Glorot/Xavier (1/sqrt(fanIn)) to keep
// activations from exploding or vanishing at the start of training.
func randDense(rows, cols int) *tensor.Dense {
	data := make([]float32, rows*cols)
	scale := float32(1.0 / math.Sqrt(float64(rows)))
	for i := range data {
		u1, u2 := rand.Float64(), rand.Float64()
		if u1 < 1e-12 {
			u1 = 1e-12
		}
		z := math.Sqrt(-2*math.Log(u1)) * math.Cos(2*math.Pi*u2)
		data[i] = float32(z) * scale
	}
	return tensor.New(tensor.WithBacking(data), tensor.WithShape(rows, cols))
}

// namedParams returns every learnable tensor with a stable name, in a fixed
// order — used to build matching gorgonia nodes each forward call and to
// serialize/deserialize the model.
func (gpt *GPT) namedParams() ([]string, []*tensor.Dense) {
	names := []string{"embeddings", "output_projection"}
	values := []*tensor.Dense{gpt.embeddings, gpt.outputProj}
	for l, lp := range gpt.layers {
		for h := range lp.wQuery {
			names = append(names, fmt.Sprintf("layer%d.head%d.wq", l, h))
			values = append(values, lp.wQuery[h])
			names = append(names, fmt.Sprintf("layer%d.head%d.wk", l, h))
			values = append(values, lp.wKey[h])
			names = append(names, fmt.Sprintf("layer%d.head%d.wv", l, h))
			values = append(values, lp.wValue[h])
		}
		names = append(names, fmt.Sprintf("layer%d.wOutput", l))
		values = append(values, lp.wOutput)
		names = append(names, fmt.Sprintf("layer%d.w1", l))
		values = append(values, lp.w1)
		names = append(names, fmt.Sprintf("layer%d.w2", l))
		values = append(values, lp.w2)
	}
	return names, values
}

// graphBuild is what buildGraph returns: the fresh graph, the parameter
// nodes bound to it (parallel to namedParams' order, so gradients can be
// mapped back to the persisted tensors), the logits node, and — only when
// targetIDs was non-nil — the scalar loss node.
type graphBuild struct {
	graph      *gorgonia.ExprGraph
	paramNodes []*gorgonia.Node
	logits     *gorgonia.Node
	loss       *gorgonia.Node
}

// buildGraph constructs a fresh computational graph for exactly the given
// token sequence. Unlike the previous scaffold, embedding lookup is a real
// one-hot(tokenIDs) x embeddings matmul — the graph's output genuinely
// depends on which tokens were passed in — and, when targetIDs is provided,
// the loss is real cross-entropy against those targets, not mean(logits).
func (gpt *GPT) buildGraph(tokenIDs []int, targetIDs []int) (*graphBuild, error) {
	if len(tokenIDs) == 0 {
		return nil, fmt.Errorf("buildGraph: empty token sequence")
	}
	cfg := gpt.config
	seqLen := len(tokenIDs)
	g := gorgonia.NewGraph()

	names, values := gpt.namedParams()
	paramNodes := make([]*gorgonia.Node, len(values))
	byName := make(map[string]*gorgonia.Node, len(values))
	for i, v := range values {
		n := gorgonia.NewMatrix(g, tensor.Float32,
			gorgonia.WithShape(v.Shape()...),
			gorgonia.WithName(names[i]),
			gorgonia.WithValue(v),
		)
		paramNodes[i] = n
		byName[names[i]] = n
	}

	// One-hot(tokenIDs) x embeddings -> [seqLen, EmbedDim]. This is the
	// standard trick for a differentiable embedding lookup without a
	// gather op: the gradient w.r.t. embeddings flows back correctly
	// through the matmul (only the rows for tokens that actually appeared
	// get a nonzero gradient).
	oneHot := make([]float32, seqLen*cfg.VocabSize)
	for i, tok := range tokenIDs {
		idx := tok % cfg.VocabSize
		if idx < 0 {
			idx += cfg.VocabSize
		}
		oneHot[i*cfg.VocabSize+idx] = 1
	}
	oneHotTensor := tensor.New(tensor.WithBacking(oneHot), tensor.WithShape(seqLen, cfg.VocabSize))
	oneHotNode := gorgonia.NewConstant(oneHotTensor, gorgonia.WithName("token_one_hot"))

	x, err := gorgonia.Mul(oneHotNode, byName["embeddings"])
	if err != nil {
		return nil, fmt.Errorf("embedding lookup: %w", err)
	}

	posEnc := sinusoidalPositionalEncoding(g, seqLen, cfg.EmbedDim)
	x, err = gorgonia.Add(x, posEnc)
	if err != nil {
		return nil, fmt.Errorf("add positional encoding: %w", err)
	}

	decay := foxDecayMatrix(g, seqLen, cfg.DecayAlpha)
	headDim := cfg.EmbedDim / cfg.NumHeads

	for l, lp := range gpt.layers {
		attnOut, err := foxMultiHeadAttention(g, x, decay, lp, l, byName, cfg.NumHeads, headDim)
		if err != nil {
			return nil, fmt.Errorf("layer %d attention: %w", l, err)
		}
		x, err = gorgonia.Add(x, attnOut)
		if err != nil {
			return nil, fmt.Errorf("layer %d attention residual: %w", l, err)
		}

		ffOut, err := feedForward(x, byName[fmt.Sprintf("layer%d.w1", l)], byName[fmt.Sprintf("layer%d.w2", l)])
		if err != nil {
			return nil, fmt.Errorf("layer %d feedforward: %w", l, err)
		}
		x, err = gorgonia.Add(x, ffOut)
		if err != nil {
			return nil, fmt.Errorf("layer %d feedforward residual: %w", l, err)
		}
	}

	logits, err := gorgonia.Mul(x, byName["output_projection"])
	if err != nil {
		return nil, fmt.Errorf("output projection: %w", err)
	}

	build := &graphBuild{graph: g, paramNodes: paramNodes, logits: logits}

	if targetIDs != nil {
		if len(targetIDs) != seqLen {
			return nil, fmt.Errorf("buildGraph: %d targets for %d tokens", len(targetIDs), seqLen)
		}
		loss, err := crossEntropyLoss(g, logits, targetIDs, cfg.VocabSize)
		if err != nil {
			return nil, fmt.Errorf("cross entropy loss: %w", err)
		}
		build.loss = loss
	}

	return build, nil
}

// foxMultiHeadAttention computes one multi-head attention block using the
// FoX-style ingredients — sharp (softmax) content matching combined
// multiplicatively with a temporal decay matrix — then concatenates heads
// and projects back through wOutput.
//
// This adapts the original hash-based FoX formula
// (sum_j exp(q.k_j) * decay(j,i) * v_j, unnormalized) for a differentiable,
// numerically-stable port: raw unnormalized exp(scores) can overflow before
// the decay multiply ever gets a chance to shrink it back down, so this
// computes softmax(scores) and multiplies that by the
// decay matrix afterward, rather than exponentiating raw scores directly.
// The result no longer sums to exactly 1 per row (decay attenuates it
// further), which is the intended behavior: distant positions are
// down-weighted both by content match *and* by explicit recency decay.
func foxMultiHeadAttention(g *gorgonia.ExprGraph, x, decay *gorgonia.Node, lp *layerParams, layerIdx int, byName map[string]*gorgonia.Node, numHeads, headDim int) (*gorgonia.Node, error) {
	seqLen := x.Shape()[0]
	heads := make([]*gorgonia.Node, numHeads)

	causalMask := causalMaskAdd(g, seqLen)

	for h := 0; h < numHeads; h++ {
		wq := byName[fmt.Sprintf("layer%d.head%d.wq", layerIdx, h)]
		wk := byName[fmt.Sprintf("layer%d.head%d.wk", layerIdx, h)]
		wv := byName[fmt.Sprintf("layer%d.head%d.wv", layerIdx, h)]

		q, err := gorgonia.Mul(x, wq)
		if err != nil {
			return nil, err
		}
		k, err := gorgonia.Mul(x, wk)
		if err != nil {
			return nil, err
		}
		v, err := gorgonia.Mul(x, wv)
		if err != nil {
			return nil, err
		}

		kT, err := gorgonia.Transpose(k)
		if err != nil {
			return nil, err
		}
		scores, err := gorgonia.Mul(q, kT)
		if err != nil {
			return nil, err
		}

		scale := float32(1.0 / math.Sqrt(float64(headDim)))
		scaleNode := gorgonia.NewScalar(g, tensor.Float32, gorgonia.WithValue(scale))
		scores, err = gorgonia.HadamardProd(scores, scaleNode)
		if err != nil {
			return nil, err
		}

		scores, err = gorgonia.Add(scores, causalMask)
		if err != nil {
			return nil, err
		}

		// Gorgonia v0.9.18's last-axis SoftMax starts every matrix row with
		// scores[0], rather than that row's first score. Transposing lets us
		// normalize original rows along axis 0, whose implementation uses the
		// correct per-column offset; transpose back to retain [query, key].
		scoresT, err := gorgonia.Transpose(scores)
		if err != nil {
			return nil, err
		}
		weightsT, err := gorgonia.SoftMax(scoresT, 0)
		if err != nil {
			return nil, err
		}
		weights, err := gorgonia.Transpose(weightsT)
		if err != nil {
			return nil, err
		}
		weights, err = gorgonia.HadamardProd(weights, decay)
		if err != nil {
			return nil, err
		}

		headOut, err := gorgonia.Mul(weights, v)
		if err != nil {
			return nil, err
		}
		heads[h] = headOut
	}

	concat, err := gorgonia.Concat(1, heads...)
	if err != nil {
		return nil, err
	}
	return gorgonia.Mul(concat, byName[fmt.Sprintf("layer%d.wOutput", layerIdx)])
}

func feedForward(x, w1, w2 *gorgonia.Node) (*gorgonia.Node, error) {
	hidden, err := gorgonia.Mul(x, w1)
	if err != nil {
		return nil, err
	}
	hidden, err = gorgonia.Tanh(hidden) // simplified activation (GELU would be closer to a real GPT FFN)
	if err != nil {
		return nil, err
	}
	return gorgonia.Mul(hidden, w2)
}

// causalMaskAdd returns a [seqLen, seqLen] constant with 0 on/below the
// diagonal and a large negative value above it, added to scores before
// softmax so future positions get ~0 probability.
func causalMaskAdd(g *gorgonia.ExprGraph, seqLen int) *gorgonia.Node {
	data := make([]float32, seqLen*seqLen)
	for i := 0; i < seqLen; i++ {
		for j := i + 1; j < seqLen; j++ {
			data[i*seqLen+j] = -1e10
		}
	}
	t := tensor.New(tensor.WithBacking(data), tensor.WithShape(seqLen, seqLen))
	return gorgonia.NewConstant(t, gorgonia.WithName("causal_mask"))
}

// foxDecayMatrix returns a [seqLen, seqLen] constant where entry (i, j) is
// alpha^(i-j) for j <= i (temporal forgetting of older positions) and 0 for
// j > i (redundant with the causal mask, but keeps this matrix correct on
// its own if ever reused without one).
func foxDecayMatrix(g *gorgonia.ExprGraph, seqLen int, alpha float32) *gorgonia.Node {
	if alpha <= 0 || alpha > 1 {
		alpha = 1
	}
	data := make([]float32, seqLen*seqLen)
	for i := 0; i < seqLen; i++ {
		v := float32(1.0)
		for j := i; j >= 0; j-- {
			data[i*seqLen+j] = v
			v *= alpha
		}
	}
	t := tensor.New(tensor.WithBacking(data), tensor.WithShape(seqLen, seqLen))
	return gorgonia.NewConstant(t, gorgonia.WithName("fox_decay"))
}

// sinusoidalPositionalEncoding returns a fixed (non-learnable) [seqLen,
// embedDim] constant, standard Transformer sin/cos positional encoding.
func sinusoidalPositionalEncoding(g *gorgonia.ExprGraph, seqLen, embedDim int) *gorgonia.Node {
	encoding := make([]float32, seqLen*embedDim)
	for pos := 0; pos < seqLen; pos++ {
		for i := 0; i < embedDim; i++ {
			angle := float64(pos) / math.Pow(10000, float64(2*(i/2))/float64(embedDim))
			if i%2 == 0 {
				encoding[pos*embedDim+i] = float32(math.Sin(angle))
			} else {
				encoding[pos*embedDim+i] = float32(math.Cos(angle))
			}
		}
	}
	t := tensor.New(tensor.WithBacking(encoding), tensor.WithShape(seqLen, embedDim))
	return gorgonia.NewConstant(t, gorgonia.WithName("pos_encoding"))
}

// crossEntropyLoss computes mean over positions of -log(softmax(logits)[i,
// target[i]]), the standard next-token-prediction loss.
func crossEntropyLoss(g *gorgonia.ExprGraph, logits *gorgonia.Node, targetIDs []int, vocabSize int) (*gorgonia.Node, error) {
	seqLen := len(targetIDs)
	if seqLen == 0 {
		return nil, fmt.Errorf("crossEntropyLoss: empty target sequence")
	}

	// Gorgonia v0.9.18's last-axis matrix LogSoftMax starts every row with
	// logits[0], rather than that row's first logit. If a later row has much
	// smaller values, its exponential sum underflows to zero and contaminates
	// the loss with NaN. Normalize the transposed matrix along axis 0 instead:
	// that code path tracks each original row's maximum correctly.
	logitsT, err := gorgonia.Transpose(logits)
	if err != nil {
		return nil, fmt.Errorf("transpose logits: %w", err)
	}
	logProbsT, err := gorgonia.LogSoftMax(logitsT, 0)
	if err != nil {
		return nil, fmt.Errorf("log softmax: %w", err)
	}
	// T-1030: pick target log-probs from the [V, seqLen] log-softmax result
	// directly, with a transposed one-hot constant. The previous code took a
	// second Transpose of logProbsT and multiplied that view in place
	// (HadamardProd), which read/overwrote shared storage for non-constant
	// logits (rows of the picked matrix were zeroed or reshuffled; T-919 rev5
	// edge G). Same math: sum over i of logProbsT[target_i, i].
	oneHotT := make([]float32, vocabSize*seqLen)
	for i, targetID := range targetIDs {
		target := targetID % vocabSize
		if target < 0 {
			target += vocabSize
		}
		oneHotT[target*seqLen+i] = 1
	}
	targetNode := gorgonia.NewConstant(
		tensor.New(tensor.WithBacking(oneHotT), tensor.WithShape(vocabSize, seqLen)),
		gorgonia.WithName("target_one_hot_T"),
	)
	picked, err := gorgonia.HadamardProd(logProbsT, targetNode)
	if err != nil {
		return nil, fmt.Errorf("select target probabilities: %w", err)
	}
	summed, err := gorgonia.Sum(picked)
	if err != nil {
		return nil, fmt.Errorf("sum selected target probabilities: %w", err)
	}
	negSummed, err := gorgonia.Neg(summed)
	if err != nil {
		return nil, fmt.Errorf("negate summed target probabilities: %w", err)
	}

	// T-1030: the divisor must be seqLen. gorgonia.NewScalar(..., WithValue(...))
	// reads back as 0.25 for seqLen=64 before any run (probe4: "nA before run =
	// 0.25"), i.e. the attention scale 1/sqrt(headDim=16). Likely the unnamed
	// NewScalar node is shared with the attention scaleNode (line ~323). That
	// made the mean CE 4x too large and the scale ~250x in the full graph.
	// A named constant scalar tensor holds seqLen exactly and is not shared.
	n := gorgonia.NewScalar(g, tensor.Float32, gorgonia.WithName("seq_len_divisor"), gorgonia.WithValue(float32(seqLen)))
	return gorgonia.HadamardDiv(negSummed, n)
}

// Forward runs inference for tokenIDs and returns flattened [seqLen x
// VocabSize] logits (row i = position i's distribution over the vocabulary).
func (gpt *GPT) Forward(tokenIDs []int) ([]float32, error) {
	build, err := gpt.buildGraph(tokenIDs, nil)
	if err != nil {
		return nil, err
	}
	vm := gorgonia.NewTapeMachine(build.graph)
	defer vm.Close()
	if err := vm.RunAll(); err != nil {
		return nil, fmt.Errorf("forward VM run: %w", err)
	}
	data, ok := build.logits.Value().Data().([]float32)
	if !ok {
		return nil, fmt.Errorf("unexpected logits value type %T", build.logits.Value().Data())
	}
	return data, nil
}

// TrainStep runs one forward+backward+SGD-update step on a single (context,
// target) example and returns the scalar loss. Parameter values are updated
// in place on gpt's persisted tensors, so the next call — whether Forward
// or another TrainStep — sees the updated weights.
func (gpt *GPT) TrainStep(tokenIDs, targetIDs []int, learningRate float32) (float32, error) {
	build, err := gpt.buildGraph(tokenIDs, targetIDs)
	if err != nil {
		return 0, err
	}
	if build.loss == nil {
		return 0, fmt.Errorf("TrainStep: no target IDs given")
	}

	// gorgonia.Grad performs symbolic differentiation: it inserts gradient
	// computation nodes into build.graph and must be called BEFORE the
	// TapeMachine is constructed, so those nodes are part of what the
	// machine compiles and runs. Calling it after (as the previous scaffold
	// this replaced did) leaves the added nodes outside the machine's
	// already-fixed instruction tape — their gradients silently never get
	// computed, which surfaces as a nil-Value panic in the solver step.
	if _, err := gorgonia.Grad(build.loss, build.paramNodes...); err != nil {
		return 0, fmt.Errorf("gradient computation: %w", err)
	}

	vm := gorgonia.NewTapeMachine(build.graph, gorgonia.BindDualValues())
	defer vm.Close()
	if err := vm.RunAll(); err != nil {
		return 0, fmt.Errorf("forward+backward VM run: %w", err)
	}
	lossVal, ok := build.loss.Value().Data().(float32)
	if !ok {
		return 0, fmt.Errorf("unexpected loss value type")
	}
	// Do not let a non-finite forward pass reach the solver. Apart from being
	// invalid training data, applying its gradients would poison the persisted
	// model weights and make every later frame fail as well.
	if math.IsNaN(float64(lossVal)) || math.IsInf(float64(lossVal), 0) {
		return 0, fmt.Errorf("non-finite loss: %v", lossVal)
	}

	// Gradient clipping (norm 1.0, matching GetPretrainingConfig's default)
	// is not optional here: an unclipped step on a freshly-initialized
	// small model can produce a large-enough weight update that the next
	// forward pass's logits overflow into a non-finite loss within a
	// handful of steps.
	solver := gorgonia.NewVanillaSolver(gorgonia.WithLearnRate(float64(learningRate)), gorgonia.WithClip(1.0))
	if err := solver.Step(gorgonia.NodesToValueGrads(build.paramNodes)); err != nil {
		return 0, fmt.Errorf("solver step: %w", err)
	}

	// Copy each parameter node's post-step value back into gpt's persisted
	// tensors, so the update actually survives past this graph's lifetime.
	_, values := gpt.namedParams()
	for i, node := range build.paramNodes {
		updated, ok := node.Value().Data().([]float32)
		if !ok {
			return 0, fmt.Errorf("param %d: unexpected value type after step", i)
		}
		copy(values[i].Data().([]float32), updated)
	}

	return lossVal, nil
}

// SetTrained marks the GPT model as trained (or not), enabling the
// GeneratorSwitcher to route generation requests to the internal model.
func (gpt *GPT) SetTrained(v bool) {
	gpt.trained.Store(v)
}

// SetProgress updates the training progress fraction [0.0, 1.0].
func (gpt *GPT) SetProgress(p float64) {
	if p < 0 {
		p = 0
	}
	if p > 1 {
		p = 1
	}
	gpt.trainingProgress.Store(math.Float64bits(p))
	if p >= 1 {
		gpt.trained.Store(true)
	}
}

// IsReady implements TrainingStateProvider.
func (gpt *GPT) IsReady() bool {
	return gpt.trained.Load()
}

// Progress implements TrainingStateProvider.
func (gpt *GPT) Progress() float64 {
	return math.Float64frombits(gpt.trainingProgress.Load())
}

type Dataset struct {
	inputs  [][]int
	targets [][]int
}

// DatasetFromWindows builds a next-token dataset from token windows that a
// producer already tokenised (e.g. a TokenWindow frame payload). Each window
// of n tokens yields an (n-1)-token input and its shifted target; windows
// shorter than two tokens are skipped rather than padded.
func DatasetFromWindows(windows [][]int) *Dataset {
	dataset := &Dataset{inputs: make([][]int, 0, len(windows)), targets: make([][]int, 0, len(windows))}
	for _, window := range windows {
		if len(window) < 2 {
			continue
		}
		input := make([]int, len(window)-1)
		target := make([]int, len(window)-1)
		copy(input, window[:len(window)-1])
		copy(target, window[1:])
		dataset.inputs = append(dataset.inputs, input)
		dataset.targets = append(dataset.targets, target)
	}
	return dataset
}

// Len reports the number of training examples.
func (d *Dataset) Len() int {
	if d == nil {
		return 0
	}
	return len(d.inputs)
}

func PrepareDataset(text string, tok tokenizer.Tokenizer, contextLen, stride int) *Dataset {
	tokens := tok.Encode(text)

	dataset := &Dataset{
		inputs:  make([][]int, 0),
		targets: make([][]int, 0),
	}

	for i := 0; i+contextLen < len(tokens); i += stride {
		input := tokens[i : i+contextLen]
		target := tokens[i+1 : i+contextLen+1]
		dataset.inputs = append(dataset.inputs, input)
		dataset.targets = append(dataset.targets, target)
	}

	return dataset
}

type TrainConfig struct {
	LearningRate float64
	WeightDecay  float64
	NumEpochs    int
	BatchSize    int
	WarmupSteps  int
	MaxLR        float64
	MinLR        float64
	GradientClip float64
	EvalFreq     int
	SaveFreq     int
	// MaxSteps caps the total number of gradient steps across all epochs. Zero
	// means unlimited. The /models/hands/train route always sets it so a caller
	// cannot turn an operator endpoint into an unbounded training run.
	MaxSteps int
	// SparseEmbedding selects the TG0-G1 training path (embedding gather +
	// sparse update) instead of the dense one-hot matmul. Default false keeps
	// the existing training behaviour and the golden-logits fixture unchanged.
	SparseEmbedding bool
	// TG0-G2: AdamW hyper-parameters (see NewAdamWFromConfig in rmsadamw.go).
	// Zero values fall back to Adam defaults, so this does not change the
	// existing training behaviour or the golden-logits fixture.
	AdamBeta1 float64
	AdamBeta2 float64
	AdamEps   float64
	// TG0-G4: step-level checkpoint cadence (in batches) and resume path for
	// TrainModelResumable (see checkpoint.go). Zero/empty values keep the
	// default epoch-level TrainModel behaviour unchanged.
	StepCheckpointEvery int
	ResumeCursor        string
}

func GetPretrainingConfig() TrainConfig {
	return TrainConfig{
		LearningRate: 3e-4,
		WeightDecay:  0.1,
		NumEpochs:    300,
		BatchSize:    32,
		WarmupSteps:  1500,
		MaxLR:        3e-4,
		MinLR:        3e-5,
		GradientClip: 1.0,
		EvalFreq:     200,
		SaveFreq:     1000,
	}
}

// TrainModel runs real gradient-descent training: each example's real input
// and target token IDs are fed through GPT.TrainStep, which is where the
// actual forward+backward+update happens. BatchSize is honored as a
// logging/reporting granularity (average loss per BatchSize examples) — each
// example still gets its own SGD step; true mini-batched gradient averaging
// across variable-length sequences is a reasonable future increment but not
// required for the loop to be real and for loss to actually decrease.
func TrainModel(model *GPT, dataset *Dataset, config TrainConfig) error {
	if len(dataset.inputs) == 0 {
		return fmt.Errorf("TrainModel: empty dataset")
	}
	batchSize := config.BatchSize
	if batchSize <= 0 {
		batchSize = 1
	}
	maxSteps := config.MaxSteps
	if maxSteps < 0 {
		maxSteps = 0
	}
	expected := len(dataset.inputs) * config.NumEpochs
	if maxSteps > 0 && (expected == 0 || maxSteps < expected) {
		expected = maxSteps
	}

	totalSteps := 0
	for epoch := 0; epoch < config.NumEpochs; epoch++ {
		epochLoss := 0.0
		steps := 0

		for i := 0; i < len(dataset.inputs); i++ {
			if maxSteps > 0 && totalSteps >= maxSteps {
				break
			}
			var loss float32
			var err error
			if config.SparseEmbedding {
				loss, err = model.TrainStepSparse(dataset.inputs[i], dataset.targets[i], float32(config.LearningRate))
			} else {
				loss, err = model.TrainStep(dataset.inputs[i], dataset.targets[i], float32(config.LearningRate))
			}
			if err != nil {
				return fmt.Errorf("train step %d: %w", i, err)
			}
			epochLoss += float64(loss)
			steps++
			totalSteps++
			if expected > 0 {
				model.SetProgress(float64(totalSteps) / float64(expected))
			}

			if steps%batchSize == 0 {
				log.Printf("Epoch %d step %d: loss=%.4f", epoch, steps, loss)
			}
		}
		if steps == 0 {
			break
		}

		avgLoss := epochLoss / float64(steps)
		log.Printf("Epoch %d: avg loss = %.4f", epoch, avgLoss)

		if config.SaveFreq > 0 && epoch%config.SaveFreq == 0 {
			if err := SaveModel(model, fmt.Sprintf("checkpoint_epoch_%d.bin", epoch)); err != nil {
				log.Printf("checkpoint save failed at epoch %d: %v", epoch, err)
			}
		}
	}
	if totalSteps > 0 {
		model.SetProgress(1)
	}

	return nil
}

// savedParam is the gob-serializable form of one named tensor.
type savedParam struct {
	Name  string
	Shape []int
	Data  []float32
}

func SaveModel(model *GPT, filepath string) error {
	file, err := os.Create(filepath)
	if err != nil {
		return err
	}
	defer file.Close()

	enc := gob.NewEncoder(file)
	if err := enc.Encode(snapshotParams(model)); err != nil {
		return err
	}
	// TG0-G4: persist trained/progress state as a second, optional gob
	// value. Old params-only checkpoints (one message) still load: LoadModel
	// treats a missing state message as "no state to restore".
	return enc.Encode(captureState(model, nil, nil))
}

func LoadModel(model *GPT, filepath string) error {
	file, err := os.Open(filepath)
	if err != nil {
		return err
	}
	defer file.Close()

	dec := gob.NewDecoder(file)
	var saved []savedParam
	if err := dec.Decode(&saved); err != nil {
		return err
	}
	if err := restoreParams(model, saved); err != nil {
		return err
	}
	// TG0-G4 r2: only a clean end-of-stream (params-only, pre-G4) is
	// tolerated. A corrupt or truncated optional state message yields a
	// non-EOF decode error (e.g. io.ErrUnexpectedEOF) and must be returned,
	// matching LoadCheckpoint's fail-closed behaviour (validator 8.2).
	var st modelState
	if err := dec.Decode(&st); err != nil {
		if err == io.EOF {
			return nil
		}
		return fmt.Errorf("LoadModel: decode optional state: %w", err)
	}
	st.apply(model)
	return nil
}

// Generate autoregressively samples maxNewTokens tokens continuing from
// startTokens, using the model's own (real, content-dependent) forward pass
// at each step.
func Generate(model *GPT, startTokens []int, maxNewTokens int, temperature float32, topK int) []int {
	tokens := make([]int, len(startTokens))
	copy(tokens, startTokens)

	for i := 0; i < maxNewTokens; i++ {
		context := tokens
		if len(context) > model.config.ContextLen {
			context = context[len(context)-model.config.ContextLen:]
		}

		logits, err := model.Forward(context)
		if err != nil {
			log.Printf("Generate: forward failed: %v", err)
			return tokens
		}

		lastStart := (len(context) - 1) * model.config.VocabSize
		lastLogits := logits[lastStart : lastStart+model.config.VocabSize]

		nextToken := SampleToken(lastLogits, temperature, topK)
		tokens = append(tokens, nextToken)
	}

	return tokens
}

func SampleToken(logits []float32, temperature float32, topK int) int {
	scored := make([]float32, len(logits))
	copy(scored, logits)
	if temperature != 1.0 && temperature > 0 {
		for i := range scored {
			scored[i] /= temperature
		}
	}

	maxLogit := scored[0]
	for _, l := range scored {
		if l > maxLogit {
			maxLogit = l
		}
	}

	expSum := float32(0)
	probs := make([]float32, len(scored))
	for i, l := range scored {
		probs[i] = float32(math.Exp(float64(l - maxLogit)))
		expSum += probs[i]
	}

	for i := range probs {
		probs[i] /= expSum
	}

	if topK > 0 && topK < len(probs) {
		type indexedProb struct {
			idx  int
			prob float32
		}

		indexed := make([]indexedProb, len(probs))
		for i, p := range probs {
			indexed[i] = indexedProb{i, p}
		}

		sort.Slice(indexed, func(i, j int) bool {
			return indexed[i].prob > indexed[j].prob
		})

		for i := topK; i < len(indexed); i++ {
			probs[indexed[i].idx] = 0
		}

		sum := float32(0)
		for _, p := range probs {
			sum += p
		}
		for i := range probs {
			probs[i] /= sum
		}
	}

	r := rand.Float32()
	cumulative := float32(0)
	for i, p := range probs {
		cumulative += p
		if r < cumulative {
			return i
		}
	}

	return len(probs) - 1
}

// (tokenizer types moved to pkg/hands/tokenizer; see pkg/hands/tokenizer)

// RunGorgoniteProtocol builds and runs a quick validation of the Gorgonite graph.
func RunGorgoniteProtocol(cfg *Config) error {
	model := NewGPT(cfg)
	if cfg == nil {
		cfg = model.config
	}
	dummy := make([]int, minInt(cfg.ContextLen, 8))
	for i := range dummy {
		dummy[i] = i % cfg.VocabSize
	}
	logits, err := model.Forward(dummy)
	if err != nil {
		return fmt.Errorf("forward pass failed: %w", err)
	}
	log.Printf("RunGorgoniteProtocol OK — logits len: %d (want %d)", len(logits), len(dummy)*cfg.VocabSize)
	return nil
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}

// CreateDummyDataset generates a random dataset for testing.
func CreateDummyDataset(numSamples, vocabSize, contextLen int) *Dataset {
	dataset := &Dataset{
		inputs:  make([][]int, numSamples),
		targets: make([][]int, numSamples),
	}

	for i := 0; i < numSamples; i++ {
		input := make([]int, contextLen)
		target := make([]int, contextLen)
		for j := 0; j < contextLen; j++ {
			input[j] = rand.Intn(vocabSize)
			if j < contextLen-1 {
				target[j] = input[j+1]
			} else {
				target[j] = rand.Intn(vocabSize)
			}
		}
		dataset.inputs[i] = input
		dataset.targets[i] = target
	}

	return dataset
}

// RunPretraining runs one epoch of pretraining on a dummy dataset for smoke-testing.
func RunPretraining(cfg *Config) error {
	if cfg == nil {
		cfg = DefaultConfig()
		cfg.VocabSize = 50257
		cfg.EmbedDim = 256
		cfg.NumHeads = 8
		cfg.NumLayers = 4
		cfg.ContextLen = 32
		cfg.FFNHiddenDim = 256
	}
	model := NewGPT(cfg)
	dataset := CreateDummyDataset(10, cfg.VocabSize, cfg.ContextLen)
	trainCfg := TrainConfig{
		LearningRate: 3e-4,
		NumEpochs:    1,
		BatchSize:    1,
		GradientClip: 1.0,
		SaveFreq:     5,
	}
	return TrainModel(model, dataset, trainCfg)
}

// Config returns the architecture the model was built with.
func (g *GPT) Config() *Config { return g.config }

// VocabSize reports the model's vocabulary size (never reaches into unexported fields).
func (g *GPT) VocabSize() int { return g.config.VocabSize }

// NamedParams returns every learnable tensor with a stable name, in a fixed order.
func (g *GPT) NamedParams() ([]string, []*tensor.Dense) { return g.namedParams() }

// ---- TG0-G1: sparse embedding gather + sparse update, last-position logits ----
//
// These paths are opt-in. buildGraph, Forward, TrainStep and crossEntropyLoss
// are left unchanged, so the fixed-seed golden-logits fixture still describes
// the default forward pass. TrainModel reaches this path only when the caller
// sets TrainConfig.SparseEmbedding.
//
// The default embedding lookup is one-hot(tokenIDs) [seqLen, VocabSize] x
// embeddings [VocabSize, EmbedDim] (see buildGraph). That matmul costs
// O(seqLen*VocabSize*EmbedDim) and produces a dense gradient over every
// vocabulary row, although only the rows for tokens present can receive a
// nonzero gradient. G1 replaces it, on the sparse path, with a gather of just
// those rows plus a scatter that writes the resulting deltas back only to
// those rows.
//
// The last-position path multiplies the hidden state by a [1, seqLen]
// selection matrix before the output projection, so when only one prediction
// is needed only one row of logits is materialised instead of
// [seqLen, VocabSize].

// embeddingRow maps a token ID into [0, VocabSize). It matches the index
// arithmetic of buildGraph's one-hot matrix exactly (including negatives).
func (gpt *GPT) embeddingRow(tok int) int {
	idx := tok % gpt.config.VocabSize
	if idx < 0 {
		idx += gpt.config.VocabSize
	}
	return idx
}

// SparseEmbeddingGather returns the [seqLen, EmbedDim] embedding rows for
// tokenIDs, flattened row-major. This is the gather: only rows for tokens
// that appear are read, with no [seqLen, VocabSize] one-hot matrix and no
// dense embedding matmul. Repeated tokens get repeated rows.
func (gpt *GPT) SparseEmbeddingGather(tokenIDs []int) ([]float32, error) {
	if len(tokenIDs) == 0 {
		return nil, fmt.Errorf("SparseEmbeddingGather: empty token sequence")
	}
	dim := gpt.config.EmbedDim
	src, ok := gpt.embeddings.Data().([]float32)
	if !ok {
		return nil, fmt.Errorf("SparseEmbeddingGather: unexpected embeddings value type %T", gpt.embeddings.Data())
	}
	if len(src) < gpt.config.VocabSize*dim {
		return nil, fmt.Errorf("SparseEmbeddingGather: embeddings too small (%d) for vocab %d x %d", len(src), gpt.config.VocabSize, dim)
	}
	out := make([]float32, len(tokenIDs)*dim)
	for i, tok := range tokenIDs {
		row := gpt.embeddingRow(tok)
		copy(out[i*dim:(i+1)*dim], src[row*dim:(row+1)*dim])
	}
	return out, nil
}

// applySparseEmbeddingUpdate scatters the per-position deltas (after-before)
// back into gpt.embeddings, and only into rows whose token appears in
// tokenIDs. Deltas from repeated positions of the same token are summed,
// which is what the dense one-hot matmul's gradient produces. Rows for tokens
// that never appear are left byte-identical.
func (gpt *GPT) applySparseEmbeddingUpdate(tokenIDs []int, before, after []float32) error {
	dim := gpt.config.EmbedDim
	if len(before) != len(tokenIDs)*dim || len(after) != len(tokenIDs)*dim {
		return fmt.Errorf("applySparseEmbeddingUpdate: %d/%d values for %d tokens x %d dims", len(before), len(after), len(tokenIDs), dim)
	}
	dst, ok := gpt.embeddings.Data().([]float32)
	if !ok {
		return fmt.Errorf("applySparseEmbeddingUpdate: unexpected embeddings value type %T", gpt.embeddings.Data())
	}
	if len(dst) < gpt.config.VocabSize*dim {
		return fmt.Errorf("applySparseEmbeddingUpdate: embeddings too small (%d) for vocab %d x %d", len(dst), gpt.config.VocabSize, dim)
	}
	for i, tok := range tokenIDs {
		row := gpt.embeddingRow(tok)
		for d := 0; d < dim; d++ {
			// before[i] is the pre-step embedding row, so adding the delta
			// reproduces after[i] for a first occurrence and accumulates
			// correctly for duplicates.
			dst[row*dim+d] += after[i*dim+d] - before[i*dim+d]
		}
	}
	return nil
}

// sparseGraph is what buildSparseGraph returns. gathered is the
// embedding-row node; its gradient is scattered back into gpt.embeddings.
// otherNodes/otherTensors are the remaining learnable parameters, parallel
// to each other and in namedParams() order minus the "embeddings" entry.
// gatheredBefore is a pristine copy of the gathered rows taken before the
// solver step (the node's own tensor backing is mutated by the solver).
type sparseGraph struct {
	graph          *gorgonia.ExprGraph
	gathered       *gorgonia.Node
	gatheredBefore []float32
	otherNodes     []*gorgonia.Node
	otherTensors   []*tensor.Dense
	logits         *gorgonia.Node
	loss           *gorgonia.Node
}

func (b *sparseGraph) gradNodes() []*gorgonia.Node {
	nodes := make([]*gorgonia.Node, 0, 1+len(b.otherNodes))
	nodes = append(nodes, b.gathered)
	nodes = append(nodes, b.otherNodes...)
	return nodes
}

// buildSparseGraph builds the same transformer stack as buildGraph, but its
// input is a gathered embedding node instead of the one-hot matmul. When
// lastPositionOnly is set, only the final hidden row is projected to logits.
// The op sequence after the embedding input is deliberately identical to
// buildGraph so the sparse and dense paths agree numerically.
func (gpt *GPT) buildSparseGraph(tokenIDs []int, targetIDs []int, lastPositionOnly bool) (*sparseGraph, error) {
	if len(tokenIDs) == 0 {
		return nil, fmt.Errorf("buildSparseGraph: empty token sequence")
	}
	cfg := gpt.config
	seqLen := len(tokenIDs)
	g := gorgonia.NewGraph()

	names, values := gpt.namedParams()
	build := &sparseGraph{graph: g}
	byName := make(map[string]*gorgonia.Node, len(values))
	for i := 1; i < len(values); i++ {
		n := gorgonia.NewMatrix(g, tensor.Float32,
			gorgonia.WithShape(values[i].Shape()...),
			gorgonia.WithName(names[i]),
			gorgonia.WithValue(values[i]),
		)
		build.otherNodes = append(build.otherNodes, n)
		build.otherTensors = append(build.otherTensors, values[i])
		byName[names[i]] = n
	}

	gathered, err := gpt.SparseEmbeddingGather(tokenIDs)
	if err != nil {
		return nil, err
	}
	build.gatheredBefore = append([]float32(nil), gathered...)
	build.gathered = gorgonia.NewMatrix(g, tensor.Float32,
		gorgonia.WithShape(seqLen, cfg.EmbedDim),
		gorgonia.WithName("sparse_embedding_gather"),
		gorgonia.WithValue(tensor.New(tensor.WithBacking(gathered), tensor.WithShape(seqLen, cfg.EmbedDim))),
	)
	x := build.gathered

	posEnc := sinusoidalPositionalEncoding(g, seqLen, cfg.EmbedDim)
	x, err = gorgonia.Add(x, posEnc)
	if err != nil {
		return nil, fmt.Errorf("add positional encoding: %w", err)
	}

	decay := foxDecayMatrix(g, seqLen, cfg.DecayAlpha)
	headDim := cfg.EmbedDim / cfg.NumHeads
	for l, lp := range gpt.layers {
		attnOut, aerr := foxMultiHeadAttention(g, x, decay, lp, l, byName, cfg.NumHeads, headDim)
		if aerr != nil {
			return nil, fmt.Errorf("layer %d attention: %w", l, aerr)
		}
		x, err = gorgonia.Add(x, attnOut)
		if err != nil {
			return nil, fmt.Errorf("layer %d attention residual: %w", l, err)
		}
		ffOut, ferr := feedForward(x, byName[fmt.Sprintf("layer%d.w1", l)], byName[fmt.Sprintf("layer%d.w2", l)])
		if ferr != nil {
			return nil, fmt.Errorf("layer %d feedforward: %w", l, ferr)
		}
		x, err = gorgonia.Add(x, ffOut)
		if err != nil {
			return nil, fmt.Errorf("layer %d feedforward residual: %w", l, err)
		}
	}

	var logits *gorgonia.Node
	if lastPositionOnly {
		// [1, seqLen] selection matrix: only the final hidden row reaches the
		// output projection, so logits are [1, VocabSize], not [seqLen, VocabSize].
		sel := make([]float32, seqLen)
		sel[seqLen-1] = 1
		selNode := gorgonia.NewConstant(
			tensor.New(tensor.WithBacking(sel), tensor.WithShape(1, seqLen)),
			gorgonia.WithName("last_position_select"),
		)
		lastHidden, merr := gorgonia.Mul(selNode, x)
		if merr != nil {
			return nil, fmt.Errorf("last-position gather: %w", merr)
		}
		logits, err = gorgonia.Mul(lastHidden, byName["output_projection"])
		if err != nil {
			return nil, fmt.Errorf("last-position output projection: %w", err)
		}
	} else {
		logits, err = gorgonia.Mul(x, byName["output_projection"])
		if err != nil {
			return nil, fmt.Errorf("output projection: %w", err)
		}
	}
	build.logits = logits

	if targetIDs != nil {
		want := seqLen
		if lastPositionOnly {
			want = 1
		}
		if len(targetIDs) != want {
			return nil, fmt.Errorf("buildSparseGraph: %d targets for %d positions (want %d)", len(targetIDs), seqLen, want)
		}
		loss, cerr := crossEntropyLoss(g, logits, targetIDs, cfg.VocabSize)
		if cerr != nil {
			return nil, fmt.Errorf("cross entropy loss: %w", cerr)
		}
		build.loss = loss
	}
	return build, nil
}

// runSparseStep runs forward+backward+SGD for a sparse graph, then scatters
// the gathered embedding deltas and copies the other parameter values back
// into gpt's persisted tensors, exactly as TrainStep does.
func (gpt *GPT) runSparseStep(build *sparseGraph, tokenIDs []int, learningRate float32) (float32, error) {
	if build.loss == nil {
		return 0, fmt.Errorf("runSparseStep: no target IDs given")
	}
	gradNodes := build.gradNodes()
	if _, err := gorgonia.Grad(build.loss, gradNodes...); err != nil {
		return 0, fmt.Errorf("gradient computation: %w", err)
	}

	vm := gorgonia.NewTapeMachine(build.graph, gorgonia.BindDualValues())
	defer vm.Close()
	if err := vm.RunAll(); err != nil {
		return 0, fmt.Errorf("forward+backward VM run: %w", err)
	}
	lossVal, ok := build.loss.Value().Data().(float32)
	if !ok {
		return 0, fmt.Errorf("unexpected loss value type")
	}
	if math.IsNaN(float64(lossVal)) || math.IsInf(float64(lossVal), 0) {
		return 0, fmt.Errorf("non-finite loss: %v", lossVal)
	}

	solver := gorgonia.NewVanillaSolver(gorgonia.WithLearnRate(float64(learningRate)), gorgonia.WithClip(1.0))
	if err := solver.Step(gorgonia.NodesToValueGrads(gradNodes)); err != nil {
		return 0, fmt.Errorf("solver step: %w", err)
	}

	updated, ok := build.gathered.Value().Data().([]float32)
	if !ok {
		return 0, fmt.Errorf("unexpected gathered value type after step %T", build.gathered.Value().Data())
	}
	if err := gpt.applySparseEmbeddingUpdate(tokenIDs, build.gatheredBefore, updated); err != nil {
		return 0, err
	}
	for i, node := range build.otherNodes {
		data, ok := node.Value().Data().([]float32)
		if !ok {
			return 0, fmt.Errorf("param %d: unexpected value type after step", i)
		}
		copy(build.otherTensors[i].Data().([]float32), data)
	}
	return lossVal, nil
}

// TrainStepSparse is the G1 training path: same transformer stack and loss as
// TrainStep, but the embedding lookup is a gather and the embedding update is
// scattered only to rows for tokens present in tokenIDs. Rows for absent
// vocabulary entries are never touched.
func (gpt *GPT) TrainStepSparse(tokenIDs, targetIDs []int, learningRate float32) (float32, error) {
	build, err := gpt.buildSparseGraph(tokenIDs, targetIDs, false)
	if err != nil {
		return 0, err
	}
	return gpt.runSparseStep(build, tokenIDs, learningRate)
}

// TrainStepLastPosition trains a single next-token target with only the last
// position's logits (G1 "last-position-only logits where only one is needed").
func (gpt *GPT) TrainStepLastPosition(tokenIDs []int, targetID int, learningRate float32) (float32, error) {
	build, err := gpt.buildSparseGraph(tokenIDs, []int{targetID}, true)
	if err != nil {
		return 0, err
	}
	return gpt.runSparseStep(build, tokenIDs, learningRate)
}

// ForwardLastPosition returns only the last position's [1, VocabSize] logits.
// It is the inference counterpart of TrainStepLastPosition and never builds
// the full [seqLen, VocabSize] projection.
func (gpt *GPT) ForwardLastPosition(tokenIDs []int) ([]float32, error) {
	build, err := gpt.buildSparseGraph(tokenIDs, nil, true)
	if err != nil {
		return nil, err
	}
	vm := gorgonia.NewTapeMachine(build.graph)
	defer vm.Close()
	if err := vm.RunAll(); err != nil {
		return nil, fmt.Errorf("forward VM run: %w", err)
	}
	data, ok := build.logits.Value().Data().([]float32)
	if !ok {
		return nil, fmt.Errorf("unexpected logits value type %T", build.logits.Value().Data())
	}
	return data, nil
}
