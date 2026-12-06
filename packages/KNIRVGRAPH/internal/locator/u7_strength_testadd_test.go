package locator

import (
	"errors"
	"testing"
)

// U7 strength-test additions (author t1z). Synthetic fixtures only.
//
// Case (a): the 8 brackets are hashed in position order, so reversing the
// suite's brackets must change suite_hash (and the per-position nrv ids).
//
// Case (b): a suite one test short of sealing must stay collecting with no
// suite_hash, refuse grading, and refuse to index as sealed.

// TestU7ReversedBracketsChangeSuiteHash reverses the 8 tests (and therefore
// their bracket positions) and checks the resulting suite_hash differs from the
// forward order. Brackets carry their position, so the reorder is not a no-op.
func TestU7ReversedBracketsChangeSuiteHash(t *testing.T) {
	tests := testSuiteTests()

	forward, err := newStore().Replace("u7-fwd", tests)
	if err != nil {
		t.Fatal(err)
	}
	if len(forward.NRVIDs) != ErrorTestSuiteSize {
		t.Fatalf("forward suite carries %d nrv ids, want %d", len(forward.NRVIDs), ErrorTestSuiteSize)
	}

	rev := make([]ErrorTestCase, len(tests))
	for i := range tests {
		rev[i] = tests[len(tests)-1-i]
	}
	backward, err := newStore().Replace("u7-bwd", rev)
	if err != nil {
		t.Fatal(err)
	}

	if forward.SuiteHash == backward.SuiteHash {
		t.Fatal("reversing the 8 brackets' positions must change suite_hash; forward and reversed produced the same hash")
	}

	// Brackets encode their position, so the reversed suite's per-position nrv
	// ids are new ids (not just the forward ids in reverse). Confirm the reversal
	// actually produced a different bracket set by checking at least one position
	// differs, and that each suite's own sidecar still verifies its hash.
	sameCount := 0
	for i := 0; i < ErrorTestSuiteSize; i++ {
		if forward.NRVIDs[i] == backward.NRVIDs[i] {
			sameCount++
		}
	}
	if sameCount == ErrorTestSuiteSize {
		t.Fatal("reversing the brackets left every per-position nrv id identical; the encoder is not position-aware")
	}

	if _, err := buildNRVIndex(testBracketEncoder{}, forward); err != nil {
		t.Fatalf("forward suite sidecar rejected its own hash: %v", err)
	}
	if _, err := buildNRVIndex(testBracketEncoder{}, backward); err != nil {
		t.Fatalf("reversed suite sidecar rejected its own hash: %v", err)
	}
}

// TestU7DroppedEighthBracketCollectingRefusal contributes 7 of 8 tests and
// checks the suite stays collecting with no hash, refuses grading, and that the
// sidecar and a would-be sealed index both stay collecting.
func TestU7DroppedEighthBracketCollectingRefusal(t *testing.T) {
	st := newStore()
	for i := 1; i < ErrorTestSuiteSize; i++ {
		if _, err := st.ContributeTest("u7-drop", arenaTest(i)); err != nil {
			t.Fatal(err)
		}
	}

	suite, err := st.Get("u7-drop")
	if err != nil {
		t.Fatal(err)
	}
	if suite.Status != SuiteCollecting {
		t.Fatalf("7 tests must stay collecting, got %q", suite.Status)
	}
	if suite.SuiteHash != "" {
		t.Fatalf("a collecting suite must not carry a suite_hash, got %q", suite.SuiteHash)
	}
	if len(suite.NRVIDs) != 0 {
		t.Fatalf("a collecting suite must not carry sealed nrv ids, got %d", len(suite.NRVIDs))
	}

	// Grading a non-sealed suite is refused.
	if _, err := suite.GradeOutputs(map[string]string{}); !errors.Is(err, ErrSuiteNotSealed) {
		t.Fatalf("expected ErrSuiteNotSealed, got %v", err)
	}

	// The sidecar is collecting with no suite_hash and a 7-bracket prefix.
	idx, err := st.indexes.Get("u7-drop")
	if err != nil {
		t.Fatalf("sidecar must exist after 7 contributions: %v", err)
	}
	if idx.Status != SuiteCollecting || idx.SuiteHash != "" || idx.Count() != ErrorTestSuiteSize-1 {
		t.Fatalf("sidecar of a 7-test suite must be collecting with %d brackets and no hash, got %+v", ErrorTestSuiteSize-1, idx)
	}

	// A 7-test replacement is refused: sealing needs exactly 8.
	seven := make([]ErrorTestCase, 0, ErrorTestSuiteSize-1)
	for i := 1; i < ErrorTestSuiteSize; i++ {
		seven = append(seven, arenaTest(i))
	}
	if _, err := st.Replace("u7-drop", seven); err == nil {
		t.Fatal("a 7-test replacement must be refused")
	}

	// An index built over 7 tests must stay collecting (not sealed).
	collecting := &ErrorTestSuite{ErrorNodeID: "u7-drop", Tests: seven, Status: SuiteCollecting, Version: 1}
	built, err := buildNRVIndex(testBracketEncoder{}, collecting)
	if err != nil {
		t.Fatalf("indexing a 7-test suite must succeed as collecting: %v", err)
	}
	if built.Status != SuiteCollecting || built.SuiteHash != "" {
		t.Fatalf("a 7-test index must stay collecting with no hash, got %+v", built)
	}
}
