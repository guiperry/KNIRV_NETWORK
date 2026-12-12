package connection

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	knirvsigning "github.com/guiperry/knirv-sdk-go/signing"
)

// T-232 I1b tests. Synthetic keys only (fixed byte scalars), no file, no env key.
// The fake Oracle stands in for I1a's route; it records what KS sends.

const rtChain = "knirv-test-1"

func rtKey(b byte) []byte { return bytes.Repeat([]byte{b}, 32) }

func rtPub(t *testing.T, priv []byte) []byte {
	t.Helper()
	s, err := knirvsigning.NewLocalSigner(priv)
	if err != nil {
		t.Fatal(err)
	}
	return s.PublicKey()
}

func rtAddr(t *testing.T, priv []byte) string {
	t.Helper()
	a, err := knirvsigning.Address(rtPub(t, priv), knirvsigning.DefaultAddressPrefix)
	if err != nil {
		t.Fatal(err)
	}
	return a
}

type rtCortexes map[string]string

func (c rtCortexes) CortexAddress(id string) (string, error) {
	a, ok := c[id]
	if !ok {
		return "", ErrCortexUnknown
	}
	return a, nil
}

type relayFakeOracle struct {
	mu      sync.Mutex
	calls   int
	payer   knirvsigning.SignedMessage
	attest  knirvsigning.SignedMessage
	ticket  knirvsigning.ResourceTicketRecord
	failFor int // the first N calls fail with err
	err     error
}

func (o *relayFakeOracle) IssueSigned(_ context.Context, payer, attest knirvsigning.SignedMessage) (knirvsigning.ResourceTicketRecord, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.calls++
	o.payer, o.attest = payer, attest
	if o.calls <= o.failFor {
		return knirvsigning.ResourceTicketRecord{}, o.err
	}
	return o.ticket, nil
}

func (o *relayFakeOracle) count() int { o.mu.Lock(); defer o.mu.Unlock(); return o.calls }

type rtEnvHarness struct {
	t       *testing.T
	svc     *Service
	oracle  *relayFakeOracle
	h       *RelayTicketHandler
	cortex  []byte
	node    []byte
	holder  string
	nonceN  int
	ticketF func(conn, holder string) knirvsigning.ResourceTicketRecord
}

func rtTicket(t *testing.T, conn, holder string) knirvsigning.ResourceTicketRecord {
	t.Helper()
	return rtTicketWith(t, conn, holder, nil)
}

// rtTicketWith signs the ticket the Oracle would return for a request of max_spend
// 1000 (the ticket's budget field holds base units), then lets mut change one field.
func rtTicketWith(t *testing.T, conn, holder string, mut func(*knirvsigning.ResourceTicket)) knirvsigning.ResourceTicketRecord {
	t.Helper()
	tk := knirvsigning.ResourceTicket{
		TicketID: "rt-test", Resource: RelayTicketResource, Action: "open", ConnectionID: conn,
		HolderPubKey: holder, Audience: RelayTicketAudience, MaxSpendNRN: 1000, MaxUses: 1, RootEpoch: 5,
	}
	if mut != nil {
		mut(&tk)
	}
	rec, err := knirvsigning.SignResourceTicket(rtKey(0x44), rtChain, knirvsigning.NewResourceTicket(tk, testNow, testNow.Add(5*time.Minute)))
	if err != nil {
		t.Fatalf("sign ticket: %v", err)
	}
	return rec
}

func newRT(t *testing.T) *rtEnvHarness {
	t.Helper()
	svc := newTestService(t, fakeVerifier{"G1": grant("g1", "cortex-a", "stem-1")}, nil)
	if _, err := svc.Bind(BindRequest{CortexID: "cortex-a", StemID: "stem-1", Grant: []byte("G1"), HoldID: "hold-1"}, testNow); err != nil {
		t.Fatalf("Bind: %v", err)
	}
	holder := hex.EncodeToString(rtPub(t, rtKey(0x22)))
	h := &rtEnvHarness{t: t, svc: svc, cortex: rtKey(0x31), node: rtKey(0x52), holder: holder}
	h.oracle = &relayFakeOracle{ticket: rtTicket(t, "conn-1", holder)}
	h.rebuild()
	return h
}

func (e *rtEnvHarness) rebuild() {
	e.t.Helper()
	node, err := knirvsigning.NewLocalSigner(e.node)
	if err != nil {
		e.t.Fatal(err)
	}
	h, err := NewRelayTicketHandler(RelayTicketConfig{
		ChainID: rtChain, Connections: e.svc, Cortexes: rtCortexes{"cortex-a": rtAddr(e.t, e.cortex)},
		Node: node, Oracle: e.oracle, Now: func() time.Time { return testNow },
	})
	if err != nil {
		e.t.Fatal(err)
	}
	e.h = h
}

// request signs a relay-ticket-request with the harness Cortex key. mut changes the
// payload and the envelope before signing.
func (e *rtEnvHarness) request(mut func(*RelayTicketRequest, *knirvsigning.MessageEnvelope), key []byte) knirvsigning.SignedMessage {
	e.t.Helper()
	e.nonceN++
	req := RelayTicketRequest{
		ConnectionID: "conn-1", StemID: "stem-1", HolderPubKey: e.holder, TargetPeerID: "dev-peer-1",
		Resource: RelayTicketResource, Audience: RelayTicketAudience, MaxSpend: "1000",
		IssuedAtUnix: testNow.Unix(), ExpiresAtUnix: testNow.Unix() + 120,
	}
	env := knirvsigning.MessageEnvelope{
		SchemaVersion: knirvsigning.MessageSchemaVersion, Domain: knirvsigning.CortexDomain, Purpose: PurposeRelayTicketRequest,
		ChainID: rtChain, Nonce: "rt:conn-1:" + strings.Repeat("a", 15) + string(rune('0'+e.nonceN%10)),
		IssuedAtUnix: req.IssuedAtUnix, ExpiresAtUnix: req.ExpiresAtUnix,
	}
	if mut != nil {
		mut(&req, &env)
	}
	payload, err := json.Marshal(req)
	if err != nil {
		e.t.Fatal(err)
	}
	env.Payload = payload
	if key == nil {
		key = e.cortex
	}
	m, err := knirvsigning.SignMessage(key, env)
	if err != nil {
		e.t.Fatalf("SignMessage: %v", err)
	}
	return m
}

func (e *rtEnvHarness) wantRefusal(name string, m knirvsigning.SignedMessage, status int, code string) {
	e.t.Helper()
	before := e.oracle.count()
	_, re := e.h.Issue(context.Background(), m)
	if re == nil {
		e.t.Fatalf("%s: a ticket was issued, want %d %s", name, status, code)
	}
	if re.Status != status || re.Code != code {
		e.t.Fatalf("%s: got %d %s (%s), want %d %s", name, re.Status, re.Code, re.Detail, status, code)
	}
	if e.oracle.count() != before {
		e.t.Fatalf("%s: the Oracle was called for a refused request", name)
	}
}

func TestRelayTicketIssuesAndAttestsBinding(t *testing.T) {
	e := newRT(t)
	m := e.request(nil, nil)
	rec, re := e.h.Issue(context.Background(), m)
	if re != nil {
		t.Fatalf("Issue: %v", re)
	}
	if rec.Ticket.ConnectionID != "conn-1" || rec.Ticket.HolderPubKey != e.holder {
		t.Fatalf("returned ticket is not the Oracle's ticket: %+v", rec.Ticket)
	}
	if e.oracle.count() != 1 {
		t.Fatalf("Oracle calls = %d, want 1", e.oracle.count())
	}
	// The payer message goes to the Oracle verbatim.
	if !bytes.Equal(e.oracle.payer.Envelope, m.Envelope) || !bytes.Equal(e.oracle.payer.Signature, m.Signature) {
		t.Fatal("the payer message was altered before it reached the Oracle")
	}
	// The attestation: node key, oracle domain, window <= 120 s, binds the payer envelope.
	a := e.oracle.attest
	env, err := knirvsigning.ParseMessageEnvelope(a.Envelope)
	if err != nil {
		t.Fatal(err)
	}
	if env.Domain != knirvsigning.OracleDomain || env.Purpose != PurposeSpendTicketAttest || env.ChainID != rtChain {
		t.Fatalf("attestation labels: %s/%s/%s", env.Domain, env.Purpose, env.ChainID)
	}
	if env.ExpiresAtUnix-env.IssuedAtUnix > int64(RelayAttestWindow/time.Second) || env.Nonce == "" {
		t.Fatalf("attestation window/nonce: %+v", env)
	}
	if err := knirvsigning.VerifyMessage(a, knirvsigning.OracleDomain, PurposeSpendTicketAttest, rtChain, env.Nonce, testNow); err != nil {
		t.Fatalf("attestation does not verify: %v", err)
	}
	if got, _ := knirvsigning.Address(a.PublicKey, knirvsigning.DefaultAddressPrefix); got != rtAddr(t, e.node) {
		t.Fatal("the attestation is not signed by the node key")
	}
	var att SpendTicketAttest
	if err := json.Unmarshal(env.Payload, &att); err != nil {
		t.Fatal(err)
	}
	sum := sha256Hex(m.Envelope)
	if att.PayerMessageSHA256 != sum || att.HoldID != "hold-1" || att.ConnectionID != "conn-1" || att.HolderPubKey != e.holder ||
		att.Resource != RelayTicketResource || att.Audience != RelayTicketAudience || att.MaxSpend != "1000" {
		t.Fatalf("attestation binding wrong: %+v (want sha %s)", att, sum)
	}
}

func TestRelayTicketNeedsConnection(t *testing.T) {
	e := newRT(t)
	e.wantRefusal("unknown connection", e.request(func(r *RelayTicketRequest, env *knirvsigning.MessageEnvelope) {
		r.ConnectionID = "conn-404"
		env.Nonce = "rt:conn-404:" + strings.Repeat("b", 16)
	}, nil), http.StatusNotFound, "no_connection")
	if err := e.svc.Disconnect("conn-1", testNow); err != nil {
		t.Fatal(err)
	}
	e.wantRefusal("disconnected connection", e.request(nil, nil), http.StatusNotFound, "no_connection")
}

type downStore struct{ Store }

func (downStore) Get(string) (Connection, bool, error) {
	return Connection{}, false, errors.New("disk gone")
}

func TestRelayTicketStoreDownRefuses(t *testing.T) {
	e := newRT(t)
	e.svc.store = downStore{e.svc.store}
	e.wantRefusal("store down", e.request(nil, nil), http.StatusServiceUnavailable, "store_unavailable")
}

func TestRelayTicketSignerMustBeConnectionCortex(t *testing.T) {
	e := newRT(t)
	e.wantRefusal("another key signs", e.request(nil, rtKey(0x77)), http.StatusForbidden, "wrong_signer")
	// A Cortex with no registered key is a refusal too.
	e.h.cfg.Cortexes = rtCortexes{}
	e.wantRefusal("no registered key", e.request(nil, nil), http.StatusForbidden, "cortex_unregistered")
}

func TestRelayTicketStemMustMatchConnection(t *testing.T) {
	e := newRT(t)
	e.wantRefusal("another stem", e.request(func(r *RelayTicketRequest, _ *knirvsigning.MessageEnvelope) { r.StemID = "stem-9" }, nil),
		http.StatusForbidden, "not_authorized")
}

func TestRelayTicketNeedsHold(t *testing.T) {
	e := newRT(t)
	// A Connection bound with no hold: the route never opens one.
	svc := newTestService(t, fakeVerifier{"G1": grant("g1", "cortex-a", "stem-1")}, nil)
	if _, err := svc.Bind(BindRequest{CortexID: "cortex-a", StemID: "stem-1", Grant: []byte("G1")}, testNow); err != nil {
		t.Fatalf("Bind: %v", err)
	}
	e.svc = svc
	e.rebuild()
	e.wantRefusal("no hold", e.request(nil, nil), http.StatusConflict, "no_hold")
}

func TestRelayTicketRefusesBadRequests(t *testing.T) {
	e := newRT(t)
	good := "rt:conn-1:" + strings.Repeat("c", 16)
	cases := []struct {
		name   string
		mut    func(*RelayTicketRequest, *knirvsigning.MessageEnvelope)
		status int
		code   string
	}{
		{"wrong resource", func(r *RelayTicketRequest, _ *knirvsigning.MessageEnvelope) { r.Resource = "knirv://gateway/other" }, 400, "bad_request"},
		{"wrong audience", func(r *RelayTicketRequest, _ *knirvsigning.MessageEnvelope) { r.Audience = "other" }, 400, "bad_request"},
		{"holder not hex", func(r *RelayTicketRequest, _ *knirvsigning.MessageEnvelope) { r.HolderPubKey = strings.Repeat("z", 66) }, 400, "bad_request"},
		{"holder uppercase", func(r *RelayTicketRequest, _ *knirvsigning.MessageEnvelope) {
			r.HolderPubKey = strings.ToUpper(e.holder)
		}, 400, "bad_request"},
		{"holder not a curve point", func(r *RelayTicketRequest, _ *knirvsigning.MessageEnvelope) {
			r.HolderPubKey = "02" + strings.Repeat("ff", 32)
		}, 400, "bad_request"},
		{"max_spend zero", func(r *RelayTicketRequest, _ *knirvsigning.MessageEnvelope) { r.MaxSpend = "0" }, 400, "bad_request"},
		{"max_spend above uint64", func(r *RelayTicketRequest, _ *knirvsigning.MessageEnvelope) { r.MaxSpend = "18446744073709551616" }, 400, "bad_request"},
		{"max_spend 20 digits above uint64", func(r *RelayTicketRequest, _ *knirvsigning.MessageEnvelope) { r.MaxSpend = "99999999999999999999" }, 400, "bad_request"},
		{"max_spend leading zero", func(r *RelayTicketRequest, _ *knirvsigning.MessageEnvelope) { r.MaxSpend = "007" }, 400, "bad_request"},
		{"max_spend sign", func(r *RelayTicketRequest, _ *knirvsigning.MessageEnvelope) { r.MaxSpend = "+5" }, 400, "bad_request"},
		{"max_spend too long", func(r *RelayTicketRequest, _ *knirvsigning.MessageEnvelope) { r.MaxSpend = strings.Repeat("9", 79) }, 400, "bad_request"},
		{"window mismatch", func(r *RelayTicketRequest, _ *knirvsigning.MessageEnvelope) { r.ExpiresAtUnix += 1 }, 400, "bad_request"},
		{"nonce not bound to the connection", func(_ *RelayTicketRequest, env *knirvsigning.MessageEnvelope) {
			env.Nonce = "rt:conn-2:" + strings.Repeat("c", 16)
		}, 400, "bad_request"},
		{"nonce tail too short", func(_ *RelayTicketRequest, env *knirvsigning.MessageEnvelope) { env.Nonce = "rt:conn-1:abc" }, 400, "bad_request"},
		{"window above 300 s", func(r *RelayTicketRequest, env *knirvsigning.MessageEnvelope) {
			r.ExpiresAtUnix = r.IssuedAtUnix + 301
			env.ExpiresAtUnix = r.ExpiresAtUnix
			env.Nonce = good
		}, 401, "bad_signature"},
		{"wrong purpose", func(_ *RelayTicketRequest, env *knirvsigning.MessageEnvelope) { env.Purpose = "record-write" }, 401, "bad_signature"},
		{"wrong domain", func(_ *RelayTicketRequest, env *knirvsigning.MessageEnvelope) { env.Domain = knirvsigning.OracleDomain }, 401, "bad_signature"},
		{"wrong chain", func(_ *RelayTicketRequest, env *knirvsigning.MessageEnvelope) { env.ChainID = "other-chain" }, 401, "bad_signature"},
	}
	for _, c := range cases {
		e.wantRefusal(c.name, e.request(c.mut, nil), c.status, c.code)
	}
}

// N3 (I1a V): the target peer is a signed, shape-checked field, never free text.
func TestRelayTicketTargetShapeRefused(t *testing.T) {
	e := newRT(t)
	for _, bad := range []string{"", "has space", "new\nline", strings.Repeat("x", 129), "a/b"} {
		bad := bad
		e.wantRefusal("target "+bad, e.request(func(r *RelayTicketRequest, _ *knirvsigning.MessageEnvelope) { r.TargetPeerID = bad }, nil),
			http.StatusBadRequest, "bad_request")
	}
}

func TestRelayTicketUnsignedFieldsAreRefused(t *testing.T) {
	e := newRT(t)
	// A payload with a field the request type does not know is refused (strict decode).
	m := e.request(func(_ *RelayTicketRequest, env *knirvsigning.MessageEnvelope) {}, nil)
	env, _ := knirvsigning.ParseMessageEnvelope(m.Envelope)
	var raw map[string]any
	_ = json.Unmarshal(env.Payload, &raw)
	raw["max_uses"] = 99
	payload, _ := json.Marshal(raw)
	signed, err := knirvsigning.SignMessage(e.cortex, knirvsigning.MessageEnvelope{
		SchemaVersion: knirvsigning.MessageSchemaVersion, Domain: knirvsigning.CortexDomain, Purpose: PurposeRelayTicketRequest,
		ChainID: rtChain, Nonce: env.Nonce, IssuedAtUnix: env.IssuedAtUnix, ExpiresAtUnix: env.ExpiresAtUnix, Payload: payload,
	})
	if err != nil {
		t.Fatal(err)
	}
	e.wantRefusal("unknown payload field", signed, http.StatusBadRequest, "bad_request")
}

func TestRelayTicketReplayRefused(t *testing.T) {
	e := newRT(t)
	m := e.request(nil, nil)
	if _, re := e.h.Issue(context.Background(), m); re != nil {
		t.Fatalf("first Issue: %v", re)
	}
	e.wantRefusal("replayed message", m, http.StatusConflict, "replay")
	if e.oracle.count() != 1 {
		t.Fatalf("the Oracle was called %d times for one message", e.oracle.count())
	}
}

// The nonce is consumed LAST: a refusal by the Oracle leaves it usable.
func TestRelayTicketNonceConsumedOnlyOnSuccess(t *testing.T) {
	e := newRT(t)
	e.oracle.failFor, e.oracle.err = 1, &OracleError{Status: http.StatusForbidden}
	m := e.request(nil, nil)
	if _, re := e.h.Issue(context.Background(), m); re == nil || re.Status != http.StatusForbidden {
		t.Fatalf("first Issue = %v, want the Oracle's refusal as 403", re)
	}
	if _, re := e.h.Issue(context.Background(), m); re != nil {
		t.Fatalf("the nonce was spent by a refused attempt: %v", re)
	}
}

func TestRelayTicketMapsOracleStatuses(t *testing.T) {
	for _, c := range []struct {
		err    error
		status int
		code   string
	}{
		{&OracleError{Status: 403}, 403, "oracle_refused"},
		{&OracleError{Status: 401}, 403, "oracle_refused"},
		{&OracleError{Status: 409}, 409, "oracle_conflict"},
		{&OracleError{Status: 404}, 409, "no_hold"},
		{&OracleError{Status: 503}, 503, "oracle_unavailable"},
		{errors.New("connection refused"), 503, "oracle_unavailable"},
	} {
		e := newRT(t)
		e.oracle.failFor, e.oracle.err = 1, c.err
		before := e.oracle.count()
		_, re := e.h.Issue(context.Background(), e.request(nil, nil))
		if re == nil || re.Status != c.status || re.Code != c.code {
			t.Fatalf("oracle error %v: got %v, want %d %s", c.err, re, c.status, c.code)
		}
		if e.oracle.count() != before+1 {
			t.Fatal("the Oracle was not called exactly once")
		}
	}
}

func TestRelayTicketDropsMismatchedOracleTicket(t *testing.T) {
	e := newRT(t)
	for name, tk := range map[string]knirvsigning.ResourceTicketRecord{
		"another connection":  rtTicket(t, "conn-OTHER", e.holder),
		"another holder":      rtTicket(t, "conn-1", hex.EncodeToString(rtPub(t, rtKey(0x23)))),
		"over-issued budget":  rtTicketWith(t, "conn-1", e.holder, func(k *knirvsigning.ResourceTicket) { k.MaxSpendNRN = 5000 }),
		"under-issued budget": rtTicketWith(t, "conn-1", e.holder, func(k *knirvsigning.ResourceTicket) { k.MaxSpendNRN = 1 }),
		"another cortex":      rtTicketWith(t, "conn-1", e.holder, func(k *knirvsigning.ResourceTicket) { k.CortexID = "cortex-b" }),
		"wrong resource":      rtTicketWith(t, "conn-1", e.holder, func(k *knirvsigning.ResourceTicket) { k.Resource = "knirv://gateway/other" }),
	} {
		e.oracle.ticket = tk
		_, re := e.h.Issue(context.Background(), e.request(nil, nil))
		if re == nil || re.Code != "oracle_bad_ticket" {
			t.Fatalf("%s: a ticket that does not match the request was returned: %v", name, re)
		}
	}
	// A window that already passed is dropped too (the clock is the handler's).
	e.h.cfg.Now = func() time.Time { return testNow.Add(10 * time.Minute) }
	e.oracle.ticket = rtTicket(t, "conn-1", e.holder)
	m := e.request(func(r *RelayTicketRequest, env *knirvsigning.MessageEnvelope) {
		r.IssuedAtUnix, r.ExpiresAtUnix = testNow.Add(10*time.Minute).Unix(), testNow.Add(10*time.Minute).Unix()+120
		env.IssuedAtUnix, env.ExpiresAtUnix = r.IssuedAtUnix, r.ExpiresAtUnix
	}, nil)
	if _, re := e.h.Issue(context.Background(), m); re == nil || re.Code != "oracle_bad_ticket" {
		t.Fatalf("an expired ticket was returned: %v", re)
	}
	// The nonces of the dropped tickets are not spent: a good ticket now issues.
	e.h.cfg.Now = func() time.Time { return testNow }
	e.oracle.ticket = rtTicket(t, "conn-1", e.holder)
	if _, re := e.h.Issue(context.Background(), e.request(nil, nil)); re != nil {
		t.Fatalf("a fresh request after dropped tickets: %v", re)
	}
}

// I1b never opens a hold: the only Oracle path it uses is the signed ticket route,
// whatever the request count, and it sends no internal token or Authorization header.
func TestRelayTicketReusesConnectionHold(t *testing.T) {
	var mu sync.Mutex
	var paths []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		paths = append(paths, r.Method+" "+r.URL.Path)
		mu.Unlock()
		_ = json.NewEncoder(w).Encode(rtTicket(t, "conn-1", hex.EncodeToString(rtPub(t, rtKey(0x22)))))
	}))
	defer srv.Close()
	e := newRT(t)
	e.h.cfg.Oracle = &HTTPOracleClient{BaseURL: srv.URL}
	for i := 0; i < 3; i++ {
		if _, re := e.h.Issue(context.Background(), e.request(nil, nil)); re != nil {
			t.Fatalf("Issue %d: %v", i, re)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if len(paths) != 3 {
		t.Fatalf("Oracle requests = %v", paths)
	}
	for _, p := range paths {
		if p != "POST /oracle/v3/spend/ticket/signed" {
			t.Fatalf("I1b used an Oracle path other than the signed ticket route: %s (it must never open a hold)", p)
		}
	}
}

func TestRelayTicketNeverSendsInternalToken(t *testing.T) {
	for _, set := range []bool{true, false} {
		if set {
			t.Setenv("KNIRV_INTERNAL_TOKEN", "must-not-be-sent")
			t.Setenv("KNIRV_INTERNAL_SERVICE_TOKEN", "must-not-be-sent")
		}
		var got http.Header
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			got = r.Header.Clone()
			_ = json.NewEncoder(w).Encode(rtTicket(t, "conn-1", hex.EncodeToString(rtPub(t, rtKey(0x22)))))
		}))
		e := newRT(t)
		e.h.cfg.Oracle = &HTTPOracleClient{BaseURL: srv.URL}
		if _, re := e.h.Issue(context.Background(), e.request(nil, nil)); re != nil {
			srv.Close()
			t.Fatalf("Issue: %v", re)
		}
		srv.Close()
		for k := range got {
			lk := strings.ToLower(k)
			if strings.Contains(lk, "internal") || lk == "authorization" || strings.Contains(lk, "token") {
				t.Fatalf("a credential header was sent to the Oracle: %s (env token set=%v)", k, set)
			}
		}
	}
}

func TestHTTPOracleClientPostsBothMessages(t *testing.T) {
	var body struct {
		PayerMessage *knirvsigning.SignedMessage `json:"payer_message"`
		Attestation  *knirvsigning.SignedMessage `json:"attestation"`
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&body)
		http.Error(w, "nope", http.StatusConflict)
	}))
	defer srv.Close()
	c := &HTTPOracleClient{BaseURL: srv.URL + "/"}
	_, err := c.IssueSigned(context.Background(), knirvsigning.SignedMessage{Envelope: []byte("p")}, knirvsigning.SignedMessage{Envelope: []byte("a")})
	var oe *OracleError
	if !errors.As(err, &oe) || oe.Status != http.StatusConflict {
		t.Fatalf("want OracleError 409, got %v", err)
	}
	if body.PayerMessage == nil || body.Attestation == nil || string(body.PayerMessage.Envelope) != "p" || string(body.Attestation.Envelope) != "a" {
		t.Fatalf("the Oracle body lacks payer_message or attestation: %+v", body)
	}
}

func TestRelayTicketHTTPHandlerShape(t *testing.T) {
	e := newRT(t)
	post := func(body string) *httptest.ResponseRecorder {
		rr := httptest.NewRecorder()
		e.h.ServeHTTP(rr, httptest.NewRequest(http.MethodPost, "/cortex/relay/ticket", strings.NewReader(body)))
		return rr
	}
	if rr := httptest.NewRecorder(); true {
		e.h.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/cortex/relay/ticket", nil))
		if rr.Code != http.StatusMethodNotAllowed {
			t.Fatalf("GET = %d, want 405", rr.Code)
		}
	}
	for name, body := range map[string]string{"empty": ``, "unknown field": `{"payer_message":{},"x":1}`, "missing message": `{}`, "trailing": `{"payer_message":{}} {}`} {
		if rr := post(body); rr.Code != http.StatusBadRequest {
			t.Fatalf("%s: %d, want 400", name, rr.Code)
		}
	}
	if rr := post(strings.Repeat("x", relayTicketMaxBody+10)); rr.Code != http.StatusBadRequest {
		t.Fatalf("an oversized body: %d, want 400", rr.Code)
	}
	m, _ := json.Marshal(map[string]any{"payer_message": e.request(nil, nil)})
	rr := post(string(m))
	if rr.Code != http.StatusOK {
		t.Fatalf("valid request: %d %s", rr.Code, rr.Body.String())
	}
	// The reply is the ticket record and nothing else: no hold id, no messages.
	var keys map[string]json.RawMessage
	if err := json.Unmarshal(rr.Body.Bytes(), &keys); err != nil {
		t.Fatal(err)
	}
	if _, ok := keys["ticket"]; !ok || len(keys) != 2 {
		t.Fatalf("the reply is not a ticket record (ticket + signed): %v", keysOf(keys))
	}
	if strings.Contains(rr.Body.String(), "hold-1") || strings.Contains(rr.Body.String(), "payer_message") {
		t.Fatal("the reply leaks the hold id or the request")
	}
	// An error reply is only a code.
	rr = post(string(m)) // same message again
	if rr.Code != http.StatusConflict || strings.TrimSpace(rr.Body.String()) != `{"error":"replay"}` {
		t.Fatalf("replay reply: %d %q", rr.Code, rr.Body.String())
	}
}

func TestNewRelayTicketHandlerFailsClosed(t *testing.T) {
	e := newRT(t)
	node, _ := knirvsigning.NewLocalSigner(e.node)
	full := RelayTicketConfig{ChainID: rtChain, Connections: e.svc, Cortexes: rtCortexes{}, Node: node, Oracle: e.oracle}
	for name, mut := range map[string]func(*RelayTicketConfig){
		"no chain": func(c *RelayTicketConfig) { c.ChainID = "" }, "no connections": func(c *RelayTicketConfig) { c.Connections = nil },
		"no cortex keys": func(c *RelayTicketConfig) { c.Cortexes = nil }, "no node signer": func(c *RelayTicketConfig) { c.Node = nil },
		"no oracle": func(c *RelayTicketConfig) { c.Oracle = nil },
	} {
		c := full
		mut(&c)
		if _, err := NewRelayTicketHandler(c); err == nil {
			t.Fatalf("%s: an incomplete configuration was accepted", name)
		}
	}
	if _, err := NewRelayTicketHandler(full); err != nil {
		t.Fatalf("a complete configuration was refused: %v", err)
	}
}

// The labels and limits equal the Oracle's (token/relay_ticket_signed.go).
func TestRelayTicketLabelsMatchOracle(t *testing.T) {
	if PurposeRelayTicketRequest != "relay-ticket-request" || PurposeSpendTicketAttest != "spend-ticket-attest" ||
		RelayTicketResource != "knirv://gateway/tunnel/relay" || RelayTicketAudience != "gateway" ||
		RelayRequestMaxWindow != 300*time.Second || RelayAttestWindow != 120*time.Second {
		t.Fatal("relay ticket constants drifted from the Oracle's")
	}
	b, _ := json.Marshal(RelayTicketRequest{})
	for _, k := range []string{"connection_id", "stem_id", "holder_pubkey", "target_peer_id", "resource", "audience", "max_spend", "issued_at_unix", "expires_at_unix"} {
		if !strings.Contains(string(b), `"`+k+`"`) {
			t.Fatalf("request field %s missing from the wire form %s", k, b)
		}
	}
	a, _ := json.Marshal(SpendTicketAttest{})
	for _, k := range []string{"payer_message_sha256", "hold_id", "connection_id", "holder_pubkey", "resource", "audience", "max_spend"} {
		if !strings.Contains(string(a), `"`+k+`"`) {
			t.Fatalf("attest field %s missing from %s", k, a)
		}
	}
}

func keysOf(m map[string]json.RawMessage) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	return out
}

func sha256Hex(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

// R2 (I1b V): the Oracle is not trusted to answer. The default client has a bounded
// timeout and does not follow redirects; a hung Oracle gives oracle_unavailable.
func TestHTTPOracleClientTimesOut(t *testing.T) {
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	defer srv.Close()
	defer close(release)
	e := newRT(t)
	e.h.cfg.Oracle = &HTTPOracleClient{BaseURL: srv.URL, HTTP: NewOracleHTTPClient(300 * time.Millisecond)}
	done := make(chan *RelayTicketError, 1)
	go func() {
		_, re := e.h.Issue(context.Background(), e.request(nil, nil))
		done <- re
	}()
	select {
	case re := <-done:
		if re == nil || re.Status != http.StatusServiceUnavailable || re.Code != "oracle_unavailable" {
			t.Fatalf("a hung Oracle gave %v, want 503 oracle_unavailable", re)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the Oracle client did not time out")
	}
}

func TestHTTPOracleClientDefaultIsBoundedAndNoRedirect(t *testing.T) {
	if defaultOracleClient.Timeout != DefaultOracleTimeout || DefaultOracleTimeout <= 0 {
		t.Fatalf("the default Oracle client has timeout %s, want %s", defaultOracleClient.Timeout, DefaultOracleTimeout)
	}
	var hits int
	var mu sync.Mutex
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		hits++
		mu.Unlock()
	}))
	defer target.Close()
	redirector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL+"/elsewhere", http.StatusTemporaryRedirect)
	}))
	defer redirector.Close()
	c := &HTTPOracleClient{BaseURL: redirector.URL} // nil HTTP: the default client
	_, err := c.IssueSigned(context.Background(), knirvsigning.SignedMessage{Envelope: []byte("p")}, knirvsigning.SignedMessage{Envelope: []byte("a")})
	var oe *OracleError
	if !errors.As(err, &oe) || oe.Status != http.StatusTemporaryRedirect {
		t.Fatalf("a redirect must surface as an OracleError 307, got %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if hits != 0 {
		t.Fatalf("the redirect was followed (%d hit(s) on the target)", hits)
	}
}
