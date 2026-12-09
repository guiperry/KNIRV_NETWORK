package locator

import (
	"errors"
	"fmt"
	"time"
)

// ErrSuiteHashMismatch is returned when a sealed suite's stored SuiteHash does
// not match the hash recomputed from its tests and the brackets the encoder
// produces. The suite was altered after sealing, or it was sealed with a
// different encoder.
var ErrSuiteHashMismatch = errors.New("suite_hash does not match the sealed tests; the suite was altered after sealing")

// SealSuite seals s in place at exactly ErrorTestSuiteSize tests. It follows the
// same steps as the store's sealLocked, for callers that hold a suite outside
// the store (the grading package and tests).
func SealSuite(enc BracketEncoder, s *ErrorTestSuite, at time.Time) error {
	if len(s.Tests) != ErrorTestSuiteSize {
		return fmt.Errorf("cannot seal %d tests; a suite seals at exactly %d", len(s.Tests), ErrorTestSuiteSize)
	}
	if enc == nil {
		return ErrNoBracketEncoder
	}
	brackets, ids, err := encodeSuiteBrackets(enc, s)
	if err != nil {
		return err
	}
	hash, err := computeSuiteHash(currentSuiteHashVersion, brackets, s.Tests)
	if err != nil {
		return err
	}
	s.Status = SuiteSealed
	s.SealedAt = &at
	s.HashVersion = currentSuiteHashVersion
	s.SuiteHash = hash
	s.NRVIDs = ids
	return nil
}

// VerifySeal recomputes s's suite hash from its tests and the brackets enc
// produces for s.ErrorNodeID, and checks it against the stored SuiteHash. It
// refuses an unsealed suite (ErrSuiteNotSealed), a nil encoder
// (ErrNoBracketEncoder), and any mismatch, including an empty SuiteHash
// (ErrSuiteHashMismatch). Call it before grading a suite that came from outside
// the store.
//
// The hash version is not trusted from the suite. Only currentSuiteHashVersion
// is accepted: a suite that claims any other version (including legacy version
// 1, which does not cover expected, assertion or case_sensitive) is refused with
// ErrSuiteHashMismatch. There is no downgrade path.
func VerifySeal(enc BracketEncoder, s *ErrorTestSuite) error {
	if !s.Sealed() {
		return ErrSuiteNotSealed
	}
	if enc == nil {
		return ErrNoBracketEncoder
	}
	if v := s.hashVersion(); v != currentSuiteHashVersion {
		return fmt.Errorf("%w: suite_hash_version %d is not accepted for grading; only version %d is accepted",
			ErrSuiteHashMismatch, v, currentSuiteHashVersion)
	}
	brackets, _, err := encodeSuiteBrackets(enc, s)
	if err != nil {
		return err
	}
	got, err := computeSuiteHash(s.hashVersion(), brackets, s.Tests)
	if err != nil {
		return err
	}
	if got != s.SuiteHash {
		return ErrSuiteHashMismatch
	}
	return nil
}
