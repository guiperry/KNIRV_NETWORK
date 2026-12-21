package token

// T-232 I1a tests. Synthetic keys only (fixed test bytes, never a real key),
// SDK canonical signing only.

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"math/big"
	"testing"
	"time"

	knirvsigning "github.com/guiperry/knirv-sdk-go/signing"
	"github.com/knirvcorp/knirvoracle/internal/oracle/ledger"
	"github.com/knirvcorp/knirvoracle/internal/oracle/types"
)

const (
	rtRootKey  = 0x09 // the root signer (spendTicketSigner uses ritKey(9))
	rtPayerKey = 0x21 // the Cortex: payer of the hold
	rtBootKey  = 0x31 // an enrolled boot node
	rtOtherKey = 0x41 // nobody
	rtConn     = "conn-rt"
	rtHolder   = "02bb"
)

type rtEnv struct {
	*bondTestEnv
	chain  string
	root   knirvsigning.RemoteSigner
	holdID string
	now    time.Time
}

func rtSigner(t *testing.T, b byte) knirvsigning.RemoteSigner {
	t.Helper()
	s, err := knirvsigning.NewLocalSigner(ritKey(b))
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// newRTEnv opens a spend hold for rtConn whose payer is the rtPayerKey address.
func newRTEnv(t *testing.T) *rtEnv {
	t.Helper()
	base := newBondTestEnv(t)
	payer := rtSigner(t, rtPayerKey)
	payerAddr, err := types.AddressFromString(payer.Address())
	if err != nil {
		t.Fatal(err)
	}
	base.nrn.balances[payerAddr] = big.NewInt(100_000)
	now := time.Now()
	holdID := SpendHoldIDForConnection(rtConn)
	hold := knirvsigning.BondHold{
		HoldID: holdID, Operator: payer.Address(), Amount: "1000",
		RootRegistryID: base.rootRegistryID, ExpiresAtUnix: uint64(now.Add(time.Hour).Unix()),
	}
	payload, _ := json.Marshal(hold)
	signed, err := knirvsigning.SignMessage(ritKey(rtPayerKey), knirvsigning.MessageEnvelope{
		SchemaVersion: knirvsigning.MessageSchemaVersion, Domain: knirvsigning.RegistryDomain,
		Purpose: knirvsigning.PurposeBondHold, ChainID: base.nrn.ChainID(), Nonce: "bond-hold:" + holdID,
		IssuedAtUnix: now.Unix(), ExpiresAtUnix: now.Add(time.Hour).Unix(), Payload: payload,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := base.nrn.SpendHold(rtConn, holdID, hold, signed, now); err != nil {
		t.Fatalf("spend hold: %v", err)
	}
	return &rtEnv{bondTestEnv: base, chain: base.nrn.ChainID(), root: rtSigner(t, rtRootKey), holdID: holdID, now: now}
}

func (e *rtEnv) sign(t *testing.T, key byte, domain, purpose, nonce string, window time.Duration, payload any) knirvsigning.SignedMessage {
	t.Helper()
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	m, err := knirvsigning.SignMessage(ritKey(key), knirvsigning.MessageEnvelope{
		SchemaVersion: knirvsigning.MessageSchemaVersion, Domain: domain, Purpose: purpose,
		ChainID: e.chain, Nonce: nonce, IssuedAtUnix: e.now.Unix(), ExpiresAtUnix: e.now.Add(window).Unix(), Payload: raw,
	})
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func rtRequest() RelayTicketRequest {
	return RelayTicketRequest{
		ConnectionID: rtConn, StemID: "stem-1", HolderPubKey: rtHolder, TargetPeerID: "peer-1",
		Resource: RelayTicketResource, Audience: RelayTicketAudience, MaxSpend: "100",
	}
}

func (e *rtEnv) payer(t *testing.T, key byte, req RelayTicketRequest) knirvsigning.SignedMessage {
	return e.sign(t, key, knirvsigning.CortexDomain, PurposeRelayTicketRequest, "rt:"+req.ConnectionID+":00112233aabbccdd", time.Minute, req)
}

func (e *rtEnv) attestFor(payer knirvsigning.SignedMessage, req RelayTicketRequest) SpendTicketAttest {
	d := sha256.Sum256(payer.Envelope)
	return SpendTicketAttest{
		PayerMessageSHA256: hex.EncodeToString(d[:]), HoldID: e.holdID, ConnectionID: req.ConnectionID,
		HolderPubKey: req.HolderPubKey, Resource: req.Resource, Audience: req.Audience, MaxSpend: req.MaxSpend,
	}
}

func (e *rtEnv) attest(t *testing.T, key byte, att SpendTicketAttest) knirvsigning.SignedMessage {
	return e.sign(t, key, knirvsigning.OracleDomain, PurposeSpendTicketAttest, "a1b2c3d4e5f60718", time.Minute, att)
}

// enroll builds a boot-node enrollment for bootKey approved by approverKey.
func (e *rtEnv) enrollment(t *testing.T, bootKey, approverKey byte, chain, nonce string) knirvsigning.BootnodeEnrollment {
	t.Helper()
	iat := uint64(e.now.Unix())
	exp := uint64(e.now.Add(10 * time.Minute).Unix())
	claims := []byte(`{"registration_id":"reg-1"}`)
	ch, err := knirvsigning.SignBootnodeEnrollChallenge(ritKey(bootKey), chain, nonce, iat, exp, "op-1", claims)
	if err != nil {
		t.Fatal(err)
	}
	ap, err := knirvsigning.SignBootnodeEnrollApproval(ritKey(approverKey), chain, nonce, iat, exp,
		base64.StdEncoding.EncodeToString(ch.Envelope), base64.StdEncoding.EncodeToString(ch.PublicKey))
	if err != nil {
		t.Fatal(err)
	}
	return knirvsigning.BootnodeEnrollment{Challenge: ch, Approval: ap}
}

func (e *rtEnv) enrollBoot(t *testing.T) {
	t.Helper()
	if _, err := e.nrn.EnrollBootnodeAttester(e.enrollment(t, rtBootKey, rtRootKey, e.chain, "enroll-n1"), e.root.PublicKey(), e.chain, e.now); err != nil {
		t.Fatalf("enroll: %v", err)
	}
}

func (e *rtEnv) issue(payer, attest knirvsigning.SignedMessage, policy AttesterPolicy) (knirvsigning.ResourceTicketRecord, error) {
	return e.nrn.IssueRelayTicketSigned(context.Background(), e.root, e.chain, spendTicketEpoch, payer, attest, policy, e.now)
}

func (e *rtEnv) policy() AttesterPolicy { return e.nrn.NewAttesterPolicy(e.root.Address(), nil) }

// An enrolled boot node's attestation plus the payer's request mint a ticket
// the gateway verifies; the same pair again is a replay (E3).
func TestRelayTicketSignedIssuesAndRefusesReplay(t *testing.T) {
	e := newRTEnv(t)
	e.enrollBoot(t)
	req := rtRequest()
	p := e.payer(t, rtPayerKey, req)
	a := e.attest(t, rtBootKey, e.attestFor(p, req))
	rec, err := e.issue(p, a, e.policy())
	if err != nil {
		t.Fatalf("issue: %v", err)
	}
	tk := rec.Ticket
	if tk.Resource != RelayTicketResource || tk.Action != RelayTicketAction || tk.Audience != RelayTicketAudience ||
		tk.ConnectionID != rtConn || tk.HolderPubKey != rtHolder || tk.MaxSpendNRN != 100 || tk.MaxUses != 1 {
		t.Fatalf("ticket fields: %+v", tk)
	}
	if err := knirvsigning.VerifyResourceTicket(rec, [][]byte{e.root.PublicKey()}, e.chain, spendTicketEpoch, e.now); err != nil {
		t.Fatalf("gateway verify: %v", err)
	}
	if _, err := e.issue(p, a, e.policy()); !errors.Is(err, ErrSignedNonceUsed) {
		t.Fatalf("replay: %v, want ErrSignedNonceUsed", err)
	}
}

// Under OQ-47 B only the root, an enrolled boot node or an active validator may
// attest. A payer attesting for itself, an unknown key and a nil policy are
// refused (design g28).
func TestSpendTicketSignedNeedsEnrolledOrRootAttester(t *testing.T) {
	e := newRTEnv(t)
	req := rtRequest()
	p := e.payer(t, rtPayerKey, req)
	att := e.attestFor(p, req)
	for name, key := range map[string]byte{"unenrolled boot": rtBootKey, "payer self": rtPayerKey, "stranger": rtOtherKey} {
		if _, err := e.issue(p, e.attest(t, key, att), e.policy()); !errors.Is(err, ErrRelayTicketAttester) {
			t.Fatalf("%s attest: %v, want ErrRelayTicketAttester", name, err)
		}
	}
	if _, err := e.issue(p, e.attest(t, rtRootKey, att), nil); !errors.Is(err, ErrRelayTicketAttester) {
		t.Fatalf("nil policy: %v, want ErrRelayTicketAttester", err)
	}
	// An active validator (stub) may attest.
	validator := func(types.Address) bool { return true }
	if _, err := e.issue(p, e.attest(t, rtOtherKey, att), e.nrn.NewAttesterPolicy(e.root.Address(), validator)); err != nil {
		t.Fatalf("validator attest: %v", err)
	}
}

// The root key may attest (root nodes).
func TestSpendTicketSignedRootAttests(t *testing.T) {
	e := newRTEnv(t)
	req := rtRequest()
	p := e.payer(t, rtPayerKey, req)
	if _, err := e.issue(p, e.attest(t, rtRootKey, e.attestFor(p, req)), e.policy()); err != nil {
		t.Fatalf("root attest: %v", err)
	}
}

// E2: the payer request must be signed by the hold's payer (design g29).
func TestSpendTicketSignedPayerMustOwnHold(t *testing.T) {
	e := newRTEnv(t)
	e.enrollBoot(t)
	req := rtRequest()
	p := e.payer(t, rtOtherKey, req)
	if _, err := e.issue(p, e.attest(t, rtBootKey, e.attestFor(p, req)), e.policy()); !errors.Is(err, ErrRelayTicketPayer) {
		t.Fatalf("foreign payer: %v, want ErrRelayTicketPayer", err)
	}
}

// The attestation binds the exact payer message and repeats its values, and
// the payer nonce names the Connection.
func TestSpendTicketSignedAttestBindsPayerMessage(t *testing.T) {
	e := newRTEnv(t)
	e.enrollBoot(t)
	req := rtRequest()
	p := e.payer(t, rtPayerKey, req)

	other := rtRequest()
	other.TargetPeerID = "peer-2"
	swapped := e.attestFor(e.payer(t, rtPayerKey, other), req)
	if _, err := e.issue(p, e.attest(t, rtBootKey, swapped), e.policy()); !errors.Is(err, ErrRelayTicketBinding) {
		t.Fatalf("swapped payer message: %v, want ErrRelayTicketBinding", err)
	}
	more := e.attestFor(p, req)
	more.MaxSpend = "900"
	if _, err := e.issue(p, e.attest(t, rtBootKey, more), e.policy()); !errors.Is(err, ErrRelayTicketBinding) {
		t.Fatalf("raised max_spend: %v, want ErrRelayTicketBinding", err)
	}
	holder := e.attestFor(p, req)
	holder.HolderPubKey = "02cc"
	if _, err := e.issue(p, e.attest(t, rtBootKey, holder), e.policy()); !errors.Is(err, ErrRelayTicketBinding) {
		t.Fatalf("other holder: %v, want ErrRelayTicketBinding", err)
	}
	unbound := e.sign(t, rtPayerKey, knirvsigning.CortexDomain, PurposeRelayTicketRequest, "rt:conn-other:0011", time.Minute, req)
	if _, err := e.issue(unbound, e.attest(t, rtBootKey, e.attestFor(unbound, req)), e.policy()); !errors.Is(err, ErrRelayTicketBinding) {
		t.Fatalf("nonce for another connection: %v, want ErrRelayTicketBinding", err)
	}
}

// Windows are capped: 300 s for the payer, 120 s for the attestation.
func TestRelayTicketWindowsCapped(t *testing.T) {
	e := newRTEnv(t)
	e.enrollBoot(t)
	req := rtRequest()
	long := e.sign(t, rtPayerKey, knirvsigning.CortexDomain, PurposeRelayTicketRequest, "rt:"+rtConn+":01", 301*time.Second, req)
	if _, err := e.issue(long, e.attest(t, rtBootKey, e.attestFor(long, req)), e.policy()); !errors.Is(err, ErrRelayTicketMessage) {
		t.Fatalf("payer window 301 s: %v, want ErrRelayTicketMessage", err)
	}
	p := e.payer(t, rtPayerKey, req)
	longAtt := e.sign(t, rtBootKey, knirvsigning.OracleDomain, PurposeSpendTicketAttest, "att-long", 121*time.Second, e.attestFor(p, req))
	if _, err := e.issue(p, longAtt, e.policy()); !errors.Is(err, ErrRelayTicketMessage) {
		t.Fatalf("attest window 121 s: %v, want ErrRelayTicketMessage", err)
	}
}

// The request must name the relay scope and a positive max_spend, and each
// message must carry its own domain and purpose.
func TestRelayTicketScopeAndPurposeFixed(t *testing.T) {
	e := newRTEnv(t)
	e.enrollBoot(t)
	req := rtRequest()
	req.Resource = "knirv://stem/x/lease/y"
	p := e.payer(t, rtPayerKey, req)
	if _, err := e.issue(p, e.attest(t, rtBootKey, e.attestFor(p, req)), e.policy()); !errors.Is(err, ErrRelayTicketScope) {
		t.Fatalf("other resource: %v, want ErrRelayTicketScope", err)
	}
	req = rtRequest()
	req.MaxSpend = "0"
	p = e.payer(t, rtPayerKey, req)
	if _, err := e.issue(p, e.attest(t, rtBootKey, e.attestFor(p, req)), e.policy()); !errors.Is(err, ErrRelayTicketMessage) {
		t.Fatalf("zero max_spend: %v, want ErrRelayTicketMessage", err)
	}
	req = rtRequest()
	p = e.payer(t, rtPayerKey, req)
	// The attestation presented as the payer message: wrong domain/purpose.
	a := e.attest(t, rtBootKey, e.attestFor(p, req))
	if _, err := e.issue(a, a, e.policy()); !errors.Is(err, ErrRelayTicketMessage) {
		t.Fatalf("attestation as payer message: %v, want ErrRelayTicketMessage", err)
	}
}

// OQ-47 B enrollment: only a root-approved enrollment on this chain enrolls,
// once per enrollment nonce.
func TestBootnodeAttesterEnrollment(t *testing.T) {
	e := newRTEnv(t)
	other := "other-chain-1"
	if _, err := e.nrn.EnrollBootnodeAttester(e.enrollment(t, rtBootKey, rtOtherKey, e.chain, "n-bad-root"), e.root.PublicKey(), e.chain, e.now); !errors.Is(err, ErrAttesterEnrollment) {
		t.Fatalf("approval by a non-root key: %v, want ErrAttesterEnrollment", err)
	}
	if _, err := e.nrn.EnrollBootnodeAttester(e.enrollment(t, rtBootKey, rtRootKey, other, "n-chain"), e.root.PublicKey(), e.chain, e.now); !errors.Is(err, ErrAttesterChain) {
		t.Fatalf("other chain: %v, want ErrAttesterChain", err)
	}
	en := e.enrollment(t, rtBootKey, rtRootKey, e.chain, "n-ok")
	if _, err := e.nrn.EnrollBootnodeAttester(en, nil, e.chain, e.now); !errors.Is(err, ErrAttesterRootUnset) {
		t.Fatalf("no root key: %v, want ErrAttesterRootUnset", err)
	}
	if _, err := e.nrn.EnrollBootnodeAttester(en, e.root.PublicKey(), e.chain, e.now.Add(time.Hour)); !errors.Is(err, ErrAttesterEnrollment) {
		t.Fatalf("expired enrollment: %v, want ErrAttesterEnrollment", err)
	}
	boot := rtSigner(t, rtBootKey).Address()
	if e.nrn.IsBootnodeAttester(boot) {
		t.Fatal("refused enrollments enrolled the node")
	}
	view, err := e.nrn.EnrollBootnodeAttester(en, e.root.PublicKey(), e.chain, e.now)
	if err != nil {
		t.Fatalf("enroll: %v", err)
	}
	if view.Address != boot || view.Operator != "op-1" || view.RegistrationID != "reg-1" || !e.nrn.IsBootnodeAttester(boot) {
		t.Fatalf("enrolled view %+v", view)
	}
	if _, err := e.nrn.EnrollBootnodeAttester(en, e.root.PublicKey(), e.chain, e.now); !errors.Is(err, ErrAttesterNonceUsed) {
		t.Fatalf("same enrollment twice: %v, want ErrAttesterNonceUsed", err)
	}
}

// Attesters and consumed nonces survive a restart: the recorded ledger entries
// replay into state that a fresh token hydrates from.
func TestAttestersAndNoncesSurviveRestart(t *testing.T) {
	e := newRTEnv(t)
	e.enrollBoot(t)
	req := rtRequest()
	p := e.payer(t, rtPayerKey, req)
	if _, err := e.issue(p, e.attest(t, rtBootKey, e.attestFor(p, req)), e.policy()); err != nil {
		t.Fatalf("issue: %v", err)
	}
	st := ledger.NewState()
	for _, r := range e.recorded {
		if r.Kind == ledger.KindBootnodeAttester || r.Kind == ledger.KindSignedNonce {
			if err := ledger.Apply(st, r); err != nil {
				t.Fatalf("apply %s: %v", r.Kind, err)
			}
		}
	}
	fresh := newBondTestEnv(t)
	if err := fresh.nrn.HydrateBootnodeAttesters(st.Attesters); err != nil {
		t.Fatal(err)
	}
	fresh.nrn.HydrateSignedNonces(st.SignedNonces)
	if !fresh.nrn.IsBootnodeAttester(rtSigner(t, rtBootKey).Address()) {
		t.Fatal("attester lost on restart")
	}
	key := PurposeRelayTicketRequest + "|" + rtSigner(t, rtPayerKey).Address() + "|rt:" + rtConn + ":00112233aabbccdd"
	if err := fresh.nrn.ConsumeSignedNonces([]string{key}, e.now.Add(time.Minute), e.now); !errors.Is(err, ErrSignedNonceUsed) {
		t.Fatalf("replay after restart: %v, want ErrSignedNonceUsed", err)
	}
}

// A key whose window closed is dropped; a key in its window is refused; the
// set and the ledger agree.
func TestSignedNonceWindowAndShape(t *testing.T) {
	e := newRTEnv(t)
	now := e.now
	if err := e.nrn.ConsumeSignedNonces(nil, now.Add(time.Minute), now); !errors.Is(err, ErrSignedNonceShape) {
		t.Fatalf("no keys: %v", err)
	}
	if err := e.nrn.ConsumeSignedNonces([]string{"k", "k"}, now.Add(time.Minute), now); !errors.Is(err, ErrSignedNonceShape) {
		t.Fatalf("duplicate key: %v", err)
	}
	if err := e.nrn.ConsumeSignedNonces([]string{"k1"}, now.Add(time.Minute), now); err != nil {
		t.Fatal(err)
	}
	if err := e.nrn.ConsumeSignedNonces([]string{"k2", "k1"}, now.Add(time.Minute), now); !errors.Is(err, ErrSignedNonceUsed) {
		t.Fatalf("k1 inside its window: %v, want ErrSignedNonceUsed", err)
	}
	if e.nrn.signedNonces["k2"] != 0 {
		t.Fatal("a refused batch consumed k2")
	}
	later := now.Add(2 * time.Minute)
	if err := e.nrn.ConsumeSignedNonces([]string{"k1"}, later.Add(time.Minute), later); err != nil {
		t.Fatalf("k1 after its window: %v", err)
	}
	st := ledger.NewState()
	for _, r := range e.recorded {
		if r.Kind == ledger.KindSignedNonce {
			if err := ledger.Apply(st, r); err != nil {
				t.Fatalf("ledger disagrees: %v", err)
			}
		}
	}
	if len(st.SignedNonces) != len(e.nrn.signedNonces) || st.SignedNonces["k1"] != e.nrn.signedNonces["k1"] {
		t.Fatalf("ledger %v vs cache %v", st.SignedNonces, e.nrn.signedNonces)
	}
}
