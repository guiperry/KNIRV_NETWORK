package blockchain

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// boundWalletMint posts a valid event bundle with the given minter and headers
// to the mint handler. The NRN burn is stubbed so no transaction chain is
// needed, and the returned counter is the number of burns attempted.
func boundWalletMint(t *testing.T, token, boundWallet, minter string) (*httptest.ResponseRecorder, *int) {
	t.Helper()
	burns := 0
	hardeningSeams(t, func(string, uint64) error { burns++; return nil }, nil)
	bcs := newBadgeCredentialServer(t)
	raw, err := json.Marshal(map[string]any{
		"schema_version": eventBundleMintSchema, "event_id": "evt-bound-1", "session_id": "sess-1",
		"project_id": "proj-1", "event_kind": "decision", "minter_address": minter,
		"skills": []map[string]string{{"id": "skill-1"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/v1/event-bundles/mint", strings.NewReader(string(raw)))
	if token != "" {
		req.Header.Set("X-KNIRV-Internal-Token", token)
	}
	if boundWallet != "" {
		req.Header.Set("X-KNIRV-Bound-Wallet", boundWallet)
	}
	rec := httptest.NewRecorder()
	bcs.handleEventBundleMint(rec, req)
	return rec, &burns
}

const testBoundWallet = "knirv1boundwallet0000000000000000000000000"

func TestEventBundleMintBoundWalletFlagOffKeepsTodaysBehaviour(t *testing.T) {
	// Unset flag: a mismatched or missing wallet must not be refused by the
	// new check. Default OFF means no behaviour change.
	t.Setenv("KNIRV_INTERNAL_AUTH_TOKEN", "secret")
	t.Setenv("KNIRV_REQUIRE_BOUND_WALLET", "")
	for _, bound := range []string{"", testBoundWallet} {
		rec, _ := boundWalletMint(t, "secret", bound, "knirv1someoneelse")
		if rec.Code == http.StatusForbidden {
			t.Fatalf("flag off, bound=%q: refused by the bound-wallet check: %s", bound, rec.Body.String())
		}
	}
}

func TestEventBundleMintBoundWalletFlagValueMustBeExactlyOne(t *testing.T) {
	t.Setenv("KNIRV_INTERNAL_AUTH_TOKEN", "secret")
	for _, value := range []string{"0", "true", "yes", "on"} {
		t.Setenv("KNIRV_REQUIRE_BOUND_WALLET", value)
		rec, _ := boundWalletMint(t, "secret", testBoundWallet, "knirv1someoneelse")
		if rec.Code == http.StatusForbidden {
			t.Fatalf("flag %q treated as ON; only exact \"1\" enables it", value)
		}
	}
}

func TestEventBundleMintBoundWalletRefusesMismatchBeforeBurn(t *testing.T) {
	t.Setenv("KNIRV_INTERNAL_AUTH_TOKEN", "secret")
	t.Setenv("KNIRV_REQUIRE_BOUND_WALLET", "1")
	rec, burns := boundWalletMint(t, "secret", testBoundWallet, "knirv1someoneelse")
	if rec.Code != http.StatusForbidden {
		t.Fatalf("mismatch: status = %d, want 403", rec.Code)
	}
	if *burns != 0 {
		t.Fatalf("mismatch burned %d times before refusing; the check must run first", *burns)
	}
	// The 403 must not reveal the bound value.
	if strings.Contains(rec.Body.String(), testBoundWallet) {
		t.Fatalf("403 body leaks the bound wallet: %q", rec.Body.String())
	}
}

func TestEventBundleMintBoundWalletRefusesMissingHeader(t *testing.T) {
	t.Setenv("KNIRV_INTERNAL_AUTH_TOKEN", "secret")
	t.Setenv("KNIRV_REQUIRE_BOUND_WALLET", "1")
	rec, burns := boundWalletMint(t, "secret", "", testBoundWallet)
	if rec.Code != http.StatusForbidden || *burns != 0 {
		t.Fatalf("missing bound wallet: status = %d burns = %d, want 403 and no burn", rec.Code, *burns)
	}
}

// The match is exact: case, whitespace and length must all agree with the
// bound wallet. Each refused variant must also burn nothing.
func TestEventBundleMintBoundWalletMatchIsExact(t *testing.T) {
	t.Setenv("KNIRV_INTERNAL_AUTH_TOKEN", "secret")
	t.Setenv("KNIRV_REQUIRE_BOUND_WALLET", "1")
	refused := map[string]string{
		"upper-cased":         strings.ToUpper(testBoundWallet),
		"leading+trailing ws": "  " + testBoundWallet + "  ",
		"leading ws":          " " + testBoundWallet,
		"trailing ws":         testBoundWallet + "\t",
		"prefix of bound":     testBoundWallet[:len(testBoundWallet)-1],
		"bound plus suffix":   testBoundWallet + "x",
	}
	for name, minter := range refused {
		rec, burns := boundWalletMint(t, "secret", testBoundWallet, minter)
		if rec.Code != http.StatusForbidden || *burns != 0 {
			t.Fatalf("%s minter %q: status = %d burns = %d, want 403 and no burn", name, minter, rec.Code, *burns)
		}
	}
}

// A whitespace-only minter passes field validation (it is non-empty raw), so
// the bound-wallet check is what must refuse it when the header is empty.
func TestEventBundleMintBoundWalletRefusesWhitespaceMinterWithEmptyHeader(t *testing.T) {
	t.Setenv("KNIRV_INTERNAL_AUTH_TOKEN", "secret")
	t.Setenv("KNIRV_REQUIRE_BOUND_WALLET", "1")
	rec, burns := boundWalletMint(t, "secret", "", "   ")
	if rec.Code != http.StatusForbidden || *burns != 0 {
		t.Fatalf("whitespace minter + empty header: status = %d burns = %d, want 403 and no burn", rec.Code, *burns)
	}
}

func TestEventBundleMintBoundWalletExactWalletAccepted(t *testing.T) {
	t.Setenv("KNIRV_INTERNAL_AUTH_TOKEN", "secret")
	t.Setenv("KNIRV_REQUIRE_BOUND_WALLET", "1")
	rec, burns := boundWalletMint(t, "secret", testBoundWallet, testBoundWallet)
	if rec.Code == http.StatusForbidden || *burns != 1 {
		t.Fatalf("exact wallet: status = %d burns = %d, want not refused and 1 burn", rec.Code, *burns)
	}
}

func TestEventBundleMintBoundWalletRequiresInternalTokenFirst(t *testing.T) {
	t.Setenv("KNIRV_INTERNAL_AUTH_TOKEN", "secret")
	t.Setenv("KNIRV_REQUIRE_BOUND_WALLET", "1")
	// No token, mismatched wallet: the token gate must answer first (401),
	// with no burn and no bound-wallet detail.
	rec, burns := boundWalletMint(t, "", testBoundWallet, "knirv1someoneelse")
	if rec.Code != http.StatusUnauthorized || *burns != 0 {
		t.Fatalf("no token: status = %d burns = %d, want 401 and no burn", rec.Code, *burns)
	}
}

func TestEventBundleMintBoundWalletAcceptsMatchingWallet(t *testing.T) {
	t.Setenv("KNIRV_INTERNAL_AUTH_TOKEN", "secret")
	t.Setenv("KNIRV_REQUIRE_BOUND_WALLET", "1")
	rec, burns := boundWalletMint(t, "secret", testBoundWallet, testBoundWallet)
	if rec.Code == http.StatusForbidden {
		t.Fatalf("matching wallet refused: %s", rec.Body.String())
	}
	if *burns != 1 {
		t.Fatalf("matching wallet: burns = %d, want 1 (the mint went on)", *burns)
	}
}
