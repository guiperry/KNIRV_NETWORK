package replica

import (
	"encoding/json"
	"testing"

	"github.com/knirvcorp/knirvoracle/internal/oracle/ledger"
)

func richState() *ledger.State {
	s := ledger.NewState()
	s.TotalSupply = "1000"
	s.Balances["owner"] = "990"
	s.Balances["esc"] = "10"
	s.Nonces["owner"] = 2
	s.Registered["owner"] = true
	s.Proposals["p1"] = json.RawMessage(`{"id":"p1"}`)
	s.Votes["p1"] = map[string]json.RawMessage{"v1": json.RawMessage(`true`)}
	s.Bonds["b1"] = ledger.BondState{HoldID: "b1", Amount: "10", Status: ledger.BondStatusPending}
	s.SpendHolds["h1"] = ledger.SpendState{
		HoldID: "h1", Cap: "100", Spent: "4", Status: ledger.SpendStatusPending,
		Captures: map[string]string{"call-1": "4"}, Receipts: map[string]string{"r1": "call-1"},
	}
	s.Starters["dev-1"] = ledger.StarterState{AllowanceAddr: "allow-1", Funder: "owner", Amount: "5"}
	return s
}

// TestCloneStateKeepsOptionalMapsNonNil is the T-197 fix A check: the follower's
// working copy must keep Bonds, SpendHolds and Starters non-nil, so the first
// replayed hold or starter record has a map to write into.
func TestCloneStateKeepsOptionalMapsNonNil(t *testing.T) {
	for name, src := range map[string]*ledger.State{"nil": nil, "empty": ledger.NewState(), "rich": richState()} {
		t.Run(name, func(t *testing.T) {
			out, err := cloneState(src)
			if err != nil {
				t.Fatal(err)
			}
			if out.Bonds == nil || out.SpendHolds == nil || out.Starters == nil {
				t.Fatalf("clone has a nil optional map: bonds=%v spend=%v starters=%v",
					out.Bonds == nil, out.SpendHolds == nil, out.Starters == nil)
			}
		})
	}
}

// TestCloneStateKeepsStateRoot: the copy hashes byte-identical to its source,
// for an empty and a non-empty state.
func TestCloneStateKeepsStateRoot(t *testing.T) {
	for name, src := range map[string]*ledger.State{"empty": ledger.NewState(), "rich": richState()} {
		t.Run(name, func(t *testing.T) {
			want, err := ledger.StateRoot(src)
			if err != nil {
				t.Fatal(err)
			}
			out, err := cloneState(src)
			if err != nil {
				t.Fatal(err)
			}
			if got, _ := ledger.StateRoot(out); got != want {
				t.Fatalf("clone root %s != source root %s", got, want)
			}
		})
	}
}

// TestCloneStateIsIndependent: mutating every map of the copy, nested ones
// included, never touches the source.
func TestCloneStateIsIndependent(t *testing.T) {
	src := richState()
	before, err := ledger.StateRoot(src)
	if err != nil {
		t.Fatal(err)
	}
	out, err := cloneState(src)
	if err != nil {
		t.Fatal(err)
	}
	out.Balances["owner"] = "0"
	out.Nonces["owner"] = 99
	out.Registered["x"] = true
	out.Proposals["p2"] = json.RawMessage(`{}`)
	out.Votes["p1"]["v2"] = json.RawMessage(`false`)
	out.Bonds["b2"] = ledger.BondState{HoldID: "b2"}
	out.SpendHolds["h1"].Captures["call-2"] = "1"
	out.SpendHolds["h1"].Receipts["r2"] = "call-2"
	out.Starters["dev-2"] = ledger.StarterState{}
	if after, _ := ledger.StateRoot(src); after != before {
		t.Fatalf("source root moved after mutating the clone: %s -> %s", before, after)
	}
	if len(src.SpendHolds["h1"].Captures) != 1 || len(src.Votes["p1"]) != 1 {
		t.Fatalf("nested source maps were aliased by the clone")
	}
}

// TestReplayFirstHoldOntoDecodedStateViaClone: a JSON-decoded local state (nil
// optional maps, as a mirror reload gives) cloned and then fed the first spend
// hold replays without panicking.
func TestReplayFirstHoldOntoDecodedStateViaClone(t *testing.T) {
	body, err := json.Marshal(ledger.NewState())
	if err != nil {
		t.Fatal(err)
	}
	var decoded ledger.State
	if err := json.Unmarshal(body, &decoded); err != nil {
		t.Fatal(err)
	}
	work, err := cloneState(&decoded)
	if err != nil {
		t.Fatal(err)
	}
	payload, _ := json.Marshal(ledger.SpendHold{HoldID: "h1", Cap: "5", Status: ledger.SpendStatusPending})
	defer func() {
		if p := recover(); p != nil {
			t.Fatalf("replay panicked: %v", p)
		}
	}()
	if err := ledger.Apply(work, ledger.Record{Kind: ledger.KindSpendHold, Payload: payload}); err != nil {
		t.Fatalf("apply spend hold: %v", err)
	}
	if _, ok := work.SpendHolds["h1"]; !ok {
		t.Fatalf("spend hold not recorded")
	}
}

// TestCloneStateKeepsRootOfPersistedMirror: the follower's local state is
// decoded from its own mirror file. Those bytes always carry "{}" (never null)
// for the non-omitempty maps, so the decoded copy and its clone hash the same
// as the state that was written (t2j R1).
func TestCloneStateKeepsRootOfPersistedMirror(t *testing.T) {
	for name, src := range map[string]*ledger.State{"empty": ledger.NewState(), "rich": richState()} {
		t.Run(name, func(t *testing.T) {
			want, err := ledger.StateRoot(src)
			if err != nil {
				t.Fatal(err)
			}
			body, err := json.Marshal(src)
			if err != nil {
				t.Fatal(err)
			}
			var decoded ledger.State
			if err := json.Unmarshal(body, &decoded); err != nil {
				t.Fatal(err)
			}
			out, err := cloneState(&decoded)
			if err != nil {
				t.Fatal(err)
			}
			if got, _ := ledger.StateRoot(out); got != want {
				t.Fatalf("clone of decoded mirror root %s != written root %s", got, want)
			}
		})
	}
}
