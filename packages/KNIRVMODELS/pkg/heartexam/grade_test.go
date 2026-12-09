package heartexam

import (
	"errors"
	"testing"
)

func smallExam(stage Stage) *Exam {
	return &Exam{
		Stage:   stage,
		Version: "synthetic-v1",
		Attempt: 1,
		Items:   synthItems(stage, 3),
		Sealed:  true,
	}
}

func perfectResponses(exam *Exam) []Response {
	out := make([]Response, len(exam.Items))
	for i, it := range exam.Items {
		ans := Answer{}
		for k, v := range it.Expected {
			ans[k] = v
		}
		out[i] = Response{
			ItemID:                    it.ID,
			Answer:                    ans,
			SchemaValid:               true,
			Renders:                   true,
			Verifies:                  true,
			Compiles:                  true,
			NoHardConstraintViolation: true,
		}
	}
	return out
}

func TestGradeDeterministic(t *testing.T) {
	exam := smallExam(Stage("heart.wasm.rule"))
	responses := perfectResponses(exam)
	r1, err := Grade(exam, responses)
	if err != nil {
		t.Fatalf("Grade: %v", err)
	}
	r2, err := Grade(exam, responses)
	if err != nil {
		t.Fatalf("Grade: %v", err)
	}
	if CanonicalReport(r1) != CanonicalReport(r2) {
		t.Fatal("grading must be deterministic")
	}
	if r1.Passed != 3 || r1.Accuracy != 1.0 || !r1.Deterministic {
		t.Fatalf("perfect answers must all pass: %+v", r1)
	}
}

func TestGradeStableRegardlessOfResponseOrder(t *testing.T) {
	exam := smallExam(Stage("heart.wasm.rule"))
	responses := perfectResponses(exam)
	reversed := make([]Response, len(responses))
	for i := range responses {
		reversed[i] = responses[len(responses)-1-i]
	}
	a, _ := Grade(exam, responses)
	b, _ := Grade(exam, reversed)
	if CanonicalReport(a) != CanonicalReport(b) {
		t.Fatal("grade must not depend on response order")
	}
}

func TestGradeMissingResponseFails(t *testing.T) {
	exam := smallExam(Stage("heart.wasm.rule"))
	rep, err := Grade(exam, perfectResponses(exam)[:1])
	if err != nil {
		t.Fatalf("Grade: %v", err)
	}
	if rep.Passed != 1 {
		t.Fatalf("only the answered item should pass, got %d", rep.Passed)
	}
	if rep.Total != 3 {
		t.Fatalf("Total must cover all sealed items, got %d", rep.Total)
	}
}

func TestGradeRejectsUnsealed(t *testing.T) {
	if _, err := Grade(&Exam{Sealed: false}, nil); !errors.Is(err, ErrNotSealed) {
		t.Fatalf("want ErrNotSealed, got %v", err)
	}
}

func TestGradeFieldRules(t *testing.T) {
	if gradeField("a", "a", FieldSpec{Kind: KindExact}) != 1 {
		t.Fatal("exact equal must score 1")
	}
	if gradeField("a", "b", FieldSpec{Kind: KindExact}) != 0 {
		t.Fatal("exact mismatch must score 0")
	}
	enum := FieldSpec{Kind: KindEnum, Allowed: []string{"a", "b"}}
	if gradeField("a", "a", enum) != 1 {
		t.Fatal("valid enum equal to expected must score 1")
	}
	if gradeField("a", "z", enum) != 0 {
		t.Fatal("out-of-enum value must score 0")
	}
	num := FieldSpec{Kind: KindNumber, Tolerance: 0.1}
	if gradeField(1.0, 1.05, num) != 1 {
		t.Fatal("within tolerance must score 1")
	}
	if gradeField(1.0, 1.2, num) != 0 {
		t.Fatal("outside tolerance must score 0")
	}
}

func TestOwnerGoldAnchorIsGated(t *testing.T) {
	g := OwnerGoldAnchor{}
	if _, err := g.Count(Stage("heart.wasm.rule"), "default"); !errors.Is(err, ErrOwnerGated) {
		t.Fatalf("Count want ErrOwnerGated, got %v", err)
	}
	if _, err := g.Verified(Stage("heart.wasm.rule"), "default"); !errors.Is(err, ErrOwnerGated) {
		t.Fatalf("Verified want ErrOwnerGated, got %v", err)
	}
}
