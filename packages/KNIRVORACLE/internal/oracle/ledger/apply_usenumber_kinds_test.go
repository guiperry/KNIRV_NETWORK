package ledger

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
)

// T-183 unit 2: KindProposalUpsert, KindVoteCast and KindParamsSet decode their
// any-typed payload with decodeUseNumber. Stdlib only. Records are built with the
// existing mkRecord (hash set) and applied through the real Apply; StateRoot is
// read through StateRoot(*State) and its error is checked.
//
// Design facts the tests rely on: nothing in internal/oracle reads these three
// kinds back as numbers (Hydrate reads only state.Governance, oracle.go:1320; the
// float64 asserts in governance/execution.go act on Hydrate-decoded Content), so
// only the stored bytes and therefore StateRoot change, and only for numbers
// float64 could not print the way the producer wrote them.

// oldDecodeBytes is the pre-T-183 algorithm for a kind: json.Unmarshal into the
// kind's struct (any fields = float64) and json.Marshal of the any field. It is
// computed here, never hard-coded.
func oldDecodeBytes(t *testing.T, kind string, payload []byte) []byte {
	t.Helper()
	var raw []byte
	var err error
	switch kind {
	case KindProposalUpsert:
		var p ProposalUpsert
		if err = json.Unmarshal(payload, &p); err != nil {
			t.Fatalf("old decode: %v", err)
		}
		raw, err = json.Marshal(p.Proposal)
	case KindVoteCast:
		var v VoteCast
		if err = json.Unmarshal(payload, &v); err != nil {
			t.Fatalf("old decode: %v", err)
		}
		raw, err = json.Marshal(v.Vote)
	case KindParamsSet:
		var p ParamsSet
		if err = json.Unmarshal(payload, &p); err != nil {
			t.Fatalf("old decode: %v", err)
		}
		raw, err = json.Marshal(p.Params)
	default:
		t.Fatalf("oldDecodeBytes: unsupported kind %s", kind)
	}
	if err != nil {
		t.Fatalf("old encode: %v", err)
	}
	return raw
}

// stateWithOldBytes is the state the pre-T-183 code would have built from the
// record: the same keys, holding the old-algorithm bytes.
func stateWithOldBytes(t *testing.T, kind string, payload []byte) *State {
	t.Helper()
	st := NewState()
	old := oldDecodeBytes(t, kind, payload)
	switch kind {
	case KindProposalUpsert:
		var p ProposalUpsert
		if err := json.Unmarshal(payload, &p); err != nil {
			t.Fatal(err)
		}
		st.Proposals[p.ID] = old
	case KindVoteCast:
		var v VoteCast
		if err := json.Unmarshal(payload, &v); err != nil {
			t.Fatal(err)
		}
		if st.Votes[v.ProposalID] == nil {
			st.Votes[v.ProposalID] = map[string]json.RawMessage{}
		}
		st.Votes[v.ProposalID][v.Voter] = old
	case KindParamsSet:
		st.Params = old
	}
	return st
}

// storedOf reads what Apply stored for the fixed ids the tests use.
func storedOf(st *State, kind string) string {
	switch kind {
	case KindProposalUpsert:
		return string(st.Proposals["p1"])
	case KindVoteCast:
		return string(st.Votes["p1"]["v1"])
	case KindParamsSet:
		return string(st.Params)
	}
	return ""
}

func rootOf(t *testing.T, st *State) string {
	t.Helper()
	root, err := StateRoot(st)
	if err != nil {
		t.Fatalf("StateRoot: %v", err)
	}
	return root
}

// wrapKind puts the inner JSON value (the any field) into the real field of the
// kind's payload: the number must reach the any field, not an unknown key.
func wrapKind(kind, inner string) []byte {
	switch kind {
	case KindProposalUpsert:
		return []byte(`{"id":"p1","proposal":` + inner + `}`)
	case KindVoteCast:
		return []byte(`{"proposal_id":"p1","voter":"v1","vote":` + inner + `}`)
	default:
		return []byte(`{"params":` + inner + `}`)
	}
}

var allKinds = []string{KindProposalUpsert, KindVoteCast, KindParamsSet}

func applyOne(t *testing.T, kind string, payload []byte) (*State, error) {
	t.Helper()
	st := NewState()
	return st, Apply(st, mkRecord(t, 1, kind, json.RawMessage(payload)))
}

// (c) exact pins: a big amount in the kind's any field is stored with its exact
// digits, equal to the original inner value, and differs from what the old
// float64 path stored (so a plain json.Unmarshal mutant fails here).
func TestApplyBigValuesSurviveReplayPerKind(t *testing.T) {
	cases := []struct{ name, inner string }{
		{"1e21", `{"deposit":1000000000000000000000}`},
		{"2^53+1", `{"staked_amount":9007199254740993}`},
		{"2^60", `{"staked_amount":1152921504606846976}`},
		{"27 digits", `{"weight":123456789012345678901234567}`},
	}
	for _, kind := range allKinds {
		for _, tc := range cases {
			t.Run(kind+"/"+tc.name, func(t *testing.T) {
				payload := wrapKind(kind, tc.inner)
				st, err := applyOne(t, kind, payload)
				if err != nil {
					t.Fatalf("Apply: %v", err)
				}
				if got := storedOf(st, kind); got != tc.inner {
					t.Fatalf("stored %s, want exactly %s", got, tc.inner)
				}
				if old := oldDecodeBytes(t, kind, payload); bytes.Equal([]byte(storedOf(st, kind)), old) {
					t.Fatalf("equals the old float64 bytes (mutant survived): %s", old)
				}
			})
		}
	}
}

// (b)/A: canonical old-format records store byte-for-byte what the old code
// stored, and the state roots are equal. Key order is the sorted order the old
// producer wrote; the numbers are ones float64 prints back the same way.
func TestApplyOldFormatSmallNumbersReplayIdentically(t *testing.T) {
	inners := []string{
		`{"id":"p1","status":"voting"}`,
		`{"n":0}`, `{"n":42}`, `{"n":-7}`, `{"n":100000000}`, `{"n":9007199254740992}`,
		`{"rate":0.33}`, `{"rate":5e-7}`, `{"rate":-0.25}`,
		`{"at":"2026-12-10T05:00:00.123456789Z"}`,
		`{"nested":{"a":[1,2,{"b":3}],"c":"d"},"none":null,"ok":true}`,
		`"plain string"`, `[1,2,3]`, `null`,
	}
	for _, kind := range allKinds {
		for _, inner := range inners {
			payload := wrapKind(kind, inner)
			st, err := applyOne(t, kind, payload)
			if err != nil {
				t.Fatalf("%s %s: %v", kind, inner, err)
			}
			old := oldDecodeBytes(t, kind, payload)
			if got := storedOf(st, kind); got != string(old) {
				t.Fatalf("%s %s: old %s != new %s", kind, inner, old, got)
			}
			if got := storedOf(st, kind); got != inner && inner != `null` {
				t.Fatalf("%s: canonical record not stored verbatim: %s vs %s", kind, got, inner)
			}
			if oldRoot, newRoot := rootOf(t, stateWithOldBytes(t, kind, payload)), rootOf(t, st); oldRoot != newRoot {
				t.Fatalf("%s %s: StateRoot differs %s vs %s", kind, inner, oldRoot, newRoot)
			}
		}
	}
}

// D: large values differ from the old decode BY DESIGN, in bytes and in
// StateRoot (the replica rule: leader and followers on the same binary).
func TestApplyLargeIntegersDifferFromTheOldDecodeByDesign(t *testing.T) {
	for _, kind := range allKinds {
		for _, v := range []string{"9007199254740993", "1000000000000000000000", "1152921504606846976"} {
			payload := wrapKind(kind, `{"x":`+v+`}`)
			st, err := applyOne(t, kind, payload)
			if err != nil {
				t.Fatalf("%s %s: %v", kind, v, err)
			}
			if bytes.Equal([]byte(storedOf(st, kind)), oldDecodeBytes(t, kind, payload)) {
				t.Fatalf("%s %s: bytes did not differ", kind, v)
			}
			if oldRoot, newRoot := rootOf(t, stateWithOldBytes(t, kind, payload)), rootOf(t, st); oldRoot == newRoot {
				t.Fatalf("%s %s: root did not differ", kind, v)
			}
		}
	}
}

// R1/N2: edge values in the REAL any field of every kind. Valid JSON numbers are
// kept as text (1e999999 never becomes 0 or Inf); a garbled token is an error and
// leaves the state untouched.
func TestApplyUseNumberEdgeValuesPerKind(t *testing.T) {
	for _, kind := range allKinds {
		for _, v := range []string{"1000000000000000000000", "9007199254740993", "1152921504606846976", "1e999999", "1.5", "-0"} {
			payload := wrapKind(kind, `{"x":`+v+`}`)
			st, err := applyOne(t, kind, payload)
			if err != nil {
				t.Fatalf("%s %s: %v", kind, v, err)
			}
			if got := storedOf(st, kind); got != `{"x":`+v+`}` {
				t.Fatalf("%s %s: stored %s", kind, v, got)
			}
		}
		for _, v := range []string{"12a", "1.2.3", "0x10", "--1", "NaN"} {
			st := NewState()
			rec := Record{Seq: 1, Kind: kind, Payload: wrapKind(kind, `{"x":`+v+`}`)}
			if err := Apply(st, rec); err == nil {
				t.Fatalf("%s %s: want an error", kind, v)
			}
			if len(st.Proposals) != 0 || len(st.Votes) != 0 || len(st.Params) != 0 {
				t.Fatalf("%s %s: state changed on error", kind, v)
			}
		}
	}
	// 1e999999: the old float64 decode errored (range); the new one stores the
	// literal. Only StateRoot is affected, no consumer reads these kinds.
	var p ParamsSet
	if err := json.Unmarshal(wrapKind(KindParamsSet, `{"x":1e999999}`), &p); err == nil {
		t.Fatal("the old float64 decode accepted 1e999999; the documented difference no longer holds")
	}
}

// Trailing data after the payload is an ERROR for every kind (json.Unmarshal
// said so before), with the state untouched; surrounding whitespace is fine.
func TestApplyTrailingDataPerKind(t *testing.T) {
	for _, kind := range allKinds {
		base := string(wrapKind(kind, `{"x":1}`))
		for _, tail := range []string{`}`, `]`, `junk`, `{"y":2}`, ` 2`} {
			st := NewState()
			if err := Apply(st, Record{Seq: 1, Kind: kind, Payload: []byte(base + tail)}); err == nil {
				t.Errorf("%s %q: trailing data accepted", kind, tail)
			}
			if len(st.Proposals) != 0 || len(st.Votes) != 0 || len(st.Params) != 0 {
				t.Errorf("%s %q: state changed on error", kind, tail)
			}
		}
		st := NewState()
		if err := Apply(st, Record{Seq: 1, Kind: kind, Payload: []byte(" \n" + base + "  \n")}); err != nil {
			t.Errorf("%s: surrounding whitespace refused: %v", kind, err)
		}
		if !strings.Contains(storedOf(st, kind), `"x":1`) {
			t.Errorf("%s: whitespace-wrapped payload not stored: %q", kind, storedOf(st, kind))
		}
	}
}
