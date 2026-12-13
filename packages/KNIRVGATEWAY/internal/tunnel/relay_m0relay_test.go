package tunnel

import (
	"bufio"
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"
)

// Public relay admission after T-232 W3 (owner OQ-37): the legacy ed25519 gateway
// challenge ticket is removed; the signed resource ticket (relay_admit.go) is the
// only admission, and with no gate installed every relay is refused. The relay
// harness helpers below are shared with relay_admit_test.go and
// relay_race_test.go.

// newTestTunnelManager returns a manager with no gate installed (the relay refuses
// everything until a test installs one with raNewGate).
func newTestTunnelManager(t *testing.T) *TunnelManager {
	t.Helper()
	return NewTunnelManager(zap.NewNop())
}

func startPublicRelay(t *testing.T, tm *TunnelManager) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("relay listen: %v", err)
	}
	prl := &PublicRelayListener{
		port:          ln.Addr().(*net.TCPAddr).Port,
		server:        ln,
		tunnelManager: tm,
		logger:        zap.NewNop(),
		config:        &Config{HTTPAPIPort: 0},
	}
	go prl.acceptConnections()
	t.Cleanup(func() { ln.Close() })
	return ln.Addr().String()
}

// newRelayHarness wires a dev control socket + a dev-side responder that binds
// the relay data connection on RELAY_REQUEST (mirroring knirv-client's tunnel
// bridge), exactly as relay_race_test.go does. Returns the public relay addr.
func newRelayHarness(t *testing.T, tm *TunnelManager, devID string) string {
	t.Helper()
	controlListener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("control listen: %v", err)
	}
	defer controlListener.Close()
	gatewayControlCh := make(chan net.Conn, 1)
	go func() {
		conn, err := controlListener.Accept()
		if err == nil {
			gatewayControlCh <- conn
		}
	}()
	devSideControl, err := net.Dial("tcp", controlListener.Addr().String())
	if err != nil {
		t.Fatalf("control dial: %v", err)
	}
	t.Cleanup(func() { devSideControl.Close() })
	gatewaySideControl := <-gatewayControlCh
	t.Cleanup(func() { gatewaySideControl.Close() })
	tm.AddControlSocket(devID, gatewaySideControl)

	relayListener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("relay listen: %v", err)
	}
	prl := &PublicRelayListener{
		port:          relayListener.Addr().(*net.TCPAddr).Port,
		server:        relayListener,
		tunnelManager: tm,
		logger:        zap.NewNop(),
		config:        &Config{HTTPAPIPort: 0},
	}
	go prl.acceptConnections()
	t.Cleanup(func() { relayListener.Close() })

	go func() {
		scanner := bufio.NewScanner(devSideControl)
		for scanner.Scan() {
			var msg ControlMessage
			if err := json.Unmarshal(scanner.Bytes(), &msg); err != nil {
				return
			}
			if msg.Action != "RELAY_REQUEST" {
				return
			}
			dataConn, err := net.Dial("tcp", relayListener.Addr().String())
			if err != nil {
				return
			}
			bind, _ := json.Marshal(RelayBindMessage{RelaySessionToken: msg.RelaySessionToken})
			if _, err := dataConn.Write(append(bind, '\n')); err != nil {
				dataConn.Close()
				return
			}
			go func() {
				io.Copy(dataConn, dataConn)
				dataConn.Close()
			}()
			return
		}
	}()

	return relayListener.Addr().String()
}

func readN(t *testing.T, conn net.Conn, n int) []byte {
	t.Helper()
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	got := make([]byte, 0, n)
	buf := make([]byte, 4096)
	for len(got) < n {
		m, err := conn.Read(buf)
		got = append(got, buf[:m]...)
		if err != nil {
			if len(got) >= n {
				break
			}
			t.Fatalf("read: %v (got %d/%d)", err, len(got), n)
		}
	}
	return got
}

func readLine(t *testing.T, conn net.Conn) string {
	t.Helper()
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	br := bufio.NewReader(conn)
	line, err := br.ReadString('\n')
	if err != nil && len(line) == 0 {
		t.Fatalf("readLine: %v", err)
	}
	return line
}

// ---- admission: positive controls ----

// A ticket signed by the trusted root relays end to end, byte for byte.
func TestRelayAdmitsValidRootTicket(t *testing.T) {
	tm := newTestTunnelManager(t)
	g := raNewGate(t, tm)
	const devID = "dev-w3-root"
	addr := newRelayHarness(t, tm, devID)
	ext, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer ext.Close()
	payload := bytes.Repeat([]byte("abcdefgh"), 512) // 4KB
	if _, err := ext.Write(append(raLine(t, devID, raValid(t, "tkt-w3-root")), payload...)); err != nil {
		t.Fatal(err)
	}
	if got := readN(t, ext, len(payload)); !bytes.Equal(got, payload) {
		t.Fatalf("relayed payload corrupted: got %d bytes, want %d", len(got), len(payload))
	}
	if u := raUsed(g, "tkt-w3-root"); u.uses != 1 {
		t.Fatalf("uses = %d, want 1", u.uses)
	}
}

// The gate keeps a LIST of trusted roots (root + promoted bootnodes, Q384): a
// ticket signed by the second trusted key relays too.
func TestRelayAdmitsSecondTrustedRootKey(t *testing.T) {
	tm := newTestTunnelManager(t)
	second := rgtKey(0x46)
	g, err := NewResourceTicketGate(rgtChain, [][]byte{rgtRootPub(t, raRootPriv()), rgtRootPub(t, second)}, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := tm.SetResourceTicketGate(g, raAdm); err != nil {
		t.Fatal(err)
	}
	const devID = "dev-w3-second"
	addr := newRelayHarness(t, tm, devID)
	ext, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer ext.Close()
	auth := &RelayResourceAuth{Ticket: rgtRecordFor(t, second, time.Now(), "tkt-w3-second", rgtConn), ConnectionID: rgtConn}
	payload := bytes.Repeat([]byte("01234567"), 512)
	if _, err := ext.Write(append(raLine(t, devID, auth), payload...)); err != nil {
		t.Fatal(err)
	}
	if got := readN(t, ext, len(payload)); !bytes.Equal(got, payload) {
		t.Fatal("a ticket by the second trusted root must relay")
	}
}

// ---- admission: refusals ----

// The legacy bare-peer-ID line ("Qm...") stays refused (Q382), gate or no gate.
func TestRelayM0_BarePeerIDRejected(t *testing.T) {
	tm := newTestTunnelManager(t)
	raNewGate(t, tm)
	relayAddr := startPublicRelay(t, tm)
	ext, err := net.Dial("tcp", relayAddr)
	if err != nil {
		t.Fatalf("external dial: %v", err)
	}
	defer ext.Close()
	if _, err := ext.Write([]byte("QmYwAPJzv5CZsnA625s3Xf2nemtYg1Fe9YDg7xgJXN2Zx\n")); err != nil {
		t.Fatalf("write: %v", err)
	}
	line := readLine(t, ext)
	if !strings.HasPrefix(line, "ERROR: Invalid initial message") {
		t.Fatalf("bare peer ID not rejected, got: %q", line)
	}
}

// A ticket signed by a key the gate does not trust is refused, never relayed, and
// records nothing. Kills a relay that skips the gate when one is installed.
func TestRelayRefusesForeignSignedTicket(t *testing.T) {
	tm := newTestTunnelManager(t)
	g := raNewGate(t, tm)
	addr := newRelayHarness(t, tm, raTarget) // a registered, echoing dev
	auth := &RelayResourceAuth{Ticket: rgtRecordFor(t, rgtKey(0x57), time.Now(), "tkt-w3-foreign", rgtConn), ConnectionID: rgtConn}
	got := raSendStrict(t, addr, raLine(t, raTarget, auth), raPayload)
	raWantRefusedNotRelayed(t, tm, g, "foreign-signed ticket admitted", got)
}

// No gate installed (no root key known on this node): every relay is refused with
// the one unavailable line, a validly signed ticket included, and nothing reaches
// Relay. The refusal is final: no second line follows it.
func TestRelayNoGateRefusesUnavailable(t *testing.T) {
	for name, line := range map[string][]byte{
		"valid resource ticket": raLine(t, raTarget, raValid(t, "tkt-w3-nogate")),
		"no resource ticket":    raLine(t, raTarget, nil),
	} {
		tm := newTestTunnelManager(t)
		addr := newRelayHarness(t, tm, raTarget)
		got := raSendStrict(t, addr, line, raPayload)
		if got != raUnavailable+"\n" {
			t.Fatalf("%s: no gate: client read %q, want exactly the unavailable line", name, got)
		}
		tm.pendingRelaysMu.Lock()
		p := len(tm.pendingRelays)
		tm.pendingRelaysMu.Unlock()
		if p != 0 {
			t.Fatalf("%s: no gate: Relay was reached (%d pending)", name, p)
		}
	}
}

// AdmitRelayResource itself fails closed with no gate (defence in depth: a caller
// that forgot the relay.go check still cannot admit).
func TestAdmitRelayResourceNoGateFailsClosed(t *testing.T) {
	tm := newTestTunnelManager(t)
	now := time.Now()
	msg := &RelayMessage{TargetPeerID: raTarget, ResourceAuth: raValid(t, "tkt-w3-admit")}
	if err := tm.AdmitRelayResource(msg, now); !errors.Is(err, ErrRelayGateMissing) {
		t.Fatalf("no gate: got %v, want ErrRelayGateMissing", err)
	}
	if err := tm.AdmitRelayResource(nil, now); !errors.Is(err, ErrRelayGateMissing) {
		t.Fatalf("no gate, nil message: got %v, want ErrRelayGateMissing", err)
	}
	if c := resourceRefusalClass(ErrRelayGateMissing); c != "no_gate" {
		t.Fatalf("class = %q, want no_gate", c)
	}
}

// ---- the removed legacy field ----

const (
	legacySentinelNonce = "LEGACY-SENTINEL-NONCE-7f3a"
	legacySentinelSig   = "LEGACY-SENTINEL-SIG-91c2"
)

// legacyLine builds a first line that still carries the removed
// "gatewayChallengeTicket" object (the old wire shape, sentinel values), plus an
// optional resource auth.
func legacyLine(t *testing.T, target string, auth *RelayResourceAuth) []byte {
	t.Helper()
	msg := struct {
		TargetPeerID string             `json:"targetPeerId"`
		Legacy       map[string]any     `json:"gatewayChallengeTicket"`
		ResourceAuth *RelayResourceAuth `json:"resourceAuth,omitempty"`
	}{
		TargetPeerID: target,
		Legacy: map[string]any{
			"nonce": legacySentinelNonce, "targetPeerId": target, "issuer": "root",
			"issuedAt": time.Now().Unix(), "expiresAt": time.Now().Add(2 * time.Minute).Unix(),
			"signature": base64.StdEncoding.EncodeToString([]byte(legacySentinelSig)),
		},
		ResourceAuth: auth,
	}
	b, err := json.Marshal(msg)
	if err != nil {
		t.Fatal(err)
	}
	return append(b, '\n')
}

// The legacy field is ignored as an unknown field and confers nothing: alone it is
// refused (gate: resource ticket refused; no gate: unavailable), and next to a
// valid resource ticket it changes nothing (the relay is admitted on the resource
// ticket alone).
func TestLegacyTicketFieldConfersNothing(t *testing.T) {
	// Gate installed, legacy field only.
	tm := newTestTunnelManager(t)
	g := raNewGate(t, tm)
	addr := newRelayHarness(t, tm, raTarget)
	got := raSendStrict(t, addr, legacyLine(t, raTarget, nil), raPayload)
	raWantRefusedNotRelayed(t, tm, g, "legacy field admitted a relay", got)

	// No gate, legacy field only.
	tm2 := newTestTunnelManager(t)
	addr2 := newRelayHarness(t, tm2, raTarget)
	if got := raSendStrict(t, addr2, legacyLine(t, raTarget, nil), raPayload); got != raUnavailable+"\n" {
		t.Fatalf("legacy field with no gate: client read %q, want exactly the unavailable line", got)
	}

	// Gate installed, legacy field next to a valid resource ticket: admitted on the
	// resource ticket (the extra field neither helps nor hurts).
	tm3 := newTestTunnelManager(t)
	g3 := raNewGate(t, tm3)
	const devID = "dev-w3-legacy-ok"
	addr3 := newRelayHarness(t, tm3, devID)
	ext, err := net.Dial("tcp", addr3)
	if err != nil {
		t.Fatal(err)
	}
	defer ext.Close()
	payload := bytes.Repeat([]byte("legacy-ok-"), 64)
	if _, err := ext.Write(append(legacyLine(t, devID, raValid(t, "tkt-w3-legacy-ok")), payload...)); err != nil {
		t.Fatal(err)
	}
	if got := readN(t, ext, len(payload)); !bytes.Equal(got, payload) {
		t.Fatal("a valid resource ticket next to a legacy field must relay")
	}
	if u := raUsed(g3, "tkt-w3-legacy-ok"); u.uses != 1 {
		t.Fatalf("uses = %d, want 1", u.uses)
	}
}

// The ignored legacy field is never logged, on any refusal path (gate refused, no
// gate). Real log capture with a negative control.
func TestLegacyTicketFieldNotLogged(t *testing.T) {
	secrets := []string{legacySentinelNonce, legacySentinelSig, base64.StdEncoding.EncodeToString([]byte(legacySentinelSig))}
	run := func(install bool) []observer.LoggedEntry {
		core, logs := observer.New(zap.DebugLevel)
		tm := newTestTunnelManager(t)
		if install {
			raNewGate(t, tm)
		}
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		defer ln.Close()
		prl := &PublicRelayListener{port: ln.Addr().(*net.TCPAddr).Port, server: ln, tunnelManager: tm, logger: zap.New(core), config: &Config{}}
		go prl.acceptConnections()
		got := raSend(t, ln.Addr().String(), legacyLine(t, raTarget, nil))
		if !strings.HasPrefix(got, "ERROR") {
			t.Fatalf("install=%v: got %q, want a refusal", install, got)
		}
		return logs.All()
	}
	for _, install := range []bool{true, false} {
		entries := run(install)
		var sawRefusal bool
		for _, e := range entries {
			if strings.HasPrefix(e.Message, "Relay refused") {
				sawRefusal = true
			}
		}
		if !sawRefusal {
			t.Fatalf("install=%v: the refusal was not logged: the scan would be vacuous", install)
		}
		if hit := scanLogsForSecrets(entries, secrets); hit != "" {
			t.Fatalf("install=%v: legacy field value %q reached a log line", install, hit)
		}
	}
	// Negative control: the scanner finds a sentinel that IS logged.
	ctlCore, ctlLogs := observer.New(zap.InfoLevel)
	zap.New(ctlCore).Info("control", zap.String("line", "x "+legacySentinelNonce))
	if scanLogsForSecrets(ctlLogs.All(), secrets) == "" {
		t.Fatal("negative control: the scanner missed a logged sentinel")
	}
}

// ---- no legacy code remains ----

var legacySymbols = regexp.MustCompile(`\b(GatewayChallengeTicket|StaticKeyVerifier|SetTicketVerifier|getTicketVerifier|TicketVerifier|VerifyAndConsumeTicket|usedTickets)\b`)

// scanLegacySymbols returns "file: line" hits of the removed legacy identifiers in
// the non-test Go files of dir. Comments count too: a doc that still names the old
// ticket would mislead.
func scanLegacySymbols(t *testing.T, dir string) (hits []string, scanned int) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read %s: %v", dir, err)
	}
	for _, e := range entries {
		n := e.Name()
		if e.IsDir() || !strings.HasSuffix(n, ".go") || strings.HasSuffix(n, "_test.go") {
			continue
		}
		b, err := os.ReadFile(filepath.Join(dir, n))
		if err != nil {
			t.Fatal(err)
		}
		scanned++
		for i, l := range strings.Split(string(b), "\n") {
			if legacySymbols.MatchString(l) {
				hits = append(hits, filepath.Join(dir, n)+":"+strconv.Itoa(i+1)+": "+strings.TrimSpace(l))
			}
		}
	}
	return hits, scanned
}

// No non-test Go file in this package, the server package or the gateway command
// defines or uses a removed legacy identifier.
func TestNoLegacyTicketSymbolsInNonTestCode(t *testing.T) {
	total := 0
	for _, dir := range []string{".", "../server", "../../cmd/gateway"} {
		if _, err := os.Stat(dir); err != nil {
			continue
		}
		hits, n := scanLegacySymbols(t, dir)
		total += n
		for _, h := range hits {
			t.Errorf("legacy ticket symbol remains: %s", h)
		}
	}
	if total == 0 {
		t.Fatal("no source file was scanned")
	}
	// Negative control: the pattern sees each removed name.
	for _, s := range []string{"type GatewayChallengeTicket struct", "tm.SetTicketVerifier(v)", "StaticKeyVerifier{}", "usedTickets map"} {
		if !legacySymbols.MatchString(s) {
			t.Fatalf("negative control: pattern missed %q", s)
		}
	}
	if legacySymbols.MatchString(`json:"gatewayChallengeTicket"`) {
		t.Fatal("the lower-case wire name is not a code symbol; the pattern must be case-sensitive")
	}
}
