package tunnel

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/guiperry/knirv-sdk-go/signing"
	"go.uber.org/zap"
)

// T-232 W4: lease admission on the public relay (design v2 G1b), off by default.
// Synthetic keys only (rgtKey); the Oracle is an httptest server.

const (
	lzLease = "rental-1"
	// lzToken is the synthetic internal token the test Oracle requires.
	lzToken = "lz-synthetic-internal-token"
)

// lzRecord signs a lease ticket for target/lease with the lease defaults.
func lzRecord(t *testing.T, id, target, lease string) signing.ResourceTicketRecord {
	t.Helper()
	return rgtSign(t, raRootPriv(), time.Now(), signing.ResourceTicket{
		TicketID: id, Resource: DefaultLeaseResourcePrefix + target + "/lease/" + lease, Action: DefaultLeaseAction,
		ConnectionID: rgtConn, Audience: raAdm.Audience, MaxUses: 1, MaxSpendNRN: 1000, RootEpoch: 5,
	})
}

func lzMsg(target, lease string, rec *signing.ResourceTicketRecord) *RelayMessage {
	m := &RelayMessage{TargetPeerID: target, LeaseID: lease}
	if rec != nil {
		m.ResourceAuth = &RelayResourceAuth{Ticket: *rec, ConnectionID: rgtConn}
	}
	return m
}

func lzLine(t *testing.T, m *RelayMessage) []byte {
	t.Helper()
	b, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	return append(b, '\n')
}

func lzEnable(t *testing.T, tm *TunnelManager, checkURL string) {
	t.Helper()
	tok := ""
	if checkURL != "" {
		tok = lzToken
	}
	if err := tm.SetLeaseAdmission(LeaseAdmission{Enabled: true, CheckURL: checkURL, CheckToken: tok}); err != nil {
		t.Fatalf("SetLeaseAdmission: %v", err)
	}
}

// lzOracle answers GET /oracle/v3/rental/<id> with the given status code and body,
// like the real Oracle only for the exact internal token (401 otherwise,
// KNIRVORACLE routes/rental.go handleRentalGet -> checkInternalServiceToken).
func lzOracle(t *testing.T, code int, body string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-KNIRV-Internal-Token") != lzToken {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		if r.Method != http.MethodGet || r.URL.Path != "/oracle/v3/rental/"+lzLease {
			http.Error(w, "unexpected request "+r.Method+" "+r.URL.Path, http.StatusTeapot)
			return
		}
		w.WriteHeader(code)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	return srv
}

func lzRental(status string) string {
	return `{"rental_id":"` + lzLease + `","deposit_hold_id":"rental:` + lzLease + `","operator":"knirv1x","status":"` + status + `","created_at":1,"released_at":0}`
}

// g14: while lease admission is off (the default, and explicitly off) a message
// carrying a leaseId is refused, both at AdmitRelayResource and on the wire, even
// with a ticket that would admit a plain relay. It is never a plain relay.
func TestLeaseRefusedWhenLeaseAdmissionOff(t *testing.T) {
	for _, explicit := range []bool{false, true} {
		tm := newTestTunnelManager(t)
		g := raNewGate(t, tm)
		if explicit {
			if err := tm.SetLeaseAdmission(LeaseAdmission{Enabled: false}); err != nil {
				t.Fatal(err)
			}
		}
		lease := lzRecord(t, "tkt-lz-off", raTarget, lzLease)
		if err := tm.AdmitRelayResource(lzMsg(raTarget, lzLease, &lease), time.Now()); !errors.Is(err, ErrLeaseAdmissionOff) {
			t.Fatalf("explicit=%v: lease ticket with lease admission off = %v, want ErrLeaseAdmissionOff", explicit, err)
		}
		plain := raValid(t, "tkt-lz-plain").Ticket
		if err := tm.AdmitRelayResource(lzMsg(raTarget, lzLease, &plain), time.Now()); !errors.Is(err, ErrLeaseAdmissionOff) {
			t.Fatalf("explicit=%v: leaseId with a plain relay ticket = %v, want ErrLeaseAdmissionOff (never a plain relay)", explicit, err)
		}
		addr := newRelayHarness(t, tm, raTarget)
		got := raSendStrict(t, addr, lzLine(t, lzMsg(raTarget, lzLease, &plain)), raPayload)
		raWantRefusedNotRelayed(t, tm, g, "leaseId while lease admission is off", got)
	}
}

// With lease admission on, a lease ticket for exactly this dev and lease relays;
// a ticket for another lease, another dev, or the plain relay scope is refused.
func TestLeaseAdmitsMatchingDevAndLease(t *testing.T) {
	tm := newTestTunnelManager(t)
	g := raNewGate(t, tm)
	lzEnable(t, tm, "")
	for name, rec := range map[string]signing.ResourceTicketRecord{
		"other lease":       lzRecord(t, "tkt-lz-ol", raTarget, "rental-2"),
		"other dev":         lzRecord(t, "tkt-lz-od", "dev-other", lzLease),
		"plain relay scope": raValid(t, "tkt-lz-pr").Ticket,
	} {
		rec := rec
		if err := tm.AdmitRelayResource(lzMsg(raTarget, lzLease, &rec), time.Now()); !errors.Is(err, ErrResourceTicketScope) {
			t.Fatalf("%s: lease admission = %v, want ErrResourceTicketScope", name, err)
		}
	}
	raNothingRecorded(t, tm, g, "lease scope mismatches")

	const devID = "dev-lz-ok"
	addr := newRelayHarness(t, tm, devID)
	ext, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer ext.Close()
	payload := bytes.Repeat([]byte("lease-ok"), 64)
	rec := lzRecord(t, "tkt-lz-ok", devID, lzLease)
	if _, err := ext.Write(append(lzLine(t, lzMsg(devID, lzLease, &rec)), payload...)); err != nil {
		t.Fatal(err)
	}
	if got := readN(t, ext, len(payload)); !bytes.Equal(got, payload) {
		t.Fatal("a matching lease ticket must relay")
	}
	if u := raUsed(g, "tkt-lz-ok"); u.uses != 1 || u.spent != 0 {
		t.Fatalf("lease open: uses=%d spent=%d, want 1 and 0", u.uses, u.spent)
	}
	// A plain relay message (no leaseId) is unchanged by lease admission.
	if err := tm.AdmitRelayResource(&RelayMessage{TargetPeerID: raTarget, ResourceAuth: raValid(t, "tkt-lz-plain2")}, time.Now()); err != nil {
		t.Fatalf("plain relay with lease admission on: %v", err)
	}
}

// The target and lease ids must match ^[A-Za-z0-9._-]{1,128}$ (no '/'), so the
// composed lease resource cannot be ambiguous. A libp2p base58 id fits.
func TestLeaseSelectorStrict(t *testing.T) {
	tm := newTestTunnelManager(t)
	g := raNewGate(t, tm)
	lzEnable(t, tm, "")
	// Target "dev/lease/x" + lease "y" and target "dev" + lease "x/lease/y" would
	// compose the same resource string; a '/' in either id is therefore refused.
	for name, m := range map[string]*RelayMessage{
		"slash in target":  {TargetPeerID: "dev/lease/x", LeaseID: "y"},
		"slash in lease":   {TargetPeerID: "dev", LeaseID: "x/lease/y"},
		"space in lease":   {TargetPeerID: "dev", LeaseID: "a b"},
		"lease too long":   {TargetPeerID: "dev", LeaseID: strings.Repeat("a", 129)},
		"target too long":  {TargetPeerID: strings.Repeat("d", 129), LeaseID: "x"},
		"percent in lease": {TargetPeerID: "dev", LeaseID: "%2F"},
	} {
		rec := lzRecord(t, "tkt-lz-sel", "dev", "x")
		m.ResourceAuth = &RelayResourceAuth{Ticket: rec, ConnectionID: rgtConn}
		if err := tm.AdmitRelayResource(m, time.Now()); !errors.Is(err, ErrLeaseSelectorInvalid) {
			t.Fatalf("%s: admission = %v, want ErrLeaseSelectorInvalid", name, err)
		}
	}
	raNothingRecorded(t, tm, g, "invalid lease selectors")
	for _, id := range []string{"12D3KooWDpJ7As7BWAwRMfu1VU2WCqNjvq387JEYKDBj4kx6nXTN", "QmYyQSo1c1Ym7orWxLYvCrM2EmxFTANf8wXmmE7DWjhx5N", strings.Repeat("a", 128), "a.b_c-d"} {
		if !leaseSelectorPattern.MatchString(id) {
			t.Fatalf("selector pattern refuses the valid id %q", id)
		}
	}
}

// g15: with the live check on, a rental the Oracle reports as ended (or
// cancelled) is refused; an active one is admitted.
func TestLeaseLiveCheckEndedRentalRefused(t *testing.T) {
	for _, status := range []string{"ended", "cancelled", "Active", ""} {
		tm := newTestTunnelManager(t)
		raNewGate(t, tm)
		lzEnable(t, tm, lzOracle(t, http.StatusOK, lzRental(status)).URL)
		rec := lzRecord(t, "tkt-lz-st", raTarget, lzLease)
		if err := tm.AdmitRelayResource(lzMsg(raTarget, lzLease, &rec), time.Now()); !errors.Is(err, ErrLeaseNotActive) {
			t.Fatalf("live check, rental status %q: admission = %v, want ErrLeaseNotActive", status, err)
		}
	}
	tm := newTestTunnelManager(t)
	raNewGate(t, tm)
	lzEnable(t, tm, lzOracle(t, http.StatusOK, lzRental("active")).URL)
	rec := lzRecord(t, "tkt-lz-act", raTarget, lzLease)
	if err := tm.AdmitRelayResource(lzMsg(raTarget, lzLease, &rec), time.Now()); err != nil {
		t.Fatalf("live check, active rental: %v", err)
	}
}

// Every answer that is not a 200 record for this rental id refuses: unknown
// rental (404), Oracle error, malformed body, another rental's record, and an
// unreachable Oracle (fail closed).
func TestLeaseLiveCheckUnknownRentalRefused(t *testing.T) {
	down := httptest.NewServer(http.NotFoundHandler())
	downURL := down.URL
	down.Close()
	for name, base := range map[string]string{
		"unknown rental":     lzOracle(t, http.StatusNotFound, "unknown rental").URL,
		"oracle error":       lzOracle(t, http.StatusInternalServerError, lzRental("active")).URL,
		"malformed body":     lzOracle(t, http.StatusOK, "{not json").URL,
		"other rental":       lzOracle(t, http.StatusOK, strings.Replace(lzRental("active"), `"rental_id":"`+lzLease+`"`, `"rental_id":"rental-9"`, 1)).URL,
		"oracle unreachable": downURL,
	} {
		tm := newTestTunnelManager(t)
		raNewGate(t, tm)
		lzEnable(t, tm, base)
		rec := lzRecord(t, "tkt-lz-unk", raTarget, lzLease)
		if err := tm.AdmitRelayResource(lzMsg(raTarget, lzLease, &rec), time.Now()); !errors.Is(err, ErrLeaseNotActive) {
			t.Fatalf("%s: admission = %v, want ErrLeaseNotActive", name, err)
		}
	}
}

// The live check never follows a redirect (pinned client).
func TestLeaseCheckNoRedirect(t *testing.T) {
	good := lzOracle(t, http.StatusOK, lzRental("active"))
	redir := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, good.URL+r.URL.Path, http.StatusFound)
	}))
	t.Cleanup(redir.Close)
	tm := newTestTunnelManager(t)
	raNewGate(t, tm)
	lzEnable(t, tm, redir.URL)
	rec := lzRecord(t, "tkt-lz-redir", raTarget, lzLease)
	if err := tm.AdmitRelayResource(lzMsg(raTarget, lzLease, &rec), time.Now()); !errors.Is(err, ErrLeaseNotActive) {
		t.Fatalf("redirected live check = %v, want ErrLeaseNotActive (redirect not followed)", err)
	}
}

// The live-check URL is https, or http to a loopback host; anything else is
// refused and changes nothing.
func TestLeaseCheckURLStrict(t *testing.T) {
	for _, u := range []string{
		"http://oracle.example.com",
		"http://10.0.0.5:8080",
		"ftp://127.0.0.1",
		"https://user:pw@oracle.example.com",
		"https://oracle.example.com/?x=1",
		"https://oracle.example.com/#f",
		"oracle.example.com",
		"https://" + strings.Repeat("a", 520) + ".com",
	} {
		tm := newTestTunnelManager(t)
		if err := tm.SetLeaseAdmission(LeaseAdmission{Enabled: true, CheckURL: u, CheckToken: lzToken}); !errors.Is(err, ErrLeaseAdmissionConfig) {
			t.Fatalf("check url %q: SetLeaseAdmission = %v, want ErrLeaseAdmissionConfig", u, err)
		}
		if tm.getLease() != nil {
			t.Fatalf("check url %q: a refused configuration changed the lease setting", u)
		}
	}
	for _, u := range []string{"https://oracle.example.com", "http://127.0.0.1:8090", "http://localhost:8090", "http://[::1]:8090"} {
		if err := newTestTunnelManager(t).SetLeaseAdmission(LeaseAdmission{Enabled: true, CheckURL: u, CheckToken: lzToken}); err != nil {
			t.Fatalf("check url %q refused: %v", u, err)
		}
	}
	for _, p := range []string{"knirv://dve", "knirv://dve/x"} {
		if err := newTestTunnelManager(t).SetLeaseAdmission(LeaseAdmission{Enabled: true, ResourcePrefix: p}); !errors.Is(err, ErrLeaseAdmissionConfig) {
			t.Fatalf("resource prefix %q (no trailing '/'): SetLeaseAdmission = %v, want ErrLeaseAdmissionConfig", p, err)
		}
	}
}

// R1 (V t2g): the Oracle rental read is internal, so the live check sends the
// internal token; a check URL without a token is refused at configuration time,
// a wrong token is refused by the Oracle (fail closed), and the token never
// appears in an error.
func TestLeaseLiveCheckSendsInternalToken(t *testing.T) {
	base := lzOracle(t, http.StatusOK, lzRental("active")).URL
	for _, tok := range []string{"", "   "} {
		tm := newTestTunnelManager(t)
		if err := tm.SetLeaseAdmission(LeaseAdmission{Enabled: true, CheckURL: base, CheckToken: tok}); !errors.Is(err, ErrLeaseAdmissionConfig) {
			t.Fatalf("check url with token %q: SetLeaseAdmission = %v, want ErrLeaseAdmissionConfig", tok, err)
		}
		if tm.getLease() != nil {
			t.Fatal("a check url without a token changed the lease setting")
		}
	}
	wrong := newTestTunnelManager(t)
	raNewGate(t, wrong)
	if err := wrong.SetLeaseAdmission(LeaseAdmission{Enabled: true, CheckURL: base, CheckToken: "wrong-token"}); err != nil {
		t.Fatal(err)
	}
	rec := lzRecord(t, "tkt-lz-tok-w", raTarget, lzLease)
	err := wrong.AdmitRelayResource(lzMsg(raTarget, lzLease, &rec), time.Now())
	if !errors.Is(err, ErrLeaseNotActive) {
		t.Fatalf("wrong token: admission = %v, want ErrLeaseNotActive", err)
	}
	if strings.Contains(err.Error(), "wrong-token") {
		t.Fatal("the internal token appears in an admission error")
	}
	right := newTestTunnelManager(t)
	raNewGate(t, right)
	lzEnable(t, right, base)
	rec2 := lzRecord(t, "tkt-lz-tok-r", raTarget, lzLease)
	if err := right.AdmitRelayResource(lzMsg(raTarget, lzLease, &rec2), time.Now()); err != nil {
		t.Fatalf("right token + active rental: admission = %v, want admitted", err)
	}
}

// The tunnel service applies Config.LeaseAdmission; the zero value is off and a
// refused configuration leaves lease admission off.
func TestServiceAppliesLeaseAdmission(t *testing.T) {
	off := NewService(&Config{}, zap.NewNop())
	if ls := off.tunnelManager.getLease(); ls == nil || ls.adm.Enabled {
		t.Fatalf("default service lease setting = %+v, want installed and off", ls)
	}
	on := NewService(&Config{LeaseAdmission: LeaseAdmission{Enabled: true}}, zap.NewNop())
	if ls := on.tunnelManager.getLease(); ls == nil || !ls.adm.Enabled || ls.adm.ResourcePrefix != DefaultLeaseResourcePrefix || ls.adm.Action != DefaultLeaseAction {
		t.Fatalf("enabled service lease setting = %+v, want on with defaults", ls)
	}
	for _, cfg := range []LeaseAdmission{
		{Enabled: true, CheckURL: "http://oracle.example.com", CheckToken: lzToken},
		{Enabled: true, CheckURL: "http://127.0.0.1:8090"},
	} {
		bad := NewService(&Config{LeaseAdmission: cfg}, zap.NewNop())
		if ls := bad.tunnelManager.getLease(); ls != nil && ls.adm.Enabled {
			t.Fatalf("a refused lease configuration (check url %q) left lease admission on", cfg.CheckURL)
		}
	}
}

func TestLeaseRefusalClassNames(t *testing.T) {
	for err, want := range map[error]string{
		ErrLeaseAdmissionOff:    "lease_off",
		ErrLeaseSelectorInvalid: "lease_selector",
		ErrLeaseNotActive:       "lease_inactive",
	} {
		if got := resourceRefusalClass(err); got != want {
			t.Errorf("class(%v) = %q, want %q", err, got, want)
		}
	}
}

// T-839: the default lease prefix is knirv://dve/. A legacy knirv://stem/ ticket
// (already stored or issued before the rename) still admits, renews and mixes
// with new tickets. Lookalikes are refused. A custom prefix does not accept legacy.
func TestLeaseLegacyPrefixCompat(t *testing.T) {
	tm := newTestTunnelManager(t)
	raNewGate(t, tm)
	lzEnable(t, tm, "")
	now := time.Now()
	legacy := func(id, resource string, maxUses uint32) signing.ResourceTicketRecord {
		return rgtSign(t, raRootPriv(), now, signing.ResourceTicket{
			TicketID: id, Resource: resource, Action: DefaultLeaseAction,
			ConnectionID: rgtConn, Audience: raAdm.Audience, MaxUses: maxUses, MaxSpendNRN: 1000, RootEpoch: 5,
		})
	}
	legacyRes := LegacyLeaseResourcePrefix + raTarget + "/lease/" + lzLease

	// Mixed: a legacy stored lease and a new-prefix lease both admit.
	old := legacy("tkt-cp-old", legacyRes, 1)
	if err := tm.AdmitRelayResource(lzMsg(raTarget, lzLease, &old), now); err != nil {
		t.Fatalf("legacy lease ticket must admit on read: %v", err)
	}
	nw := lzRecord(t, "tkt-cp-new", raTarget, lzLease)
	if err := tm.AdmitRelayResource(lzMsg(raTarget, lzLease, &nw), now); err != nil {
		t.Fatalf("new-prefix lease ticket must admit: %v", err)
	}

	// Renew: a legacy ticket with two uses admits twice, then is refused on uses.
	renew := legacy("tkt-cp-renew", legacyRes, 2)
	for i := 0; i < 2; i++ {
		if err := tm.AdmitRelayResource(lzMsg(raTarget, lzLease, &renew), now); err != nil {
			t.Fatalf("legacy renew use %d: %v", i+1, err)
		}
	}
	if err := tm.AdmitRelayResource(lzMsg(raTarget, lzLease, &renew), now); !errors.Is(err, ErrResourceTicketReused) {
		t.Fatalf("legacy renew past max_uses = %v, want ErrResourceTicketReused", err)
	}

	// Lookalikes and wrong scope are refused by the exact match.
	for i, c := range []struct{ name, res string }{
		{"stemx prefix", "knirv://stemx/" + raTarget + "/lease/" + lzLease},
		{"dvex prefix", "knirv://dvex/" + raTarget + "/lease/" + lzLease},
		{"dve without slash", "knirv://dve" + raTarget + "/lease/" + lzLease},
		{"legacy other lease", LegacyLeaseResourcePrefix + raTarget + "/lease/rental-2"},
		{"legacy other dev", LegacyLeaseResourcePrefix + "dev-other/lease/" + lzLease},
	} {
		rec := legacy(fmt.Sprintf("tkt-cp-bad-%d", i), c.res, 1)
		if err := tm.AdmitRelayResource(lzMsg(raTarget, lzLease, &rec), now); !errors.Is(err, ErrResourceTicketScope) {
			t.Fatalf("%s: lease admission = %v, want ErrResourceTicketScope", c.name, err)
		}
	}

	// A custom configured prefix does not accept the legacy default.
	if err := tm.SetLeaseAdmission(LeaseAdmission{Enabled: true, ResourcePrefix: "knirv://ops/"}); err != nil {
		t.Fatalf("SetLeaseAdmission custom prefix: %v", err)
	}
	custom := legacy("tkt-cp-custom-legacy", legacyRes, 1)
	if err := tm.AdmitRelayResource(lzMsg(raTarget, lzLease, &custom), now); !errors.Is(err, ErrResourceTicketScope) {
		t.Fatalf("custom prefix + legacy ticket = %v, want ErrResourceTicketScope", err)
	}
}
