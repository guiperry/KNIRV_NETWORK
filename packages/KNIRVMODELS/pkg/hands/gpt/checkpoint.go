package gpt

import (
	"encoding/gob"
	"fmt"
	"os"
	"path/filepath"
)

// ---- TG0-G4: real batching + step-level checkpoints with a data cursor ----
//
// GPU-free, dependency-free training-progress machinery layered on the
// existing TrainStep / namedParams / SaveModel / LoadModel primitives. The
// numeric forward+backward kernel is unchanged: a mini-batch is trained by
// averaging the per-example gradients (obtained by reusing TrainStep as a
// gradient oracle) into ONE update. The cursor, checkpoint format and
// trained/progress restore are pure Go and need no gorgonia VM, so their
// resume behaviour is deterministic and unit-testable without a model run.

// DataCursor is a deterministic, serializable position in the training data.
// Start indexes the first example of the NEXT mini-batch to train. Persisting
// a cursor in each step-level checkpoint is what makes a resumed run
// reproduce the exact next batch (three_layer_inference.md:671).
type DataCursor struct {
	Epoch       int
	Start       int
	Step        int
	BatchSize   int
	NumExamples int
	NumEpochs   int
}

// Batch is one real mini-batch: the half-open example range [Start, End)
// within Epoch, carrying the 0-based step (batch) index.
type Batch struct {
	Epoch int
	Step  int
	Start int
	End   int
}

// NextBatch returns the next mini-batch from the cursor. It is pure: given
// the same cursor it always returns the same batch, which is the property
// that makes resume reproducible.
func (c DataCursor) NextBatch() (Batch, bool) {
	if c.BatchSize <= 0 || c.NumExamples <= 0 || c.NumEpochs <= 0 {
		return Batch{}, false
	}
	if c.Epoch >= c.NumEpochs || c.Start >= c.NumExamples {
		return Batch{}, false
	}
	end := c.Start + c.BatchSize
	if end > c.NumExamples {
		end = c.NumExamples
	}
	return Batch{Epoch: c.Epoch, Step: c.Step, Start: c.Start, End: end}, true
}

// Advanced returns the cursor pointing at the batch AFTER b. Reaching the
// end of the examples rolls over to the next epoch.
func (c DataCursor) Advanced(b Batch) DataCursor {
	next := DataCursor{
		Epoch:       c.Epoch,
		Start:       b.End,
		Step:        c.Step + 1,
		BatchSize:   c.BatchSize,
		NumExamples: c.NumExamples,
		NumEpochs:   c.NumEpochs,
	}
	if next.Start >= next.NumExamples {
		next.Start = 0
		next.Epoch++
	}
	return next
}

// WalkBatches iterates batches from c in deterministic order. visit receives
// the current batch and the cursor that points at the NEXT batch (the cursor a
// step-level checkpoint taken after this batch would persist). Returning false
// stops the walk after that batch; the returned cursor is that next-batch
// cursor, or the exhausted cursor if the walk ran to completion.
func WalkBatches(c DataCursor, visit func(Batch, DataCursor) bool) DataCursor {
	for {
		b, ok := c.NextBatch()
		if !ok {
			return c
		}
		next := c.Advanced(b)
		if !visit(b, next) {
			return next
		}
		c = next
	}
}

// PlanBatches returns the full, uninterrupted batch plan from c. It is the
// reference against which a resumed run's remaining batches are compared.
func PlanBatches(c DataCursor) []Batch {
	var out []Batch
	WalkBatches(c, func(b Batch, _ DataCursor) bool {
		out = append(out, b)
		return true
	})
	return out
}

// snapshotParams serialises every learnable tensor, in namedParams() order.
func snapshotParams(model *GPT) []savedParam {
	names, values := model.namedParams()
	saved := make([]savedParam, len(names))
	for i, name := range names {
		saved[i] = savedParam{
			Name:  name,
			Shape: values[i].Shape(),
			Data:  values[i].Data().([]float32),
		}
	}
	return saved
}

// restoreParams copies saved tensors back by name (the params-only behaviour
// of the original LoadModel).
func restoreParams(model *GPT, saved []savedParam) error {
	byName := make(map[string][]float32, len(saved))
	for _, sp := range saved {
		byName[sp.Name] = sp.Data
	}
	names, values := model.namedParams()
	for i, name := range names {
		data, ok := byName[name]
		if !ok {
			continue
		}
		dst, ok := values[i].Data().([]float32)
		if !ok || len(dst) != len(data) {
			return fmt.Errorf("restoreParams: param %q shape mismatch", name)
		}
		copy(dst, data)
	}
	return nil
}

// AdamWSnapshot is the gob-safe snapshot of TG0-G2's AdamW optimiser state.
// It depends on G2: checkpoint.go does not compile unless rmsadamw.go (G2)
// is applied first, which is the intended stack (G1 -> G2 -> G4).
type AdamWSnapshot struct {
	Beta1       float64
	Beta2       float64
	Eps         float64
	WeightDecay float64
	M           []float64
	V           []float64
	T           int
}

func snapshotAdamW(o *AdamW) *AdamWSnapshot {
	if o == nil {
		return nil
	}
	return &AdamWSnapshot{
		Beta1:       o.Beta1,
		Beta2:       o.Beta2,
		Eps:         o.Eps,
		WeightDecay: o.WeightDecay,
		M:           append([]float64(nil), o.M...),
		V:           append([]float64(nil), o.V...),
		T:           o.T,
	}
}

func (s AdamWSnapshot) restoreAdamW(o *AdamW) {
	if o == nil {
		return
	}
	o.Beta1, o.Beta2, o.Eps, o.WeightDecay = s.Beta1, s.Beta2, s.Eps, s.WeightDecay
	o.M = append([]float64(nil), s.M...)
	o.V = append([]float64(nil), s.V...)
	o.T = s.T
}

// modelState is the optional second gob value written after the params. It is
// a superset of the old params-only format, so pre-G4 checkpoints (which have
// no second message) remain loadable.
type modelState struct {
	Trained      bool
	Progress     float64
	HasCursor    bool
	Cursor       DataCursor
	HasOptimizer bool
	Optimizer    AdamWSnapshot
}

func captureState(model *GPT, cursor *DataCursor, opt *AdamW) modelState {
	st := modelState{Trained: model.IsReady(), Progress: model.Progress()}
	if cursor != nil {
		st.HasCursor = true
		st.Cursor = *cursor
	}
	if snap := snapshotAdamW(opt); snap != nil {
		st.HasOptimizer = true
		st.Optimizer = *snap
	}
	return st
}

func (s modelState) apply(model *GPT) {
	model.SetTrained(s.Trained)
	model.SetProgress(s.Progress)
}

// SaveCheckpoint writes a STEP-level checkpoint: params + trained/progress +
// the data cursor + optional G2 optimiser state. The cursor points at the next
// batch to train, so loading it reproduces that batch exactly.
func SaveCheckpoint(model *GPT, filepath string, cursor DataCursor, opt *AdamW) error {
	file, err := os.Create(filepath)
	if err != nil {
		return err
	}
	defer file.Close()
	enc := gob.NewEncoder(file)
	if err := enc.Encode(snapshotParams(model)); err != nil {
		return err
	}
	return enc.Encode(captureState(model, &cursor, opt))
}

// LoadCheckpoint restores params + trained/progress + optional optimiser
// state and returns the persisted data cursor (zero cursor if the checkpoint
// had none).
func LoadCheckpoint(model *GPT, filepath string, opt *AdamW) (DataCursor, error) {
	file, err := os.Open(filepath)
	if err != nil {
		return DataCursor{}, err
	}
	defer file.Close()
	dec := gob.NewDecoder(file)
	var saved []savedParam
	if err := dec.Decode(&saved); err != nil {
		return DataCursor{}, err
	}
	if err := restoreParams(model, saved); err != nil {
		return DataCursor{}, err
	}
	var st modelState
	if err := dec.Decode(&st); err != nil {
		return DataCursor{}, err
	}
	st.apply(model)
	if opt != nil && st.HasOptimizer {
		st.Optimizer.restoreAdamW(opt)
	}
	if !st.HasCursor {
		return DataCursor{}, nil
	}
	return st.Cursor, nil
}

func (gpt *GPT) paramSnapshot() [][]float32 {
	_, values := gpt.namedParams()
	out := make([][]float32, len(values))
	for i, v := range values {
		out[i] = append([]float32(nil), v.Data().([]float32)...)
	}
	return out
}

func (gpt *GPT) paramRestore(snap [][]float32) {
	_, values := gpt.namedParams()
	for i, v := range values {
		if i < len(snap) {
			copy(v.Data().([]float32), snap[i])
		}
	}
}

// trainMiniBatch performs REAL mini-batched gradient averaging: it obtains
// each example's gradient by reusing TrainStep as a gradient oracle (a single
// lr=1 SGD step is exactly -clipped_grad), averages those gradients, and
// applies ONE update. This is genuinely one optimiser step per batch rather
// than one step per example. When opt is non-nil the averaged gradient is
// applied with TG0-G2's AdamW instead of plain SGD (TG0-G4 r2, validator
// 8.1), so the optimiser state in step checkpoints is live data.
func (gpt *GPT) trainMiniBatch(inputs, targets [][]int, start, end int, lr float32, opt *AdamW) (float32, error) {
	if end <= start {
		return 0, fmt.Errorf("trainMiniBatch: empty batch [%d,%d)", start, end)
	}
	before := gpt.paramSnapshot()
	deltas := make([][]float32, len(before))
	for i := range deltas {
		deltas[i] = make([]float32, len(before[i]))
	}
	var totalLoss float64
	for e := start; e < end; e++ {
		gpt.paramRestore(before)
		loss, err := gpt.TrainStep(inputs[e], targets[e], 1.0)
		if err != nil {
			gpt.paramRestore(before)
			return 0, fmt.Errorf("trainMiniBatch example %d: %w", e, err)
		}
		totalLoss += float64(loss)
		_, values := gpt.namedParams()
		for p, v := range values {
			cur := v.Data().([]float32)
			for k := range cur {
				deltas[p][k] += cur[k] - before[p][k]
			}
		}
	}
	gpt.paramRestore(before)
	n := end - start
	inv := float32(1.0 / float64(n))
	meanLoss := float32(totalLoss / float64(n))
	if opt == nil {
		// Default SGD path, byte-identical to TG0-G4 v1.
		_, values := gpt.namedParams()
		for p, v := range values {
			dst := v.Data().([]float32)
			for k := range dst {
				dst[k] = before[p][k] + lr*inv*deltas[p][k]
			}
		}
		return meanLoss, nil
	}
	// TG0-G4 r2: wire opts.Adam into the update so the optimiser is used in
	// the training path (validator 8.1).
	if err := gpt.applyAdamW(before, deltas, inv, float64(lr), opt); err != nil {
		return 0, err
	}
	return meanLoss, nil
}

// applyAdamW applies the averaged mini-batch gradient with TG0-G2's AdamW.
// The learnable tensors are flattened into one float64 vector (namedParams()
// order) because AdamW is a float64 kernel; after Step the updated values are
// scattered back into the persisted float32 tensors. The gradient oracle
// stores delta = -grad, so the averaged gradient is grad = -(1/n)*delta.
// opt's M/V/T advance once per batch, making the optimiser snapshot in
// SaveCheckpoint meaningful (validator 8.1).
func (gpt *GPT) applyAdamW(before, deltas [][]float32, inv float32, lr float64, opt *AdamW) error {
	total := 0
	for _, p := range before {
		total += len(p)
	}
	params := make([]float64, total)
	grads := make([]float64, total)
	idx := 0
	for p := range before {
		for k := range before[p] {
			params[idx] = float64(before[p][k])
			grads[idx] = -float64(inv) * float64(deltas[p][k])
			idx++
		}
	}
	// AdamW.Step requires M/V sized to the parameter vector. A fresh AdamW (or
	// one restored for a differently sized model) is resized; correctly sized
	// state, including state restored by LoadCheckpoint, is left intact so
	// T/M/V continue across a step-level resume.
	if len(opt.M) != total || len(opt.V) != total {
		opt.M = make([]float64, total)
		opt.V = make([]float64, total)
		opt.T = 0
	}
	if err := opt.Step(params, grads, lr); err != nil {
		return fmt.Errorf("applyAdamW: %w", err)
	}
	_, values := gpt.namedParams()
	idx = 0
	for _, v := range values {
		dst := v.Data().([]float32)
		for k := range dst {
			dst[k] = float32(params[idx])
			idx++
		}
	}
	return nil
}

// ResumableOptions configures TrainModelResumable. Step-level checkpoints are
// written every CheckpointEvery batches (which can be mid-epoch) as
// checkpoint_step_N.bin into CheckpointDir.
type ResumableOptions struct {
	CheckpointDir   string
	CheckpointEvery int
	ResumeFrom      string
	Adam            *AdamW
}

// TrainModelResumable is the G4 training entry point: real mini-batches, a
// persisted data cursor, step-level checkpoints, and resume. On resume it
// restores params/trained/progress/optimiser via LoadCheckpoint and continues
// from the saved cursor, so the first batch after resume is exactly the batch
// that would have trained next in an uninterrupted run.
func TrainModelResumable(model *GPT, dataset *Dataset, cfg TrainConfig, opts ResumableOptions) error {
	if dataset == nil || len(dataset.inputs) == 0 {
		return fmt.Errorf("TrainModelResumable: empty dataset")
	}
	// TG0-G4 TrainConfig wiring: when the caller did not set explicit
	// ResumableOptions, fall back to the config's step-level cadence/resume.
	if opts.CheckpointEvery <= 0 {
		opts.CheckpointEvery = cfg.StepCheckpointEvery
	}
	if opts.ResumeFrom == "" {
		opts.ResumeFrom = cfg.ResumeCursor
	}
	batchSize := cfg.BatchSize
	if batchSize <= 0 {
		batchSize = 1
	}
	epochs := cfg.NumEpochs
	if epochs <= 0 {
		epochs = 1
	}
	cur := DataCursor{BatchSize: batchSize, NumExamples: len(dataset.inputs), NumEpochs: epochs}
	if opts.ResumeFrom != "" {
		loaded, err := LoadCheckpoint(model, opts.ResumeFrom, opts.Adam)
		if err != nil {
			return fmt.Errorf("TrainModelResumable resume: %w", err)
		}
		loaded.BatchSize = batchSize
		loaded.NumExamples = cur.NumExamples
		loaded.NumEpochs = epochs
		cur = loaded
	}
	every := opts.CheckpointEvery
	if every <= 0 {
		every = 1
	}
	if opts.CheckpointDir != "" {
		if err := os.MkdirAll(opts.CheckpointDir, 0755); err != nil {
			return fmt.Errorf("TrainModelResumable checkpoint dir: %w", err)
		}
	}
	maxSteps := cfg.MaxSteps
	totalBatches := epochs * ((cur.NumExamples + batchSize - 1) / batchSize)
	for {
		b, ok := cur.NextBatch()
		if !ok {
			break
		}
		if maxSteps > 0 && b.Step >= maxSteps {
			break
		}
		// TG0-G4 r2: pass opts.Adam so the optimiser is used in the training
		// path (validator 8.1); nil opts.Adam keeps the original SGD update.
		if _, err := model.trainMiniBatch(dataset.inputs, dataset.targets, b.Start, b.End, float32(cfg.LearningRate), opts.Adam); err != nil {
			return fmt.Errorf("TrainModelResumable batch %d: %w", b.Step, err)
		}
		next := cur.Advanced(b)
		if opts.CheckpointDir != "" && next.Step%every == 0 {
			p := filepath.Join(opts.CheckpointDir, fmt.Sprintf("checkpoint_step_%d.bin", next.Step))
			if err := SaveCheckpoint(model, p, next, opts.Adam); err != nil {
				return fmt.Errorf("TrainModelResumable checkpoint step %d: %w", next.Step, err)
			}
		}
		if totalBatches > 0 {
			model.SetProgress(float64(next.Step) / float64(totalBatches))
		}
		cur = next
	}
	return nil
}
