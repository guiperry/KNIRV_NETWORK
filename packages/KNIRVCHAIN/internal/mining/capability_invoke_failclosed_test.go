package mining

import (
	"context"
	"errors"
	"testing"

	"KNIRVCHAIN/internal/types"
)

// TestCapabilityMinter_InvokeFailsClosed: InvokeCapability refuses with no
// fabricated result and no state change. The balance check comes before the MCP
// call and cannot pass, so the mock MCP path is never reached.
func TestCapabilityMinter_InvokeFailsClosed(t *testing.T) {
	minter, ns, db := q158Fixture(t, nil)
	node := &types.CapabilityNode{
		ID:            "cap_q188",
		ContextNodeID: "ctx_q158",
		MCPPointer:    &types.MCPServerPointer{ServerID: "srv_q158", EndpointURI: "wss://example.invalid/mcp"},
		MinterAddress: "minter_q158",
		NRNCost:       10,
	}
	if err := ns.StoreCapabilityNode(node); err != nil {
		t.Fatalf("seed capability node: %v", err)
	}
	before := db.keys()

	t.Run("invoke_refused", func(t *testing.T) {
		res, err, ok := q158Try(t, "InvokeCapability", func() (interface{}, error) {
			return minter.InvokeCapability(context.Background(), "cap_q188", "minter_q158", nil)
		})
		if !ok {
			return
		}
		if err == nil || res != nil {
			t.Fatalf("expected refusal with no result, got res=%v err=%v", res, err)
		}
		if !errors.Is(err, ErrNRNBalanceUnverified) {
			t.Fatalf("expected ErrNRNBalanceUnverified, got %v", err)
		}
		if !q158EqualKeys(before, db.keys()) {
			t.Errorf("invoke refusal changed state")
		}
	})

	t.Run("mcp_invoke_refused", func(t *testing.T) {
		res, err, ok := q158Try(t, "invokeViaMCP", func() (interface{}, error) {
			return minter.invokeViaMCP(context.Background(), node, nil)
		})
		if !ok {
			return
		}
		if res != nil {
			t.Fatalf("expected no fabricated result, got %v", res)
		}
		if !errors.Is(err, ErrMCPInvocationNotImplemented) {
			t.Fatalf("expected ErrMCPInvocationNotImplemented, got %v", err)
		}
	})

	t.Run("balance_check_refused", func(t *testing.T) {
		err, ok := q158TryErr(t, "checkNRNBalance", func() error {
			return minter.checkNRNBalance("minter_q158", 10)
		})
		if !ok {
			return
		}
		if !errors.Is(err, ErrNRNBalanceUnverified) {
			t.Fatalf("expected ErrNRNBalanceUnverified, got %v", err)
		}
	})
}
