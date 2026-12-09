package locator

import (
	"errors"
	"testing"
	"time"
)

// verifyFixture returns a suite sealed with testBracketEncoder over the golden
// tests.
func verifyFixture(t *testing.T) *ErrorTestSuite {
	t.Helper()
	s := &ErrorTestSuite{ErrorNodeID: "node-verify", Tests: testSuiteTests(), Status: SuiteCollecting, Version: 1}
	if err := SealSuite(testBracketEncoder{}, s, time.Unix(1700000000, 0)); err != nil {
		t.Fatalf("SealSuite: %v", err)
	}
	return s
}

func TestVerifySealAcceptsUntamperedSuite(t *testing.T) {
	s := verifyFixture(t)
	if err := VerifySeal(testBracketEncoder{}, s); err != nil {
		t.Fatalf("untampered sealed suite refused: %v", err)
	}
}

func TestVerifySealRefusesTamperedExpected(t *testing.T) {
	s := verifyFixture(t)
	s.Tests[0].Expected += " changed"
	if err := VerifySeal(testBracketEncoder{}, s); !errors.Is(err, ErrSuiteHashMismatch) {
		t.Fatalf("tampered expected: want ErrSuiteHashMismatch, got %v", err)
	}
}

func TestVerifySealRefusesTamperedAssertion(t *testing.T) {
	s := verifyFixture(t)
	s.Tests[1].CaseSensitive = !s.Tests[1].CaseSensitive
	if err := VerifySeal(testBracketEncoder{}, s); !errors.Is(err, ErrSuiteHashMismatch) {
		t.Fatalf("tampered case_sensitive: want ErrSuiteHashMismatch, got %v", err)
	}
}

func TestVerifySealRefusesReorderedTests(t *testing.T) {
	s := verifyFixture(t)
	s.Tests[0], s.Tests[1] = s.Tests[1], s.Tests[0]
	if err := VerifySeal(testBracketEncoder{}, s); !errors.Is(err, ErrSuiteHashMismatch) {
		t.Fatalf("reordered tests: want ErrSuiteHashMismatch, got %v", err)
	}
}

func TestVerifySealRefusesChangedNode(t *testing.T) {
	s := verifyFixture(t)
	s.ErrorNodeID = "node-other"
	if err := VerifySeal(testBracketEncoder{}, s); !errors.Is(err, ErrSuiteHashMismatch) {
		t.Fatalf("changed node: want ErrSuiteHashMismatch, got %v", err)
	}
}

func TestVerifySealRefusesEmptyHash(t *testing.T) {
	s := verifyFixture(t)
	s.SuiteHash = ""
	if err := VerifySeal(testBracketEncoder{}, s); !errors.Is(err, ErrSuiteHashMismatch) {
		t.Fatalf("empty hash: want ErrSuiteHashMismatch, got %v", err)
	}
}

// TestVerifySealRefusesDowngradedHashVersion is the F1 case: the suite is
// tampered, then re-hashed under the weaker version 1 (which does not cover
// expected) and the stored hash is replaced with the v1 hash. VerifySeal must
// refuse it. Version 0 (absent, read as v1) and any unknown version are refused
// too.
func TestVerifySealRefusesDowngradedHashVersion(t *testing.T) {
	for _, version := range []int{0, suiteHashV1, 3} {
		s := verifyFixture(t)
		s.Tests[0].Expected += " changed"
		brackets, _, err := encodeSuiteBrackets(testBracketEncoder{}, s)
		if err != nil {
			t.Fatalf("encodeSuiteBrackets: %v", err)
		}
		forged, err := computeSuiteHash(suiteHashV1, brackets, s.Tests)
		if err != nil {
			t.Fatalf("computeSuiteHash v1: %v", err)
		}
		s.HashVersion = version
		s.SuiteHash = forged
		if err := VerifySeal(testBracketEncoder{}, s); !errors.Is(err, ErrSuiteHashMismatch) {
			t.Fatalf("downgraded hash_version %d with tampered expected: want ErrSuiteHashMismatch, got %v", version, err)
		}
	}
}

func TestVerifySealRefusesUnsealed(t *testing.T) {
	s := &ErrorTestSuite{ErrorNodeID: "node-verify", Tests: testSuiteTests(), Status: SuiteCollecting}
	if err := VerifySeal(testBracketEncoder{}, s); !errors.Is(err, ErrSuiteNotSealed) {
		t.Fatalf("unsealed: want ErrSuiteNotSealed, got %v", err)
	}
}

func TestVerifySealRefusesNilEncoder(t *testing.T) {
	s := verifyFixture(t)
	if err := VerifySeal(nil, s); !errors.Is(err, ErrNoBracketEncoder) {
		t.Fatalf("nil encoder: want ErrNoBracketEncoder, got %v", err)
	}
}

func TestSealSuiteRejectsWrongTestCount(t *testing.T) {
	s := &ErrorTestSuite{ErrorNodeID: "node-verify", Tests: testSuiteTests()[:ErrorTestSuiteSize-1], Status: SuiteCollecting}
	if err := SealSuite(testBracketEncoder{}, s, time.Unix(1700000000, 0)); err == nil {
		t.Fatal("sealing 7 tests must fail")
	}
	if s.Status != SuiteCollecting || s.SuiteHash != "" {
		t.Fatalf("failed seal must leave the suite unchanged, got status=%q hash=%q", s.Status, s.SuiteHash)
	}
}
