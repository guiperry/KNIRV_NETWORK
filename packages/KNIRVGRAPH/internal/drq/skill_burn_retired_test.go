package drq

// Skill canonicalization burn is retired from KNIRVGRAPH (owner decision Q380).
//
// KNIRVGRAPH's DRQ pipeline is an unattended background process that only holds the
// shared KNIRV_INTERNAL_AUTH_TOKEN service key and never the payer's (creator's)
// private key, so it cannot produce the payer-signed SignedMessage that KNIRVORACLE's
// /oracle/v3/skills/burn now requires. The Broker is to perform the burn instead, as a
// Cortex-signed request (canonical KNIRV signing):
//   - domain "knirv.oracle", purpose "oracle-burn"
//   - reason "skill-invocation:<skill_id>"
//   - payload "burn:<from>:<amount>:<reason>:<nonce>"
//
// Owner decisions still required (to be made by the Broker owner):
//   - where the Broker obtains the creator's (payer's) signing key;
//   - the KNIRVORACLE chainID the signature must be bound to (token/burn.go's n.chainID);
//   - how the burn nonce is sourced (KNIRVORACLE expects the payer's next nonce).

import (
	"testing"
)

// TestSkillBurnRetiredFromGraph confirms the mint flow no longer issues the
// KNIRVORACLE burn call: the burn is the Broker's responsibility now, not
// KNIRVGRAPH's. If a future change re-adds a direct burn here, this test fails.
func TestSkillBurnRetiredFromGraph(t *testing.T) {
	h := newE2EHarness(t, e2eOpts{verified: true})
	if _, err := h.mint(); err != nil {
		t.Fatalf("mint: %v", err)
	}
	if got := h.calls.bodies("oracle.burn"); len(got) != 0 {
		t.Fatalf("KNIRVGRAPH must not burn NRN directly; got %d oracle.burn call(s): %v", len(got), got)
	}
	for _, s := range h.calls.steps() {
		if s == "oracle.burn" {
			t.Fatalf("unexpected oracle.burn step in call sequence: %v", h.calls.steps())
		}
	}
}
