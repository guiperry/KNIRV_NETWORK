package ledger

import (
	"encoding/json"
	"strings"
	"testing"
)

// T-183 unit 1: the decodeUseNumber helper (UseNumber + trailing-data
// rejection). Stdlib only. The helper is not wired into Apply yet, so no stored
// byte of any existing record changes in this unit.

type numHolder struct {
	X any `json:"x"`
}

// oldFloatBytes is the pre-T-183 algorithm: json.Unmarshal into the any field
// (float64) and re-marshal. Computed in the test, never hard-coded.
func oldFloatBytes(t *testing.T, payload string) string {
	t.Helper()
	var h numHolder
	if err := json.Unmarshal([]byte(payload), &h); err != nil {
		t.Fatalf("old decode %s: %v", payload, err)
	}
	out, err := json.Marshal(h)
	if err != nil {
		t.Fatalf("old encode: %v", err)
	}
	return string(out)
}

func newBytes(t *testing.T, payload string) (string, error) {
	t.Helper()
	var h numHolder
	if err := decodeUseNumber([]byte(payload), &h); err != nil {
		return "", err
	}
	out, err := json.Marshal(h)
	if err != nil {
		t.Fatalf("new encode: %v", err)
	}
	return string(out), nil
}

// (c) the helper keeps the exact digits, and for these values the old float64
// path does NOT (so a plain json.Unmarshal mutant fails here).
func TestDecodeUseNumberKeepsExactDigits(t *testing.T) {
	for _, v := range []string{
		"1000000000000000000000",      // 1e21: old prints 1e+21
		"9007199254740993",            // 2^53+1: old rounds to ...992
		"1152921504606846976",         // 2^60: old prints 1152921504606847000
		"123456789012345678901234567", // 27 digits
	} {
		payload := `{"x":` + v + `}`
		got, err := newBytes(t, payload)
		if err != nil {
			t.Fatalf("%s: %v", v, err)
		}
		if got != payload {
			t.Fatalf("%s: got %s, want the original digits", v, got)
		}
		if old := oldFloatBytes(t, payload); old == payload {
			t.Fatalf("%s: the old float64 path also kept the digits; the row proves nothing", v)
		}
	}
}

// (b) numbers float64 holds exactly and prints canonically are byte-identical
// old vs new.
func TestDecodeUseNumberMatchesTheOldBytesForCanonicalNumbers(t *testing.T) {
	for _, v := range []string{"0", "1", "-1", "42", "100000000", "1000000000", "9007199254740992", "0.5", "0.33", "-0.25", "50400", `"s"`, "true", "null", `[1,2,{"y":3}]`} {
		payload := `{"x":` + v + `}`
		got, err := newBytes(t, payload)
		if err != nil {
			t.Fatalf("%s: %v", v, err)
		}
		if old := oldFloatBytes(t, payload); got != old {
			t.Fatalf("%s: old %s != new %s", v, old, got)
		}
	}
}

// (d) edge values: 1e999999 is valid JSON syntax and is kept as text (never 0,
// never Inf); 1.5 and -0 are unchanged; the old float path ERRORS on 1e999999
// (range), the helper does not parse it. Only the stored text is affected, and
// no consumer reads these kinds (design C1).
func TestDecodeUseNumberEdgeValues(t *testing.T) {
	for _, v := range []string{"1e999999", "1.5", "-0", "1E3", "1.0"} {
		payload := `{"x":` + v + `}`
		got, err := newBytes(t, payload)
		if err != nil {
			t.Fatalf("%s: %v", v, err)
		}
		if got != payload {
			t.Fatalf("%s: stored %s", v, got)
		}
	}
	var h numHolder
	if err := json.Unmarshal([]byte(`{"x":1e999999}`), &h); err == nil {
		t.Fatal("the old float64 decode accepted 1e999999; the documented difference no longer holds")
	}
}

// (d) a token that is not a JSON number is an ERROR, never zero.
func TestDecodeUseNumberRejectsGarbledTokens(t *testing.T) {
	for _, v := range []string{"12a", "1.2.3", "0x10", "--1", "NaN", "+5", "01", "1e"} {
		var h numHolder
		if err := decodeUseNumber([]byte(`{"x":`+v+`}`), &h); err == nil {
			t.Errorf("%s: accepted", v)
		}
		if h.X != nil {
			t.Errorf("%s: left a partial value %v", v, h.X)
		}
	}
}

// Trailing data after the value must ERROR, whitespace must not. This is the
// check a dec.More() mutant gets wrong for `}` and `]`, and a mutant that skips
// the check gets wrong for every row.
func TestDecodeUseNumberTrailingData(t *testing.T) {
	for _, bad := range []string{`{"x":1}}`, `{"x":1}]`, `{"x":1}junk`, `{"x":1}{"y":2}`, `{"x":1} 2`, `{"x":1},`} {
		var h numHolder
		err := decodeUseNumber([]byte(bad), &h)
		if err == nil {
			t.Errorf("%q: trailing data accepted", bad)
		} else if !strings.Contains(err.Error(), "after the JSON value") && !strings.Contains(err.Error(), "invalid character") {
			t.Errorf("%q: unexpected error %v", bad, err)
		}
	}
	for _, ok := range []string{`{"x":1}`, "{\"x\":1}  \n", "\t{\"x\":1}\r\n\r\n"} {
		var h numHolder
		if err := decodeUseNumber([]byte(ok), &h); err != nil {
			t.Errorf("%q: refused: %v", ok, err)
		}
	}
}

// Empty or whitespace-only input is an error (json.Unmarshal said "unexpected
// end of JSON input"), and a type mismatch is still an error.
func TestDecodeUseNumberEmptyAndTypeErrors(t *testing.T) {
	for _, in := range []string{``, `   `, "\n"} {
		var h numHolder
		if err := decodeUseNumber([]byte(in), &h); err == nil {
			t.Errorf("%q: accepted", in)
		}
	}
	var s struct {
		X string `json:"x"`
	}
	if err := decodeUseNumber([]byte(`{"x":5}`), &s); err == nil {
		t.Error("type mismatch accepted")
	}
}

// The helper returns a json.Number for numbers in an any field (the mechanism
// the later units rely on).
func TestDecodeUseNumberYieldsJSONNumber(t *testing.T) {
	var h numHolder
	if err := decodeUseNumber([]byte(`{"x":9007199254740993}`), &h); err != nil {
		t.Fatal(err)
	}
	n, ok := h.X.(json.Number)
	if !ok || n.String() != "9007199254740993" {
		t.Fatalf("X = %#v, want json.Number 9007199254740993", h.X)
	}
}
