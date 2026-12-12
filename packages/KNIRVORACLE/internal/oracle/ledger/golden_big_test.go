package ledger

import (
	"encoding/json"
	"path/filepath"
	"testing"
)

// T-183 unit 2: a SECOND golden log that carries big-amount records for the
// three any-typed kinds, written through the real Log.Append path. The original
// goldenStateRoot / goldenLastHash (golden_test.go:15-16) are NOT touched and
// must not be regenerated: they pin the small-number log and prove old-format
// records still replay byte for byte. These constants pin the NEW behaviour and
// were taken from a fresh process replay of this log (reviewed, see the author
// report). Any later change to Apply, the canonical encoding or the record hash
// changes them and must be a deliberate format change.
const (
	goldenBigStateRoot = "27ec9cc14272a366cedafcfe755410012b968c430a2238b5da164be1f1bfbb0e"
	goldenBigLastHash  = "c8f1efc53f84694e12f4fd93f6d593ba0f0cd4bf6497676c701cfbc1269b4cb4"
)

// appendAllBig is appendAll's twin: the same genesis, one big-amount record per
// any-typed kind (1e21, 2^53+1, 2^60) and one small-number record per kind. The
// payloads are raw JSON so the exact old-format number text reaches the log.
func appendAllBig(t *testing.T, log *Log) {
	t.Helper()
	steps := []struct {
		kind    string
		payload any
	}{
		{KindGenesis, Genesis{ChainID: "knirvoracle-1", Name: "NRN", Symbol: "NRN", Owner: "owner", InitialSupply: "1000", MaxSupply: "10000"}},
		{KindProposalUpsert, json.RawMessage(`{"id":"p1","proposal":{"deposit":1000000000000000000000,"id":"p1","status":"voting"}}`)},
		{KindProposalUpsert, json.RawMessage(`{"id":"p2","proposal":{"id":"p2","staked_amount":9007199254740993}}`)},
		{KindProposalUpsert, json.RawMessage(`{"id":"p3","proposal":{"id":"p3","status":"passed","tally":{"yes":5,"no":0},"rate":0.33}}`)},
		{KindVoteCast, json.RawMessage(`{"proposal_id":"p1","voter":"v1","vote":{"option":"yes","weight":1000000000000000000000}}`)},
		{KindVoteCast, json.RawMessage(`{"proposal_id":"p1","voter":"v2","vote":{"option":"no","weight":7}}`)},
		{KindParamsSet, json.RawMessage(`{"params":{"min_stake":"10","min_validator_stake":1152921504606846976,"quorum":0.33}}`)},
	}
	for _, step := range steps {
		if _, err := log.Append(step.kind, step.payload); err != nil {
			t.Fatalf("append %s: %v", step.kind, err)
		}
	}
}

func TestReplayMatchesGoldenBigStateRootAndHead(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state_log.json")
	writer, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	appendAllBig(t, writer)
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}

	// A fresh Log and a fresh State, as a new process would build them.
	reader, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	state, err := Replay(reader.Records())
	if err != nil {
		t.Fatal(err)
	}
	root, err := StateRoot(state)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("BIG_GOLDEN root=%s head=%s", root, reader.LastHash())
	if reader.LastHash() != goldenBigLastHash {
		t.Fatalf("log head = %s, want %s", reader.LastHash(), goldenBigLastHash)
	}
	if root != goldenBigStateRoot {
		t.Fatalf("state root = %s, want %s", root, goldenBigStateRoot)
	}
	// The big values really are in the replayed state, digit for digit.
	if got := string(state.Proposals["p1"]); got != `{"deposit":1000000000000000000000,"id":"p1","status":"voting"}` {
		t.Fatalf("p1 = %s", got)
	}
	if got := string(state.Proposals["p2"]); got != `{"id":"p2","staked_amount":9007199254740993}` {
		t.Fatalf("p2 = %s", got)
	}
	if got := string(state.Votes["p1"]["v1"]); got != `{"option":"yes","weight":1000000000000000000000}` {
		t.Fatalf("v1 vote = %s", got)
	}
	if got := string(state.Params); got != `{"min_stake":"10","min_validator_stake":1152921504606846976,"quorum":0.33}` {
		t.Fatalf("params = %s", got)
	}
}

// Replaying the same big log twice in one process gives the same root: the new
// decode has no map-order or time dependence.
func TestBigGoldenReplayIsDeterministic(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state_log.json")
	log, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	appendAllBig(t, log)
	var roots [3]string
	for i := range roots {
		state, err := Replay(log.Records())
		if err != nil {
			t.Fatal(err)
		}
		roots[i] = rootOf(t, state)
	}
	if roots[0] != roots[1] || roots[1] != roots[2] {
		t.Fatalf("replay roots differ: %v", roots)
	}
	if err := log.Close(); err != nil {
		t.Fatal(err)
	}
}
