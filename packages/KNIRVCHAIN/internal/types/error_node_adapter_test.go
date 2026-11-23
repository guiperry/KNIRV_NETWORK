package types

import "testing"

// The ErrorNode record type was removed in D3-4: the chain now stores the shared
// proto ErrorNode (internal/protocol/proto), and the store-level tests live in
// internal/graph/error_node_store_test.go. What remains in this package is the
// status vocabulary those tests depend on, so it is pinned here.

// The canonical status strings are the exact values persisted and sent on the
// wire. Changing one of them silently breaks every stored row.
func TestNodeStatusCanonicalStrings(t *testing.T) {
	want := map[NodeStatus]string{
		NodeStatusOpen:       "Open",
		NodeStatusInProgress: "InProgress",
		NodeStatusResolved:   "Resolved",
		NodeStatusValidated:  "Validated",
		NodeStatusRejected:   "Rejected",
	}
	for status, s := range want {
		if string(status) != s {
			t.Errorf("status constant = %q, want %q", status, s)
		}
		if !IsValidNodeStatus(status) {
			t.Errorf("IsValidNodeStatus(%q) = false, want true", status)
		}
	}
}

// Case is not folded and the empty string is not a valid status; the store
// applies its own empty-means-Open policy before it calls this.
func TestIsValidNodeStatusRejectsNonCanonical(t *testing.T) {
	for _, s := range []NodeStatus{"", "open", "OPEN", "Bogus", "Open "} {
		if IsValidNodeStatus(s) {
			t.Errorf("IsValidNodeStatus(%q) = true, want false", s)
		}
	}
}
