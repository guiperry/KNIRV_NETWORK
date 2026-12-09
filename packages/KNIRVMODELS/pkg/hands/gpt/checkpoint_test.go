package gpt

import (
	"encoding/gob"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

// TG0-G4 deterministic tests. All are seed-independent: they exercise the
// pure cursor/checkpoint machinery and the gob state round-trip; none call
// rand.Seed or rely on golden logits. tinyGorgoniteConfig() comes from
// gpt_test.go; NewAdamW comes from rmsadamw.go (TG0-G2), which is the stack
// dependency this unit is authored on.

func g4SameBatch(a, b Batch) bool {
	return a == b
}

// TestLoadModelRestoresTrainedProgressState: SaveModel -> LoadModel must
// restore IsReady()/Progress() as well as the learnable tensors.
func TestLoadModelRestoresTrainedProgressState(t *testing.T) {
	cfg := tinyGorgoniteConfig()
	model := NewGPT(cfg)
	model.SetProgress(0.42)
	model.SetTrained(true)

	path := filepath.Join(t.TempDir(), "model_latest.bin")
	if err := SaveModel(model, path); err != nil {
		t.Fatalf("SaveModel: %v", err)
	}

	loaded := NewGPT(cfg)
	if loaded.IsReady() {
		t.Fatalf("fresh model must not be ready before LoadModel")
	}
	if err := LoadModel(loaded, path); err != nil {
		t.Fatalf("LoadModel: %v", err)
	}
	if !loaded.IsReady() {
		t.Fatalf("IsReady() not restored after LoadModel")
	}
	if math.Abs(loaded.Progress()-0.42) > 1e-9 {
		t.Fatalf("Progress() = %v, want 0.42", loaded.Progress())
	}

	// params still round-trip (pre-G4 behaviour preserved)
	_, want := model.NamedParams()
	_, got := loaded.NamedParams()
	if len(want) != len(got) {
		t.Fatalf("param count mismatch: %d vs %d", len(want), len(got))
	}
	for i := range want {
		w := want[i].Data().([]float32)
		g := got[i].Data().([]float32)
		if len(w) != len(g) {
			t.Fatalf("param %d length mismatch", i)
		}
		for k := range w {
			if w[k] != g[k] {
				t.Fatalf("param %d value %d mismatch after LoadModel", i, k)
			}
		}
	}
}

// TestSaveModelLoadsParamsOnlyCheckpoint verifies backward compatibility: a
// pre-G4 params-only file (single gob value) still loads and does not clobber
// trained/progress state.
func TestSaveModelLoadsParamsOnlyCheckpoint(t *testing.T) {
	cfg := tinyGorgoniteConfig()
	model := NewGPT(cfg)
	path := filepath.Join(t.TempDir(), "old.bin")
	f, err := os.Create(path)
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	names, values := model.namedParams()
	saved := make([]savedParam, len(names))
	for i, n := range names {
		saved[i] = savedParam{Name: n, Shape: values[i].Shape(), Data: values[i].Data().([]float32)}
	}
	if err := gob.NewEncoder(f).Encode(saved); err != nil {
		f.Close()
		t.Fatalf("encode: %v", err)
	}
	f.Close()

	loaded := NewGPT(cfg)
	loaded.SetTrained(true)
	if err := LoadModel(loaded, path); err != nil {
		t.Fatalf("LoadModel (params-only): %v", err)
	}
	if !loaded.IsReady() {
		t.Fatalf("params-only LoadModel must not clear trained state")
	}
}

// TestLoadModelRejectsCorruptStatePayload (TG0-G4 r2 / validator 8.2): a
// params value followed by a corrupt optional-state message must make
// LoadModel fail closed. v1 discarded every second-message decode error, so
// this returned nil; r2 returns any non-EOF error. The clean params-only
// (io.EOF) case is TestSaveModelLoadsParamsOnlyCheckpoint and the valid
// 2-message case is TestLoadModelRestoresTrainedProgressState.
func TestLoadModelRejectsCorruptStatePayload(t *testing.T) {
	cfg := tinyGorgoniteConfig()
	model := NewGPT(cfg)
	path := filepath.Join(t.TempDir(), "corrupt_state.bin")
	f, err := os.Create(path)
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	names, values := model.namedParams()
	saved := make([]savedParam, len(names))
	for i, n := range names {
		saved[i] = savedParam{Name: n, Shape: values[i].Shape(), Data: values[i].Data().([]float32)}
	}
	if err := gob.NewEncoder(f).Encode(saved); err != nil {
		f.Close()
		t.Fatalf("encode params: %v", err)
	}
	// Append a deliberately truncated second gob message: its count prefix
	// announces 32 bytes but only two are present. gob's Decoder returns
	// io.ErrUnexpectedEOF (NOT io.EOF), so LoadModel must now propagate the
	// error instead of treating it as a params-only file.
	if _, err := f.Write([]byte{0x20, 0x01, 0x02}); err != nil {
		f.Close()
		t.Fatalf("write corrupt state: %v", err)
	}
	if err := f.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}

	loaded := NewGPT(cfg)
	if err := LoadModel(loaded, path); err == nil {
		t.Fatalf("LoadModel must fail closed on a corrupt optional state message (validator 8.2)")
	}
}

// TestStepCheckpointResumeReproducesNextBatch: a step-level checkpoint taken
// mid-epoch persists a cursor; loading it and continuing must reproduce the
// exact next batch from the uninterrupted plan.
func TestStepCheckpointResumeReproducesNextBatch(t *testing.T) {
	const (
		N = 7 // examples (sequences)
		B = 2 // batch size
		E = 3 // epochs
	)
	zero := DataCursor{BatchSize: B, NumExamples: N, NumEpochs: E}
	full := PlanBatches(zero)
	if len(full) == 0 {
		t.Fatalf("empty plan")
	}

	const K = 3 // interrupt after 3 batches (mid-epoch-1)
	var trained []Batch
	ck := WalkBatches(zero, func(b Batch, next DataCursor) bool {
		trained = append(trained, b)
		return len(trained) < K
	})
	if len(trained) != K {
		t.Fatalf("interrupted run trained %d batches, want %d", len(trained), K)
	}

	// Persist the step-level checkpoint (params + state + cursor) and reload.
	cfg := tinyGorgoniteConfig()
	model := NewGPT(cfg)
	model.SetProgress(0.25)
	path := filepath.Join(t.TempDir(), "checkpoint_step_3.bin")
	if err := SaveCheckpoint(model, path, ck, nil); err != nil {
		t.Fatalf("SaveCheckpoint: %v", err)
	}
	loaded := NewGPT(cfg)
	resumedCursor, err := LoadCheckpoint(loaded, path, nil)
	if err != nil {
		t.Fatalf("LoadCheckpoint: %v", err)
	}
	if math.Abs(loaded.Progress()-0.25) > 1e-9 {
		t.Fatalf("LoadCheckpoint did not restore progress: %v", loaded.Progress())
	}

	// The very next batch after resume must equal the plan's batch K.
	nextBatch, ok := resumedCursor.NextBatch()
	if !ok {
		t.Fatalf("resumed cursor has no next batch")
	}
	if !g4SameBatch(nextBatch, full[K]) {
		t.Fatalf("resume next batch = %+v, want %+v", nextBatch, full[K])
	}
	resumed := PlanBatches(resumedCursor)
	if !g4SameBatch(resumed[0], full[K]) {
		t.Fatalf("first resumed batch = %+v, want %+v", resumed[0], full[K])
	}
	if len(trained)+len(resumed) != len(full) {
		t.Fatalf("trained(%d)+resumed(%d) != full(%d)", len(trained), len(resumed), len(full))
	}
	for i, b := range resumed {
		if !g4SameBatch(b, full[K+i]) {
			t.Fatalf("resumed batch %d = %+v, want %+v", i, b, full[K+i])
		}
	}
}

// TestStepCheckpointRoundTripsAdamWState exercises the G2 stack: the AdamW
// optimiser state must survive a step-level checkpoint round-trip.
func TestStepCheckpointRoundTripsAdamWState(t *testing.T) {
	cfg := tinyGorgoniteConfig()
	model := NewGPT(cfg)
	opt := NewAdamW(4, 0.9, 0.999, 1e-8, 0.1)
	if err := opt.Step([]float64{1, 2, 3, 4}, []float64{0.1, 0.2, 0.3, 0.4}, 0.01); err != nil {
		t.Fatalf("AdamW.Step: %v", err)
	}
	cur := DataCursor{BatchSize: 2, NumExamples: 6, NumEpochs: 2, Epoch: 1, Start: 2, Step: 5}

	path := filepath.Join(t.TempDir(), "checkpoint_step_5.bin")
	if err := SaveCheckpoint(model, path, cur, opt); err != nil {
		t.Fatalf("SaveCheckpoint: %v", err)
	}
	loaded := NewGPT(cfg)
	opt2 := NewAdamW(4, 0, 0, 0, 0)
	gotCur, err := LoadCheckpoint(loaded, path, opt2)
	if err != nil {
		t.Fatalf("LoadCheckpoint: %v", err)
	}
	if gotCur != cur {
		t.Fatalf("cursor = %+v, want %+v", gotCur, cur)
	}
	if opt2.T != opt.T || !reflect.DeepEqual(opt2.M, opt.M) || !reflect.DeepEqual(opt2.V, opt.V) {
		t.Fatalf("AdamW state not restored: T=%d M=%v V=%v (want T=%d M=%v V=%v)",
			opt2.T, opt2.M, opt2.V, opt.T, opt.M, opt.V)
	}
}
