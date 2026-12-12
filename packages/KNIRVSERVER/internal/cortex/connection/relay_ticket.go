package connection

// T-232 I1b: the KNIRVSERVER relay-ticket route logic (design v3.4-1, owner
// OQ-37 / OQ-47 B, SUP 16:28: the signer is the controller-signed request).
//
//	POST /cortex/relay/ticket  {"payer_message": <SDK SignedMessage>}
//
// The Cortex (its controller) signs a relay-ticket-request (domain knirv.cortex).
// KS checks it against the Connection table, then signs a spend-ticket-attest with
// its NODE key and sends both to the Oracle's public route
// /oracle/v3/spend/ticket/signed (I1a). The Oracle verifies both, checks that the
// payer owns the hold and that the attester is the root or an enrolled boot node,
// and signs the ticket. KS returns only that ticket.
//
// This file is the handler logic and its ports; it is NOT mounted (no route table
// in this package, like the records store): the wiring card mounts it next to the
// Connection routes. It reads no environment, no file and no internal service
// token, and it never opens a spend hold: the hold is the Connection's own (opened
// when T-231 bound it).

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	knirvsigning "github.com/guiperry/knirv-sdk-go/signing"
)

// Labels and limits of the relay ticket request. They equal the Oracle's
// (KNIRVORACLE token/relay_ticket_signed.go) and are pinned by a test.
const (
	PurposeRelayTicketRequest = "relay-ticket-request"
	PurposeSpendTicketAttest  = "spend-ticket-attest"
	RelayTicketResource       = "knirv://gateway/tunnel/relay"
	RelayTicketAudience       = "gateway"

	// RelayRequestMaxWindow caps the payer message's lifetime.
	RelayRequestMaxWindow = 300 * time.Second
	// RelayAttestWindow is the lifetime of the node attestation KS signs.
	RelayAttestWindow = 120 * time.Second

	relayTicketMaxBody = 64 << 10
	relayOracleMaxBody = 64 << 10
)

var (
	// ErrCortexUnknown: the Cortex has no registered key (a refusal, not an outage).
	ErrCortexUnknown = errors.New("relay ticket: the Cortex has no registered address")
	// ErrRelayNonceUsed: the request nonce was already spent.
	ErrRelayNonceUsed = errors.New("relay ticket: request nonce already used")
)

// RelayConnections is the part of *Service the route reads. *Service satisfies it.
type RelayConnections interface {
	Lookup(connectionID string) (Connection, bool, error)
	Authorize(connectionID, stemID string, now time.Time) error
}

// CortexAddressSource returns the knirv address of the key a Cortex signs with,
// taken from the registry by id, never from the request. ErrCortexUnknown means
// "not registered"; any other error is an outage.
type CortexAddressSource interface {
	CortexAddress(cortexID string) (string, error)
}

// RelayNonceStore remembers spent request nonces. Seen is read-only; Consume is the
// last step of an issue and fails with ErrRelayNonceUsed on a second use.
type RelayNonceStore interface {
	Seen(key string, now time.Time) (bool, error)
	Consume(key string, until, now time.Time) error
}

// OracleTicketIssuer sends the two signed messages to the Oracle and returns the
// root-signed ticket.
type OracleTicketIssuer interface {
	IssueSigned(ctx context.Context, payer, attest knirvsigning.SignedMessage) (knirvsigning.ResourceTicketRecord, error)
}

// OracleError is a non-200 answer of the Oracle (Msg is not echoed to clients).
type OracleError struct {
	Status int
	Msg    string
}

func (e *OracleError) Error() string { return fmt.Sprintf("oracle answered %d", e.Status) }

// RelayTicketRequest is the payload of the payer's signed request. The JSON names
// are the Oracle's (RelayTicketRequest there).
type RelayTicketRequest struct {
	ConnectionID  string `json:"connection_id"`
	StemID        string `json:"stem_id"`
	HolderPubKey  string `json:"holder_pubkey"`
	TargetPeerID  string `json:"target_peer_id"`
	Resource      string `json:"resource"`
	Audience      string `json:"audience"`
	MaxSpend      string `json:"max_spend"`
	IssuedAtUnix  int64  `json:"issued_at_unix"`
	ExpiresAtUnix int64  `json:"expires_at_unix"`
}

// SpendTicketAttest is the payload of the node attestation (the Oracle's type).
type SpendTicketAttest struct {
	PayerMessageSHA256 string `json:"payer_message_sha256"`
	HoldID             string `json:"hold_id"`
	ConnectionID       string `json:"connection_id"`
	HolderPubKey       string `json:"holder_pubkey"`
	Resource           string `json:"resource"`
	Audience           string `json:"audience"`
	MaxSpend           string `json:"max_spend"`
}

// RelayTicketError carries an HTTP status and a short code. Detail is for logs only.
type RelayTicketError struct {
	Status int
	Code   string
	Detail string
}

func (e *RelayTicketError) Error() string { return e.Code + ": " + e.Detail }

func refuse(status int, code, format string, args ...any) *RelayTicketError {
	return &RelayTicketError{Status: status, Code: code, Detail: fmt.Sprintf(format, args...)}
}

// RelayTicketConfig wires the handler. Every field except Now and Nonces is required.
type RelayTicketConfig struct {
	ChainID     string
	Connections RelayConnections
	Cortexes    CortexAddressSource
	Node        knirvsigning.RemoteSigner // this node's key: the attester (OQ-47 B)
	Oracle      OracleTicketIssuer
	Nonces      RelayNonceStore // nil = an in-memory store
	Now         func() time.Time
}

// RelayTicketHandler issues relay tickets. Build it with NewRelayTicketHandler.
type RelayTicketHandler struct {
	cfg RelayTicketConfig
}

// NewRelayTicketHandler refuses an incomplete configuration (fail closed).
func NewRelayTicketHandler(cfg RelayTicketConfig) (*RelayTicketHandler, error) {
	switch {
	case cfg.ChainID == "":
		return nil, errors.New("relay ticket: chain id required")
	case cfg.Connections == nil:
		return nil, errors.New("relay ticket: connections required")
	case cfg.Cortexes == nil:
		return nil, errors.New("relay ticket: Cortex address source required")
	case cfg.Node == nil:
		return nil, errors.New("relay ticket: node signer required")
	case cfg.Oracle == nil:
		return nil, errors.New("relay ticket: oracle client required")
	}
	if cfg.Nonces == nil {
		cfg.Nonces = NewMemoryRelayNonceStore()
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	return &RelayTicketHandler{cfg: cfg}, nil
}

var (
	reTarget  = regexp.MustCompile(`^[A-Za-z0-9._:-]{1,128}$`)
	reAmount  = regexp.MustCompile(`^[1-9][0-9]{0,19}$`)
	reNonceTl = regexp.MustCompile(`^[0-9a-f]{16,64}$`)
	reHolder  = regexp.MustCompile(`^0[23][0-9a-f]{64}$`)
)

func strictDecode(raw []byte, v any) error {
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return err
	}
	if dec.More() {
		return errors.New("trailing data")
	}
	return nil
}

// Issue runs the checks of design v3.4-1 in order, failing closed, and returns the
// ticket or a *RelayTicketError.
func (h *RelayTicketHandler) Issue(ctx context.Context, payer knirvsigning.SignedMessage) (knirvsigning.ResourceTicketRecord, *RelayTicketError) {
	var none knirvsigning.ResourceTicketRecord
	now := h.cfg.Now()

	// 1. the payer message: SDK envelope, signature, exact payload bytes, window.
	env, err := knirvsigning.ParseMessageEnvelope(payer.Envelope)
	if err != nil {
		return none, refuse(http.StatusUnauthorized, "bad_signature", "envelope: %v", err)
	}
	if env.Domain != knirvsigning.CortexDomain || env.Purpose != PurposeRelayTicketRequest || env.Nonce == "" {
		return none, refuse(http.StatusUnauthorized, "bad_signature", "domain/purpose/nonce")
	}
	if env.ExpiresAtUnix <= env.IssuedAtUnix || time.Duration(env.ExpiresAtUnix-env.IssuedAtUnix)*time.Second > RelayRequestMaxWindow {
		return none, refuse(http.StatusUnauthorized, "bad_signature", "window above %s", RelayRequestMaxWindow)
	}
	if err := knirvsigning.VerifyMessage(payer, knirvsigning.CortexDomain, PurposeRelayTicketRequest, h.cfg.ChainID, env.Nonce, now); err != nil {
		return none, refuse(http.StatusUnauthorized, "bad_signature", "verify: %v", err)
	}
	if err := knirvsigning.VerifyMessagePayload(payer, knirvsigning.CortexDomain, PurposeRelayTicketRequest, h.cfg.ChainID, env.Payload, now); err != nil {
		return none, refuse(http.StatusUnauthorized, "bad_signature", "payload: %v", err)
	}
	signerAddr, err := knirvsigning.Address(payer.PublicKey, knirvsigning.DefaultAddressPrefix)
	if err != nil {
		return none, refuse(http.StatusUnauthorized, "bad_signature", "signer key: %v", err)
	}

	var req RelayTicketRequest
	if err := strictDecode(env.Payload, &req); err != nil {
		return none, refuse(http.StatusBadRequest, "bad_request", "payload: %v", err)
	}
	if e := h.checkRequest(req, env); e != nil {
		return none, e
	}

	// 2. replay: read-only here, consumed last.
	nonceKey := PurposeRelayTicketRequest + "|" + signerAddr + "|" + env.Nonce
	used, err := h.cfg.Nonces.Seen(nonceKey, now)
	if err != nil {
		return none, refuse(http.StatusServiceUnavailable, "nonce_store_unavailable", "%v", err)
	}
	if used {
		return none, refuse(http.StatusConflict, "replay", "nonce already used")
	}

	// 3. the Connection: found and active; a store error is an outage, not a 404.
	conn, found, err := h.cfg.Connections.Lookup(req.ConnectionID)
	if err != nil {
		return none, refuse(http.StatusServiceUnavailable, "store_unavailable", "%v", err)
	}
	if !found || conn.Status != StatusActive {
		return none, refuse(http.StatusNotFound, "no_connection", "connection unknown or not active")
	}

	// 4. the signer is the Connection's Cortex key, taken from the registry by id.
	want, err := h.cfg.Cortexes.CortexAddress(conn.CortexID)
	if errors.Is(err, ErrCortexUnknown) {
		return none, refuse(http.StatusForbidden, "cortex_unregistered", "no key for the Cortex")
	}
	if err != nil || want == "" {
		return none, refuse(http.StatusServiceUnavailable, "cortex_keys_unavailable", "%v", err)
	}
	if signerAddr != want {
		return none, refuse(http.StatusForbidden, "wrong_signer", "the signer is not the Connection's Cortex")
	}

	// 5. the Stem is the Connection's Stem and its grant is live.
	if err := h.cfg.Connections.Authorize(req.ConnectionID, req.StemID, now); err != nil {
		if errors.Is(err, ErrStore) || errors.Is(err, ErrCorruptStore) {
			return none, refuse(http.StatusServiceUnavailable, "store_unavailable", "%v", err)
		}
		return none, refuse(http.StatusForbidden, "not_authorized", "%v", err)
	}

	// 6. the Connection's hold. I1b never opens one; the Oracle checks it is open.
	if conn.HoldID == "" {
		return none, refuse(http.StatusConflict, "no_hold", "the Connection has no spend hold")
	}

	// 7. the node attestation, signed by this node's key.
	digest := sha256.Sum256(payer.Envelope)
	attestPayload, err := json.Marshal(SpendTicketAttest{
		PayerMessageSHA256: hex.EncodeToString(digest[:]),
		HoldID:             conn.HoldID,
		ConnectionID:       req.ConnectionID,
		HolderPubKey:       req.HolderPubKey,
		Resource:           req.Resource,
		Audience:           req.Audience,
		MaxSpend:           req.MaxSpend,
	})
	if err != nil {
		return none, refuse(http.StatusInternalServerError, "internal", "attest payload: %v", err)
	}
	var nb [16]byte
	if _, err := io.ReadFull(rand.Reader, nb[:]); err != nil {
		return none, refuse(http.StatusServiceUnavailable, "node_signer_unavailable", "nonce: %v", err)
	}
	attest, err := h.cfg.Node.SignMessage(ctx, knirvsigning.MessageEnvelope{
		SchemaVersion: knirvsigning.MessageSchemaVersion,
		Domain:        knirvsigning.OracleDomain,
		Purpose:       PurposeSpendTicketAttest,
		ChainID:       h.cfg.ChainID,
		Nonce:         hex.EncodeToString(nb[:]),
		IssuedAtUnix:  now.Unix(),
		ExpiresAtUnix: now.Add(RelayAttestWindow).Unix(),
		Payload:       attestPayload,
	})
	if err != nil {
		return none, refuse(http.StatusServiceUnavailable, "node_signer_unavailable", "%v", err)
	}

	// 8. the Oracle signs the ticket. Its answer is checked before it is returned.
	rec, err := h.cfg.Oracle.IssueSigned(ctx, payer, attest)
	if err != nil {
		var oe *OracleError
		if errors.As(err, &oe) {
			switch {
			case oe.Status == http.StatusForbidden || oe.Status == http.StatusUnauthorized:
				return none, refuse(http.StatusForbidden, "oracle_refused", "oracle %d", oe.Status)
			case oe.Status == http.StatusConflict:
				return none, refuse(http.StatusConflict, "oracle_conflict", "oracle %d", oe.Status)
			case oe.Status == http.StatusNotFound:
				return none, refuse(http.StatusConflict, "no_hold", "oracle %d", oe.Status)
			}
		}
		return none, refuse(http.StatusServiceUnavailable, "oracle_unavailable", "%v", err)
	}
	// The Oracle's answer is checked before it is released (I1b V N1): the same
	// Connection, holder and scope, a spend budget equal to the one asked for (the
	// ticket field holds base units), a Cortex that is the Connection's when the
	// Oracle names one, and a window that has not already passed.
	t := rec.Ticket
	asked, _ := strconv.ParseUint(req.MaxSpend, 10, 64)
	if t.ConnectionID != req.ConnectionID || t.HolderPubKey != req.HolderPubKey || t.Resource != RelayTicketResource || t.Audience != RelayTicketAudience ||
		t.MaxSpendNRN != asked || (t.CortexID != "" && t.CortexID != conn.CortexID) || t.ExpiresAtUnix <= now.Unix() {
		return none, refuse(http.StatusBadGateway, "oracle_bad_ticket", "the ticket does not match the request")
	}

	// 9. the nonce is consumed last. If that fails the ticket is dropped.
	if err := h.cfg.Nonces.Consume(nonceKey, time.Unix(env.ExpiresAtUnix, 0), now); err != nil {
		if errors.Is(err, ErrRelayNonceUsed) {
			return none, refuse(http.StatusConflict, "replay", "nonce already used")
		}
		return none, refuse(http.StatusServiceUnavailable, "nonce_store_unavailable", "%v", err)
	}
	return rec, nil
}

// checkRequest validates the decoded payload. Every field is either checked or
// bound to something signed: nothing is decoded and then ignored (I1a V N3).
func (h *RelayTicketHandler) checkRequest(req RelayTicketRequest, env knirvsigning.ParsedMessageEnvelope) *RelayTicketError {
	bad := func(why string) *RelayTicketError { return refuse(http.StatusBadRequest, "bad_request", "%s", why) }
	switch {
	case req.ConnectionID == "" || len(req.ConnectionID) > 256:
		return bad("connection_id")
	case req.StemID == "" || len(req.StemID) > 256:
		return bad("stem_id")
	case !reHolder.MatchString(req.HolderPubKey):
		return bad("holder_pubkey")
	case !reTarget.MatchString(req.TargetPeerID):
		return bad("target_peer_id")
	case req.Resource != RelayTicketResource || req.Audience != RelayTicketAudience:
		return bad("resource or audience is not the relay scope")
	case !reAmount.MatchString(req.MaxSpend):
		return bad("max_spend must be a positive decimal of at most 20 digits")
	case req.IssuedAtUnix != env.IssuedAtUnix || req.ExpiresAtUnix != env.ExpiresAtUnix:
		return bad("issued_at_unix/expires_at_unix differ from the signed window")
	}
	// The ticket's spend field is a uint64 and the gateway and the Oracle both refuse
	// a zero budget, so a request that could never be served is refused here, before
	// it costs a node attestation and an Oracle call (I1b V R1).
	if v, err := strconv.ParseUint(req.MaxSpend, 10, 64); err != nil || v == 0 {
		return bad("max_spend does not fit the ticket's uint64 budget or is zero")
	}
	if b, err := hex.DecodeString(req.HolderPubKey); err != nil {
		return bad("holder_pubkey")
	} else if _, err := knirvsigning.Address(b, knirvsigning.DefaultAddressPrefix); err != nil {
		return bad("holder_pubkey is not a curve point")
	}
	prefix := "rt:" + req.ConnectionID + ":"
	if !strings.HasPrefix(env.Nonce, prefix) || !reNonceTl.MatchString(strings.TrimPrefix(env.Nonce, prefix)) {
		return bad("nonce is not rt:<connection_id>:<16-64 hex>")
	}
	return nil
}

// ServeHTTP is POST /cortex/relay/ticket. The reply is the ticket record and
// nothing else; an error reply is {"error": code}.
func (h *RelayTicketHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeRelayError(w, refuse(http.StatusMethodNotAllowed, "method_not_allowed", "POST only"))
		return
	}
	var body struct {
		PayerMessage *knirvsigning.SignedMessage `json:"payer_message"`
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, relayTicketMaxBody))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&body); err != nil || dec.More() || body.PayerMessage == nil {
		writeRelayError(w, refuse(http.StatusBadRequest, "bad_request", "body"))
		return
	}
	rec, e := h.Issue(r.Context(), *body.PayerMessage)
	if e != nil {
		writeRelayError(w, e)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(rec)
}

func writeRelayError(w http.ResponseWriter, e *RelayTicketError) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(e.Status)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": e.Code})
}

// MemoryRelayNonceStore is the default RelayNonceStore. It is per process: the
// Oracle's durable nonce record (I1a) is the authority across restarts.
type MemoryRelayNonceStore struct {
	mu   sync.Mutex
	used map[string]int64 // key -> unix time after which it may be forgotten
}

// NewMemoryRelayNonceStore returns an empty store.
func NewMemoryRelayNonceStore() *MemoryRelayNonceStore {
	return &MemoryRelayNonceStore{used: map[string]int64{}}
}

func (m *MemoryRelayNonceStore) prune(now time.Time) {
	for k, until := range m.used {
		if until < now.Unix() {
			delete(m.used, k)
		}
	}
}

// Seen reports whether key was consumed and is still remembered.
func (m *MemoryRelayNonceStore) Seen(key string, now time.Time) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.prune(now)
	_, ok := m.used[key]
	return ok, nil
}

// Consume records key until the given time, or fails with ErrRelayNonceUsed.
func (m *MemoryRelayNonceStore) Consume(key string, until, now time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.prune(now)
	if _, ok := m.used[key]; ok {
		return ErrRelayNonceUsed
	}
	m.used[key] = until.Unix()
	return nil
}
