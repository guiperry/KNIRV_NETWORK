// Package grading is the public entry point to the sealed-suite grader.
//
// The backend cannot import KNIRVGRAPH/internal/locator (Go internal rule), so
// it reaches the grader through this package. GradeVerified checks the suite
// seal before it grades, so a suite altered after sealing is refused and never
// scored. The bracket encoder comes from the caller; the production binding is
// owner question Q466.
package grading

import (
	"encoding/json"
	"errors"
	"fmt"

	"github.com/KNIRV/KNIRV_NETWORK/KNIRVGRAPH/internal/locator"

	"github.com/knirvcorp/knirvbase/pkg/nrv"
)

// ErrNotSealed is returned when a suite is not complete and gradable.
var ErrNotSealed = errors.New("grading: suite is not sealed")

// ParseSealedSuite decodes a sealed ErrorTestSuite from its JSON form.
func ParseSealedSuite(raw json.RawMessage) (*locator.ErrorTestSuite, error) {
	var s locator.ErrorTestSuite
	if err := json.Unmarshal(raw, &s); err != nil {
		return nil, fmt.Errorf("grading: decode suite: %w", err)
	}
	if !s.Sealed() {
		return nil, ErrNotSealed
	}
	return &s, nil
}

// GradeVerified verifies the seal of the suite in raw with enc, and only then
// grades outputs (test ID -> candidate output) against it. A suite whose tests
// or hash changed after sealing is refused with an error that wraps
// locator.ErrSuiteHashMismatch, and no report is returned.
func GradeVerified(enc locator.BracketEncoder, raw json.RawMessage, outputs map[string]string) (*locator.GradeReport, error) {
	s, err := ParseSealedSuite(raw)
	if err != nil {
		return nil, err
	}
	if err := locator.VerifySeal(enc, s); err != nil {
		return nil, fmt.Errorf("grading: suite refused: %w", err)
	}
	return s.GradeOutputs(outputs)
}

// NewNRVBracketEncoder returns the production BracketEncoder: one 80-byte NRV
// bracket per test via KNIRVBASE nrv, the same mapping as the backend sighting
// path (Input and Position; DomainSig, IntentFlags and SubSecondUS zero).
// errorNodeID is not part of the bracket.
func NewNRVBracketEncoder() locator.BracketEncoder { return nrvBracketEncoder{} }

type nrvBracketEncoder struct{}

func (nrvBracketEncoder) EncodeTestBracket(errorNodeID string, position int, tc locator.ErrorTestCase) ([locator.BracketSize]byte, error) {
	if position < 0 || position >= nrv.ErrorTestSuiteBracketSlots {
		return [locator.BracketSize]byte{}, nrv.ErrTestCasePosition
	}
	b, err := nrv.EncodeTestCaseToNRV(nrv.ErrorTestCase{Input: tc.Input, Position: uint8(position)})
	if err != nil {
		return [locator.BracketSize]byte{}, err
	}
	return nrv.EncodeBracket(&b), nil
}
