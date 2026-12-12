package network

import (
	"strings"
	"testing"
)

const ownerTestToken = "owner-read-test-token"

// ownerCommit is visCommit with the signer (the owner Cortex) chosen.
func ownerCommit(t *testing.T, desc, visibility, signer string) map[string]interface{} {
	t.Helper()
	c := visCommit(t, desc, visibility)
	c["signer_id"], c["signing_key_id"] = signer, signer
	return c
}

func ownerRouter(t *testing.T) (serve func(path string, headers map[string]string) string) {
	t.Helper()
	t.Setenv("KNIRV_INTERNAL_AUTH_TOKEN", ownerTestToken)
	h, _ := visRouter(t)
	for _, c := range []map[string]interface{}{
		ownerCommit(t, "alpha private failure", "", "cortex-a"),
		ownerCommit(t, "alpha public failure", "public", "cortex-a"),
		ownerCommit(t, "bravo private failure", "", "cortex-b"),
	} {
		if rec := doJSON(t, h, "POST", "/graph/errors/commit", "", c); rec.Code != 200 {
			t.Fatalf("setup commit: %d %s", rec.Code, rec.Body.String())
		}
	}
	return func(path string, headers map[string]string) string { return get(t, h, path, headers) }
}

func ownerAs(owner string) map[string]string {
	return map[string]string{"X-KNIRV-Internal-Token": ownerTestToken, "X-KNIRV-Cortex-ID": owner}
}

func TestOwnerReadSeesOwnPrivateAndPublic(t *testing.T) {
	serve := ownerRouter(t)
	body := serve("/graph/errors", ownerAs("cortex-a"))
	if !strings.Contains(body, "alpha private failure") || !strings.Contains(body, "alpha public failure") {
		t.Fatalf("owner must see own private and public nodes: %s", body)
	}
	if strings.Contains(body, "bravo private failure") {
		t.Fatalf("owner saw another owner's private node: %s", body)
	}
}

func TestOwnerReadOtherOwnerSeesPublicOnly(t *testing.T) {
	serve := ownerRouter(t)
	body := serve("/graph/errors", ownerAs("cortex-b"))
	if !strings.Contains(body, "alpha public failure") || !strings.Contains(body, "bravo private failure") {
		t.Fatalf("cortex-b must see public and its own private node: %s", body)
	}
	if strings.Contains(body, "alpha private failure") {
		t.Fatalf("cortex-b saw cortex-a's private node: %s", body)
	}
	body = serve("/graph/errors", ownerAs("cortex-c"))
	if strings.Contains(body, "private failure") || !strings.Contains(body, "alpha public failure") {
		t.Fatalf("an owner with no nodes must see public only: %s", body)
	}
}

func TestOwnerHeaderWithoutTokenIsIgnored(t *testing.T) {
	serve := ownerRouter(t)
	for name, headers := range map[string]map[string]string{
		"spoofed header, no token": {"X-KNIRV-Cortex-ID": "cortex-a"},
		"header with a bad token":  {"X-KNIRV-Internal-Token": "wrong", "X-KNIRV-Cortex-ID": "cortex-a"},
		"header with empty token":  {"X-KNIRV-Internal-Token": "", "X-KNIRV-Cortex-ID": "cortex-a"},
		"token of the wrong size":  {"X-KNIRV-Internal-Token": ownerTestToken + "x", "X-KNIRV-Cortex-ID": "cortex-a"},
	} {
		body := serve("/graph/errors", headers)
		if strings.Contains(body, "private failure") {
			t.Fatalf("%s: private node served: %s", name, body)
		}
		if !strings.Contains(body, "alpha public failure") {
			t.Fatalf("%s: public node missing: %s", name, body)
		}
		if body != serve("/graph/errors", nil) {
			t.Fatalf("%s: answer differs from the plain public listing", name)
		}
	}
}

func TestOwnerHeaderMissingKeepsExistingBehaviour(t *testing.T) {
	serve := ownerRouter(t)
	internal := serve("/graph/errors", map[string]string{"X-KNIRV-Internal-Token": ownerTestToken})
	if !strings.Contains(internal, "alpha private failure") || !strings.Contains(internal, "bravo private failure") {
		t.Fatalf("the internal token without the header must still read the full listing: %s", internal)
	}
	if strings.Contains(serve("/graph/errors", nil), "private failure") {
		t.Fatal("the token-less listing must stay public only")
	}
}

func TestOwnerHeaderMalformedOrEmptyIsPublicOnly(t *testing.T) {
	serve := ownerRouter(t)
	for _, owner := range []string{"", "   ", "../cortex-a", "cortex a", "cortex-a\x00", strings.Repeat("a", 129), "-cortex-a", "cortex-a,cortex-b", "*"} {
		body := serve("/graph/errors", ownerAs(owner))
		if strings.Contains(body, "private failure") {
			t.Fatalf("owner %q: private node served: %s", owner, body)
		}
		if !strings.Contains(body, "alpha public failure") {
			t.Fatalf("owner %q: public node missing: %s", owner, body)
		}
	}
}

// A caller cannot tell a private node of another owner from a node that does not
// exist: the owner-scoped answer is identical with or without it.
func TestOwnerReadHasNoExistenceOracle(t *testing.T) {
	t.Setenv("KNIRV_INTERNAL_AUTH_TOKEN", ownerTestToken)
	h, _ := visRouter(t)
	doJSON(t, h, "POST", "/graph/errors/commit", "", ownerCommit(t, "shared public failure", "public", "cortex-a"))
	before := get(t, h, "/graph/errors", ownerAs("cortex-c"))
	doJSON(t, h, "POST", "/graph/errors/commit", "", ownerCommit(t, "hidden private failure", "", "cortex-a"))
	after := get(t, h, "/graph/errors", ownerAs("cortex-c"))
	if before != after {
		t.Fatalf("another owner's private node changed the answer:\nbefore=%s\nafter=%s", before, after)
	}
}
