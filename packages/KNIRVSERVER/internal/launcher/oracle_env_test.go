package launcher

import "testing"

func TestOracleEnvOverridesForwardsInternalToken(t *testing.T) {
	if got := oracleEnvOverrides(""); got != nil {
		t.Fatalf("empty token must not be forwarded, got %d entries", len(got))
	}
	if got := oracleEnvOverrides("   "); got != nil {
		t.Fatal("blank token must not be forwarded")
	}
	got := oracleEnvOverrides(" tok ")
	if len(got) != 1 || got["KNIRV_INTERNAL_AUTH_TOKEN"] != "tok" {
		t.Fatalf("unexpected overrides: %d entries", len(got))
	}
}
