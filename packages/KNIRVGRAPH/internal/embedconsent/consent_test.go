package embedconsent

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/KNIRV/KNIRV_NETWORK/KNIRVGRAPH/internal/locator"
	knirvsigning "github.com/guiperry/knirv-sdk-go/signing"
)

// T-355: per-Cortex consent for remote idea embedding (OQ-43 B). Keys are
// synthetic, drawn from crypto/rand for each test; nothing here is real.

const (
	testChain    = "knirvgraph-test"
	testProvider = "ollama@https://embed.example.com"
	dveA         = "stem-a"
	dveB         = "stem-b"
)

type cortexKey struct {
	priv []byte
	id   string
}

func newCortexKey(t *testing.T) cortexKey {
	t.Helper()
	for i := 0; i < 8; i++ {
		k := make([]byte, 32)
		if _, err := rand.Read(k); err != nil {
			t.Fatal(err)
		}
		msg, err := knirvsigning.SignMessage(k, knirvsigning.MessageEnvelope{
			SchemaVersion: knirvsigning.MessageSchemaVersion, Domain: "probe", Purpose: "probe", ChainID: "probe",
			Nonce: "probe", IssuedAtUnix: 1, ExpiresAtUnix: 2, Payload: []byte("probe"),
		})
		if err == nil {
			return cortexKey{priv: k, id: CortexIDFromPublicKey(msg.PublicKey)}
		}
	}
	t.Fatal("no valid synthetic key")
	return cortexKey{}
}

var base = time.Unix(1_800_000_000, 0)

func record(t *testing.T, k cortexKey, c Consent, issued, expires time.Time) []byte {
	t.Helper()
	r, err := Sign(k.priv, c, testChain, "consent-"+c.Decision, issued, expires)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func consent(k cortexKey, dve, decision string, seq uint64) Consent {
	return Consent{Schema: Schema, CortexID: k.id, DVEID: dve, Provider: testProvider, Decision: decision, Seq: seq}
}

// memSource is a mutable test Source keyed by (dve, cortex), counting reads.
type memSource struct {
	mu    sync.Mutex
	recs  map[string][][]byte
	reads atomic.Int64
	err   error
}

func newSource() *memSource { return &memSource{recs: map[string][][]byte{}} }

func (s *memSource) put(dve, cortex string, r []byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.recs[dve+"|"+cortex] = append(s.recs[dve+"|"+cortex], r)
}

func (s *memSource) EmbeddingConsentRecords(dveID, cortexID string) ([][]byte, error) {
	s.reads.Add(1)
	s.mu.Lock()
	defer s.mu.Unlock()
	// A failing store may still hand back what it read: the error alone must refuse.
	return append([][]byte(nil), s.recs[dveID+"|"+cortexID]...), s.err
}

func gateAt(src Source, now time.Time) *Gate {
	g := NewGate(src, testChain, testProvider)
	g.now = func() time.Time { return now }
	return g
}

func TestConsentNoRecordNoRemote(t *testing.T) {
	k := newCortexKey(t)
	if gateAt(newSource(), base).RemoteEmbeddingAllowed(dveA, k.id) {
		t.Fatal("no record: remote allowed")
	}
	if NewGate(nil, testChain, testProvider).RemoteEmbeddingAllowed(dveA, k.id) {
		t.Fatal("no source: remote allowed")
	}
	var nilGate *Gate
	if nilGate.RemoteEmbeddingAllowed(dveA, k.id) {
		t.Fatal("nil gate: remote allowed")
	}
}

func TestConsentSignedAllowAllows(t *testing.T) {
	k := newCortexKey(t)
	src := newSource()
	src.put(dveA, k.id, record(t, k, consent(k, dveA, DecisionAllow, 1), base, base.Add(24*time.Hour)))
	g := gateAt(src, base.Add(time.Hour))
	if !g.RemoteEmbeddingAllowed(dveA, k.id) {
		t.Fatal("signed allow: remote refused")
	}
	if g.RemoteEmbeddingAllowed("", k.id) || g.RemoteEmbeddingAllowed(dveA, "") {
		t.Fatal("empty DVE or Cortex: remote allowed")
	}
}

// Revoke takes effect on the next call: the gate reads the source every call.
func TestConsentRevokedRefusedNextCall(t *testing.T) {
	k := newCortexKey(t)
	src := newSource()
	src.put(dveA, k.id, record(t, k, consent(k, dveA, DecisionAllow, 1), base, base.Add(24*time.Hour)))
	g := gateAt(src, base.Add(time.Hour))
	if !g.RemoteEmbeddingAllowed(dveA, k.id) {
		t.Fatal("before revoke: refused")
	}
	src.put(dveA, k.id, record(t, k, consent(k, dveA, DecisionRevoke, 2), base.Add(time.Minute), base.Add(3*time.Hour)))
	if g.RemoteEmbeddingAllowed(dveA, k.id) {
		t.Fatal("revoked: remote allowed on the next call")
	}
	// An expired revoke still revokes: the older allow never comes back.
	if gateAt(src, base.Add(10*time.Hour)).RemoteEmbeddingAllowed(dveA, k.id) {
		t.Fatal("expired revoke: the older allow came back")
	}
	if src.reads.Load() < 3 {
		t.Fatalf("source read %d times: the gate cached a decision", src.reads.Load())
	}
}

func TestConsentSameSeqRevokeWins(t *testing.T) {
	k := newCortexKey(t)
	allow := record(t, k, consent(k, dveA, DecisionAllow, 3), base, base.Add(24*time.Hour))
	revoke := record(t, k, consent(k, dveA, DecisionRevoke, 3), base, base.Add(time.Hour))
	for name, order := range map[string][][]byte{"allow first": {allow, revoke}, "revoke first": {revoke, allow}} {
		src := newSource()
		for _, r := range order {
			src.put(dveA, k.id, r)
		}
		if gateAt(src, base.Add(time.Minute)).RemoteEmbeddingAllowed(dveA, k.id) {
			t.Fatalf("same seq (%s): allow beat revoke", name)
		}
	}
}

func TestConsentSignedByAnotherCortexRefused(t *testing.T) {
	owner, other := newCortexKey(t), newCortexKey(t)
	src := newSource()
	// other signs a record that names owner's Cortex.
	src.put(dveA, owner.id, record(t, other, consent(owner, dveA, DecisionAllow, 1), base, base.Add(24*time.Hour)))
	if gateAt(src, base.Add(time.Hour)).RemoteEmbeddingAllowed(dveA, owner.id) {
		t.Fatal("record signed by another Cortex: remote allowed")
	}
	// A forged higher-seq allow from another key cannot outrank owner's revoke either.
	src.put(dveA, owner.id, record(t, owner, consent(owner, dveA, DecisionRevoke, 5), base, base.Add(time.Hour)))
	src.put(dveA, owner.id, record(t, other, consent(owner, dveA, DecisionAllow, 9), base, base.Add(24*time.Hour)))
	if gateAt(src, base.Add(time.Minute)).RemoteEmbeddingAllowed(dveA, owner.id) {
		t.Fatal("another Cortex's higher seq outranked the owner's revoke")
	}
}

func TestConsentForgedSignatureRefused(t *testing.T) {
	k := newCortexKey(t)
	good := record(t, k, consent(k, dveA, DecisionAllow, 1), base, base.Add(24*time.Hour))
	var msg knirvsigning.SignedMessage
	if err := json.Unmarshal(good, &msg); err != nil {
		t.Fatal(err)
	}
	forged := msg
	forged.Signature = append([]byte(nil), msg.Signature...)
	forged.Signature[5] ^= 0x01
	forgedRec, _ := json.Marshal(forged)
	// The payload is swapped for another DVE's, keeping the old signature.
	swapped := msg
	fields, err := knirvsigning.ParseMessageEnvelope(msg.Envelope)
	if err != nil {
		t.Fatal(err)
	}
	other := consent(k, dveA, DecisionAllow, 7)
	p, _ := other.Payload()
	swapped.Envelope, err = knirvsigning.MarshalMessageEnvelope(knirvsigning.MessageEnvelope{
		SchemaVersion: fields.SchemaVersion, Domain: fields.Domain, Purpose: fields.Purpose, ChainID: fields.ChainID,
		Nonce: fields.Nonce, IssuedAtUnix: fields.IssuedAtUnix, ExpiresAtUnix: fields.ExpiresAtUnix, Payload: p,
	})
	if err != nil {
		t.Fatal(err)
	}
	swappedRec, _ := json.Marshal(swapped)
	for name, r := range map[string][]byte{"bit-flipped signature": forgedRec, "payload swapped under the old signature": swappedRec} {
		if _, _, _, err := Verify(r, testChain, dveA, k.id, testProvider); err == nil {
			t.Fatalf("forged signature (%s): verified", name)
		}
		src := newSource()
		src.put(dveA, k.id, r)
		if gateAt(src, base.Add(time.Hour)).RemoteEmbeddingAllowed(dveA, k.id) {
			t.Fatalf("forged signature (%s): remote allowed", name)
		}
	}
}

func TestConsentOtherDVENotUsed(t *testing.T) {
	k := newCortexKey(t)
	src := newSource()
	rec := record(t, k, consent(k, dveA, DecisionAllow, 1), base, base.Add(24*time.Hour))
	src.put(dveA, k.id, rec)
	src.put(dveB, k.id, rec) // a store that misfiles stem-a's record under stem-b
	if gateAt(src, base.Add(time.Hour)).RemoteEmbeddingAllowed(dveB, k.id) {
		t.Fatal("other DVE's consent used")
	}
}

func TestConsentBindsProviderChainAndWindow(t *testing.T) {
	k := newCortexKey(t)
	other := consent(k, dveA, DecisionAllow, 1)
	other.Provider = "ollama@https://other.example.com"
	cases := map[string][]byte{
		"other provider":   record(t, k, other, base, base.Add(24*time.Hour)),
		"expired allow":    record(t, k, consent(k, dveA, DecisionAllow, 1), base.Add(-48*time.Hour), base.Add(-24*time.Hour)),
		"not yet issued":   record(t, k, consent(k, dveA, DecisionAllow, 1), base.Add(48*time.Hour), base.Add(72*time.Hour)),
		"zero seq":         record(t, k, consent(k, dveA, DecisionAllow, 0), base, base.Add(24*time.Hour)),
		"unknown decision": record(t, k, consent(k, dveA, "maybe", 1), base, base.Add(24*time.Hour)),
	}
	wrongChain, err := Sign(k.priv, consent(k, dveA, DecisionAllow, 1), "other-chain", "n", base, base.Add(24*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	cases["other chain"] = wrongChain
	for name, r := range cases {
		src := newSource()
		src.put(dveA, k.id, r)
		if gateAt(src, base.Add(time.Hour)).RemoteEmbeddingAllowed(dveA, k.id) {
			t.Fatalf("binding (%s): remote allowed", name)
		}
	}
}

func TestConsentStrictRecordShape(t *testing.T) {
	k := newCortexKey(t)
	good := record(t, k, consent(k, dveA, DecisionAllow, 1), base, base.Add(24*time.Hour))
	extra := strings.Replace(string(good), `{"envelope"`, `{"x":1,"envelope"`, 1)
	nonCanonical, err := knirvsigning.SignMessage(k.priv, knirvsigning.MessageEnvelope{
		SchemaVersion: knirvsigning.MessageSchemaVersion, Domain: SigningDomain, Purpose: SigningPurpose, ChainID: testChain,
		Nonce: "n", IssuedAtUnix: base.Unix(), ExpiresAtUnix: base.Add(time.Hour).Unix(),
		Payload: []byte(`{"seq":1,"schema":"` + Schema + `","cortex_id":"` + k.id + `","stem_id":"stem-a","provider":"` + testProvider + `","decision":"allow"}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	nc, _ := json.Marshal(nonCanonical)
	for name, r := range map[string][]byte{
		"unknown field": []byte(extra), "trailing data": append(append([]byte(nil), good...), []byte(" {}")...),
		"non-canonical payload": nc, "oversized": make([]byte, MaxRecordBytes+1), "empty": nil,
	} {
		if _, _, _, err := Verify(r, testChain, dveA, k.id, testProvider); err == nil {
			t.Fatalf("shape (%s): verified", name)
		}
	}
	if _, _, _, err := Verify(good, testChain, dveA, k.id, testProvider); err != nil {
		t.Fatalf("good record refused: %v", err)
	}
}

func TestConsentSourceFailureRefused(t *testing.T) {
	k := newCortexKey(t)
	src := newSource()
	src.put(dveA, k.id, record(t, k, consent(k, dveA, DecisionAllow, 1), base, base.Add(24*time.Hour)))
	src.err = errors.New("store unavailable")
	if gateAt(src, base.Add(time.Hour)).RemoteEmbeddingAllowed(dveA, k.id) {
		t.Fatal("source error: remote allowed")
	}
	src.err = nil
	for i := 0; i < MaxRecords; i++ {
		src.put(dveA, k.id, []byte("x"))
	}
	if gateAt(src, base.Add(time.Hour)).RemoteEmbeddingAllowed(dveA, k.id) {
		t.Fatal("over MaxRecords: remote allowed")
	}
}

func TestProviderID(t *testing.T) {
	cases := []struct {
		typ, endpoint, want string
		ok                  bool
	}{
		{"ollama", "https://Embed.Example.com/api", "ollama@https://embed.example.com", true},
		{"Candle", "http://10.0.0.5:8091", "candle@http://10.0.0.5:8091", true},
		{"ollama", "http://[2001:db8::1]:11434", "ollama@http://[2001:db8::1]:11434", true},
		{"ollama", "exec:///opt/worker", "", false},
		{"ollama", "http://", "", false},
		{"", "https://embed.example.com", "", false},
	}
	for _, c := range cases {
		got, ok := ProviderID(c.typ, c.endpoint)
		if got != c.want || ok != c.ok {
			t.Fatalf("ProviderID(%q, %q) = %q, %v; want %q, %v", c.typ, c.endpoint, got, ok, c.want, c.ok)
		}
	}
}

// End to end with the locator (I4): a remote provider gets a Cortex's idea text
// only while its signed consent for that DVE is in force.
type countingProvider struct{ calls *atomic.Int64 }

func (p countingProvider) Embed(text string) ([]float64, error) {
	p.calls.Add(1)
	return []float64{1, 0, 0}, nil
}

func (p countingProvider) EmbedBatch(texts []string) ([][]float64, error) {
	out := make([][]float64, len(texts))
	for i := range texts {
		p.calls.Add(1)
		out[i] = []float64{1, 0, 0}
	}
	return out, nil
}

func TestConsentGatesLocatorRemoteCalls(t *testing.T) {
	k := newCortexKey(t)
	src := newSource()
	g := NewGate(src, testChain, testProvider) // real clock: records span now
	now := time.Now()
	n := locator.NewLocatorSystem("test-peer", nil)
	var calls atomic.Int64
	if err := n.SetIdeaEmbeddingProvider(countingProvider{calls: &calls}, locator.IdeaEmbeddingRemote, g); err != nil {
		t.Fatal(err)
	}
	create := func(dve string) {
		t.Helper()
		if _, err := n.CreateIdeaNode("feature", "retry queue for failed uploads", nil, locator.IdeaOwnership{
			OwnerCortexID: k.id, Visibility: locator.IdeaVisibilityPrivate, CapturedByDVEID: dve,
		}); err != nil {
			t.Fatal(err)
		}
	}
	create(dveA)
	if calls.Load() != 0 || n.IdeaSemanticEnabledFor(dveA, k.id) {
		t.Fatalf("no consent record: remote called %d times", calls.Load())
	}
	src.put(dveA, k.id, record(t, k, consent(k, dveA, DecisionAllow, 1), now.Add(-time.Minute), now.Add(time.Hour)))
	create(dveA)
	if calls.Load() == 0 || !n.IdeaSemanticEnabledFor(dveA, k.id) {
		t.Fatal("signed consent: remote not used")
	}
	before := calls.Load()
	create(dveB)
	if calls.Load() != before {
		t.Fatal("other DVE: remote used on stem-a's consent")
	}
	src.put(dveA, k.id, record(t, k, consent(k, dveA, DecisionRevoke, 2), now.Add(-time.Minute), now.Add(time.Hour)))
	create(dveA)
	if calls.Load() != before || n.IdeaSemanticEnabledFor(dveA, k.id) {
		t.Fatal("revoked: remote used on the next call")
	}
}

// SUP 14:50: an allow may not last longer than 30 days (hard-coded). Exactly 30
// days verifies and allows; one second more is refused by Verify and by the gate.
// A revoke is not capped: an over-long revoke still verifies and wins.
func TestConsentAllowWindowCap(t *testing.T) {
	k := newCortexKey(t)
	allow := consent(k, dveA, DecisionAllow, 1)
	at30 := record(t, k, allow, base, base.Add(MaxAllowWindow))
	over := record(t, k, allow, base, base.Add(MaxAllowWindow+time.Second))
	if MaxAllowWindow != 30*24*time.Hour {
		t.Fatalf("MaxAllowWindow = %v, want 30 days", MaxAllowWindow)
	}
	if _, _, _, err := Verify(at30, testChain, dveA, k.id, testProvider); err != nil {
		t.Fatalf("allow of exactly 30 days refused: %v", err)
	}
	if _, _, _, err := Verify(over, testChain, dveA, k.id, testProvider); err == nil {
		t.Fatal("allow of 30 days + 1 s verified (window cap not enforced)")
	}
	src := newSource()
	src.put(dveA, k.id, at30)
	if !gateAt(src, base.Add(time.Hour)).RemoteEmbeddingAllowed(dveA, k.id) {
		t.Fatal("allow of exactly 30 days: remote refused")
	}
	src2 := newSource()
	src2.put(dveA, k.id, over)
	if gateAt(src2, base.Add(time.Hour)).RemoteEmbeddingAllowed(dveA, k.id) {
		t.Fatal("allow of 30 days + 1 s: remote allowed (window cap not enforced)")
	}
	longRevoke := record(t, k, consent(k, dveA, DecisionRevoke, 2), base, base.Add(MaxAllowWindow+time.Hour))
	if _, _, _, err := Verify(longRevoke, testChain, dveA, k.id, testProvider); err != nil {
		t.Fatalf("revoke longer than 30 days refused: %v (a revoke must never be capped away)", err)
	}
	src3 := newSource()
	src3.put(dveA, k.id, at30)
	src3.put(dveA, k.id, longRevoke)
	if gateAt(src3, base.Add(time.Hour)).RemoteEmbeddingAllowed(dveA, k.id) {
		t.Fatal("over-long revoke did not win")
	}
}
