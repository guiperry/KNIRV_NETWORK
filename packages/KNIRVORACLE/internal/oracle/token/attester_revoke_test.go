package token

// T-354 (T-232 I1a hold H3) tests: revoking an enrolled boot-node attester.
// Synthetic keys only (fixed test bytes, never a real key); the "root" here is
// the synthetic rtRootKey signer. SDK canonical signing only.

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	knirvsigning "github.com/guiperry/knirv-sdk-go/signing"
	"github.com/knirvcorp/knirvoracle/internal/oracle/ledger"
	"github.com/knirvcorp/knirvoracle/internal/oracle/types"
)

// revokingSigner runs revoke inside SignMessage, so a revocation lands while the
// ticket is being signed (after the first checks, before the nonce consume).
type revokingSigner struct {
	knirvsigning.RemoteSigner
	revoke func()
}

func (s revokingSigner) SignMessage(ctx context.Context, env knirvsigning.MessageEnvelope) (knirvsigning.SignedMessage, error) {
	s.revoke()
	return s.RemoteSigner.SignMessage(ctx, env)
}

const rtBoot2Key = 0x51 // a second enrolled boot node

// revocation signs a revocation of target with key; tweak may change the
// envelope fields before signing.
func (e *rtEnv) revocation(t *testing.T, key byte, target string, tweak func(*knirvsigning.MessageEnvelope), payload any) knirvsigning.SignedMessage {
	t.Helper()
	if payload == nil {
		payload = BootnodeRevokeRequest{Schema: BootnodeRevokeSchema, Address: target, Reason: "key leaked"}
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	env := knirvsigning.MessageEnvelope{
		SchemaVersion: knirvsigning.MessageSchemaVersion, Domain: knirvsigning.AuthorityDomain, Purpose: PurposeBootnodeRevoke,
		ChainID: e.chain, Nonce: "revoke-" + target, IssuedAtUnix: e.now.Unix(), ExpiresAtUnix: e.now.Add(time.Hour).Unix(), Payload: raw,
	}
	if tweak != nil {
		tweak(&env)
	}
	m, err := knirvsigning.SignMessage(ritKey(key), env)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func (e *rtEnv) revoke(t *testing.T, target string) {
	t.Helper()
	if _, already, err := e.nrn.RevokeBootnodeAttester(e.revocation(t, rtRootKey, target, nil, nil), e.root.PublicKey(), e.chain, e.now); err != nil || already {
		t.Fatalf("revoke %s: already=%v err=%v", target, already, err)
	}
}

// payerN is a payer request with its own nonce, so a second check is not a replay.
func (e *rtEnv) payerN(t *testing.T, nonce string, req RelayTicketRequest) knirvsigning.SignedMessage {
	return e.sign(t, rtPayerKey, knirvsigning.CortexDomain, PurposeRelayTicketRequest, "rt:"+req.ConnectionID+":"+nonce, time.Minute, req)
}

func (e *rtEnv) attestN(t *testing.T, key byte, nonce string, att SpendTicketAttest) knirvsigning.SignedMessage {
	return e.sign(t, key, knirvsigning.OracleDomain, PurposeSpendTicketAttest, nonce, time.Minute, att)
}

func (e *rtEnv) countKind(kind string) int {
	n := 0
	for _, r := range e.recorded {
		if r.Kind == kind {
			n++
		}
	}
	return n
}

// A ticket request attested by a revoked boot node is refused with the revoked
// reason, even through a policy that would allow it.
func TestRevokedAttesterTicketRefused(t *testing.T) {
	e := newRTEnv(t)
	e.enrollBoot(t)
	boot := rtSigner(t, rtBootKey).Address()
	e.revoke(t, boot)
	req := rtRequest()
	p := e.payer(t, rtPayerKey, req)
	a := e.attest(t, rtBootKey, e.attestFor(p, req))
	_, err := e.issue(p, a, func(string) bool { return true })
	if !errors.Is(err, ErrAttesterRevoked) || !errors.Is(err, ErrRelayTicketAttester) {
		t.Fatalf("revoked attester: %v, want ErrAttesterRevoked", err)
	}
	if e.nrn.IsBootnodeAttester(boot) || !e.nrn.IsRevokedBootnodeAttester(boot) {
		t.Fatal("revoked boot node still an attester")
	}
	if e.policy()(boot) {
		t.Fatal("policy allows a revoked boot node")
	}
}

// Revoked between two checks: the first ticket is issued, the second (fresh
// nonces, so not a replay) is refused. No cache outlives the revocation.
func TestAttesterRevokedBetweenChecksRefused(t *testing.T) {
	e := newRTEnv(t)
	e.enrollBoot(t)
	policy := e.policy() // built once, used for both checks
	req := rtRequest()
	p1 := e.payerN(t, "0000000000000001", req)
	if _, err := e.issue(p1, e.attestN(t, rtBootKey, "att-0000000000000001", e.attestFor(p1, req)), policy); err != nil {
		t.Fatalf("first check: %v", err)
	}
	e.revoke(t, rtSigner(t, rtBootKey).Address())
	p2 := e.payerN(t, "0000000000000002", req)
	if _, err := e.issue(p2, e.attestN(t, rtBootKey, "att-0000000000000002", e.attestFor(p2, req)), policy); !errors.Is(err, ErrAttesterRevoked) {
		t.Fatalf("second check after revocation: %v, want ErrAttesterRevoked", err)
	}
}

// Revoking one boot node leaves another enrolled one accepted.
func TestNonRevokedAttesterStillAccepted(t *testing.T) {
	e := newRTEnv(t)
	e.enrollBoot(t)
	if _, err := e.nrn.EnrollBootnodeAttester(e.enrollment(t, rtBoot2Key, rtRootKey, e.chain, "enroll-n2"), e.root.PublicKey(), e.chain, e.now); err != nil {
		t.Fatalf("enroll second: %v", err)
	}
	e.revoke(t, rtSigner(t, rtBootKey).Address())
	if !e.nrn.IsBootnodeAttester(rtSigner(t, rtBoot2Key).Address()) {
		t.Fatal("revoking one boot node dropped another")
	}
	req := rtRequest()
	p := e.payer(t, rtPayerKey, req)
	if _, err := e.issue(p, e.attest(t, rtBoot2Key, e.attestFor(p, req)), e.policy()); err != nil {
		t.Fatalf("unrevoked attester refused: %v", err)
	}
}

// A revocation not signed by the root key, or not exactly the root's revocation
// message, is refused; the attester stays and nothing is recorded.
func TestForgedRevocationRefused(t *testing.T) {
	e := newRTEnv(t)
	e.enrollBoot(t)
	boot := rtSigner(t, rtBootKey).Address()
	cases := map[string]knirvsigning.SignedMessage{
		"signed by a stranger":    e.revocation(t, rtOtherKey, boot, nil, nil),
		"signed by the boot node": e.revocation(t, rtBootKey, boot, nil, nil),
		"other chain":             e.revocation(t, rtRootKey, boot, func(m *knirvsigning.MessageEnvelope) { m.ChainID = "other-chain-1" }, nil),
		"oracle domain":           e.revocation(t, rtRootKey, boot, func(m *knirvsigning.MessageEnvelope) { m.Domain = knirvsigning.OracleDomain }, nil),
		"other purpose":           e.revocation(t, rtRootKey, boot, func(m *knirvsigning.MessageEnvelope) { m.Purpose = "bootnode-unrevoke" }, nil),
		"window over 24h":         e.revocation(t, rtRootKey, boot, func(m *knirvsigning.MessageEnvelope) { m.ExpiresAtUnix = e.now.Add(25 * time.Hour).Unix() }, nil),
		"expired": e.revocation(t, rtRootKey, boot, func(m *knirvsigning.MessageEnvelope) {
			m.IssuedAtUnix = e.now.Add(-2 * time.Hour).Unix()
			m.ExpiresAtUnix = e.now.Add(-time.Hour).Unix()
		}, nil),
		"wrong schema":    e.revocation(t, rtRootKey, boot, nil, BootnodeRevokeRequest{Schema: "x", Address: boot}),
		"unknown field":   e.revocation(t, rtRootKey, boot, nil, map[string]string{"schema": BootnodeRevokeSchema, "address": boot, "extra": "1"}),
		"bad address":     e.revocation(t, rtRootKey, boot, nil, BootnodeRevokeRequest{Schema: BootnodeRevokeSchema, Address: "not-an-address"}),
		"the root itself": e.revocation(t, rtRootKey, boot, nil, BootnodeRevokeRequest{Schema: BootnodeRevokeSchema, Address: e.root.Address()}),
	}
	for name, m := range cases {
		if _, _, err := e.nrn.RevokeBootnodeAttester(m, e.root.PublicKey(), e.chain, e.now); !errors.Is(err, ErrAttesterRevocation) {
			t.Fatalf("%s: %v, want ErrAttesterRevocation", name, err)
		}
	}
	if _, _, err := e.nrn.RevokeBootnodeAttester(e.revocation(t, rtRootKey, boot, nil, nil), nil, e.chain, e.now); !errors.Is(err, ErrAttesterRootUnset) {
		t.Fatalf("no root key: %v, want ErrAttesterRootUnset", err)
	}
	if !e.nrn.IsBootnodeAttester(boot) || e.nrn.IsRevokedBootnodeAttester(boot) || e.countKind(ledger.KindBootnodeRevoke) != 0 {
		t.Fatal("a refused revocation changed the attesters or recorded a revocation")
	}
}

// After revocation the node's old enrollment (replayed inside its window) and
// a fresh root-approved enrollment of the same key are both refused.
func TestEnrollmentReplayAfterRevocationRefused(t *testing.T) {
	e := newRTEnv(t)
	old := e.enrollment(t, rtBootKey, rtRootKey, e.chain, "enroll-old")
	if _, err := e.nrn.EnrollBootnodeAttester(old, e.root.PublicKey(), e.chain, e.now); err != nil {
		t.Fatalf("enroll: %v", err)
	}
	boot := rtSigner(t, rtBootKey).Address()
	e.revoke(t, boot)
	if _, err := e.nrn.EnrollBootnodeAttester(old, e.root.PublicKey(), e.chain, e.now); !errors.Is(err, ErrAttesterRevoked) {
		t.Fatalf("old enrollment replayed: %v, want ErrAttesterRevoked", err)
	}
	fresh := e.enrollment(t, rtBootKey, rtRootKey, e.chain, "enroll-new")
	if _, err := e.nrn.EnrollBootnodeAttester(fresh, e.root.PublicKey(), e.chain, e.now); !errors.Is(err, ErrAttesterRevoked) {
		t.Fatalf("new enrollment of a revoked key: %v, want ErrAttesterRevoked", err)
	}
	if e.nrn.IsBootnodeAttester(boot) || e.countKind(ledger.KindBootnodeAttester) != 1 {
		t.Fatal("a revoked key enrolled again")
	}
}

// A revocation is recorded once (a second one is a no-op that says so) and
// survives a restart: the replayed state hydrates a fresh token that still
// refuses the node and its enrollment.
func TestRevocationIdempotentAndSurvivesRestart(t *testing.T) {
	e := newRTEnv(t)
	e.enrollBoot(t)
	boot := rtSigner(t, rtBootKey).Address()
	e.revoke(t, boot)
	view, already, err := e.nrn.RevokeBootnodeAttester(e.revocation(t, rtRootKey, boot, nil, nil), e.root.PublicKey(), e.chain, e.now)
	if err != nil || !already || view.Address != boot || view.Reason != "key leaked" {
		t.Fatalf("second revocation: view=%+v already=%v err=%v", view, already, err)
	}
	if n := e.countKind(ledger.KindBootnodeRevoke); n != 1 {
		t.Fatalf("revocation records = %d, want 1", n)
	}
	st := ledger.NewState()
	for _, r := range e.recorded {
		if r.Kind == ledger.KindBootnodeAttester || r.Kind == ledger.KindBootnodeRevoke {
			if err := ledger.Apply(st, r); err != nil {
				t.Fatalf("apply %s: %v", r.Kind, err)
			}
		}
	}
	fresh := newBondTestEnv(t)
	if err := fresh.nrn.HydrateBootnodeAttesters(st.Attesters); err != nil {
		t.Fatal(err)
	}
	if err := fresh.nrn.HydrateRevokedAttesters(st.RevokedAttesters); err != nil {
		t.Fatal(err)
	}
	if fresh.nrn.IsBootnodeAttester(boot) || !fresh.nrn.IsRevokedBootnodeAttester(boot) {
		t.Fatal("revocation lost on restart")
	}
	// Hydrating a stale attester set (written before the revocation) still drops the node.
	stale := map[string]ledger.BootnodeAttester{}
	for _, r := range e.recorded {
		if r.Kind == ledger.KindBootnodeAttester {
			s2 := ledger.NewState()
			if err := ledger.Apply(s2, r); err != nil {
				t.Fatal(err)
			}
			for k, v := range s2.Attesters {
				stale[k] = v
			}
		}
	}
	other := newBondTestEnv(t)
	if err := other.nrn.HydrateBootnodeAttesters(stale); err != nil {
		t.Fatal(err)
	}
	if err := other.nrn.HydrateRevokedAttesters(st.RevokedAttesters); err != nil {
		t.Fatal(err)
	}
	if other.nrn.IsBootnodeAttester(boot) {
		t.Fatal("hydrate kept a revoked attester")
	}
}

// A forgery that CLAIMS the root key (its public_key and address are the
// root's) passes the signer-equals-root check, so only the SDK signature
// verification can refuse it. Each case is refused, the attester stays
// enrolled and nothing is recorded. (T-354 V R1.)
func TestRevocationClaimingRootKeyRefused(t *testing.T) {
	e := newRTEnv(t)
	e.enrollBoot(t)
	boot := rtSigner(t, rtBootKey).Address()
	boot2 := rtSigner(t, rtBoot2Key).Address()
	claimRoot := func(m knirvsigning.SignedMessage) knirvsigning.SignedMessage {
		m.PublicKey = append([]byte(nil), e.root.PublicKey()...)
		m.Address = e.root.Address()
		return m
	}
	stranger := claimRoot(e.revocation(t, rtOtherKey, boot, nil, nil))
	flipped := e.revocation(t, rtRootKey, boot, nil, nil)
	flipped.Signature = append([]byte(nil), flipped.Signature...)
	flipped.Signature[len(flipped.Signature)-1] ^= 0x01
	swapped := e.revocation(t, rtRootKey, boot, nil, nil)
	swapped.Envelope = e.revocation(t, rtRootKey, boot2, nil, nil).Envelope
	cases := []struct {
		name string
		m    knirvsigning.SignedMessage
	}{
		{"stranger signature claiming the root key", stranger},
		{"root signature with a flipped byte", flipped},
		{"root signature over another payload", swapped},
	}
	for _, c := range cases {
		if _, _, err := e.nrn.RevokeBootnodeAttester(c.m, e.root.PublicKey(), e.chain, e.now); !errors.Is(err, ErrAttesterRevocation) {
			t.Fatalf("%s: %v, want ErrAttesterRevocation", c.name, err)
		}
	}
	if !e.nrn.IsBootnodeAttester(boot) || e.nrn.IsRevokedBootnodeAttester(boot) || e.nrn.IsRevokedBootnodeAttester(boot2) ||
		e.countKind(ledger.KindBootnodeRevoke) != 0 {
		t.Fatal("a forged root-key revocation changed the attesters or recorded a revocation")
	}
}

// n1 (T-354 r2, TOCTOU): a revocation that lands while the ticket is being
// signed refuses the ticket at the final check under the nonce lock. The nonces
// are not consumed and no ticket is returned. The revoke runs inside the signer,
// which is called with no token lock held (IssueSpendTicket releases its read
// lock before signing).
func TestRevocationDuringSigningRefused(t *testing.T) {
	e := newRTEnv(t)
	e.enrollBoot(t)
	boot := rtSigner(t, rtBootKey).Address()
	req := rtRequest()
	p := e.payer(t, rtPayerKey, req)
	a := e.attest(t, rtBootKey, e.attestFor(p, req))
	before := e.countKind(ledger.KindSignedNonce)
	signer := revokingSigner{RemoteSigner: e.root, revoke: func() { e.revoke(t, boot) }}
	rec, err := e.nrn.IssueRelayTicketSigned(context.Background(), signer, e.chain, spendTicketEpoch, p, a, e.policy(), e.now)
	if !errors.Is(err, ErrAttesterRevoked) {
		t.Fatalf("revoked during signing: %v, want ErrAttesterRevoked", err)
	}
	if rec.Ticket.TicketID != "" {
		t.Fatal("a ticket was returned after the revocation")
	}
	if e.countKind(ledger.KindSignedNonce) != before {
		t.Fatal("nonces were consumed by a refused ticket")
	}
}

// n1 accepted window (T-354 r2): revocation is checked at issuance, for every new
// ticket. A ticket already returned is not called back by a later revocation; it
// stays a signed artifact until its own expiry (at most
// knirvsigning.MaxResourceTicketLifetime). The next ticket is refused.
func TestIssuedTicketOutlivesLaterRevocation(t *testing.T) {
	e := newRTEnv(t)
	e.enrollBoot(t)
	boot := rtSigner(t, rtBootKey).Address()
	req := rtRequest()
	p1 := e.payerN(t, "0000000000000011", req)
	rec, err := e.issue(p1, e.attestN(t, rtBootKey, "att-0000000000000011", e.attestFor(p1, req)), e.policy())
	if err != nil || rec.Ticket.TicketID == "" {
		t.Fatalf("first ticket: %v", err)
	}
	sig := append([]byte(nil), rec.Signed.Signature...)
	e.revoke(t, boot)
	if string(rec.Signed.Signature) != string(sig) || len(sig) == 0 {
		t.Fatal("revocation changed an already issued ticket")
	}
	p2 := e.payerN(t, "0000000000000012", req)
	if _, err := e.issue(p2, e.attestN(t, rtBootKey, "att-0000000000000012", e.attestFor(p2, req)), e.policy()); !errors.Is(err, ErrAttesterRevoked) {
		t.Fatalf("next ticket after revocation: %v, want ErrAttesterRevoked", err)
	}
}

// n2 (T-354 r2): revoking an address also blocks its active-validator path. The
// policy itself refuses the revoked address even when the validator check would
// allow it, and issuance is refused with the revoked reason.
func TestValidatorPathRefusedWhenRevoked(t *testing.T) {
	e := newRTEnv(t)
	boot := rtSigner(t, rtBootKey).Address()
	isValidator := func(a types.Address) bool { return a.String() == boot }
	policy := e.nrn.NewAttesterPolicy(e.root.Address(), isValidator)
	if !policy(boot) {
		t.Fatal("setup: the validator path should allow the address before revocation")
	}
	e.revoke(t, boot)
	if policy(boot) {
		t.Fatal("policy allows a revoked validator address")
	}
	req := rtRequest()
	p := e.payer(t, rtPayerKey, req)
	a := e.attest(t, rtBootKey, e.attestFor(p, req))
	if _, err := e.issue(p, a, policy); !errors.Is(err, ErrAttesterRevoked) {
		t.Fatalf("revoked validator address: %v, want ErrAttesterRevoked", err)
	}
}
