package tunnel

import (
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/guiperry/knirv-sdk-go/signing"
)

// Q509 Unit A: gate configuration. Root keys here are synthetic test keys.

func gcRootHex(t *testing.T, b byte) string { return hex.EncodeToString(rgtRootPub(t, rgtKey(b))) }

func gcLoad(t *testing.T, js string) *GateConfig {
	t.Helper()
	c, err := LoadGateConfig([]byte(js))
	if err != nil {
		t.Fatalf("LoadGateConfig(%s): %v", js, err)
	}
	return c
}

func gcAdmit(g *ResourceTicketGate, rec signing.ResourceTicketRecord, now time.Time) error {
	return g.Admit(rec, raAdm.Resource, raAdm.Action, raAdm.Audience, rgtConn, now, nil)
}

func TestGateConfigBuildsAGateThatTrustsOnlyTheConfiguredRoots(t *testing.T) {
	now := time.Now()
	c := gcLoad(t, fmt.Sprintf(`{"chain_id":%q,"trusted_root_keys":[%q]}`, rgtChain, gcRootHex(t, 0x44)))
	g, adm, err := c.Build("")
	if err != nil {
		t.Fatal(err)
	}
	if want := (RelayAdmission{DefaultRelayResource, DefaultRelayAction, DefaultRelayAudience}); adm != want {
		t.Fatalf("default scope = %+v, want %+v", adm, want)
	}
	if err := gcAdmit(g, rgtRecordFor(t, rgtKey(0x44), now, "tkt-gc-ok", rgtConn), now); err != nil {
		t.Fatalf("a ticket by the configured root: %v", err)
	}
	// Unknown / forged root: signed by a key that is NOT configured.
	err = gcAdmit(g, rgtRecordFor(t, rgtKey(0x55), now, "tkt-gc-forged", rgtConn), now)
	if !errors.Is(err, signing.ErrTicketWrongSigner) {
		t.Fatalf("a ticket by an unconfigured root: got %v, want ErrTicketWrongSigner", err)
	}
	// And it installs on a manager.
	tm, _, _ := setupTunnelManagerWithVerifier(t)
	if err := tm.SetResourceTicketGate(g, adm); err != nil {
		t.Fatal(err)
	}
}

func TestGateConfigChainIDDefaultsToTheGatewaysAndConfiguredWins(t *testing.T) {
	now := time.Now()
	root := gcRootHex(t, 0x44)
	noChain := gcLoad(t, fmt.Sprintf(`{"trusted_root_keys":[%q]}`, root))
	if _, _, err := noChain.Build(""); !errors.Is(err, ErrGateConfigChainID) {
		t.Fatalf("no chain id anywhere: got %v, want ErrGateConfigChainID", err)
	}
	g, _, err := noChain.Build(rgtChain) // the gateway's configured chain id is the default
	if err != nil {
		t.Fatal(err)
	}
	if err := gcAdmit(g, rgtRecordFor(t, rgtKey(0x44), now, "tkt-gc-chain", rgtConn), now); err != nil {
		t.Fatalf("default chain id: %v", err)
	}
	// A chain id in the config beats the default: a ticket for rgtChain is refused.
	other := gcLoad(t, fmt.Sprintf(`{"chain_id":"knirv-other-1","trusted_root_keys":[%q]}`, root))
	g2, _, err := other.Build(rgtChain)
	if err != nil {
		t.Fatal(err)
	}
	if err := gcAdmit(g2, rgtRecordFor(t, rgtKey(0x44), now, "tkt-gc-chain2", rgtConn), now); err == nil {
		t.Fatal("a ticket for another chain must be refused")
	}
}

func TestGateConfigRootKeysFailClosed(t *testing.T) {
	good := gcRootHex(t, 0x44)
	if _, _, err := gcLoad(t, `{"trusted_root_keys":[]}`).Build(rgtChain); !errors.Is(err, ErrResourceTicketNoRoots) {
		t.Fatalf("no roots: got %v", err)
	}
	if _, _, err := (*GateConfig)(nil).Build(rgtChain); !errors.Is(err, ErrResourceTicketNoRoots) {
		t.Fatalf("nil config: got %v", err)
	}
	for name, k := range map[string]string{
		"not hex":              "zz" + good[2:],
		"empty":                "",
		"too short":            good[:60],
		"too long":             good + "00",
		"prefix 04":            "04" + good[2:],
		"uncompressed 65 byte": "04" + strings.Repeat("ab", 64),
	} {
		_, _, err := gcLoad(t, fmt.Sprintf(`{"trusted_root_keys":[%q,%q]}`, good, k)).Build(rgtChain)
		if !errors.Is(err, ErrGateConfigRootKey) {
			t.Errorf("%s: got %v, want ErrGateConfigRootKey (one bad key refuses the whole config)", name, err)
		}
	}
	g, _, err := gcLoad(t, fmt.Sprintf(`{"trusted_root_keys":[%q,%q]}`, good, good)).Build(rgtChain)
	if err != nil {
		t.Fatal(err)
	}
	if len(g.roots) != 1 {
		t.Fatalf("a duplicate root must be kept once, got %d", len(g.roots))
	}
}

func TestGateConfigEpochAndRelayScopeKeys(t *testing.T) {
	now := time.Now()
	root := gcRootHex(t, 0x44)
	g, _, err := gcLoad(t, fmt.Sprintf(`{"trusted_root_keys":[%q]}`, root)).Build(rgtChain)
	if err != nil {
		t.Fatal(err)
	}
	if g.minEpoch != 0 {
		t.Fatalf("the default epoch floor is 0 (no assertion), got %d", g.minEpoch)
	}
	g6, _, err := gcLoad(t, fmt.Sprintf(`{"trusted_root_keys":[%q],"min_root_epoch":6}`, root)).Build(rgtChain)
	if err != nil {
		t.Fatal(err)
	}
	// The fixture ticket has root_epoch 5: below a floor of 6.
	if err := gcAdmit(g6, rgtRecordFor(t, rgtKey(0x44), now, "tkt-gc-ep", rgtConn), now); !errors.Is(err, signing.ErrTicketEpoch) {
		t.Fatalf("below the floor: got %v, want ErrTicketEpoch", err)
	}
	_, adm, err := gcLoad(t, fmt.Sprintf(`{"trusted_root_keys":[%q],"relay_resource":"knirv://r","relay_action":"a","relay_audience":"aud"}`, root)).Build(rgtChain)
	if err != nil {
		t.Fatal(err)
	}
	if adm != (RelayAdmission{"knirv://r", "a", "aud"}) {
		t.Fatalf("scope overrides not applied: %+v", adm)
	}
	big := strings.Repeat("r", 513)
	if _, _, err := gcLoad(t, fmt.Sprintf(`{"trusted_root_keys":[%q],"relay_resource":%q}`, root, big)).Build(rgtChain); !errors.Is(err, ErrRelayAdmissionConfig) {
		t.Fatalf("oversized scope: got %v", err)
	}
}

func TestLoadGateConfigIsStrict(t *testing.T) {
	for name, in := range map[string]string{
		"empty":            "",
		"not json":         "nope",
		"unknown field":    `{"trusted_root_keys":["aa"],"extra":1}`,
		"trailing object":  `{"trusted_root_keys":["aa"]}{}`,
		"trailing garbage": `{"trusted_root_keys":["aa"]} x`,
		"array":            `[]`,
		"too large":        `{"trusted_root_keys":["` + strings.Repeat("a", 70<<10) + `"]}`,
	} {
		if _, err := LoadGateConfig([]byte(in)); !errors.Is(err, ErrGateConfigSyntax) {
			t.Errorf("%s: got %v, want ErrGateConfigSyntax", name, err)
		}
	}
}
