package routes

import (
	"encoding/hex"
	"errors"
	"fmt"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	knirvsigning "github.com/guiperry/knirv-sdk-go/signing"
	"github.com/knirvcorp/knirvoracle/internal/oracle"
	"github.com/knirvcorp/knirvoracle/internal/oracle/crypto"
	"github.com/knirvcorp/knirvoracle/internal/oracle/governance"
	"github.com/knirvcorp/knirvoracle/internal/oracle/token"
	"github.com/knirvcorp/knirvoracle/internal/oracle/types"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"
)

// U3a (M0-R4 / §11 P1, card T-194): two REAL Oracle instances, one active and one
// standby, replicating over REAL HTTP (the production routes on an
// httptest.Server, the production replica.HTTPSource with signed pulls), then a
// REAL outage of the active node (its listener closed and the Oracle stopped).
//
// What it proves: after the outage the standby still holds exactly the state the
// active node had signed before it went down (head, state root, every spend hold
// view and the operator balance), it does not move on its own, it refuses every
// write route, and the over-cap rule still holds on the hydrated holds.
//
// What it does NOT prove (stated in the author report): this is one OS process,
// not a process kill; no standby is promoted to an active writer (the Oracle has
// no promotion path, mode is fixed at startup); the pull identity is a local test
// signer, not the OpenBao oracle-standby AppRole (no key/vault in tests); no root
// epoch is asserted (Q459, owner-held). Promotion is decided by the backend
// FailoverService, covered by TestTwoNodeFailoverRequiresQuorum/WithQuorum.

const outagePollInterval = 50 * time.Millisecond

// openOutageSpendHold escrows capAmount from the operator and registers it as the
// spend hold for connectionID on the active node.
func openOutageSpendHold(t *testing.T, o *oracle.Oracle, kp *crypto.KeyPair, connectionID string, capAmount int64) string {
	t.Helper()
	tok := o.GetNRNToken()
	holdID := token.SpendHoldIDForConnection(connectionID)
	expiry := time.Now().Add(time.Hour)
	hold := knirvsigning.BondHold{
		HoldID:         holdID,
		Operator:       kp.Address.String(),
		Amount:         big.NewInt(capAmount).String(),
		RootRegistryID: tok.RootRegistryID(),
		ExpiresAtUnix:  uint64(expiry.Unix()),
	}
	raw, err := hex.DecodeString(kp.PrivateKeyHex())
	if err != nil {
		t.Fatalf("operator key: %v", err)
	}
	signed, err := knirvsigning.SignMessage(raw, knirvsigning.MessageEnvelope{
		SchemaVersion: knirvsigning.MessageSchemaVersion,
		Domain:        knirvsigning.RegistryDomain,
		Purpose:       knirvsigning.PurposeBondHold,
		ChainID:       tok.ChainID(),
		Nonce:         "bond-hold:" + holdID,
		IssuedAtUnix:  time.Now().Unix(),
		ExpiresAtUnix: int64(hold.ExpiresAtUnix),
		Payload:       mustJSON(t, hold),
	})
	if err != nil {
		t.Fatalf("sign hold: %v", err)
	}
	if err := tok.SpendHold(connectionID, holdID, hold, signed, time.Now()); err != nil {
		t.Fatalf("spend hold %s: %v", connectionID, err)
	}
	return holdID
}

type outageHoldView struct {
	Cap, Spent, Status string
}

func holdViewOf(t *testing.T, o *oracle.Oracle, holdID string) outageHoldView {
	t.Helper()
	v, err := o.GetNRNToken().GetSpendHold(holdID)
	if err != nil {
		t.Fatalf("get spend hold %s: %v", holdID, err)
	}
	return outageHoldView{Cap: v.Cap.String(), Spent: v.Spent.String(), Status: v.Status}
}

func waitFor(t *testing.T, what string, timeout time.Duration, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(outagePollInterval)
	}
}

func TestStandbyKeepsSignedStateAfterActiveOutage(t *testing.T) {
	// ---- active node, serving the production routes over real HTTP ----
	active := newTestOracleWithMode(t, oracle.ModeActive)
	mux := http.NewServeMux()
	NewOracleRoutes(active, zap.NewNop()).RegisterRoutes(mux)
	server := httptest.NewServer(mux)
	serverClosed := false
	defer func() {
		if !serverClosed {
			server.Close()
		}
	}()

	// The standby's pull identity must be an active validator (AuthorizePull).
	pullKey, err := crypto.GenerateKeyPair()
	if err != nil {
		t.Fatal(err)
	}
	minStake := active.GetGovernanceSystem().GetNetworkParameters().MinValidatorStake
	if _, err := active.GetGovernanceSystem().RegisterValidator(&governance.ValidatorRegistration{
		Address:        pullKey.Address,
		PubKey:         []byte{0x02, 0x04},
		StakedAmount:   new(big.Int).Add(minStake, big.NewInt(1)),
		CommissionRate: 0.1,
	}); err != nil {
		t.Fatalf("register pull validator: %v", err)
	}
	rawPull, err := hex.DecodeString(pullKey.PrivateKeyHex())
	if err != nil {
		t.Fatal(err)
	}
	pullSigner, err := knirvsigning.NewLocalSigner(rawPull)
	if err != nil {
		t.Fatal(err)
	}

	// ---- business state on the active node: funded operator + 4 spend holds ----
	opKey, err := crypto.GenerateKeyPair()
	if err != nil {
		t.Fatal(err)
	}
	opAddr, err := types.AddressFromString(opKey.Address.String())
	if err != nil {
		t.Fatal(err)
	}
	tok := active.GetNRNToken()
	if _, err := tok.Mint(opAddr, big.NewInt(1_000_000)); err != nil {
		t.Fatalf("mint: %v", err)
	}
	holds := map[string]string{
		"open":    openOutageSpendHold(t, active, opKey, "conn-outage-open", 100),
		"partial": openOutageSpendHold(t, active, opKey, "conn-outage-partial", 100),
		"full":    openOutageSpendHold(t, active, opKey, "conn-outage-full", 60),
		"closed":  openOutageSpendHold(t, active, opKey, "conn-outage-closed", 100),
	}
	now := time.Now()
	if err := tok.CaptureWithReceipt(holds["partial"], "call-p1", "rcpt-p1", big.NewInt(40), now); err != nil {
		t.Fatalf("partial capture: %v", err)
	}
	if err := tok.CaptureWithReceipt(holds["full"], "call-f1", "rcpt-f1", big.NewInt(60), now); err != nil {
		t.Fatalf("full capture: %v", err)
	}
	if err := tok.CaptureWithReceipt(holds["closed"], "call-c1", "rcpt-c1", big.NewInt(25), now); err != nil {
		t.Fatalf("closed capture: %v", err)
	}
	if err := tok.CloseSpendHold(holds["closed"], now); err != nil {
		t.Fatalf("close hold: %v", err)
	}

	// Sign a head that covers all of the above.
	signedHead, err := active.Replication().ProduceHead()
	if err != nil {
		t.Fatalf("produce head: %v", err)
	}
	if signedHead.Head.StateRoot != active.StateRoot() {
		t.Fatalf("signed head root %s != active root %s", signedHead.Head.StateRoot, active.StateRoot())
	}
	want := map[string]outageHoldView{}
	for name, id := range holds {
		want[name] = holdViewOf(t, active, id)
	}
	wantBalance := tok.GetBalance(opAddr).String()
	wantRoot := active.StateRoot()

	// ---- standby node, pulling over HTTP with signed pulls ----
	standbyOwner, err := crypto.GenerateKeyPair()
	if err != nil {
		t.Fatal(err)
	}
	cfg := oracle.DefaultOracleConfig()
	cfg.Mode = oracle.ModeStandby
	cfg.OwnerPrivateKey = standbyOwner.PrivateKeyHex()
	cfg.DataDir = t.TempDir()
	cfg.DBBackend = "memory"
	cfg.ChainID = active.ChainID()
	cfg.ReplicationSources = []string{server.URL}
	cfg.ReplicationSigner = pullSigner
	cfg.ReplicationTrustAnchor = signedHead.Head.OwnerAddress
	cfg.ReplicationInterval = outagePollInterval
	standbyCore, standbyLogs := observer.New(zap.WarnLevel)
	standby, err := oracle.NewOracle(cfg, zap.New(standbyCore))
	if err != nil {
		t.Fatalf("new standby: %v", err)
	}
	if err := standby.Start(); err != nil {
		t.Fatalf("start standby: %v", err)
	}
	defer standby.Stop()

	synced := func() bool {
		return standby.ReplicaStatus().HeadSeq >= signedHead.Head.Seq && standby.StateRoot() == wantRoot
	}
	for deadline := time.Now().Add(30 * time.Second); !synced(); time.Sleep(outagePollInterval) {
		if time.Now().After(deadline) {
			entries := standbyLogs.All()
			last := make([]string, 0, 3)
			seen := map[string]bool{}
			for _, e := range entries {
				line := e.Message + " " + fmt.Sprint(e.ContextMap())
				if len(last) < 3 && !seen[line] && !strings.Contains(line, "no source ready") {
					seen[line] = true
					last = append(last, line)
				}
			}
			t.Fatalf("standby never reached the signed head (seq %d, root %s): status %+v, root %s, %d warn logs, last: %v",
				signedHead.Head.Seq, wantRoot, standby.ReplicaStatus(), standby.StateRoot(), len(entries), last)
		}
	}
	if st := standby.ReplicaStatus(); st.Diverged {
		t.Fatalf("standby diverged before the outage: %+v", st)
	}

	// ---- OUTAGE: the active node's listener goes away and the Oracle stops ----
	server.Close()
	serverClosed = true
	if err := active.Stop(); err != nil {
		t.Logf("active stop returned %v (outage proceeds)", err)
	}
	headAtOutage := standby.ReplicaStatus().HeadSeq

	// Give the standby several pull rounds against the dead source.
	time.Sleep(10 * outagePollInterval)

	// (a) signed state is kept exactly.
	st := standby.ReplicaStatus()
	if st.Diverged {
		t.Fatalf("standby marked diverged by a source outage: %+v", st)
	}
	if st.HeadSeq != headAtOutage || st.HeadSeq < signedHead.Head.Seq {
		t.Fatalf("standby head moved during the outage: at outage %d, now %d, signed %d", headAtOutage, st.HeadSeq, signedHead.Head.Seq)
	}
	if got := standby.StateRoot(); got != wantRoot {
		t.Fatalf("standby state root %s, want the pre-outage %s", got, wantRoot)
	}
	for name, id := range holds {
		if got := holdViewOf(t, standby, id); got != want[name] {
			t.Fatalf("%s hold on standby = %+v, want %+v", name, got, want[name])
		}
	}
	if got := standby.GetNRNToken().GetBalance(opAddr).String(); got != wantBalance {
		t.Fatalf("operator balance on standby = %s, want %s", got, wantBalance)
	}

	// (b) the standby refuses every write route (it is a failover ledger, not an authority).
	standbyMux := http.NewServeMux()
	NewOracleRoutes(standby, zap.NewNop()).RegisterRoutes(standbyMux)
	for _, path := range []string{"/oracle/v3/spend/hold", "/oracle/v3/spend/capture", "/oracle/v3/spend/close"} {
		rec := httptest.NewRecorder()
		standbyMux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, path, strings.NewReader(`{}`)))
		// The refusal must be the standby's own (503 + "oracle standby"), not
		// a 400 from the handler rejecting the empty body.
		if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "oracle standby") {
			t.Fatalf("standby did not refuse write route %s as standby: status %d body %q", path, rec.Code, rec.Body.String())
		}
	}

	// (c) the cap still binds on the hydrated holds: the partial hold has 60 left,
	// so 61 more cannot be captured, and a full hold cannot take one more unit.
	if err := standby.GetNRNToken().CaptureWithReceipt(holds["partial"], "call-p2", "rcpt-p2", big.NewInt(61), time.Now()); !errors.Is(err, token.ErrSpendHoldExhausted) {
		// The refusal must come from the cap check itself, not from a later
		// escrow or ledger-write failure on the standby.
		t.Fatalf("over-cap capture on the standby's partial hold: err = %v, want ErrSpendHoldExhausted", err)
	}
	if err := standby.GetNRNToken().CaptureWithReceipt(holds["full"], "call-f2", "rcpt-f2", big.NewInt(1), time.Now()); !errors.Is(err, token.ErrSpendHoldExhausted) {
		t.Fatalf("capture on the standby's fully captured hold: err = %v, want ErrSpendHoldExhausted", err)
	}
	if got := holdViewOf(t, standby, holds["partial"]); got != want["partial"] {
		t.Fatalf("refused captures changed the partial hold: %+v", got)
	}
}
