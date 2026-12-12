package p2p

import (
	"strings"
	"testing"
)

// The prefix is exactly /KNIRVCHAIN-dht/<chainID>, with no peer-id segment.
func TestChainDHTProtocolPrefixIsChainWide(t *testing.T) {
	got := string(chainDHTProtocolPrefix("knirv-testnet-1"))
	if got != "/KNIRVCHAIN-dht/knirv-testnet-1" {
		t.Fatalf("prefix = %q", got)
	}
	if strings.Count(got, "/") != 2 {
		t.Fatalf("prefix %q has a segment after the chain id", got)
	}
	if chainDHTProtocolPrefix("knirv-testnet-1") != chainDHTProtocolPrefix("knirv-testnet-1") {
		t.Fatal("prefix is not deterministic")
	}
	if chainDHTProtocolPrefix("a") == chainDHTProtocolPrefix("b") {
		t.Fatal("different chains must not share a prefix")
	}
}
