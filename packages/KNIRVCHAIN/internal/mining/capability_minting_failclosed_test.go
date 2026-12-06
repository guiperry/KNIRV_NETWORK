package mining

import (
	"context"
	"errors"
	"sort"
	"strings"
	"sync"
	"testing"

	"KNIRVCHAIN/internal/database"
	"KNIRVCHAIN/internal/graph"
	pb "KNIRVCHAIN/internal/protocol/proto"
	"KNIRVCHAIN/internal/types"
	"KNIRVCHAIN/internal/validation"
)

// q158MemDB is an in-memory database.LevelDBManager used only by these tests.
type q158MemDB struct {
	mu   sync.Mutex
	data map[string][]byte
}

var q158ErrNotFound = errors.New("q158 memdb: not found")

func newQ158MemDB() *q158MemDB { return &q158MemDB{data: map[string][]byte{}} }

func (m *q158MemDB) Put(key, value []byte) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.data[string(key)] = append([]byte(nil), value...)
	return nil
}

func (m *q158MemDB) Get(key []byte) ([]byte, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	v, ok := m.data[string(key)]
	if !ok {
		return nil, q158ErrNotFound
	}
	return append([]byte(nil), v...), nil
}

func (m *q158MemDB) Delete(key []byte) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.data, string(key))
	return nil
}

func (m *q158MemDB) Has(key []byte) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	_, ok := m.data[string(key)]
	return ok, nil
}

func (m *q158MemDB) NewBatch() database.Batch { return nil }
func (m *q158MemDB) WriteBatch(database.Batch) error {
	return errors.New("q158 memdb: batches not supported")
}
func (m *q158MemDB) NewIterator(prefix []byte) database.Iterator { return q158EmptyIter{} }
func (m *q158MemDB) Close() error                                { return nil }
func (m *q158MemDB) CompactRange(start, limit []byte) error      { return nil }
func (m *q158MemDB) GetProperty(property string) (string, error) { return "", nil }

// keys returns the sorted set of stored keys, used to prove no partial state.
func (m *q158MemDB) keys() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]string, 0, len(m.data))
	for k := range m.data {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

type q158EmptyIter struct{}

func (q158EmptyIter) Valid() bool   { return false }
func (q158EmptyIter) Next()         {}
func (q158EmptyIter) Key() []byte   { return nil }
func (q158EmptyIter) Value() []byte { return nil }
func (q158EmptyIter) Error() error  { return nil }
func (q158EmptyIter) Release()      {}

// q158Verifier is a test-only fake that reports whatever the test sets.
type q158Verifier struct {
	result *validation.CapabilityValidationResult
	err    error
	calls  int
}

func (f *q158Verifier) ValidateSkill(ctx context.Context, errorNode *pb.ErrorNode, loraAdapter *types.LoRAAdapterPointer) (*validation.ValidationResponse, error) {
	return nil, validation.ErrVerifierNotConfigured
}

func (f *q158Verifier) ValidateCapabilityProposal(capabilityNode *types.CapabilityNode) (*validation.CapabilityValidationResult, error) {
	f.calls++
	return f.result, f.err
}

var _ validation.Verifier = (*q158Verifier)(nil)

func q158Fixture(t *testing.T, verifier validation.Verifier) (*CapabilityMinter, *graph.NodeStore, *q158MemDB) {
	t.Helper()
	db := newQ158MemDB()
	ns := graph.NewNodeStore(db, nil)
	rm := graph.NewRelationshipManager(db)
	if err := ns.StoreContextNode(&types.ContextNode{ID: "ctx_q158", ContextType: "tool_use", PatternSignature: "sig"}); err != nil {
		t.Fatalf("seed context node: %v", err)
	}
	// A nil *BlockchainStruct: any ledger write reaches a nil receiver and panics,
	// which the mint test reports as a failure.
	return NewCapabilityMinter(nil, ns, rm, nil, verifier), ns, db
}

func q158Proposal(id string) *MintingProposal {
	return &MintingProposal{
		ContextNodeID:        "ctx_q158",
		MinterAddress:        "minter_q158",
		MCPServer:            &types.MCPServerPointer{ServerID: "srv_q158", EndpointURI: "wss://example.invalid/mcp"},
		CapabilityType:       types.CapabilityTypeTool,
		AccessControl:        types.AccessControlPolicy{},
		ProposedCapabilityID: id,
		Status:               MintingStatusProposed,
	}
}

// q158Try runs fn and turns a panic into a named failure of the running test
// or subtest. Without it, a nil dereference (a missing refusal guard) aborts
// the whole test binary, and the report shows a panic instead of the broken
// assertion. ok is false when fn panicked; the caller must then stop.
func q158Try[T any](t *testing.T, what string, fn func() (T, error)) (out T, err error, ok bool) {
	t.Helper()
	defer func() {
		if r := recover(); r != nil {
			t.Errorf("%s panicked instead of refusing (missing guard): %v", what, r)
			ok = false
		}
	}()
	out, err = fn()
	return out, err, true
}

// q158TryErr is q158Try for calls that return only an error.
func q158TryErr(t *testing.T, what string, fn func() error) (err error, ok bool) {
	t.Helper()
	_, err, ok = q158Try(t, what, func() (struct{}, error) { return struct{}{}, fn() })
	return err, ok
}

func q158EqualKeys(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// TestCapabilityMinter_PlaceholderRefusesMint: with the placeholder verifier
// wired in, validation refuses, no capability node is stored and the DB is
// byte-for-byte the same key set as before.
func TestCapabilityMinter_PlaceholderRefusesMint(t *testing.T) {
	minter, ns, db := q158Fixture(t, validation.NewProofVerifier("http://127.0.0.1:9"))
	before := db.keys()

	proposal := q158Proposal("cap_q158_placeholder")
	node, err, ok := q158Try(t, "ValidateCapabilityProposal with placeholder verifier", func() (*types.CapabilityNode, error) {
		return minter.ValidateCapabilityProposal(proposal)
	})
	if !ok {
		return
	}

	if !errors.Is(err, validation.ErrVerifierNotConfigured) {
		t.Fatalf("expected ErrVerifierNotConfigured, got err=%v", err)
	}
	if node != nil {
		t.Fatalf("expected no capability node, got %+v", node)
	}
	if proposal.Status != MintingStatusRejected {
		t.Errorf("expected status rejected, got %q", proposal.Status)
	}
	if _, gerr := ns.GetCapabilityNode("cap_q158_placeholder"); gerr == nil {
		t.Error("capability node must not be stored on refusal")
	}
	if !q158EqualKeys(before, db.keys()) {
		t.Errorf("refusal left partial state: before=%v after=%v", before, db.keys())
	}
}

// TestCapabilityMinter_NilVerifierRefuses: no verifier injected at all.
func TestCapabilityMinter_NilVerifierRefuses(t *testing.T) {
	t.Run("nil_verifier_refuses", func(t *testing.T) {
		minter, _, db := q158Fixture(t, nil)
		before := db.keys()
		_, err, ok := q158Try(t, "ValidateCapabilityProposal with nil verifier", func() (*types.CapabilityNode, error) {
			return minter.ValidateCapabilityProposal(q158Proposal("cap_q158_nil"))
		})
		if !ok {
			return
		}
		if !errors.Is(err, validation.ErrVerifierNotConfigured) {
			t.Fatalf("expected ErrVerifierNotConfigured with nil verifier, got %v", err)
		}
		if !q158EqualKeys(before, db.keys()) {
			t.Errorf("nil-verifier refusal left partial state")
		}
	})
}

// TestCapabilityMinter_RefusesOnVerifierErrorOrInvalid covers the two other
// fail-closed branches: a verifier error, and a verifier verdict of invalid.
func TestCapabilityMinter_RefusesOnVerifierErrorOrInvalid(t *testing.T) {
	cases := map[string]*q158Verifier{
		"verifier_error":  {err: errors.New("dve unreachable")},
		"verdict_invalid": {result: &validation.CapabilityValidationResult{IsValid: false, Notes: "no"}},
		"verdict_nil_nil": {},
	}
	for name, v := range cases {
		t.Run(name, func(t *testing.T) {
			minter, ns, db := q158Fixture(t, v)
			before := db.keys()
			node, err, ok := q158Try(t, "ValidateCapabilityProposal with "+name, func() (*types.CapabilityNode, error) {
				return minter.ValidateCapabilityProposal(q158Proposal("cap_q158_" + name))
			})
			if !ok {
				return
			}
			if err == nil || node != nil {
				t.Fatalf("expected refusal, got node=%v err=%v", node, err)
			}
			if _, gerr := ns.GetCapabilityNode("cap_q158_" + name); gerr == nil {
				t.Error("capability node stored despite refusal")
			}
			if !q158EqualKeys(before, db.keys()) {
				t.Errorf("refusal left partial state")
			}
		})
	}
}

// TestCapabilityMinter_FakeVerifierProceeds: a test-only verifier that returns
// valid lets the same minting code store the capability node.
func TestCapabilityMinter_FakeVerifierProceeds(t *testing.T) {
	fake := &q158Verifier{result: &validation.CapabilityValidationResult{IsValid: true, ComplianceScore: 0.9}}
	minter, ns, _ := q158Fixture(t, fake)

	proposal := q158Proposal("cap_q158_fake")
	node, err := minter.ValidateCapabilityProposal(proposal)
	if err != nil {
		t.Fatalf("expected success with fake verifier, got %v", err)
	}
	if node == nil || node.ID != "cap_q158_fake" {
		t.Fatalf("expected capability node cap_q158_fake, got %+v", node)
	}
	if proposal.Status != MintingStatusValidated {
		t.Errorf("expected status validated, got %q", proposal.Status)
	}
	if fake.calls != 1 {
		t.Errorf("expected exactly one verifier call, got %d", fake.calls)
	}
	if _, gerr := ns.GetCapabilityNode("cap_q158_fake"); gerr != nil {
		t.Errorf("expected stored capability node, got %v", gerr)
	}
}

// TestCapabilityMinter_MintRefusesWithPlaceholder: a node stored earlier (for
// example under the old placeholder) must not mint. The refusal happens before
// the blockchain call, which is nil here, so reaching it would panic.
func TestCapabilityMinter_MintRefusesWithPlaceholder(t *testing.T) {
	minter, ns, db := q158Fixture(t, validation.NewProofVerifier("http://127.0.0.1:9"))
	node := &types.CapabilityNode{
		ID:            "cap_q158_mint",
		ContextNodeID: "ctx_q158",
		MCPPointer:    &types.MCPServerPointer{ServerID: "srv_q158", EndpointURI: "wss://example.invalid/mcp"},
		MinterAddress: "minter_q158",
	}
	if err := ns.StoreCapabilityNode(node); err != nil {
		t.Fatalf("seed capability node: %v", err)
	}
	before := db.keys()

	t.Run("mint_gate_refuses", func(t *testing.T) {
		err, ok := q158TryErr(t, "MintCapabilityNode", func() error {
			return minter.MintCapabilityNode("cap_q158_mint")
		})
		if !ok {
			return
		}
		if !errors.Is(err, validation.ErrVerifierNotConfigured) {
			t.Fatalf("expected mint refusal wrapping ErrVerifierNotConfigured, got %v", err)
		}
		if !strings.Contains(err.Error(), "refusing to mint") {
			t.Errorf("expected refusal message, got %v", err)
		}
		if !q158EqualKeys(before, db.keys()) {
			t.Errorf("mint refusal changed state")
		}
	})
}

// TestSkillMiner_PlaceholderFailsClosed: the skill path must not fabricate
// metrics or mint a skill node when no DVE backend is wired.
func TestSkillMiner_PlaceholderFailsClosed(t *testing.T) {
	db := newQ158MemDB()
	ns := graph.NewNodeStore(db, nil)
	rm := graph.NewRelationshipManager(db)
	sm := NewSkillMiner(nil, ns, rm, nil)

	if err := ns.StoreErrorNode(&pb.ErrorNode{Id: "err_q158", ErrorType: "RuntimeError", ErrorSignature: "sig", Status: graph.ErrorNodeStatusOpen}); err != nil {
		t.Fatalf("seed error node: %v", err)
	}

	res, err := sm.validateWithKNIRVNEXUS(&pb.ErrorNode{Id: "err_q158"}, &types.LoRAAdapterPointer{AdapterID: "ad_q158", Rank: 8, Alpha: 0.5})
	if !errors.Is(err, validation.ErrVerifierNotConfigured) || res != nil {
		t.Fatalf("expected (nil, ErrVerifierNotConfigured), got (%+v, %v)", res, err)
	}

	// Real local check still applies and stays a closed verdict.
	bad, err := sm.validateWithKNIRVNEXUS(&pb.ErrorNode{Id: "err_q158"}, &types.LoRAAdapterPointer{AdapterID: "ad_q158", Rank: 0, Alpha: 0.5})
	if err != nil || bad == nil || bad.IsValid {
		t.Fatalf("expected IsValid=false for invalid LoRA params, got (%+v, %v)", bad, err)
	}

	before := db.keys()
	// Status Proposed: ValidateSkillProposal now refuses any other state (FINDINGS M8).
	proposal := &MiningProposal{ErrorNodeID: "err_q158", MinerAddress: "miner_q158", LoRAAdapter: &types.LoRAAdapterPointer{AdapterID: "ad_q158", Rank: 8, Alpha: 0.5}, ProposedSkillID: "skill_q158", Status: MiningStatusProposed}
	skill, err := sm.ValidateSkillProposal(proposal)
	if err == nil || skill != nil {
		t.Fatalf("expected skill proposal refusal, got skill=%v err=%v", skill, err)
	}
	if !errors.Is(err, validation.ErrVerifierNotConfigured) {
		t.Errorf("expected wrapped ErrVerifierNotConfigured, got %v", err)
	}
	if proposal.Status != MiningStatusRejected {
		t.Errorf("expected status rejected, got %q", proposal.Status)
	}
	if !q158EqualKeys(before, db.keys()) {
		t.Errorf("skill refusal left partial state")
	}
}

// TestCapabilityMinter_SubmitRefusesWithoutVerifier: with no verifier injected,
// SubmitMintingProposal refuses before any transaction and writes nothing. The
// blockchain is nil here, so reaching the submit call would panic and be
// reported as a missing guard.
func TestCapabilityMinter_SubmitRefusesWithoutVerifier(t *testing.T) {
	minter, _, db := q158Fixture(t, nil)
	before := db.keys()

	t.Run("submit_refuses_without_verifier", func(t *testing.T) {
		proposal, err, ok := q158Try(t, "SubmitMintingProposal with nil verifier", func() (*MintingProposal, error) {
			return minter.SubmitMintingProposal("ctx_q158", "minter_q158", &types.MCPServerPointer{ServerID: "srv_q158", EndpointURI: "wss://example.invalid/mcp"}, types.CapabilityTypeTool, types.AccessControlPolicy{})
		})
		if !ok {
			return
		}
		if err == nil || proposal != nil {
			t.Fatalf("expected refusal, got proposal=%v err=%v", proposal, err)
		}
		if !errors.Is(err, ErrNoProofVerifier) {
			t.Fatalf("expected ErrNoProofVerifier, got %v", err)
		}
		if !q158EqualKeys(before, db.keys()) {
			t.Errorf("submit refusal wrote state: before=%v after=%v", before, db.keys())
		}
	})
}

// TestCapabilityMinter_HelperRejectsInvalidVerdict pins the fail-closed gate
// inside validateMCPServerCompliance itself (not only the caller's check in
// ValidateCapabilityProposal): an invalid verdict or a nil verdict must be an
// error, with no result returned.
func TestCapabilityMinter_HelperRejectsInvalidVerdict(t *testing.T) {
	cases := map[string]*q158Verifier{
		"verdict_invalid_nil_error": {result: &validation.CapabilityValidationResult{IsValid: false, Notes: "not compliant"}},
		"verdict_nil_nil_error":     {},
	}
	for name, v := range cases {
		t.Run(name, func(t *testing.T) {
			minter, _, _ := q158Fixture(t, v)
			res, err, ok := q158Try(t, "validateMCPServerCompliance", func() (*validation.CapabilityValidationResult, error) {
				return minter.validateMCPServerCompliance(&types.MCPServerPointer{ServerID: "srv_q158", EndpointURI: "wss://example.invalid/mcp"})
			})
			if !ok {
				return
			}
			if err == nil {
				t.Fatalf("expected error from validateMCPServerCompliance, got nil")
			}
			if res != nil {
				t.Fatalf("expected no result on refusal, got %+v", res)
			}
			if v.calls != 1 {
				t.Errorf("expected exactly one verifier call, got %d", v.calls)
			}
		})
	}
}
