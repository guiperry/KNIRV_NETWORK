package heartexam

import (
	"errors"
	"fmt"
	"testing"
)

func synthItems(stage Stage, n int) []Item {
	out := make([]Item, n)
	for i := 0; i < n; i++ {
		out[i] = Item{
			ID:     ItemID(fmt.Sprintf("item-%04d", i)),
			Stage:  stage,
			Family: "default",
			Input:  fmt.Sprintf("synthetic inquiry number %d about the stage", i),
			Expected: Answer{
				"category": "alpha",
				"score":    float64(i % 10),
				"flag":     true,
			},
			Specs: []FieldSpec{
				{Name: "category", Kind: KindEnum, Allowed: []string{"alpha", "beta", "gamma"}, Required: true},
				{Name: "score", Kind: KindNumber, Tolerance: 0.001, Required: true},
				{Name: "flag", Kind: KindExact, Required: true},
			},
		}
	}
	return out
}

func emptyChecker() *ContaminationChecker {
	return NewContaminationChecker(0, 0)
}

func TestSealedSubsetAtLeast200(t *testing.T) {
	a := NewExamAuthor(nil, emptyChecker())
	exam, err := a.BuildFromItems(Stage("heart.wasm.rule"), synthItems(Stage("heart.wasm.rule"), 250))
	if err != nil {
		t.Fatalf("BuildFromItems: %v", err)
	}
	if !exam.Sealed {
		t.Fatal("exam must be sealed")
	}
	if len(exam.Items) < DefaultMinSubset {
		t.Fatalf("sealed subset must be >= %d, got %d", DefaultMinSubset, len(exam.Items))
	}
	if exam.Version == "" {
		t.Fatal("exam version must be a content hash")
	}
}

func TestInsufficientItemsRejected(t *testing.T) {
	a := NewExamAuthor(nil, emptyChecker())
	_, err := a.BuildFromItems(Stage("heart.wasm.rule"), synthItems(Stage("heart.wasm.rule"), 5))
	if !errors.Is(err, ErrInsufficientItems) {
		t.Fatalf("want ErrInsufficientItems, got %v", err)
	}
}

func TestNewExamVersionPerAttempt(t *testing.T) {
	stage := Stage("heart.wasm.rule")
	a := NewExamAuthor(nil, emptyChecker())
	first, err := a.BuildFromItems(stage, synthItems(stage, 210))
	if err != nil {
		t.Fatalf("first build: %v", err)
	}
	second, err := a.BuildFromItems(stage, synthItems(stage, 210))
	if err != nil {
		t.Fatalf("second build: %v", err)
	}
	if first.Version == second.Version {
		t.Fatal("each promotion attempt must use a new exam version")
	}
	if second.Attempt <= first.Attempt {
		t.Fatal("attempt counter must increase")
	}
}

func TestVettingDropsContaminatedAndInvalid(t *testing.T) {
	stage := Stage("heart.wasm.rule")
	checker := NewContaminationChecker(3, 0.8)
	training := "the quick brown fox jumps over the lazy dog"
	checker.AddTrainingRecord("rec1", training)

	clean := synthItems(stage, 1)[0]
	leaked := clean
	leaked.ID = "leaked"
	leaked.Input = training
	invalid := clean
	invalid.ID = "invalid"
	invalid.Expected = Answer{"category": "not-in-enum", "score": 1.0, "flag": true}

	vr := Vet([]Item{clean, leaked, invalid}, checker)
	if len(vr.Kept) != 1 || vr.Kept[0].ID != clean.ID {
		t.Fatalf("only the clean item should survive, kept=%d", len(vr.Kept))
	}
	if len(vr.Dropped) != 2 {
		t.Fatalf("want 2 dropped, got %d", len(vr.Dropped))
	}
}

func TestQwenGeneratorIsGated(t *testing.T) {
	a := NewExamAuthor(QwenItemGenerator{}, emptyChecker())
	if _, err := a.Build(Stage("heart.wasm.rule"), 10); !errors.Is(err, ErrGPUGated) {
		t.Fatalf("want ErrGPUGated, got %v", err)
	}
}

func TestContentHashDeterministic(t *testing.T) {
	stage := Stage("heart.wasm.rule")
	items := synthItems(stage, 3)
	h1 := contentHash(stage, 1, items)
	h2 := contentHash(stage, 1, items)
	if h1 != h2 {
		t.Fatal("contentHash must be deterministic")
	}
	if h1 == contentHash(stage, 2, items) {
		t.Fatal("attempt nonce must change the version")
	}
}

func TestValidateItemRejectsEmptyInput(t *testing.T) {
	stage := Stage("heart.wasm.rule")
	base := synthItems(stage, 1)[0]
	for _, tc := range []struct {
		name   string
		input  string
		reject bool
	}{
		{"empty", "", true},
		{"whitespace", "   ", true},
		{"valid", "a genuine inquiry about the stage", false},
	} {
		it := base
		it.Input = tc.input
		err := validateItem(it)
		if tc.reject && err == nil {
			t.Fatalf("%s: validateItem must reject empty Input", tc.name)
		}
		if !tc.reject && err != nil {
			t.Fatalf("%s: validateItem must accept non-empty Input, got %v", tc.name, err)
		}
	}
	// End-to-end: Vet must not keep an empty-Input item (it would otherwise
	// slip past R-5 because Check("") has no n-grams and reports clean).
	empty := base
	empty.ID = "empty-input"
	empty.Input = ""
	vr := Vet([]Item{empty}, emptyChecker())
	if len(vr.Kept) != 0 || len(vr.Dropped) != 1 {
		t.Fatalf("empty-Input item must be dropped, kept=%d dropped=%d", len(vr.Kept), len(vr.Dropped))
	}
}
