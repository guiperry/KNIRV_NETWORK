package network

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/KNIRV/KNIRV_NETWORK/KNIRVGRAPH/internal/locator"
)

// T-353: a revoked Cortex's key can date nothing after its revocation, even
// when the key self-certifies the Cortex ID; a pre-revocation entry stays valid;
// a registry outage hides an entry instead of marking the chain tampered.

// revokedResolver is a signer resolver that also answers the revocation date.
type revokedResolver struct {
	addr      string
	revokedAt int64
	revoked   bool
	err       error
}

func (r revokedResolver) ResolveErrorCommitSigner(string) (string, bool) { return r.addr, r.err == nil }

func (r revokedResolver) LookupErrorCommitSigner(string) (string, error) {
	if r.err != nil {
		return "", r.err
	}
	return r.addr, nil
}

func (r revokedResolver) LookupRevocation(string) (int64, bool, error) {
	if r.err != nil {
		return 0, false, r.err
	}
	return r.revokedAt, r.revoked, nil
}

func TestHistoryEntryAfterRevocationRefused(t *testing.T) {
	key := randomTestKey(t)
	payload, _ := locator.VisibilityChangePayload("n1", 1, locator.VisibilityPrivate, locator.VisibilityPublic, "cortex-a", "h0", locator.PublishAck)
	at := time.Unix(1_700_000_000, 0)
	sig, addr := signVisibilityForTest(t, key, errorVisibilitySigningPurpose, payload, at)
	owner := testCortexID(t, sig)
	res := revokedResolver{addr: addr, revoked: true, revokedAt: at.Add(time.Minute).Unix()}
	v := NewErrorCommitVerifier(res, testErrorCommitChainID)

	if issuedAt, err := v.VerifyVisibilityHistory(owner, payload, sig); err != nil {
		t.Fatalf("entry signed before the revocation refused: %v", err)
	} else if issuedAt != at.Unix() {
		t.Fatalf("history issue time = %d, want the signed %d", issuedAt, at.Unix())
	}

	late, _ := signVisibilityForTest(t, key, errorVisibilitySigningPurpose, payload, at.Add(2*time.Minute))
	_, err := v.VerifyVisibilityHistory(owner, payload, late)
	if err == nil {
		t.Fatal("entry signed after the revocation was accepted")
	}
	if errors.Is(err, locator.ErrVisibilityVerifyUnavailable) || errors.Is(err, locator.ErrVisibilitySignerNotRegistered) {
		t.Fatalf("entry after revocation err=%v, want a chain refusal", err)
	}

	// Exactly the revocation second is still pre-revocation.
	edge, _ := signVisibilityForTest(t, key, errorVisibilitySigningPurpose, payload, time.Unix(res.revokedAt, 0))
	if _, err := v.VerifyVisibilityHistory(owner, payload, edge); err != nil {
		t.Fatalf("entry at the revocation second refused: %v", err)
	}
}

func TestHistoryRegistryOutageHidesNewEntry(t *testing.T) {
	key := randomTestKey(t)
	payload, _ := locator.VisibilityChangePayload("n1", 1, locator.VisibilityPrivate, locator.VisibilityPublic, "cortex-a", "h0", locator.PublishAck)
	sig, addr := signVisibilityForTest(t, key, errorVisibilitySigningPurpose, payload, time.Unix(1_700_000_000, 0))
	owner := testCortexID(t, sig)
	res := revokedResolver{addr: addr, err: fmt.Errorf("%w: backend down", ErrSignerSourceUnavailable)}
	v := NewErrorCommitVerifier(res, testErrorCommitChainID)
	if _, err := v.VerifyVisibilityHistory(owner, payload, sig); !errors.Is(err, locator.ErrVisibilityVerifyUnavailable) {
		t.Fatalf("registry outage err=%v, want ErrVisibilityVerifyUnavailable", err)
	}
}

func TestSignerSourceKeepsRevocationThroughOutage(t *testing.T) {
	_, addr := signVisibilityForTest(t, randomTestKey(t), errorVisibilitySigningPurpose, []byte("probe"), time.Now())
	down := false
	fetch := func(context.Context, string) (CortexSignerRecord, bool, error) {
		if down {
			return CortexSignerRecord{}, false, errors.New("backend down")
		}
		return CortexSignerRecord{Address: addr, Revoked: true, RevokedAt: 1_700_000_000}, true, nil
	}
	src := NewCortexSignerSource(fetch, CortexSignerSourceConfig{})
	if at, revoked, err := src.LookupRevocation("cx-r"); err != nil || !revoked || at != 1_700_000_000 {
		t.Fatalf("first lookup = %d %v %v", at, revoked, err)
	}
	if _, err := src.LookupErrorCommitSigner("cx-r"); !errors.Is(err, ErrSignerNotRegistered) {
		t.Fatalf("revoked signer address lookup err=%v, want ErrSignerNotRegistered", err)
	}
	down = true
	// Past the 60 s positive refresh: only the permanent revocation cache can answer.
	src.now = func() time.Time { return time.Now().Add(2 * time.Hour) }
	if at, revoked, err := src.LookupRevocation("cx-r"); err != nil || !revoked || at != 1_700_000_000 {
		t.Fatalf("cached revocation lost in an outage: %d %v %v", at, revoked, err)
	}
	if _, _, err := src.LookupRevocation("cx-new"); !errors.Is(err, ErrSignerSourceUnavailable) {
		t.Fatalf("uncached signer in an outage err=%v, want ErrSignerSourceUnavailable", err)
	}
}
