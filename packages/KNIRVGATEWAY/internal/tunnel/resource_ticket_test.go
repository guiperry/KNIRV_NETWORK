package tunnel

import (
	"bytes"
	"encoding/hex"
	"errors"
	"math"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/guiperry/knirv-sdk-go/signing"
)

const rgtChain = "knirv-test-1"

func rgtKey(b byte) []byte { return bytes.Repeat([]byte{b}, 32) }

const rgtConn = "conn-1"

func rgtRecord(t *testing.T, priv []byte, now time.Time) signing.ResourceTicketRecord {
	t.Helper()
	return rgtRecordFor(t, priv, now, "tkt-gw-1", rgtConn)
}

// rgtRecordFor signs a ticket with the given id, bound to connection conn
// (empty conn gives a ticket with no connection binding). It names no holder key,
// so no holder proof is required.
func rgtRecordFor(t *testing.T, priv []byte, now time.Time, id, conn string) signing.ResourceTicketRecord {
	t.Helper()
	return rgtSign(t, priv, now, signing.ResourceTicket{
		TicketID:     id,
		Resource:     "knirv://cortex/c1/stem/s1",
		Action:       "invoke",
		ConnectionID: conn,
		Audience:     "gateway",
		MaxUses:      1,
		MaxSpendNRN:  1000,
		RootEpoch:    5,
	})
}

// rgtHolderRecord signs a ticket that names holderHex (hex compressed secp256k1)
// as its holder key.
func rgtHolderRecord(t *testing.T, priv []byte, now time.Time, id, holderHex string) signing.ResourceTicketRecord {
	t.Helper()
	return rgtSign(t, priv, now, signing.ResourceTicket{
		TicketID:     id,
		Resource:     "knirv://cortex/c1/stem/s1",
		Action:       "invoke",
		ConnectionID: rgtConn,
		HolderPubKey: holderHex,
		Audience:     "gateway",
		MaxUses:      1,
		MaxSpendNRN:  1000,
		RootEpoch:    5,
	})
}

func rgtSign(t *testing.T, priv []byte, now time.Time, base signing.ResourceTicket) signing.ResourceTicketRecord {
	t.Helper()
	tk := signing.NewResourceTicket(base, now, now.Add(time.Minute))
	rec, err := signing.SignResourceTicket(priv, rgtChain, tk)
	if err != nil {
		t.Fatalf("SignResourceTicket: %v", err)
	}
	return rec
}

func rgtRootPub(t *testing.T, priv []byte) []byte {
	t.Helper()
	s, err := signing.NewLocalSigner(priv)
	if err != nil {
		t.Fatal(err)
	}
	return s.PublicKey()
}

// rgtHolder returns the holder's private key and its hex compressed public key.
func rgtHolder(t *testing.T) ([]byte, string) {
	t.Helper()
	priv := rgtKey(0x22)
	return priv, hex.EncodeToString(rgtRootPub(t, priv))
}

func TestResourceTicketGateAdmitsOnceThenRefusesReplay(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	priv := rgtKey(0x44)
	g, err := NewResourceTicketGate(rgtChain, [][]byte{rgtRootPub(t, priv)}, 0)
	if err != nil {
		t.Fatal(err)
	}
	rec := rgtRecord(t, priv, now)
	if err := g.Admit(rec, "knirv://cortex/c1/stem/s1", "invoke", "gateway", rgtConn, now, nil); err != nil {
		t.Fatalf("first admit: %v", err)
	}
	if err := g.Admit(rec, "knirv://cortex/c1/stem/s1", "invoke", "gateway", rgtConn, now, nil); !errors.Is(err, ErrResourceTicketReused) {
		t.Fatalf("replay: got %v, want ErrResourceTicketReused", err)
	}
}

func TestResourceTicketGateRefusesWrongScope(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	priv := rgtKey(0x44)
	g, err := NewResourceTicketGate(rgtChain, [][]byte{rgtRootPub(t, priv)}, 0)
	if err != nil {
		t.Fatal(err)
	}
	rec := rgtRecord(t, priv, now)
	cases := []struct{ name, res, action, aud string }{
		{"wrong resource", "knirv://cortex/other", "invoke", "gateway"},
		{"wrong action", "knirv://cortex/c1/stem/s1", "delete", "gateway"},
		{"wrong audience", "knirv://cortex/c1/stem/s1", "invoke", "elsewhere"},
	}
	for _, c := range cases {
		if err := g.Admit(rec, c.res, c.action, c.aud, rgtConn, now, nil); !errors.Is(err, ErrResourceTicketScope) {
			t.Fatalf("%s: got %v, want ErrResourceTicketScope", c.name, err)
		}
	}
	// A refused scope attempt must not burn the ticket.
	if err := g.Admit(rec, "knirv://cortex/c1/stem/s1", "invoke", "gateway", rgtConn, now, nil); err != nil {
		t.Fatalf("in-scope admit after refusals: %v", err)
	}
}

func TestResourceTicketGateRefusesWrongConnection(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	priv := rgtKey(0x44)
	g, err := NewResourceTicketGate(rgtChain, [][]byte{rgtRootPub(t, priv)}, 0)
	if err != nil {
		t.Fatal(err)
	}
	const res, act, aud = "knirv://cortex/c1/stem/s1", "invoke", "gateway"

	// A ticket issued for conn-1 is refused on another connection, and when the
	// caller supplies no connection id.
	rec := rgtRecord(t, priv, now)
	if err := g.Admit(rec, res, act, aud, "conn-2", now, nil); !errors.Is(err, ErrResourceTicketConnection) {
		t.Fatalf("other connection: got %v, want ErrResourceTicketConnection", err)
	}
	if err := g.Admit(rec, res, act, aud, "", now, nil); !errors.Is(err, ErrResourceTicketConnection) {
		t.Fatalf("no connection id: got %v, want ErrResourceTicketConnection", err)
	}

	// A validly signed ticket with no connection binding is refused on any connection.
	unbound := rgtRecordFor(t, priv, now, "tkt-gw-unbound", "")
	if err := g.Admit(unbound, res, act, aud, rgtConn, now, nil); !errors.Is(err, ErrResourceTicketConnection) {
		t.Fatalf("unbound ticket: got %v, want ErrResourceTicketConnection", err)
	}

	// Rewriting connection_id after signing breaks the signature.
	forged := rgtRecord(t, priv, now)
	forged.Ticket.ConnectionID = "conn-2"
	if err := g.Admit(forged, res, act, aud, "conn-2", now, nil); !errors.Is(err, signing.ErrTicketBadSignature) {
		t.Fatalf("rebound ticket: got %v, want ErrTicketBadSignature", err)
	}

	// A refused wrong-connection attempt must not burn the ticket.
	if err := g.Admit(rec, res, act, aud, rgtConn, now, nil); err != nil {
		t.Fatalf("own-connection admit after refusals: %v", err)
	}
}

func TestResourceTicketGateRefusesExpiredAndStaleEpoch(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	priv := rgtKey(0x44)
	g, err := NewResourceTicketGate(rgtChain, [][]byte{rgtRootPub(t, priv)}, 0)
	if err != nil {
		t.Fatal(err)
	}
	rec := rgtRecord(t, priv, now)
	if err := g.Admit(rec, "knirv://cortex/c1/stem/s1", "invoke", "gateway", rgtConn, now.Add(2*time.Minute), nil); !errors.Is(err, signing.ErrTicketExpired) {
		t.Fatalf("expired: got %v, want ErrTicketExpired", err)
	}
	g.SetMinRootEpoch(6) // root rotated past the ticket's epoch 5
	if err := g.Admit(rec, "knirv://cortex/c1/stem/s1", "invoke", "gateway", rgtConn, now, nil); !errors.Is(err, signing.ErrTicketEpoch) {
		t.Fatalf("stale epoch: got %v, want ErrTicketEpoch", err)
	}
}

func TestResourceTicketGateFailsClosedWithoutRoots(t *testing.T) {
	if _, err := NewResourceTicketGate(rgtChain, nil, 0); !errors.Is(err, ErrResourceTicketNoRoots) {
		t.Fatalf("no roots: got %v, want ErrResourceTicketNoRoots", err)
	}
}

// Without a holder key on the ticket, no holder proof is needed (today's behaviour).
func TestResourceTicketWithoutHolderKeyNeedsNoProof(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	priv := rgtKey(0x44)
	g, err := NewResourceTicketGate(rgtChain, [][]byte{rgtRootPub(t, priv)}, 0)
	if err != nil {
		t.Fatal(err)
	}
	rec := rgtRecord(t, priv, now)
	if err := g.Admit(rec, "knirv://cortex/c1/stem/s1", "invoke", "gateway", rgtConn, now, nil); err != nil {
		t.Fatalf("no holder key, nil proof: %v", err)
	}
}

// A ticket with a holder key is admitted once, on a valid holder proof over its
// ticket id, connection and the gateway nonce.
func TestResourceTicketHolderProofAdmitsOnce(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	rootPriv := rgtKey(0x44)
	holderPriv, holderHex := rgtHolder(t)
	g, err := NewResourceTicketGate(rgtChain, [][]byte{rgtRootPub(t, rootPriv)}, 0)
	if err != nil {
		t.Fatal(err)
	}
	rec := rgtHolderRecord(t, rootPriv, now, "tkt-holder-1", holderHex)
	proof, err := SignHolderProof(holderPriv, rgtChain, "tkt-holder-1", rgtConn, "nonce-1", now)
	if err != nil {
		t.Fatalf("SignHolderProof: %v", err)
	}
	const res, act, aud = "knirv://cortex/c1/stem/s1", "invoke", "gateway"
	if err := g.Admit(rec, res, act, aud, rgtConn, now, &proof); err != nil {
		t.Fatalf("valid holder proof: %v", err)
	}
	if err := g.Admit(rec, res, act, aud, rgtConn, now, &proof); !errors.Is(err, ErrResourceTicketReused) {
		t.Fatalf("replay with the same proof: got %v, want ErrResourceTicketReused", err)
	}
}

// A missing or empty-nonce holder proof is refused, and the refused attempt does
// not burn the ticket: a later valid proof is admitted.
func TestResourceTicketHolderMissingProofRefusedNotBurned(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	rootPriv := rgtKey(0x44)
	holderPriv, holderHex := rgtHolder(t)
	g, err := NewResourceTicketGate(rgtChain, [][]byte{rgtRootPub(t, rootPriv)}, 0)
	if err != nil {
		t.Fatal(err)
	}
	rec := rgtHolderRecord(t, rootPriv, now, "tkt-holder-2", holderHex)
	const res, act, aud = "knirv://cortex/c1/stem/s1", "invoke", "gateway"

	if err := g.Admit(rec, res, act, aud, rgtConn, now, nil); !errors.Is(err, ErrResourceTicketHolderProof) {
		t.Fatalf("nil proof: got %v, want ErrResourceTicketHolderProof", err)
	}
	empty := HolderProof{}
	if err := g.Admit(rec, res, act, aud, rgtConn, now, &empty); !errors.Is(err, ErrResourceTicketHolderProof) {
		t.Fatalf("empty proof: got %v, want ErrResourceTicketHolderProof", err)
	}

	proof, err := SignHolderProof(holderPriv, rgtChain, "tkt-holder-2", rgtConn, "nonce-2", now)
	if err != nil {
		t.Fatal(err)
	}
	if err := g.Admit(rec, res, act, aud, rgtConn, now, &proof); err != nil {
		t.Fatalf("valid proof after refusals (ticket must not be burned): %v", err)
	}
}

// A proof signed by a key other than the ticket's holder key is refused, and does
// not burn the ticket.
func TestResourceTicketHolderWrongSignerRefused(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	rootPriv := rgtKey(0x44)
	holderPriv, holderHex := rgtHolder(t)
	g, err := NewResourceTicketGate(rgtChain, [][]byte{rgtRootPub(t, rootPriv)}, 0)
	if err != nil {
		t.Fatal(err)
	}
	rec := rgtHolderRecord(t, rootPriv, now, "tkt-holder-3", holderHex)
	const res, act, aud = "knirv://cortex/c1/stem/s1", "invoke", "gateway"

	imposter, err := SignHolderProof(rgtKey(0x33), rgtChain, "tkt-holder-3", rgtConn, "nonce-3", now)
	if err != nil {
		t.Fatal(err)
	}
	if err := g.Admit(rec, res, act, aud, rgtConn, now, &imposter); !errors.Is(err, ErrResourceTicketHolderKeyMismatch) {
		t.Fatalf("imposter key: got %v, want ErrResourceTicketHolderKeyMismatch", err)
	}

	proof, err := SignHolderProof(holderPriv, rgtChain, "tkt-holder-3", rgtConn, "nonce-3", now)
	if err != nil {
		t.Fatal(err)
	}
	if err := g.Admit(rec, res, act, aud, rgtConn, now, &proof); err != nil {
		t.Fatalf("holder proof after imposter refusal: %v", err)
	}
}

// A proof is bound to the connection and the nonce it was signed for. Presenting
// it with a different connection or nonce is refused.
func TestResourceTicketHolderProofBoundToConnectionAndNonce(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	rootPriv := rgtKey(0x44)
	holderPriv, holderHex := rgtHolder(t)
	g, err := NewResourceTicketGate(rgtChain, [][]byte{rgtRootPub(t, rootPriv)}, 0)
	if err != nil {
		t.Fatal(err)
	}
	rec := rgtHolderRecord(t, rootPriv, now, "tkt-holder-4", holderHex)
	const res, act, aud = "knirv://cortex/c1/stem/s1", "invoke", "gateway"

	// Signed for another connection, presented on conn-1: the payload does not match.
	other, err := SignHolderProof(holderPriv, rgtChain, "tkt-holder-4", "conn-2", "nonce-4", now)
	if err != nil {
		t.Fatal(err)
	}
	if err := g.Admit(rec, res, act, aud, rgtConn, now, &other); !errors.Is(err, ErrResourceTicketHolderProof) {
		t.Fatalf("proof for another connection: got %v, want ErrResourceTicketHolderProof", err)
	}

	// Signed for nonce-5, then the presenter swaps in a different nonce.
	swapped, err := SignHolderProof(holderPriv, rgtChain, "tkt-holder-4", rgtConn, "nonce-5", now)
	if err != nil {
		t.Fatal(err)
	}
	swapped.Nonce = "nonce-6"
	if err := g.Admit(rec, res, act, aud, rgtConn, now, &swapped); !errors.Is(err, ErrResourceTicketHolderProof) {
		t.Fatalf("swapped nonce: got %v, want ErrResourceTicketHolderProof", err)
	}

	// Neither refusal burned the ticket.
	good, err := SignHolderProof(holderPriv, rgtChain, "tkt-holder-4", rgtConn, "nonce-7", now)
	if err != nil {
		t.Fatal(err)
	}
	if err := g.Admit(rec, res, act, aud, rgtConn, now, &good); err != nil {
		t.Fatalf("correct proof after refusals: %v", err)
	}
}

// A holder key that is not a compressed secp256k1 key is refused (fail closed),
// whatever proof is presented.
func TestResourceTicketMalformedHolderKeyFailsClosed(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	rootPriv := rgtKey(0x44)
	holderPriv, _ := rgtHolder(t)
	g, err := NewResourceTicketGate(rgtChain, [][]byte{rgtRootPub(t, rootPriv)}, 0)
	if err != nil {
		t.Fatal(err)
	}
	rec := rgtHolderRecord(t, rootPriv, now, "tkt-holder-5", "02aa")
	proof, err := SignHolderProof(holderPriv, rgtChain, "tkt-holder-5", rgtConn, "nonce-8", now)
	if err != nil {
		t.Fatal(err)
	}
	if err := g.Admit(rec, "knirv://cortex/c1/stem/s1", "invoke", "gateway", rgtConn, now, &proof); !errors.Is(err, ErrResourceTicketHolderKey) {
		t.Fatalf("malformed holder key: got %v, want ErrResourceTicketHolderKey", err)
	}
}

// rgtUses signs a connection-bound ticket with the given id and max_uses.
func rgtUses(t *testing.T, priv []byte, now time.Time, id string, maxUses uint32) signing.ResourceTicketRecord {
	t.Helper()
	return rgtSign(t, priv, now, signing.ResourceTicket{
		TicketID:     id,
		Resource:     "knirv://cortex/c1/stem/s1",
		Action:       "invoke",
		ConnectionID: rgtConn,
		Audience:     "gateway",
		MaxUses:      maxUses,
		MaxSpendNRN:  1000,
		RootEpoch:    5,
	})
}

func rgtUsesGate(t *testing.T, priv []byte) *ResourceTicketGate {
	t.Helper()
	g, err := NewResourceTicketGate(rgtChain, [][]byte{rgtRootPub(t, priv)}, 0)
	if err != nil {
		t.Fatal(err)
	}
	return g
}

func rgtAdmit(g *ResourceTicketGate, rec signing.ResourceTicketRecord, now time.Time) error {
	return g.Admit(rec, "knirv://cortex/c1/stem/s1", "invoke", "gateway", rgtConn, now, nil)
}

func TestResourceTicketMaxUsesAdmitsNThenRefuses(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	priv := rgtKey(0x44)
	g := rgtUsesGate(t, priv)
	rec := rgtUses(t, priv, now, "tkt-uses-3", 3)
	for i := 1; i <= 3; i++ { // boundary: the 3rd admit (== max_uses) is accepted
		if err := rgtAdmit(g, rec, now); err != nil {
			t.Fatalf("admit %d of 3: %v", i, err)
		}
	}
	for i := 0; i < 2; i++ {
		if err := rgtAdmit(g, rec, now); !errors.Is(err, ErrResourceTicketReused) {
			t.Fatalf("admit past limit: got %v, want ErrResourceTicketReused", err)
		}
	}
}

func TestResourceTicketMaxUsesOneKeepsSingleUse(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	priv := rgtKey(0x44)
	g := rgtUsesGate(t, priv)
	rec := rgtUses(t, priv, now, "tkt-uses-1", 1)
	if err := rgtAdmit(g, rec, now); err != nil {
		t.Fatal(err)
	}
	if err := rgtAdmit(g, rec, now); !errors.Is(err, ErrResourceTicketReused) {
		t.Fatalf("replay: got %v", err)
	}
}

func TestResourceTicketMaxUsesZeroFailsClosed(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	priv := rgtKey(0x44)
	g := rgtUsesGate(t, priv)
	rec := rgtUses(t, priv, now, "tkt-uses-0", 0)
	err := rgtAdmit(g, rec, now)
	if !errors.Is(err, ErrResourceTicketUses) {
		t.Fatalf("max_uses 0: got %v, want ErrResourceTicketUses", err)
	}
	if strings.Contains(err.Error(), "tkt-uses-0") || strings.Contains(err.Error(), rgtConn) {
		t.Fatalf("error leaks ticket data: %v", err)
	}
}

// A refused attempt (wrong scope, wrong connection) must not consume a use.
func TestResourceTicketMaxUsesRefusedAttemptsDoNotBurn(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	priv := rgtKey(0x44)
	g := rgtUsesGate(t, priv)
	rec := rgtUses(t, priv, now, "tkt-uses-2", 2)
	for i := 0; i < 5; i++ {
		if err := g.Admit(rec, "knirv://cortex/other", "invoke", "gateway", rgtConn, now, nil); !errors.Is(err, ErrResourceTicketScope) {
			t.Fatalf("scope: %v", err)
		}
		if err := g.Admit(rec, "knirv://cortex/c1/stem/s1", "invoke", "gateway", "conn-2", now, nil); !errors.Is(err, ErrResourceTicketConnection) {
			t.Fatalf("conn: %v", err)
		}
	}
	for i := 1; i <= 2; i++ {
		if err := rgtAdmit(g, rec, now); err != nil {
			t.Fatalf("admit %d: %v", i, err)
		}
	}
	if err := rgtAdmit(g, rec, now); !errors.Is(err, ErrResourceTicketReused) {
		t.Fatalf("third: %v", err)
	}
}

// Counts are per ticket id: another ticket is unaffected.
func TestResourceTicketMaxUsesCountsPerTicketID(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	priv := rgtKey(0x44)
	g := rgtUsesGate(t, priv)
	a := rgtUses(t, priv, now, "tkt-a", 1)
	b := rgtUses(t, priv, now, "tkt-b", 1)
	if err := rgtAdmit(g, a, now); err != nil {
		t.Fatal(err)
	}
	if err := rgtAdmit(g, b, now); err != nil {
		t.Fatalf("other ticket: %v", err)
	}
}

func TestResourceTicketMaxUsesConcurrentAdmitsExactlyLimit(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	priv := rgtKey(0x44)
	g := rgtUsesGate(t, priv)
	const limit, workers = 5, 64
	rec := rgtUses(t, priv, now, "tkt-race", limit)
	var wg sync.WaitGroup
	var mu sync.Mutex
	admitted, reused := 0, 0
	start := make(chan struct{})
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			err := rgtAdmit(g, rec, now)
			mu.Lock()
			defer mu.Unlock()
			switch {
			case err == nil:
				admitted++
			case errors.Is(err, ErrResourceTicketReused):
				reused++
			}
		}()
	}
	close(start)
	wg.Wait()
	if admitted != limit || reused != workers-limit {
		t.Fatalf("admitted %d reused %d, want %d and %d", admitted, reused, limit, workers-limit)
	}
}

// rgtSpend signs a connection-bound ticket with the given id, max_uses and
// max_spend_nrn.
func rgtSpend(t *testing.T, priv []byte, now time.Time, id string, maxUses uint32, maxSpend uint64) signing.ResourceTicketRecord {
	t.Helper()
	return rgtSign(t, priv, now, signing.ResourceTicket{
		TicketID:     id,
		Resource:     "knirv://cortex/c1/stem/s1",
		Action:       "invoke",
		ConnectionID: rgtConn,
		Audience:     "gateway",
		MaxUses:      maxUses,
		MaxSpendNRN:  maxSpend,
		RootEpoch:    5,
	})
}

func rgtAdmitSpend(g *ResourceTicketGate, rec signing.ResourceTicketRecord, now time.Time, cost uint64) error {
	return g.AdmitSpend(rec, "knirv://cortex/c1/stem/s1", "invoke", "gateway", rgtConn, now, nil, cost)
}

func TestResourceTicketSpendExactlyAtCapAccepted(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	priv := rgtKey(0x45)
	g := rgtUsesGate(t, priv)
	rec := rgtSpend(t, priv, now, "tkt-cap", 5, 100)
	if err := rgtAdmitSpend(g, rec, now, 60); err != nil {
		t.Fatalf("60 of 100: %v", err)
	}
	if err := rgtAdmitSpend(g, rec, now, 40); err != nil {
		t.Fatalf("spend exactly equal to the cap must be accepted: %v", err)
	}
	if err := rgtAdmitSpend(g, rec, now, 0); err != nil {
		t.Fatalf("cost 0 at the cap is within budget: %v", err)
	}
	if err := rgtAdmitSpend(g, rec, now, 1); !errors.Is(err, ErrResourceTicketOverspend) {
		t.Fatalf("cap+1: got %v, want ErrResourceTicketOverspend", err)
	}
}

func TestResourceTicketSpendCapPlusOneRefused(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	priv := rgtKey(0x46)
	g := rgtUsesGate(t, priv)
	rec := rgtSpend(t, priv, now, "tkt-over", 5, 100)
	if err := rgtAdmitSpend(g, rec, now, 101); !errors.Is(err, ErrResourceTicketOverspend) {
		t.Fatalf("101 of 100: got %v, want ErrResourceTicketOverspend", err)
	}
}

func TestResourceTicketSpendOverflowRefused(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	priv := rgtKey(0x47)
	g := rgtUsesGate(t, priv)
	rec := rgtSpend(t, priv, now, "tkt-ovf", 5, math.MaxUint64)
	if err := rgtAdmitSpend(g, rec, now, 1); err != nil {
		t.Fatal(err)
	}
	// spent is 1; 1 + MaxUint64 wraps to 0, which a naive sum would accept.
	if err := rgtAdmitSpend(g, rec, now, math.MaxUint64); !errors.Is(err, ErrResourceTicketOverspend) {
		t.Fatalf("overflow: got %v, want ErrResourceTicketOverspend", err)
	}
	// The refusal recorded nothing: exactly the remaining budget is still accepted.
	if err := rgtAdmitSpend(g, rec, now, math.MaxUint64-1); err != nil {
		t.Fatalf("remaining budget after a refused overflow: %v", err)
	}
	if err := rgtAdmitSpend(g, rec, now, 1); !errors.Is(err, ErrResourceTicketOverspend) {
		t.Fatalf("budget exhausted: got %v, want ErrResourceTicketOverspend", err)
	}
}

func TestResourceTicketSpendZeroBudgetFailsClosed(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	priv := rgtKey(0x48)
	g := rgtUsesGate(t, priv)
	rec := rgtSpend(t, priv, now, "tkt-nobudget", 5, 0)
	for _, err := range []error{rgtAdmitSpend(g, rec, now, 0), rgtAdmitSpend(g, rec, now, 1), rgtAdmit(g, rec, now)} {
		if !errors.Is(err, ErrResourceTicketBudget) {
			t.Fatalf("max_spend_nrn 0: got %v, want ErrResourceTicketBudget", err)
		}
		if strings.Contains(err.Error(), "tkt-nobudget") || strings.Contains(err.Error(), rgtConn) {
			t.Fatalf("error leaks ticket or connection id: %v", err)
		}
	}
}

func TestResourceTicketAdmitIsCostZeroWrapper(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	priv := rgtKey(0x49)
	g := rgtUsesGate(t, priv)
	rec := rgtSpend(t, priv, now, "tkt-wrap", 2, 10)
	if err := rgtAdmit(g, rec, now); err != nil {
		t.Fatal(err)
	}
	if err := rgtAdmitSpend(g, rec, now, 0); err != nil {
		t.Fatal(err)
	}
	// Both cost-0 admits counted a use: the (a) max_uses semantics are unchanged.
	if err := rgtAdmit(g, rec, now); !errors.Is(err, ErrResourceTicketReused) {
		t.Fatalf("third admit of max_uses 2: got %v, want ErrResourceTicketReused", err)
	}
}

func TestResourceTicketSpendRefusedAdmitLeavesStateUnchanged(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	priv := rgtKey(0x4a)
	g := rgtUsesGate(t, priv)
	rec := rgtSpend(t, priv, now, "tkt-state", 2, 10)
	if err := rgtAdmitSpend(g, rec, now, 4); err != nil {
		t.Fatal(err)
	}
	if err := rgtAdmitSpend(g, rec, now, 7); !errors.Is(err, ErrResourceTicketOverspend) {
		t.Fatalf("4+7 of 10: got %v, want ErrResourceTicketOverspend", err)
	}
	// If the refusal had burned a use or recorded spend, this second use (cost 6,
	// total exactly 10) would be refused.
	if err := rgtAdmitSpend(g, rec, now, 6); err != nil {
		t.Fatalf("refused admit changed state: %v", err)
	}
	if err := rgtAdmitSpend(g, rec, now, 0); !errors.Is(err, ErrResourceTicketReused) {
		t.Fatalf("max_uses 2 exhausted: got %v, want ErrResourceTicketReused", err)
	}
	// An exhausted-uses refusal must not record spend either: still at 10 of 10.
	if err := rgtAdmitSpend(g, rec, now, 1); !errors.Is(err, ErrResourceTicketReused) {
		t.Fatalf("uses are checked before spend: got %v, want ErrResourceTicketReused", err)
	}
}

func TestResourceTicketSpendConcurrentAdmitsNeverExceedBudget(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	priv := rgtKey(0x4b)
	g := rgtUsesGate(t, priv)
	const workers, cost, budget = 64, 10, 100
	rec := rgtSpend(t, priv, now, "tkt-race-spend", 1000, budget)
	var wg sync.WaitGroup
	var mu sync.Mutex
	admitted, over := 0, 0
	start := make(chan struct{})
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			err := rgtAdmitSpend(g, rec, now, cost)
			mu.Lock()
			defer mu.Unlock()
			switch {
			case err == nil:
				admitted++
			case errors.Is(err, ErrResourceTicketOverspend):
				over++
			}
		}()
	}
	close(start)
	wg.Wait()
	if admitted != budget/cost || over != workers-budget/cost {
		t.Fatalf("admitted %d over %d, want %d and %d", admitted, over, budget/cost, workers-budget/cost)
	}
	g.mu.Lock()
	spent := g.used["tkt-race-spend"].spent
	g.mu.Unlock()
	if spent != budget {
		t.Fatalf("recorded spend %d, want exactly %d", spent, budget)
	}
}

func TestResourceTicketSpendErrorsLeakNoSecrets(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	priv := rgtKey(0x4c)
	g := rgtUsesGate(t, priv)
	rec := rgtSpend(t, priv, now, "tkt-secret-id", 5, 10)
	err := rgtAdmitSpend(g, rec, now, 11)
	if err == nil || strings.Contains(err.Error(), "tkt-secret-id") || strings.Contains(err.Error(), rgtConn) {
		t.Fatalf("overspend error: %v", err)
	}
}
