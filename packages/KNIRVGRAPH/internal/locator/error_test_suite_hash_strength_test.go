package locator

import (
	"crypto/sha256"
	"encoding/hex"
	"testing"
)

// independentSuiteHashV1 restates the version-1 spec inside the test:
// H(b0 || b1 || ... || b7), in position order (the D-7 bracket layout).
func independentSuiteHashV1(brackets [][BracketSize]byte) string {
	h := sha256.New()
	for _, b := range brackets {
		h.Write(b[:])
	}
	return hex.EncodeToString(h.Sum(nil))
}

func strengthBrackets(t *testing.T) [][BracketSize]byte {
	t.Helper()
	brackets, _, err := encodeSuiteBrackets(testBracketEncoder{}, &ErrorTestSuite{ErrorNodeID: "strength", Tests: testSuiteTests()})
	if err != nil {
		t.Fatal(err)
	}
	if len(brackets) != ErrorTestSuiteSize {
		t.Fatalf("want %d brackets, got %d", ErrorTestSuiteSize, len(brackets))
	}
	return brackets
}

// TestSuiteHashIsTheOrderedBracketConcat pins the strength of the bracket half:
// suite_hash is the concatenation of all 8 encoded brackets in position order -
// not a set, not sorted, not truncated.
func TestSuiteHashIsTheOrderedBracketConcat(t *testing.T) {
	brackets := strengthBrackets(t)
	got := suiteHashFromBrackets(brackets)
	if want := independentSuiteHashV1(brackets); got != want {
		t.Fatalf("suite_hash does not match the v1 spec: got %s want %s", got, want)
	}

	swapped := append([][BracketSize]byte(nil), brackets...)
	swapped[0], swapped[1] = swapped[1], swapped[0]
	if suiteHashFromBrackets(swapped) == got {
		t.Fatal("swapping two brackets must change suite_hash (position order is the input)")
	}

	duplicated := append([][BracketSize]byte(nil), brackets...)
	duplicated[ErrorTestSuiteSize-1] = duplicated[0]
	if suiteHashFromBrackets(duplicated) == got {
		t.Fatal("repeating a bracket must change suite_hash (no set semantics)")
	}

	if suiteHashFromBrackets(brackets[:ErrorTestSuiteSize-1]) == got {
		t.Fatal("dropping the 8th bracket must change suite_hash")
	}
}

// TestSuiteHashV2BindsBracketsAndDigest pins the v2 strength: the domain
// separates it from v1, and both halves (position-ordered brackets, the sorted
// test digest) are bound.
func TestSuiteHashV2BindsBracketsAndDigest(t *testing.T) {
	tests := testSuiteTests()
	brackets := strengthBrackets(t)

	v2, err := computeSuiteHash(suiteHashV2, brackets, tests)
	if err != nil {
		t.Fatal(err)
	}
	if v2 == suiteHashFromBrackets(brackets) {
		t.Fatal("v2 must be domain-separated from v1")
	}

	swapped := append([][BracketSize]byte(nil), brackets...)
	swapped[0], swapped[1] = swapped[1], swapped[0]
	swappedHash, err := computeSuiteHash(suiteHashV2, swapped, tests)
	if err != nil {
		t.Fatal(err)
	}
	if swappedHash == v2 {
		t.Fatal("v2 must bind the bracket bytes in position order")
	}

	changed := append([]ErrorTestCase(nil), tests...)
	changed[3].Expected = "a different golden answer"
	changedHash, err := computeSuiteHash(suiteHashV2, brackets, changed)
	if err != nil {
		t.Fatal(err)
	}
	if changedHash == v2 {
		t.Fatal("v2 must bind the test digest (expected answer changed)")
	}
}
