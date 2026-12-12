package ledger

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
)

// T-183 U2a: KindValidatorUpsert decodes its payload with decodeUseNumber, so a
// number in the any-typed Metadata keeps its digits. Stdlib only; records go
// through the real Apply. Reuses applyOne and rootOf (apply_usenumber_kinds_test.go).
//
// Design facts: no production code writes a validator_upsert record today (only
// tests build one), and nothing in internal/oracle reads ValidatorState.Metadata
// back as a number (state.go only copies it). So only the stored bytes, and with
// them StateRoot, change, and only for numbers float64 could not print the way
// the producer wrote them. Stake is a string field: unaffected.

func validatorPayload(inner string) []byte {
	return []byte(`{"address":"v1","stake":"100","active":true,"reason":"r","metadata":` + inner + `}`)
}

// oldValidatorMetadata is the pre-U2a algorithm: json.Unmarshal (any = float64)
// and json.Marshal of Metadata. Computed, never hard-coded.
func oldValidatorMetadata(t *testing.T, payload []byte) []byte {
	t.Helper()
	var v ValidatorUpsert
	if err := json.Unmarshal(payload, &v); err != nil {
		t.Fatalf("old decode: %v", err)
	}
	raw, err := json.Marshal(v.Metadata)
	if err != nil {
		t.Fatalf("old encode: %v", err)
	}
	return raw
}

// stateWithOldValidator is the state the pre-U2a code built from the record.
func stateWithOldValidator(t *testing.T, payload []byte) *State {
	t.Helper()
	var v ValidatorUpsert
	if err := json.Unmarshal(payload, &v); err != nil {
		t.Fatal(err)
	}
	st := NewState()
	st.Validators[v.Address] = ValidatorState{
		Stake: v.Stake, Active: v.Active, Jailed: v.Jailed, Reason: v.Reason,
		Metadata: oldValidatorMetadata(t, payload),
	}
	return st
}

func storedMetadata(st *State) string { return string(st.Validators["v1"].Metadata) }

// Exact pins: a big amount in Metadata is stored with its exact digits and
// differs from the old float64 bytes (a plain json.Unmarshal mutant fails here).
func TestValidatorMetadataBigValuesSurviveReplay(t *testing.T) {
	for _, tc := range []struct{ name, inner string }{
		{"1e21", `{"bond":1000000000000000000000}`},
		{"2^53+1", `{"bond":9007199254740993}`},
		{"2^60", `{"bond":1152921504606846976}`},
		{"27 digits", `{"weight":123456789012345678901234567}`},
		{"nested", `{"a":[9007199254740993,{"b":1000000000000000000000}]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			payload := validatorPayload(tc.inner)
			st, err := applyOne(t, KindValidatorUpsert, payload)
			if err != nil {
				t.Fatalf("Apply: %v", err)
			}
			if got := storedMetadata(st); got != tc.inner {
				t.Fatalf("stored %s, want exactly %s", got, tc.inner)
			}
			if old := oldValidatorMetadata(t, payload); bytes.Equal([]byte(storedMetadata(st)), old) {
				t.Fatalf("equals the old float64 bytes (mutant survived): %s", old)
			}
			v := st.Validators["v1"]
			if v.Stake != "100" || !v.Active || v.Jailed || v.Reason != "r" {
				t.Fatalf("other fields changed: %+v", v)
			}
		})
	}
}

// Old-format records (numbers float64 prints back the same way, sorted keys,
// absent metadata) store byte-for-byte what the old code stored; roots equal.
func TestValidatorMetadataOldFormatReplaysIdentically(t *testing.T) {
	payloads := [][]byte{
		[]byte(`{"address":"v1","stake":"100","active":true}`), // no metadata (the existing tests' shape)
		[]byte(`{"address":"v1","stake":"1000000000000000000000","active":false,"jailed":true,"reason":"slash"}`),
	}
	for _, inner := range []string{
		`{"moniker":"node-1"}`, `{"n":0}`, `{"n":42}`, `{"n":-7}`, `{"n":100000000}`,
		`{"n":9007199254740992}`, `{"rate":0.33}`, `{"rate":5e-7}`, `{"rate":-0.25}`,
		`{"nested":{"a":[1,2,{"b":3}],"c":"d"},"none":null,"ok":true}`,
		`"plain string"`, `[1,2,3]`, `null`,
	} {
		payloads = append(payloads, validatorPayload(inner))
	}
	for _, payload := range payloads {
		st, err := applyOne(t, KindValidatorUpsert, payload)
		if err != nil {
			t.Fatalf("%s: %v", payload, err)
		}
		old := stateWithOldValidator(t, payload)
		if got, want := storedMetadata(st), string(old.Validators["v1"].Metadata); got != want {
			t.Fatalf("%s: old %s != new %s", payload, want, got)
		}
		if st.Validators["v1"].Stake != old.Validators["v1"].Stake {
			t.Fatalf("%s: stake differs", payload)
		}
		if oldRoot, newRoot := rootOf(t, old), rootOf(t, st); oldRoot != newRoot {
			t.Fatalf("%s: StateRoot differs %s vs %s", payload, oldRoot, newRoot)
		}
	}
}

// Large integers differ from the old decode BY DESIGN, in bytes and StateRoot
// (replica rule: leader and followers on the same binary).
func TestValidatorMetadataLargeIntegersDifferByDesign(t *testing.T) {
	for _, v := range []string{"9007199254740993", "1000000000000000000000", "1152921504606846976"} {
		payload := validatorPayload(`{"x":` + v + `}`)
		st, err := applyOne(t, KindValidatorUpsert, payload)
		if err != nil {
			t.Fatalf("%s: %v", v, err)
		}
		if bytes.Equal([]byte(storedMetadata(st)), oldValidatorMetadata(t, payload)) {
			t.Fatalf("%s: bytes did not differ", v)
		}
		if rootOf(t, stateWithOldValidator(t, payload)) == rootOf(t, st) {
			t.Fatalf("%s: root did not differ", v)
		}
	}
}

// Valid JSON numbers are kept as text; a garbled token is an ERROR (never zero)
// and leaves the state untouched. A JSON number in the string Stake field was
// an error before and still is.
func TestValidatorMetadataEdgeValuesAndGarbledNumbers(t *testing.T) {
	for _, v := range []string{"1000000000000000000000", "9007199254740993", "1e999999", "1.5", "-0"} {
		st, err := applyOne(t, KindValidatorUpsert, validatorPayload(`{"x":`+v+`}`))
		if err != nil {
			t.Fatalf("%s: %v", v, err)
		}
		if got := storedMetadata(st); got != `{"x":`+v+`}` {
			t.Fatalf("%s: stored %s", v, got)
		}
	}
	bad := []string{}
	for _, v := range []string{"12a", "1.2.3", "0x10", "--1", "NaN"} {
		bad = append(bad, string(validatorPayload(`{"x":`+v+`}`)))
	}
	bad = append(bad, `{"address":"v1","stake":5}`, `{"address":"v1","stake":1e21}`)
	for _, p := range bad {
		st := NewState()
		if err := Apply(st, Record{Seq: 1, Kind: KindValidatorUpsert, Payload: []byte(p)}); err == nil {
			t.Fatalf("%s: want an error", p)
		}
		if len(st.Validators) != 0 {
			t.Fatalf("%s: state changed on error", p)
		}
	}
}

// Trailing data after the payload is an ERROR (json.Unmarshal said so before),
// state untouched; surrounding whitespace is fine.
func TestValidatorUpsertTrailingData(t *testing.T) {
	base := string(validatorPayload(`{"x":1}`))
	for _, tail := range []string{`}`, `]`, `junk`, `{"y":2}`, ` 2`} {
		st := NewState()
		if err := Apply(st, Record{Seq: 1, Kind: KindValidatorUpsert, Payload: []byte(base + tail)}); err == nil {
			t.Errorf("%q: trailing data accepted", tail)
		}
		if len(st.Validators) != 0 {
			t.Errorf("%q: state changed on error", tail)
		}
	}
	st := NewState()
	if err := Apply(st, Record{Seq: 1, Kind: KindValidatorUpsert, Payload: []byte(" \n" + base + "  \n")}); err != nil {
		t.Fatalf("surrounding whitespace refused: %v", err)
	}
	if !strings.Contains(storedMetadata(st), `"x":1`) {
		t.Fatalf("whitespace-wrapped payload not stored: %q", storedMetadata(st))
	}
}
