package heartexam

import "testing"

func TestContaminationDetectsLeak(t *testing.T) {
	c := NewContaminationChecker(3, 0.8)
	train := "the quick brown fox jumps over the lazy dog"
	c.AddTrainingRecord("rec1", train)
	r := c.Check(train)
	if !r.Contaminated {
		t.Fatalf("exact training text must be contaminated, got overlap %.3f", r.MaxOverlap)
	}
	if r.MaxOverlap != 1.0 {
		t.Fatalf("want overlap 1.0, got %.3f", r.MaxOverlap)
	}
	if r.RecordID != "rec1" {
		t.Fatalf("want record rec1, got %q", r.RecordID)
	}
}

func TestContaminationCleanItem(t *testing.T) {
	c := NewContaminationChecker(3, 0.8)
	c.AddTrainingRecord("rec1", "the quick brown fox jumps over the lazy dog")
	r := c.Check("purple velvet moonlight dances softly tonight")
	if r.Contaminated {
		t.Fatalf("disjoint item must be clean, got overlap %.3f", r.MaxOverlap)
	}
}

func TestContaminationThresholdBoundary(t *testing.T) {
	// n=2, training 5 bigrams: a b, b c, c d, d e, e f.
	c := NewContaminationChecker(2, 0.8)
	c.AddTrainingRecord("rec1", "a b c d e f")
	atEight := c.Check("a b c d e X") // 4 of 5 bigrams in training = 0.8
	if !atEight.Contaminated {
		t.Fatalf("0.8 overlap must be contaminated (>=), got %.3f", atEight.MaxOverlap)
	}
	belowEight := c.Check("a b c d X Y") // 3 of 5 = 0.6
	if belowEight.Contaminated {
		t.Fatalf("0.6 overlap must be clean, got %.3f", belowEight.MaxOverlap)
	}
}

func TestContaminationDeterministic(t *testing.T) {
	c := NewContaminationChecker(3, 0.8)
	c.AddTrainingRecord("rec1", "alpha beta gamma delta epsilon")
	c.AddTrainingRecord("rec2", "one two three four five")
	a := c.Check("alpha beta gamma delta X")
	b := c.Check("alpha beta gamma delta X")
	if a != b {
		t.Fatalf("Check must be deterministic: %+v vs %+v", a, b)
	}
}
