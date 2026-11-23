package api

import (
	"strings"
	"testing"
)

// Zero, negative and unset counts are refused. A value with no leading number is
// a label and is accepted as long as it is non-empty.
func TestBaseModelSpecRefusesUnusableParamCount(t *testing.T) {
	for _, pc := range []string{"", "   ", "0", "0b", "0.0B", "-1", "-7b", "-0"} {
		s := baseModelSpec("llama2")
		s.ParamCount = pc
		err := s.Validate()
		if err == nil {
			t.Errorf("param_count %q must be refused", pc)
			continue
		}
		if !strings.Contains(err.Error(), "param_count") {
			t.Errorf("param_count %q: error must name the field, got: %v", pc, err)
		}
	}
}

func TestBaseModelSpecAcceptsUsableParamCount(t *testing.T) {
	for _, pc := range []string{"238960128", "7.61b", "7B", "8b", "35b-a3b", "+5", "v3"} {
		s := baseModelSpec("llama2")
		s.ParamCount = pc
		if err := s.Validate(); err != nil {
			t.Errorf("param_count %q must be accepted, got: %v", pc, err)
		}
	}
}

// The manifest path reaches the same check through BaseSourceModel.
func TestManifestRefusesZeroSourceParamCount(t *testing.T) {
	m := validManifest()
	m.BaseSourceModel.ParamCount = "0"
	err := m.Validate()
	if err == nil || !strings.Contains(err.Error(), "base_source_model") || !strings.Contains(err.Error(), "param_count") {
		t.Fatalf("zero source param_count must be refused on base_source_model.param_count, got: %v", err)
	}
}

// A digit string too long for float64 parses as +Inf. It must be refused
// with the field named, not accepted as a very large count.
//
// Experiment (Gaps3): the leading-number regex admits only digits with an
// optional fraction, so strconv.ParseFloat fails only by overflow, and overflow
// always returns +Inf with ErrRange. The ParseFloat error guard and the IsInf
// guard therefore fire on exactly the same inputs; no input separates them.
// The boundary pair below pins the real edge: the largest finite count is
// accepted and one more digit is refused.
func TestBaseModelSpecRefusesOverflowingParamCount(t *testing.T) {
	for _, pc := range []string{
		strings.Repeat("9", 400) + "b", // ParseFloat ErrRange, +Inf
		"1" + strings.Repeat("0", 309), // just past MaxFloat64, +Inf
	} {
		s := baseModelSpec("llama2")
		s.ParamCount = pc
		err := s.Validate()
		if err == nil || !strings.Contains(err.Error(), "param_count") {
			t.Fatalf("an overflowing param_count must be refused naming the field, got: %v", err)
		}
	}
}

// Largest finite count (1e308) is still a usable number and must be accepted.
func TestBaseModelSpecAcceptsLargestFiniteParamCount(t *testing.T) {
	s := baseModelSpec("llama2")
	s.ParamCount = "1" + strings.Repeat("0", 308)
	if err := s.Validate(); err != nil {
		t.Fatalf("largest finite param_count must be accepted, got: %v", err)
	}
}

// BackFix4: the leading-number regex admits an optional fraction (`\d+(?:\.\d+)?`). A
// sub-1 count such as 0.5b is a real size label and is accepted; a zero or negative
// fraction is refused as non-positive. Pinned to the live behaviour.
func TestBaseModelSpecFractionalParamCount(t *testing.T) {
	for _, pc := range []string{"0.5b", "1.5b", "0.5", "0.5B", "0.0001b", "+0.5b", "0.5-a3b"} {
		s := baseModelSpec("llama2")
		s.ParamCount = pc
		if err := s.Validate(); err != nil {
			t.Errorf("fractional param_count %q must be accepted, got: %v", pc, err)
		}
	}
	for _, pc := range []string{"-0.5b", "0.00b", "-0.0b"} {
		s := baseModelSpec("llama2")
		s.ParamCount = pc
		err := s.Validate()
		if err == nil || !strings.Contains(err.Error(), "param_count") {
			t.Errorf("fractional param_count %q must be refused naming the field, got: %v", pc, err)
		}
	}
}

// Non-finite literals (inf, infinity, nan, any case, optional sign) are refused
// naming the field. They do not start with a digit, so they would otherwise pass as
// opaque labels; the owner decided they are refused (BackFix3 known gap, closed).
func TestBaseModelSpecRefusesNonFiniteLiterals(t *testing.T) {
	for _, pc := range []string{
		"inf", "+inf", "-inf", "Infinity", "INF", "-infinity", "nan", "NaN",
		"  inf  ", strings.Repeat("9", 400) + "b",
	} {
		s := baseModelSpec("llama2")
		s.ParamCount = pc
		err := s.Validate()
		if err == nil || !strings.Contains(err.Error(), "param_count") {
			t.Errorf("non-finite param_count %q must be refused naming the field, got: %v", pc, err)
		}
	}
}

// Normal counts remain accepted after the non-finite refusal.
func TestBaseModelSpecAcceptsNormalCountsAfterNonFiniteRefusal(t *testing.T) {
	for _, pc := range []string{"7b", "0.5b", "1.5b", "70b"} {
		s := baseModelSpec("llama2")
		s.ParamCount = pc
		if err := s.Validate(); err != nil {
			t.Errorf("param_count %q must be accepted, got: %v", pc, err)
		}
	}
}
