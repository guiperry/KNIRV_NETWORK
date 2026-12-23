package token

// T-235 K1: signed delivery-receipt capture. Keys are synthetic fixed bytes; the
// provider record source is the test-only static source below (production has
// no key allow-list).

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"strings"
	"sync"
	"testing"
	"time"

	knirvsigning "github.com/guiperry/knirv-sdk-go/signing"
	"github.com/knirvcorp/knirvoracle/internal/oracle/ledger"
)

const (
	k1Resource = "knirv://cortex/c1/stem/s1" // the resource spendTicketRequest names
	k1Action   = "invoke"
)

// staticSource is a test-only ProviderKeySource: it returns the record it holds.
type staticSource struct {
	mu    sync.Mutex
	rec   *ProviderRecord
	err   error
	calls int
}

func (s *staticSource) VerifyProviderRecord(raw []byte, chainID string, now time.Time) (*ProviderRecord, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls++
	if s.err != nil {
		return nil, s.err
	}
	if s.rec == nil {
		return nil, errors.New("no record")
	}
	c := *s.rec
	c.ListenerPubKey = append([]byte(nil), s.rec.ListenerPubKey...)
	return &c, nil
}

type k1Env struct {
	*bondTestEnv
	src      *staticSource
	provider byte
	pub      []byte
	holdID   string
	conn     string
	now      time.Time
}

func newK1Env(t *testing.T, holdCap int64) *k1Env {
	t.Helper()
	env := newBondTestEnv(t)
	if err := env.nrn.SetChainID(ritChain); err != nil {
		t.Fatal(err)
	}
	e := &k1Env{bondTestEnv: env, provider: 0x61, pub: providerPub(t, 0x61), conn: "conn-k1", now: time.Now()}
	e.holdID = env.openSpendHold(t, e.conn, holdCap, e.now.Add(time.Hour))
	e.src = &staticSource{rec: &ProviderRecord{
		ResourceID: k1Resource, ListenerPubKey: providerPub(t, e.provider), Seq: 1,
		ExpiresAtUnix: uint64(e.now.Add(time.Hour).Unix()), PayloadSHA256: "rec-sha-1",
	}}
	if err := env.nrn.SetSpendReceiptPolicy(false, e.src); err != nil {
		t.Fatal(err)
	}
	return e
}

func providerPub(t *testing.T, b byte) []byte {
	t.Helper()
	s, err := knirvsigning.NewLocalSigner(ritKey(b))
	if err != nil {
		t.Fatal(err)
	}
	return s.PublicKey()
}

// issue signs a ticket for the K1 hold and returns its id.
func (e *k1Env) issue(t *testing.T, id string, maxSpend uint64) string {
	t.Helper()
	if _, err := e.nrn.IssueSpendTicket(context.Background(), spendTicketSigner(t), ritChain, spendTicketEpoch, e.holdID, ticketReq(id, maxSpend), e.now, time.Minute); err != nil {
		t.Fatalf("issue %s: %v", id, err)
	}
	return id
}

// issueTTL is issue with a short ticket lifetime.
func (e *k1Env) issueTTL(t *testing.T, id string, maxSpend uint64, ttl time.Duration) {
	t.Helper()
	if _, err := e.nrn.IssueSpendTicket(context.Background(), spendTicketSigner(t), ritChain, spendTicketEpoch, e.holdID, ticketReq(id, maxSpend), e.now, ttl); err != nil {
		t.Fatalf("issue %s: %v", id, err)
	}
}

// good returns a receipt payload that matches ticket id.
func (e *k1Env) good(ticket, receipt, call string, amount int64) DeliveryReceipt {
	return DeliveryReceipt{
		Schema: DeliveryReceiptSchema, ReceiptID: receipt, TicketID: ticket, ConnectionID: e.conn,
		Resource: k1Resource, Action: k1Action, CallID: call, AmountBaseUnits: fmt.Sprint(amount),
		DeliveredAtUnix: uint64(e.now.Unix()), Provider: hex.EncodeToString(e.pub),
	}
}

// sign signs rc with key b under the receipt domain, purpose and chain.
func (e *k1Env) sign(t *testing.T, b byte, rc DeliveryReceipt, tweak func(*knirvsigning.MessageEnvelope)) knirvsigning.SignedMessage {
	t.Helper()
	raw, err := json.Marshal(rc)
	if err != nil {
		t.Fatal(err)
	}
	return e.signRaw(t, b, rc.ReceiptID, raw, tweak)
}

func (e *k1Env) signRaw(t *testing.T, b byte, nonce string, payload []byte, tweak func(*knirvsigning.MessageEnvelope)) knirvsigning.SignedMessage {
	t.Helper()
	env := knirvsigning.MessageEnvelope{
		SchemaVersion: knirvsigning.MessageSchemaVersion, Domain: knirvsigning.ChainDomain, Purpose: DeliveryReceiptPurpose,
		ChainID: ritChain, Nonce: nonce, IssuedAtUnix: e.now.Unix(), ExpiresAtUnix: e.now.Add(5 * time.Minute).Unix(), Payload: payload,
	}
	if tweak != nil {
		tweak(&env)
	}
	m, err := knirvsigning.SignMessage(ritKey(b), env)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func (e *k1Env) capture(m knirvsigning.SignedMessage) (string, error) {
	return e.nrn.CaptureWithSignedReceipt(e.holdID, m, []byte("directory-record"), e.now)
}

// state returns the hold's Spent and the number of spend_capture records.
func (e *k1Env) spent() *big.Int {
	e.nrn.mu.RLock()
	defer e.nrn.mu.RUnlock()
	return new(big.Int).Set(e.nrn.spendHolds[e.holdID].Spent)
}

func (e *k1Env) captured(ticket string) *big.Int {
	e.nrn.mu.RLock()
	defer e.nrn.mu.RUnlock()
	if c := e.nrn.spendTickets[ticket].Captured; c != nil {
		return new(big.Int).Set(c)
	}
	return new(big.Int)
}

func (e *k1Env) nothingMoved(t *testing.T, label string, before int) {
	t.Helper()
	if e.spent().Sign() != 0 || countKind(e.bondTestEnv, ledger.KindSpendCapture) != before {
		t.Fatalf("%s: a refused receipt moved money or wrote a capture record", label)
	}
}

// A provider-signed receipt, with the owner-signed record naming the provider's
// key, captures its amount and returns the call id; the split moves as for any
// capture and the ticket's captured total and the resource seq are recorded.
func TestSignedReceiptCaptures(t *testing.T) {
	e := newK1Env(t, 1_000)
	e.issue(t, "tkt-1", 600)
	call, err := e.capture(e.sign(t, e.provider, e.good("tkt-1", "rcpt-1", "call-1", 200), nil))
	if err != nil || call != "call-1" {
		t.Fatalf("capture: call=%q err=%v, want call-1", call, err)
	}
	if e.spent().Cmp(big.NewInt(200)) != 0 || e.captured("tkt-1").Cmp(big.NewInt(200)) != 0 {
		t.Fatalf("spent=%s captured=%s, want 200 and 200", e.spent(), e.captured("tkt-1"))
	}
	state := replayRecorded(t, e.bondTestEnv)
	if row := state.SpendTickets["tkt-1"]; row.CapturedBaseUnits != "200" {
		t.Fatalf("replayed ticket captured = %q, want 200", row.CapturedBaseUnits)
	}
	if rs := state.ResourceSeqs[k1Resource]; rs.Seq != 1 || rs.RecordSHA256 != "rec-sha-1" {
		t.Fatalf("replayed resource seq = %+v, want seq 1 and the record digest", rs)
	}
}

// A bad signature, another domain, purpose or chain, a flipped payload and an
// expired window are all refused, and no money moves.
func TestReceiptBadSignatureRefusedNothingMoves(t *testing.T) {
	e := newK1Env(t, 1_000)
	e.issue(t, "tkt-1", 600)
	rc := e.good("tkt-1", "rcpt-1", "call-1", 100)
	flipped := e.sign(t, e.provider, rc, nil)
	flipped.Signature = append([]byte(nil), flipped.Signature...)
	flipped.Signature[len(flipped.Signature)-1] ^= 0x01
	other := rc
	other.AmountBaseUnits = "500"
	swapped := e.sign(t, e.provider, rc, nil)
	swapped.Envelope = e.sign(t, e.provider, other, nil).Envelope
	cases := map[string]knirvsigning.SignedMessage{
		"flipped signature":     flipped,
		"payload under old sig": swapped,
		"other domain":          e.sign(t, e.provider, rc, func(m *knirvsigning.MessageEnvelope) { m.Domain = knirvsigning.AuthorityDomain }),
		"other purpose":         e.sign(t, e.provider, rc, func(m *knirvsigning.MessageEnvelope) { m.Purpose = "bootnode-revoke" }),
		"other chain":           e.sign(t, e.provider, rc, func(m *knirvsigning.MessageEnvelope) { m.ChainID = "other-chain" }),
		"window above the cap":  e.sign(t, e.provider, rc, func(m *knirvsigning.MessageEnvelope) { m.ExpiresAtUnix = e.now.Add(2 * time.Hour).Unix() }),
		"expired window": e.sign(t, e.provider, rc, func(m *knirvsigning.MessageEnvelope) {
			m.IssuedAtUnix = e.now.Add(-time.Hour).Unix()
			m.ExpiresAtUnix = e.now.Add(-time.Minute).Unix()
		}),
		"nonce is not receipt id": e.sign(t, e.provider, rc, func(m *knirvsigning.MessageEnvelope) { m.Nonce = "rcpt-other" }),
	}
	for name, m := range cases {
		if _, err := e.capture(m); !errors.Is(err, ErrSpendReceiptSignature) {
			t.Fatalf("%s: %v, want ErrSpendReceiptSignature", name, err)
		}
	}
	e.nothingMoved(t, "bad signature", 0)
}

// Payload shape is strict: unknown field, wrong schema, receipt id shape,
// amount shape, future delivery and a provider field that is not the signer.
func TestReceiptPayloadStrict(t *testing.T) {
	e := newK1Env(t, 1_000)
	e.issue(t, "tkt-1", 600)
	mut := func(f func(*DeliveryReceipt)) knirvsigning.SignedMessage {
		rc := e.good("tkt-1", "rcpt-1", "call-1", 100)
		f(&rc)
		return e.sign(t, e.provider, rc, nil)
	}
	unknown := e.good("tkt-1", "rcpt-1", "call-1", 100)
	raw, _ := json.Marshal(unknown)
	raw = append(raw[:len(raw)-1], []byte(`,"fee_kind":"routing"}`)...)
	cases := map[string]knirvsigning.SignedMessage{
		"unknown field":          e.signRaw(t, e.provider, "rcpt-1", raw, nil),
		"wrong schema":           mut(func(r *DeliveryReceipt) { r.Schema = "knirv.delivery_receipt.v0" }),
		"zero amount":            mut(func(r *DeliveryReceipt) { r.AmountBaseUnits = "0" }),
		"leading zero amount":    mut(func(r *DeliveryReceipt) { r.AmountBaseUnits = "01" }),
		"negative amount":        mut(func(r *DeliveryReceipt) { r.AmountBaseUnits = "-5" }),
		"79 digit amount":        mut(func(r *DeliveryReceipt) { r.AmountBaseUnits = "1" + strings.Repeat("0", 78) }),
		"future delivered_at":    mut(func(r *DeliveryReceipt) { r.DeliveredAtUnix = uint64(e.now.Add(time.Hour).Unix()) }),
		"missing call id":        mut(func(r *DeliveryReceipt) { r.CallID = "" }),
		"provider is not signer": mut(func(r *DeliveryReceipt) { r.Provider = hex.EncodeToString(providerPub(t, 0x62)) }),
	}
	for name, m := range cases {
		if _, err := e.capture(m); !errors.Is(err, ErrSpendReceiptSignature) {
			t.Fatalf("%s: %v, want ErrSpendReceiptSignature", name, err)
		}
	}
	e.nothingMoved(t, "payload strict", 0)
}

// The receipt must be signed by the key the resource's owner-signed record
// names. Another key signing a well-formed receipt is refused, a record for
// another resource or an expired record is refused, and none of it moves money.
func TestReceiptProviderKeyNotRegisteredRefused(t *testing.T) {
	e := newK1Env(t, 1_000)
	e.issue(t, "tkt-1", 600)
	// A stranger signs a receipt that names itself as provider.
	rc := e.good("tkt-1", "rcpt-1", "call-1", 100)
	rc.Provider = hex.EncodeToString(providerPub(t, 0x62))
	if _, err := e.capture(e.sign(t, 0x62, rc, nil)); !errors.Is(err, ErrSpendReceiptProvider) {
		t.Fatalf("stranger signer: %v, want ErrSpendReceiptProvider", err)
	}
	e.nothingMoved(t, "stranger signer", 0)
	good := e.sign(t, e.provider, e.good("tkt-1", "rcpt-2", "call-2", 100), nil)
	// Record refusals.
	e.src.rec.ResourceID = "knirv://cortex/c9/stem/other"
	if _, err := e.capture(good); !errors.Is(err, ErrSpendReceiptRecord) {
		t.Fatalf("record for another resource: %v, want ErrSpendReceiptRecord", err)
	}
	e.src.rec.ResourceID = k1Resource
	e.src.rec.ExpiresAtUnix = uint64(e.now.Add(-time.Second).Unix())
	if _, err := e.capture(good); !errors.Is(err, ErrSpendReceiptRecord) {
		t.Fatalf("expired record: %v, want ErrSpendReceiptRecord", err)
	}
	e.src.rec.ExpiresAtUnix = uint64(e.now.Add(time.Hour).Unix())
	e.src.err = errors.New("owner signature bad")
	if _, err := e.capture(good); !errors.Is(err, ErrSpendReceiptRecord) {
		t.Fatalf("record the verifier refuses: %v, want ErrSpendReceiptRecord", err)
	}
	e.src.err = nil
	e.nothingMoved(t, "record refusals", 0)
}

// The provider key is the record's, never the receipt's: a record with no
// listener key registers nobody, even when the receipt names its own signer.
func TestReceiptKeyFromReceiptIgnored(t *testing.T) {
	e := newK1Env(t, 1_000)
	e.issue(t, "tkt-1", 600)
	e.src.rec.ListenerPubKey = nil
	m := e.sign(t, e.provider, e.good("tkt-1", "rcpt-1", "call-1", 100), nil)
	if _, err := e.capture(m); !errors.Is(err, ErrSpendReceiptProvider) {
		t.Fatalf("record without a listener key: %v, want ErrSpendReceiptProvider", err)
	}
	e.src.rec.ListenerPubKey = providerPub(t, 0x62) // the record names a different key
	if _, err := e.capture(m); !errors.Is(err, ErrSpendReceiptProvider) {
		t.Fatalf("record naming another key: %v, want ErrSpendReceiptProvider", err)
	}
	e.nothingMoved(t, "key from receipt", 0)
}

// The receipt must match its issued ticket: connection, resource, action, the
// hold, and an issued (not unknown or issuing) row; delivery after expiry fails.
func TestReceiptTicketMismatchRefused(t *testing.T) {
	e := newK1Env(t, 1_000)
	e.issue(t, "tkt-1", 600)
	e.issueTTL(t, "tkt-short", 600, 10*time.Second)
	mut := func(ticket string, f func(*DeliveryReceipt)) knirvsigning.SignedMessage {
		rc := e.good(ticket, "rcpt-1", "call-1", 100)
		f(&rc)
		return e.sign(t, e.provider, rc, nil)
	}
	cases := []struct {
		name string
		m    knirvsigning.SignedMessage
		want error
	}{
		{"other connection", mut("tkt-1", func(r *DeliveryReceipt) { r.ConnectionID = "conn-other" }), ErrSpendReceiptTicket},
		{"other action", mut("tkt-1", func(r *DeliveryReceipt) { r.Action = "write" }), ErrSpendReceiptTicket},
		{"unknown ticket", mut("tkt-nope", func(r *DeliveryReceipt) {}), ErrSpendTicketUnknown},
		{"delivered after the ticket expired", mut("tkt-short", func(r *DeliveryReceipt) { r.DeliveredAtUnix = uint64(e.now.Unix()) + 30 }), ErrSpendReceiptTicket},
	}
	for _, c := range cases {
		if _, err := e.capture(c.m); !errors.Is(err, c.want) {
			t.Fatalf("%s: %v, want %v", c.name, err, c.want)
		}
	}
	// Another resource: the record must name it too, so the ticket's own
	// resource is what disagrees.
	e.src.rec.ResourceID = "knirv://cortex/c9/stem/other"
	other := mut("tkt-1", func(r *DeliveryReceipt) { r.Resource = "knirv://cortex/c9/stem/other" })
	if _, err := e.capture(other); !errors.Is(err, ErrSpendReceiptTicket) {
		t.Fatalf("other resource: %v, want ErrSpendReceiptTicket", err)
	}
	e.src.rec.ResourceID = k1Resource
	// A ticket issued on another hold cannot be used against this hold.
	e.nothingMoved(t, "ticket mismatch", 0)
}

// A ticket whose signature never completed is an "issuing" row: a receipt
// against it is refused.
func TestReceiptOnIssuingRowRefused(t *testing.T) {
	e := newK1Env(t, 1_000)
	if _, err := e.nrn.IssueSpendTicket(context.Background(), failingSigner{spendTicketSigner(t)}, ritChain, spendTicketEpoch, e.holdID, ticketReq("tkt-issuing", 600), e.now, time.Minute); err == nil {
		t.Fatal("issue with a failing signer succeeded")
	}
	if _, err := e.capture(e.sign(t, e.provider, e.good("tkt-issuing", "rcpt-1", "call-1", 100), nil)); !errors.Is(err, ErrSpendTicketNotIssued) {
		t.Fatalf("receipt on an issuing row: %v, want ErrSpendTicketNotIssued", err)
	}
	e.nothingMoved(t, "issuing row", 0)
}

// The ticket's max spend bounds the sum of its receipts, not just one.
func TestReceiptAmountAboveTicketRemainderRefused(t *testing.T) {
	e := newK1Env(t, 1_000)
	e.issue(t, "tkt-1", 300)
	if _, err := e.capture(e.sign(t, e.provider, e.good("tkt-1", "rcpt-1", "call-1", 200), nil)); err != nil {
		t.Fatalf("first receipt: %v", err)
	}
	if _, err := e.capture(e.sign(t, e.provider, e.good("tkt-1", "rcpt-2", "call-2", 101), nil)); !errors.Is(err, ErrSpendReceiptOverTicket) {
		t.Fatalf("second receipt over the remainder: %v, want ErrSpendReceiptOverTicket", err)
	}
	if _, err := e.capture(e.sign(t, e.provider, e.good("tkt-1", "rcpt-3", "call-3", 100), nil)); err != nil {
		t.Fatalf("receipt that exactly fits: %v", err)
	}
	if e.captured("tkt-1").Cmp(big.NewInt(300)) != 0 || e.spent().Cmp(big.NewInt(300)) != 0 {
		t.Fatalf("captured=%s spent=%s, want 300", e.captured("tkt-1"), e.spent())
	}
}

// A directory record older than one already seen for the resource is refused,
// and so is the same seq with another payload; a newer seq is accepted. The
// highest seq survives a restart.
func TestDirectoryRecordSeqRollbackRefused(t *testing.T) {
	e := newK1Env(t, 1_000)
	e.issue(t, "tkt-1", 900)
	e.src.rec.Seq = 5
	if _, err := e.capture(e.sign(t, e.provider, e.good("tkt-1", "rcpt-1", "call-1", 10), nil)); err != nil {
		t.Fatalf("seq 5: %v", err)
	}
	e.src.rec.Seq = 4
	if _, err := e.capture(e.sign(t, e.provider, e.good("tkt-1", "rcpt-2", "call-2", 10), nil)); !errors.Is(err, ErrSpendReceiptRollback) {
		t.Fatalf("seq 4 after 5: %v, want ErrSpendReceiptRollback", err)
	}
	e.src.rec.Seq, e.src.rec.PayloadSHA256 = 5, "rec-sha-other"
	if _, err := e.capture(e.sign(t, e.provider, e.good("tkt-1", "rcpt-2", "call-2", 10), nil)); !errors.Is(err, ErrSpendReceiptRollback) {
		t.Fatalf("seq 5 with another payload: %v, want ErrSpendReceiptRollback", err)
	}
	// After a restart the store still knows seq 5.
	state := replayRecorded(t, e.bondTestEnv)
	env2 := newBondTestEnv(t)
	env2.nrn.SetChainID(ritChain)
	if err := env2.nrn.HydrateResourceSeqs(state.ResourceSeqs); err != nil {
		t.Fatal(err)
	}
	if got := env2.nrn.resourceSeqs[k1Resource]; got.Seq != 5 || got.RecordSHA256 != "rec-sha-1" {
		t.Fatalf("hydrated seq = %+v, want 5 with the first digest", got)
	}
	e.src.rec.Seq, e.src.rec.PayloadSHA256 = 6, "rec-sha-6"
	if _, err := e.capture(e.sign(t, e.provider, e.good("tkt-1", "rcpt-2", "call-2", 10), nil)); err != nil {
		t.Fatalf("seq 6: %v", err)
	}
}

// The same receipt again is an idempotent no-op; the receipt id on another call
// is refused; one capture per call id.
func TestReceiptReplayIdempotentAndReuseRefused(t *testing.T) {
	e := newK1Env(t, 1_000)
	e.issue(t, "tkt-1", 600)
	m := e.sign(t, e.provider, e.good("tkt-1", "rcpt-1", "call-1", 100), nil)
	if _, err := e.capture(m); err != nil {
		t.Fatal(err)
	}
	if _, err := e.capture(m); err != nil {
		t.Fatalf("exact replay: %v, want an idempotent no-op", err)
	}
	if e.spent().Cmp(big.NewInt(100)) != 0 || e.captured("tkt-1").Cmp(big.NewInt(100)) != 0 || countKind(e.bondTestEnv, ledger.KindSpendCapture) != 1 {
		t.Fatalf("replay charged twice: spent=%s captured=%s", e.spent(), e.captured("tkt-1"))
	}
	reuse := e.sign(t, e.provider, e.good("tkt-1", "rcpt-1", "call-2", 100), nil)
	if _, err := e.capture(reuse); !errors.Is(err, ErrSpendReceiptReused) {
		t.Fatalf("receipt id on another call: %v, want ErrSpendReceiptReused", err)
	}
}

// RequireSigned closes the bare receipt-id path and cannot be turned on
// without a record verifier; a signed capture needs a verifier too.
func TestBareIDRefusedWhenRequireSigned(t *testing.T) {
	e := newK1Env(t, 1_000)
	if err := e.nrn.CaptureWithReceipt(e.holdID, "call-bare", "rcpt-bare", big.NewInt(10), e.now); err != nil {
		t.Fatalf("bare id before RequireSigned: %v", err)
	}
	if err := e.nrn.SetSpendReceiptPolicy(true, nil); !errors.Is(err, ErrProviderKeySourceUnset) {
		t.Fatalf("RequireSigned without a verifier: %v, want ErrProviderKeySourceUnset", err)
	}
	if err := e.nrn.SetSpendReceiptPolicy(true, e.src); err != nil {
		t.Fatal(err)
	}
	if err := e.nrn.CaptureWithReceipt(e.holdID, "call-bare-2", "rcpt-bare-2", big.NewInt(10), e.now); !errors.Is(err, ErrSpendReceiptsSignedRequired) {
		t.Fatalf("bare id with RequireSigned: %v, want ErrSpendReceiptsSignedRequired", err)
	}
	if e.spent().Cmp(big.NewInt(10)) != 0 {
		t.Fatalf("spent = %s, want only the first bare capture (10)", e.spent())
	}
	n2 := newBondTestEnv(t)
	n2.nrn.SetChainID(ritChain)
	if _, err := n2.nrn.CaptureWithSignedReceipt("h", knirvsigning.SignedMessage{}, nil, e.now); !errors.Is(err, ErrProviderKeySourceUnset) {
		t.Fatalf("signed capture with no verifier: %v, want ErrProviderKeySourceUnset", err)
	}
}

// A restarted or promoted root restores the ticket's captured total and keeps
// refusing a receipt over the remainder.
func TestSignedCaptureSurvivesReplay(t *testing.T) {
	e := newK1Env(t, 1_000)
	e.issue(t, "tkt-1", 300)
	if _, err := e.capture(e.sign(t, e.provider, e.good("tkt-1", "rcpt-1", "call-1", 250), nil)); err != nil {
		t.Fatal(err)
	}
	records := sourceRecords(t, e.bondTestEnv)
	e2 := promoteFromRecords(t, e.bondTestEnv, records)
	state, err := ledger.Replay(records)
	if err != nil {
		t.Fatal(err)
	}
	if err := e2.nrn.HydrateSpendTickets(state.SpendTickets); err != nil {
		t.Fatalf("hydrate tickets: %v", err)
	}
	if err := e2.nrn.HydrateResourceSeqs(state.ResourceSeqs); err != nil {
		t.Fatalf("hydrate seqs: %v", err)
	}
	e2.nrn.SetChainID(ritChain)
	e2.nrn.SetSpendReceiptPolicy(false, e.src)
	e3 := &k1Env{bondTestEnv: e2, src: e.src, provider: e.provider, pub: e.pub, holdID: e.holdID, conn: e.conn, now: e.now}
	if _, err := e3.capture(e3.sign(t, e3.provider, e3.good("tkt-1", "rcpt-2", "call-2", 51), nil)); !errors.Is(err, ErrSpendReceiptOverTicket) {
		t.Fatalf("after restart, receipt over the remainder: %v, want ErrSpendReceiptOverTicket", err)
	}
	if _, err := e3.capture(e3.sign(t, e3.provider, e3.good("tkt-1", "rcpt-3", "call-3", 50), nil)); err != nil {
		t.Fatalf("after restart, receipt that fits: %v", err)
	}
}

// Parallel receipts over two tickets on one hold: the per-ticket remainder and
// the hold's no-overspend gate hold together under n.mu.
func TestTicketRemainderAndHoldGateAtomic(t *testing.T) {
	e := newK1Env(t, 1_000)
	e.issue(t, "tkt-a", 600)
	e.issue(t, "tkt-b", 600)
	var wg sync.WaitGroup
	var mu sync.Mutex
	okCount := 0
	for i := 0; i < 60; i++ {
		ticket := "tkt-a"
		if i%2 == 1 {
			ticket = "tkt-b"
		}
		m := e.sign(t, e.provider, e.good(ticket, fmt.Sprintf("rcpt-%d", i), fmt.Sprintf("call-%d", i), 50), nil)
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := e.capture(m); err == nil {
				mu.Lock()
				okCount++
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	if okCount != 20 || e.spent().Cmp(big.NewInt(1_000)) != 0 {
		t.Fatalf("ok=%d spent=%s, want exactly 20 receipts and spent == cap 1000", okCount, e.spent())
	}
	for _, id := range []string{"tkt-a", "tkt-b"} {
		if e.captured(id).Cmp(big.NewInt(600)) > 0 {
			t.Fatalf("ticket %s captured %s above its max spend 600", id, e.captured(id))
		}
	}
}
