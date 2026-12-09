package heartexam

import (
	"errors"
	"testing"
)

func TestSpotCheckFractionDeterministic(t *testing.T) {
	stage := Stage("heart.wasm.rule")
	exam := smallExam(stage)
	q1, err := SelectSpotCheck(exam, DefaultSpotCheckFraction)
	if err != nil {
		t.Fatal(err)
	}
	q2, err := SelectSpotCheck(exam, DefaultSpotCheckFraction)
	if err != nil {
		t.Fatal(err)
	}
	if len(q1) != len(q2) {
		t.Fatalf("non-deterministic size: %d vs %d", len(q1), len(q2))
	}
	for i := range q1 {
		if q1[i] != q2[i] {
			t.Fatalf("non-deterministic record %d", i)
		}
	}
	if len(q1) == 0 {
		t.Fatal("~10% of a non-empty sealed exam must select at least one")
	}
}

func TestSpotCheckAboutTenPercent(t *testing.T) {
	stage := Stage("heart.wasm.rule")
	a := NewExamAuthor(nil, emptyChecker())
	exam, err := a.BuildFromItems(stage, synthItems(stage, 210))
	if err != nil {
		t.Fatal(err)
	}
	q, err := SelectSpotCheck(exam, DefaultSpotCheckFraction)
	if err != nil {
		t.Fatal(err)
	}
	// sealed subset is 200 (SubsetSize default = DefaultMinSubset); ceil(0.1*200)=20
	if len(q) != 20 {
		t.Fatalf("want ~10%% = 20 of %d, got %d", len(exam.Items), len(q))
	}
	for i, r := range q {
		if r.Ordinal != i+1 {
			t.Fatalf("ordinal must be 1-based consecutive, got %d at %d", r.Ordinal, i)
		}
		if r.Status != SpotCheckPending {
			t.Fatalf("record must start pending, got %s", r.Status)
		}
		if r.ExamVersion != exam.Version {
			t.Fatal("record must carry the exam version")
		}
		if r.SelectionKey == "" {
			t.Fatal("record must carry its selection hash")
		}
	}
}

func TestSpotCheckStableUnderItemOrder(t *testing.T) {
	stage := Stage("heart.wasm.rule")
	base := smallExam(stage)
	reversed := *base
	reversed.Items = append([]Item(nil), base.Items...)
	for i, j := 0, len(reversed.Items)-1; i < j; i, j = i+1, j-1 {
		reversed.Items[i], reversed.Items[j] = reversed.Items[j], reversed.Items[i]
	}
	a, _ := SelectSpotCheck(base, DefaultSpotCheckFraction)
	b, _ := SelectSpotCheck(&reversed, DefaultSpotCheckFraction)
	if len(a) != len(b) {
		t.Fatal("item order changed selection size")
	}
	for i := range a {
		if a[i].ItemID != b[i].ItemID || a[i].SelectionKey != b[i].SelectionKey {
			t.Fatalf("selection must be order-independent at %d", i)
		}
	}
}

func TestSpotCheckFailsClosedUnsealed(t *testing.T) {
	if _, err := SelectSpotCheck(&Exam{Sealed: false}, DefaultSpotCheckFraction); !errors.Is(err, ErrNotSealed) {
		t.Fatalf("want ErrNotSealed, got %v", err)
	}
	if _, err := SelectSpotCheck(nil, DefaultSpotCheckFraction); !errors.Is(err, ErrNotSealed) {
		t.Fatalf("nil exam want ErrNotSealed, got %v", err)
	}
}

func TestSpotCheckFractionClamped(t *testing.T) {
	stage := Stage("heart.wasm.rule")
	exam := smallExam(stage)
	for _, f := range []float64{0, -1, 2} {
		q, err := SelectSpotCheck(exam, f)
		if err != nil {
			t.Fatal(err)
		}
		if len(q) != 1 {
			t.Fatalf("invalid fraction %v must fall back to default, got %d items", f, len(q))
		}
	}
	all, err := SelectSpotCheck(exam, 1.0)
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != len(exam.Items) {
		t.Fatalf("fraction 1.0 must select all %d, got %d", len(exam.Items), len(all))
	}
}

func TestEmptySealedExamSelectsNone(t *testing.T) {
	q, err := SelectSpotCheck(&Exam{Version: "v", Sealed: true}, DefaultSpotCheckFraction)
	if err != nil {
		t.Fatal(err)
	}
	if len(q) != 0 {
		t.Fatalf("empty exam must select none, got %d", len(q))
	}
}

func TestSpotCheckExactTenthAtFloatSensitiveSize(t *testing.T) {
	stage := Stage("heart.wasm.rule")
	exam := &Exam{Version: "v", Stage: stage, Sealed: true, Items: synthItems(stage, 30)}
	q, err := SelectSpotCheck(exam, DefaultSpotCheckFraction)
	if err != nil {
		t.Fatal(err)
	}
	// 0.1*30 = 3.0000000000000004 in binary float; the exact-integer ceiling
	// must still give 3, not 4.
	if len(q) != 3 {
		t.Fatalf("want exactly 3 of 30, got %d", len(q))
	}
}
