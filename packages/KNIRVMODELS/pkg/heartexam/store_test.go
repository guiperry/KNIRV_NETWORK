package heartexam

import (
	"errors"
	"testing"
)

func TestMemStoreExamRoundTrip(t *testing.T) {
	stage := Stage("heart.wasm.rule")
	a := NewExamAuthor(nil, emptyChecker())
	exam, err := a.BuildFromItems(stage, synthItems(stage, 210))
	if err != nil {
		t.Fatal(err)
	}
	s := NewMemStore()
	if err := s.SaveExam(exam); err != nil {
		t.Fatal(err)
	}
	got, err := s.LoadExam(exam.Version)
	if err != nil {
		t.Fatal(err)
	}
	if got.Version != exam.Version || !got.Sealed || len(got.Items) != len(exam.Items) || got.Attempt != exam.Attempt {
		t.Fatalf("round-trip mismatch: %+v", got)
	}
}

func TestMemStoreReturnsCopy(t *testing.T) {
	stage := Stage("heart.wasm.rule")
	s := NewMemStore()
	e := &Exam{Stage: stage, Version: "v1", Sealed: true, Items: synthItems(stage, 2)}
	if err := s.SaveExam(e); err != nil {
		t.Fatal(err)
	}
	got, err := s.LoadExam("v1")
	if err != nil {
		t.Fatal(err)
	}
	got.Items[0].ID = "mutated"
	again, _ := s.LoadExam("v1")
	if again.Items[0].ID == "mutated" {
		t.Fatal("LoadExam must return a copy, not shared backing storage")
	}
}

func TestStoreRejectsUnsealedAndBadVersion(t *testing.T) {
	s := NewMemStore()
	if err := s.SaveExam(&Exam{Sealed: false}); !errors.Is(err, ErrNotSealed) {
		t.Fatalf("unsealed want ErrNotSealed, got %v", err)
	}
	if err := s.SaveExam(&Exam{Sealed: true, Version: "../evil"}); !errors.Is(err, ErrInvalidVersion) {
		t.Fatalf("traversal version want ErrInvalidVersion, got %v", err)
	}
	if _, err := s.LoadExam("missing"); !errors.Is(err, ErrExamNotFound) {
		t.Fatalf("missing version want ErrExamNotFound, got %v", err)
	}
}

func TestMemStoreVersionsSorted(t *testing.T) {
	stage := Stage("heart.wasm.rule")
	s := NewMemStore()
	for _, v := range []string{"vC", "vA", "vB"} {
		if err := s.SaveExam(&Exam{Stage: stage, Version: v, Sealed: true}); err != nil {
			t.Fatal(err)
		}
	}
	vs, err := s.ListExamVersions()
	if err != nil {
		t.Fatal(err)
	}
	if len(vs) != 3 || vs[0] != "vA" || vs[1] != "vB" || vs[2] != "vC" {
		t.Fatalf("versions must be sorted, got %v", vs)
	}
}

func TestMemStoreAttemptsDeterministic(t *testing.T) {
	s := NewMemStore()
	rec := AttemptRecord{ExamVersion: "v1", Stage: Stage("heart.wasm.rule"), Report: GradeReport{Version: "v1", Total: 3, Passed: 3}}
	for i := 0; i < 3; i++ {
		if err := s.SaveAttempt(rec); err != nil {
			t.Fatal(err)
		}
	}
	got, err := s.LoadAttempts("v1")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 {
		t.Fatalf("want 3 attempts, got %d", len(got))
	}
	for i, r := range got {
		if r.Ordinal != i+1 {
			t.Fatalf("ordinal must be deterministic 1..3, got %d at %d", r.Ordinal, i)
		}
	}
}

func TestJSONFileStoreRoundTrip(t *testing.T) {
	stage := Stage("heart.wasm.rule")
	a := NewExamAuthor(nil, emptyChecker())
	exam, err := a.BuildFromItems(stage, synthItems(stage, 210))
	if err != nil {
		t.Fatal(err)
	}
	s := NewJSONFileStore(t.TempDir())
	if err := s.SaveExam(exam); err != nil {
		t.Fatal(err)
	}
	got, err := s.LoadExam(exam.Version)
	if err != nil {
		t.Fatal(err)
	}
	if got.Version != exam.Version || !got.Sealed || len(got.Items) != len(exam.Items) || got.Attempt != exam.Attempt {
		t.Fatalf("json round-trip mismatch: %+v", got)
	}
	vs, err := s.ListExamVersions()
	if err != nil {
		t.Fatal(err)
	}
	if len(vs) != 1 || vs[0] != exam.Version {
		t.Fatalf("want one version, got %v", vs)
	}
	rec := AttemptRecord{ExamVersion: exam.Version, Canonical: "abc"}
	if err := s.SaveAttempt(rec); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveAttempt(rec); err != nil {
		t.Fatal(err)
	}
	attempts, err := s.LoadAttempts(exam.Version)
	if err != nil {
		t.Fatal(err)
	}
	if len(attempts) != 2 || attempts[0].Ordinal != 1 || attempts[1].Ordinal != 2 {
		t.Fatalf("append-only ordinals, got %+v", attempts)
	}
}
