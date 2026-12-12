package tunnel

import (
	"bytes"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/guiperry/knirv-sdk-go/signing"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"
)

// Q509 Unit A: resource ticket admission on the public relay path (W1-W2).
// The gate is installed per test through SetResourceTicketGate; nothing here mounts
// anything or touches server.go.

const (
	raRefused = "ERROR: Resource ticket refused."
	raTarget  = "dev-ra"
)

var raNonce atomic.Int64

// raRootPriv is the secp256k1 root key the test gate trusts (synthetic).
func raRootPriv() []byte { return rgtKey(0x44) }

// raAdm is the scope the rgt* fixture tickets cover (rgtRecordFor).
var raAdm = RelayAdmission{Resource: "knirv://cortex/c1/stem/s1", Action: "invoke", Audience: "gateway"}

func raNewGate(t *testing.T, tm *TunnelManager) *ResourceTicketGate {
	t.Helper()
	g, err := NewResourceTicketGate(rgtChain, [][]byte{rgtRootPub(t, raRootPriv())}, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := tm.SetResourceTicketGate(g, raAdm); err != nil {
		t.Fatal(err)
	}
	return g
}

// raLine builds the first line: a valid legacy gateway challenge ticket (unique nonce)
// plus the given resource auth (nil = none).
func raLine(t *testing.T, target string, legacyPriv ed25519.PrivateKey, auth *RelayResourceAuth) []byte {
	t.Helper()
	tk := GatewayChallengeTicket{
		Nonce:        fmt.Sprintf("ra-n-%d", raNonce.Add(1)),
		TargetPeerID: target,
		Issuer:       "root",
		IssuedAt:     time.Now().Unix(),
		ExpiresAt:    time.Now().Add(2 * time.Minute).Unix(),
	}
	tk.Sign(legacyPriv)
	b, err := json.Marshal(RelayMessage{TargetPeerID: target, GatewayChallengeTicket: tk, ResourceAuth: auth})
	if err != nil {
		t.Fatal(err)
	}
	return append(b, '\n')
}

func raValid(t *testing.T, id string) *RelayResourceAuth {
	t.Helper()
	return &RelayResourceAuth{Ticket: rgtRecordFor(t, raRootPriv(), time.Now(), id, rgtConn), ConnectionID: rgtConn}
}

// raBase is the ticket body rgtRecordFor signs, for the cases that change one field.
func raBase(id string) signing.ResourceTicket {
	return signing.ResourceTicket{
		TicketID: id, Resource: raAdm.Resource, Action: raAdm.Action, ConnectionID: rgtConn,
		Audience: raAdm.Audience, MaxUses: 1, MaxSpendNRN: 1000, RootEpoch: 5,
	}
}

func raSend(t *testing.T, addr string, line []byte) string {
	t.Helper()
	c, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if _, err := c.Write(line); err != nil {
		t.Fatal(err)
	}
	_ = c.SetReadDeadline(time.Now().Add(5 * time.Second))
	b, _ := io.ReadAll(c) // a refusal writes a line; an admitted-but-failed relay just closes
	return string(b)
}

// raSendStrict sends the first line followed by payload on a relay that has a
// REGISTERED dev (newRelayHarness: the dev echoes whatever it is relayed) and
// returns everything the external client reads until the relay closes it. It fails
// if the relay does not close within the deadline (a refused connection must be
// closed, not left open).
func raSendStrict(t *testing.T, addr string, line, payload []byte) string {
	t.Helper()
	c, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if _, err := c.Write(append(append([]byte(nil), line...), payload...)); err != nil {
		t.Fatal(err)
	}
	_ = c.SetReadDeadline(time.Now().Add(5 * time.Second))
	b, err := io.ReadAll(c)
	if err != nil {
		t.Fatalf("the relay did not close a refused connection: %v (read %q)", err, b)
	}
	return string(b)
}

// raPayload is sent right after the first line on every refusal-with-dev case.
var raPayload = bytes.Repeat([]byte("never-relayed-"), 64)

// raWantRefusedNotRelayed is the "a refusal NEVER forwards" assertion (Q509 V
// required fix 1). With a registered, echoing dev the ONLY bytes the client may
// read are the refusal line: any echoed payload means the connection was relayed.
// Mutant it kills: delete the `return` after the refusal write in relay.go (or
// move the admission after Relay): the refusal line is still written, but with a
// registered dev the payload would then come back and a pending relay would exist.
func raWantRefusedNotRelayed(t *testing.T, tm *TunnelManager, g *ResourceTicketGate, name, got string) {
	t.Helper()
	if got != raRefused+"\n" {
		t.Fatalf("%s: client read %q, want exactly the refusal line (nothing relayed, no echoed payload)", name, got)
	}
	raNothingRecorded(t, tm, g, name)
}

func raUsed(g *ResourceTicketGate, id string) usedTicket {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.used[id]
}

func raNothingRecorded(t *testing.T, tm *TunnelManager, g *ResourceTicketGate, why string) {
	t.Helper()
	g.mu.Lock()
	n := len(g.used)
	g.mu.Unlock()
	if n != 0 {
		t.Fatalf("%s: a refused attempt recorded %d use(s) in the gate", why, n)
	}
	tm.pendingRelaysMu.Lock()
	p := len(tm.pendingRelays)
	tm.pendingRelaysMu.Unlock()
	if p != 0 {
		t.Fatalf("%s: Relay was reached (%d pending relay session(s))", why, p)
	}
}

// W1: a nil gate is refused and changes nothing; an installed gate cannot be cleared.
// With no gate the relay behaves as before and ignores the resource auth field.
func TestRelayResourceNilGateRefusedAndNoGateKeepsLegacyBehaviour(t *testing.T) {
	tm, rootPriv, _ := setupTunnelManagerWithVerifier(t)
	if err := tm.SetResourceTicketGate(nil, RelayAdmission{}); !errors.Is(err, ErrResourceTicketGateNil) {
		t.Fatalf("nil gate: got %v, want ErrResourceTicketGateNil", err)
	}
	if tm.getResourceGate() != nil {
		t.Fatal("a refused nil gate must install nothing")
	}
	// No gate: a garbage resource auth is ignored and the legacy ticket relays end to end.
	const devID = "dev-ra-nogate"
	addr := newRelayHarness(t, tm, devID)
	ext, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer ext.Close()
	payload := bytes.Repeat([]byte("abcdefgh"), 64)
	line := raLine(t, devID, rootPriv, &RelayResourceAuth{ConnectionID: "ignored"})
	if _, err := ext.Write(append(line, payload...)); err != nil {
		t.Fatal(err)
	}
	if got := readN(t, ext, len(payload)); !bytes.Equal(got, payload) {
		t.Fatal("legacy relay with no gate must relay unchanged")
	}

	// Once installed, the gate cannot be cleared by a nil.
	g := raNewGate(t, tm)
	if err := tm.SetResourceTicketGate(nil, RelayAdmission{}); !errors.Is(err, ErrResourceTicketGateNil) {
		t.Fatal(err)
	}
	if st := tm.getResourceGate(); st == nil || st.gate != g {
		t.Fatal("a nil gate must not clear the installed gate")
	}
}

func TestRelayResourceAdmissionDefaultsAndBounds(t *testing.T) {
	tm, _, _ := setupTunnelManagerWithVerifier(t)
	g, err := NewResourceTicketGate(rgtChain, [][]byte{rgtRootPub(t, raRootPriv())}, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := tm.SetResourceTicketGate(g, RelayAdmission{Resource: strings.Repeat("r", 513)}); !errors.Is(err, ErrRelayAdmissionConfig) {
		t.Fatalf("oversized scope: got %v", err)
	}
	if tm.getResourceGate() != nil {
		t.Fatal("a refused scope must install nothing")
	}
	if err := tm.SetResourceTicketGate(g, RelayAdmission{}); err != nil {
		t.Fatal(err)
	}
	want := RelayAdmission{Resource: DefaultRelayResource, Action: DefaultRelayAction, Audience: DefaultRelayAudience}
	if got := tm.getResourceGate().adm; got != want {
		t.Fatalf("defaults = %+v, want %+v", got, want)
	}
	if DefaultRelayResource == "" || DefaultRelayAction == "" || DefaultRelayAudience == "" {
		t.Fatal("a built-in default must never be empty")
	}
}

// W2: with a gate installed the legacy ticket alone is not enough.
func TestRelayResourceGateRequiresAResourceTicket(t *testing.T) {
	tm, rootPriv, _ := setupTunnelManagerWithVerifier(t)
	g := raNewGate(t, tm)
	addr := newRelayHarness(t, tm, raTarget) // a registered, echoing dev
	got := raSendStrict(t, addr, raLine(t, raTarget, rootPriv, nil), raPayload)
	raWantRefusedNotRelayed(t, tm, g, "missing resource ticket", got)
}

// Positive control: a valid ticket opens, consumes exactly one use and spends nothing.
func TestRelayResourceValidTicketRelaysConsumesOneUseCostZero(t *testing.T) {
	tm, rootPriv, _ := setupTunnelManagerWithVerifier(t)
	g := raNewGate(t, tm)
	const devID = "dev-ra-ok"
	addr := newRelayHarness(t, tm, devID)
	ext, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer ext.Close()
	payload := bytes.Repeat([]byte("01234567"), 64)
	line := raLine(t, devID, rootPriv, raValid(t, "tkt-ra-ok"))
	if _, err := ext.Write(append(line, payload...)); err != nil {
		t.Fatal(err)
	}
	if got := readN(t, ext, len(payload)); !bytes.Equal(got, payload) {
		t.Fatal("a valid resource ticket must relay")
	}
	if u := raUsed(g, "tkt-ra-ok"); u.uses != 1 || u.spent != 0 {
		t.Fatalf("after one open: uses=%d spent=%d, want 1 and 0 (a connection open is not a charge)", u.uses, u.spent)
	}
}

// Every refusal: the relay answers the refusal, Relay is never reached, and the gate
// records nothing (a refused attempt burns no use).
func TestRelayResourceRefusalsReachNoRelayAndRecordNothing(t *testing.T) {
	now := time.Now()
	holderPriv, holderHex := rgtHolder(t)
	mutated := func(id string) *RelayResourceAuth {
		a := raValid(t, id)
		a.Ticket.Ticket.MaxSpendNRN = 999999 // changed after signing
		return a
	}
	custom := func(id string, f func(*signing.ResourceTicket)) *RelayResourceAuth {
		b := raBase(id)
		f(&b)
		return &RelayResourceAuth{Ticket: rgtSign(t, raRootPriv(), now, b), ConnectionID: rgtConn}
	}
	proofFor := func(priv []byte, id, conn string) *RelayHolderProof {
		p, err := SignHolderProof(priv, rgtChain, id, conn, "nonce-ra-1", now)
		if err != nil {
			t.Fatal(err)
		}
		return &RelayHolderProof{Nonce: p.Nonce, Signed: p.Signed}
	}
	holderTicket := func(id string, proof *RelayHolderProof) *RelayResourceAuth {
		return &RelayResourceAuth{Ticket: rgtHolderRecord(t, raRootPriv(), now, id, holderHex), ConnectionID: rgtConn, HolderProof: proof}
	}
	cases := map[string]*RelayResourceAuth{
		"forged: signed by a root the gateway does not trust": {Ticket: rgtRecordFor(t, rgtKey(0x55), now, "tkt-f", rgtConn), ConnectionID: rgtConn},
		"tampered after signing":                              mutated("tkt-t"),
		"wrong audience":                                      custom("tkt-a", func(b *signing.ResourceTicket) { b.Audience = "someone-else" }),
		"wrong resource":                                      custom("tkt-r", func(b *signing.ResourceTicket) { b.Resource = "knirv://other" }),
		"wrong action":                                        custom("tkt-x", func(b *signing.ResourceTicket) { b.Action = "delete" }),
		"zero budget":                                         custom("tkt-b", func(b *signing.ResourceTicket) { b.MaxSpendNRN = 0 }),
		"zero uses":                                           custom("tkt-u", func(b *signing.ResourceTicket) { b.MaxUses = 0 }),
		"presented on another connection":                     {Ticket: rgtRecordFor(t, raRootPriv(), now, "tkt-c", rgtConn), ConnectionID: "conn-2"},
		"no connection id presented":                          {Ticket: rgtRecordFor(t, raRootPriv(), now, "tkt-n", rgtConn), ConnectionID: ""},
		"ticket names no connection":                          {Ticket: rgtRecordFor(t, raRootPriv(), now, "tkt-nc", ""), ConnectionID: rgtConn},
		"holder key named, no proof":                          holderTicket("tkt-h1", nil),
		"holder proof for another connection":                 holderTicket("tkt-h2", proofFor(holderPriv, "tkt-h2", "conn-2")),
		"holder proof signed by another key":                  holderTicket("tkt-h3", proofFor(rgtKey(0x23), "tkt-h3", rgtConn)),
	}
	names := make([]string, 0, len(cases))
	for n := range cases {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, name := range names {
		auth := cases[name]
		tm, rootPriv, _ := setupTunnelManagerWithVerifier(t)
		g := raNewGate(t, tm)
		addr := newRelayHarness(t, tm, raTarget) // a registered, echoing dev
		got := raSendStrict(t, addr, raLine(t, raTarget, rootPriv, auth), raPayload)
		raWantRefusedNotRelayed(t, tm, g, name, got)
	}
	// Control for the holder cases: the SAME holder ticket with a correct proof is admitted.
	tm, rootPriv, _ := setupTunnelManagerWithVerifier(t)
	g := raNewGate(t, tm)
	addr := newRelayHarness(t, tm, raTarget)
	ext, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer ext.Close()
	if _, err := ext.Write(append(raLine(t, raTarget, rootPriv, holderTicket("tkt-h4", proofFor(holderPriv, "tkt-h4", rgtConn))), raPayload...)); err != nil {
		t.Fatal(err)
	}
	if got := readN(t, ext, len(raPayload)); !bytes.Equal(got, raPayload) {
		t.Fatal("a correct holder proof must be admitted AND relayed (echo)")
	}
	if u := raUsed(g, "tkt-h4"); u.uses != 1 {
		t.Fatalf("holder positive control: uses=%d, want 1", u.uses)
	}
}

// An expired ticket is refused (admission time is a parameter, so the test moves the
// clock instead of signing a ticket in the past) and the gate records nothing.
func TestRelayResourceExpiredTicketRefusedAndRecordsNothing(t *testing.T) {
	tm, _, _ := setupTunnelManagerWithVerifier(t)
	g := raNewGate(t, tm)
	now := time.Now()
	msg := &RelayMessage{ResourceAuth: &RelayResourceAuth{Ticket: rgtRecordFor(t, raRootPriv(), now, "tkt-ra-exp", rgtConn), ConnectionID: rgtConn}}
	if err := tm.AdmitRelayResource(msg, now.Add(2*time.Minute)); !errors.Is(err, signing.ErrTicketExpired) {
		t.Fatalf("expired: got %v, want signing.ErrTicketExpired", err)
	}
	raNothingRecorded(t, tm, g, "expired")
	// Control: the same message is admitted inside its window.
	if err := tm.AdmitRelayResource(msg, now); err != nil {
		t.Fatalf("inside the window: %v", err)
	}
	if u := raUsed(g, "tkt-ra-exp"); u.uses != 1 {
		t.Fatalf("uses = %d, want 1", u.uses)
	}
}

// A ticket signed for another chain id is refused by a gate built for this chain.
func TestRelayResourceWrongChainRefused(t *testing.T) {
	tm, rootPriv, _ := setupTunnelManagerWithVerifier(t)
	g, err := NewResourceTicketGate("knirv-other-chain", [][]byte{rgtRootPub(t, raRootPriv())}, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := tm.SetResourceTicketGate(g, raAdm); err != nil {
		t.Fatal(err)
	}
	addr := newRelayHarness(t, tm, raTarget)                                                        // a registered, echoing dev
	got := raSendStrict(t, addr, raLine(t, raTarget, rootPriv, raValid(t, "tkt-chain")), raPayload) // signed under rgtChain
	raWantRefusedNotRelayed(t, tm, g, "wrong chain id", got)
}

// A13: a relay that fails after admission has consumed the use (documented), and the
// same ticket is then refused as reused (max_uses 1).
func TestRelayResourceFailedRelayStillConsumedAUseThenReplayRefused(t *testing.T) {
	tm, rootPriv, _ := setupTunnelManagerWithVerifier(t)
	g := raNewGate(t, tm)
	addr := startPublicRelay(t, tm) // no dev registered: Relay fails after admission
	auth := raValid(t, "tkt-ra-replay")
	first := raSend(t, addr, raLine(t, raTarget, rootPriv, auth))
	if strings.Contains(first, raRefused) {
		t.Fatalf("first open must be admitted (the relay then fails), got %q", first)
	}
	if u := raUsed(g, "tkt-ra-replay"); u.uses != 1 || u.spent != 0 {
		t.Fatalf("a failed relay still consumed a use: uses=%d spent=%d, want 1 and 0", u.uses, u.spent)
	}
	second := raSend(t, addr, raLine(t, raTarget, rootPriv, auth)) // fresh legacy ticket, same resource ticket
	if !strings.Contains(second, raRefused) {
		t.Fatalf("replay: got %q, want the refusal", second)
	}
	if u := raUsed(g, "tkt-ra-replay"); u.uses != 1 {
		t.Fatalf("a refused replay must not record: uses=%d", u.uses)
	}
}

// Two or more concurrent opens on a max_uses 1 ticket: exactly one is admitted (-race).
func TestRelayResourceConcurrentOpensOnOneUseTicketAdmitExactlyOne(t *testing.T) {
	tm, rootPriv, _ := setupTunnelManagerWithVerifier(t)
	g := raNewGate(t, tm)
	addr := startPublicRelay(t, tm)
	auth := raValid(t, "tkt-ra-race")
	const n = 8
	lines := make([][]byte, n)
	for i := range lines {
		lines[i] = raLine(t, raTarget, rootPriv, auth)
	}
	got := make([]string, n)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			c, err := net.Dial("tcp", addr)
			if err != nil {
				return
			}
			defer c.Close()
			_, _ = c.Write(lines[i])
			_ = c.SetReadDeadline(time.Now().Add(5 * time.Second))
			b, _ := io.ReadAll(c)
			got[i] = string(b)
		}(i)
	}
	wg.Wait()
	admitted, refused := 0, 0
	for _, s := range got {
		if strings.Contains(s, raRefused) {
			refused++
		} else {
			admitted++
		}
	}
	if admitted != 1 || refused != n-1 {
		t.Fatalf("admitted=%d refused=%d, want exactly 1 and %d", admitted, refused, n-1)
	}
	if u := raUsed(g, "tkt-ra-race"); u.uses != 1 {
		t.Fatalf("gate uses = %d, want 1", u.uses)
	}
}

// scanLogsForSecrets returns the first secret found in any log entry (message or field).
func scanLogsForSecrets(entries []observer.LoggedEntry, secrets []string) string {
	for _, e := range entries {
		hay := e.Message
		for k, v := range e.ContextMap() {
			hay += "|" + k + "=" + fmt.Sprint(v)
		}
		for _, s := range secrets {
			if strings.Contains(hay, s) {
				return s
			}
		}
	}
	return ""
}

// No ticket, proof, signature or raw line reaches a log. Real-secret scan with a
// negative control (a deliberately logged secret IS found by the same scanner).
func TestRelayResourceRefusalsLogNoTicketProofOrRawLine(t *testing.T) {
	secrets := []string{"SECRET-NONCE-xyz", "SECRET-ADDR-ghi", "SECRET-RAW-jkl", "SECRET-BIND-mno",
		base64.StdEncoding.EncodeToString([]byte("SECRET-SIG-abc")),
		base64.StdEncoding.EncodeToString([]byte("SECRET-ENV-def"))}

	core, logs := observer.New(zap.InfoLevel)
	tm, rootPriv, _ := setupTunnelManagerWithVerifier(t)
	raNewGate(t, tm)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	prl := &PublicRelayListener{port: ln.Addr().(*net.TCPAddr).Port, server: ln, tunnelManager: tm, logger: zap.New(core), config: &Config{}}
	go prl.acceptConnections()
	addr := ln.Addr().String()

	// 1. A refused resource ticket carrying secret-looking proof and signature fields.
	auth := raValid(t, "tkt-ra-log")
	auth.Ticket.Ticket.MaxSpendNRN = 7 // tampered: refused
	auth.HolderProof = &RelayHolderProof{Nonce: "SECRET-NONCE-xyz", Signed: signing.SignedMessage{
		Signature: []byte("SECRET-SIG-abc"), Envelope: []byte("SECRET-ENV-def"), Address: "SECRET-ADDR-ghi"}}
	if got := raSend(t, addr, raLine(t, raTarget, rootPriv, auth)); !strings.Contains(got, raRefused) {
		t.Fatalf("got %q", got)
	}
	// 2. A malformed first line (truncated JSON) that still holds a secret.
	if got := raSend(t, addr, []byte(`{"targetPeerId":"x","resourceAuth":{"ticket":"SECRET-RAW-jkl"`+"\n")); !strings.Contains(got, "Invalid initial message") {
		t.Fatalf("malformed line: got %q", got)
	}

	// 3. A relay data-connection bind with an unknown session token (a bearer value).
	if got := raSend(t, addr, []byte(`{"relaySessionToken":"SECRET-BIND-mno"}`+"\n")); !strings.Contains(got, "Unknown or expired relay session token") {
		t.Fatalf("bind message: got %q", got)
	}

	entries := logs.All()
	if len(entries) == 0 {
		t.Fatal("no log entries were captured: the scan did not run")
	}
	var sawRefusal bool
	for _, e := range entries {
		if e.Message == "Relay refused: resource ticket" {
			sawRefusal = true
			if e.ContextMap()["class"] == nil || e.ContextMap()["ticketId"] != "tkt-ra-log" {
				t.Fatalf("refusal log must carry the ticket id and the class: %v", e.ContextMap())
			}
		}
	}
	if !sawRefusal {
		t.Fatal("the refusal was not logged")
	}
	var sawBind bool
	for _, e := range entries {
		if e.Message == "Unknown or expired relay session token" {
			sawBind = true
		}
	}
	if !sawBind {
		t.Fatal("the unknown-token path was not exercised: the scan would be vacuous")
	}
	if hit := scanLogsForSecrets(entries, secrets); hit != "" {
		t.Fatalf("secret %q reached a log line", hit)
	}

	// Negative control: the scanner finds a secret that IS logged.
	ctlCore, ctlLogs := observer.New(zap.InfoLevel)
	zap.New(ctlCore).Info("control", zap.String("k", "xx SECRET-NONCE-xyz xx"))
	if scanLogsForSecrets(ctlLogs.All(), secrets) == "" {
		t.Fatal("negative control: the scanner missed a logged secret")
	}
}

// The error classes in logs never carry error text.
func TestResourceRefusalClassNames(t *testing.T) {
	for err, want := range map[error]string{
		ErrRelayResourceMissing:                      "missing",
		ErrResourceTicketScope:                       "scope",
		ErrResourceTicketConnection:                  "connection",
		ErrResourceTicketUses:                        "uses",
		ErrResourceTicketBudget:                      "budget",
		ErrResourceTicketReused:                      "reused",
		ErrResourceTicketOverspend:                   "overspend",
		ErrResourceTicketHolderProof:                 "holder",
		ErrResourceTicketHolderKeyMismatch:           "holder",
		ErrResourceTicketNoRoots:                     "no_roots",
		signing.ErrTicketWrongSigner:                 "invalid",
		fmt.Errorf("x: %w", ErrResourceTicketReused): "reused",
	} {
		if got := resourceRefusalClass(err); got != want {
			t.Errorf("class(%v) = %q, want %q", err, got, want)
		}
	}
}

// countCalls counts occurrences of "name(" in src.
func countCalls(src, name string) int { return strings.Count(src, name+"(") }

// Dormant: no non-test file installs a gate, builds one outside the config path, or
// loads the config or price table. A later unit (server.go plumbing, held) does.
func TestNothingInstallsOrLoadsAGateInProductionYet(t *testing.T) {
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	type rule struct {
		name  string
		only  map[string]bool // files allowed to contain "name("
		wants int             // total occurrences allowed across the allowed files
	}
	rules := []rule{
		{"SetResourceTicketGate", map[string]bool{"relay_admit.go": true}, 1},
		{"NewResourceTicketGate", map[string]bool{"resource_ticket.go": true, "gate_config.go": true}, 1},
		{"LoadGateConfig", map[string]bool{"gate_config.go": true}, 1},
		{"LoadPriceTable", map[string]bool{"price_table.go": true}, 1},
		{"AdmitRelayResource", map[string]bool{"relay_admit.go": true, "relay.go": true}, 2},
	}
	total := map[string]int{}
	scanned := 0
	for _, e := range entries {
		n := e.Name()
		if e.IsDir() || !strings.HasSuffix(n, ".go") || strings.HasSuffix(n, "_test.go") {
			continue
		}
		b, err := os.ReadFile(n)
		if err != nil {
			t.Fatal(err)
		}
		scanned++
		for _, r := range rules {
			c := countCalls(string(b), r.name)
			if c > 0 && !r.only[n] {
				t.Errorf("%s contains a call to %s: only %v may", n, r.name, r.only)
			}
			total[r.name] += c
		}
	}
	if scanned == 0 {
		t.Fatal("no source file was scanned")
	}
	for _, r := range rules {
		if total[r.name] < r.wants {
			t.Errorf("%s: expected at least %d occurrence(s) (definition/use), found %d", r.name, r.wants, total[r.name])
		}
	}
	// Negative control: the counter sees a call.
	if countCalls("x := SetResourceTicketGate(g, a)", "SetResourceTicketGate") != 1 {
		t.Fatal("negative control: the call counter missed a call")
	}
}
