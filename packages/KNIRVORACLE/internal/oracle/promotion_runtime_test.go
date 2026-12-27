package oracle

import (
	"bytes"
	"encoding/hex"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/guiperry/knirv-sdk-go/signing"
	"github.com/knirvcorp/knirvoracle/internal/oracle/promotion"
)

// T-222 E3a runtime tests. Synthetic values only: fixed hex, no keys, no vault.

var (
	prNet    = "knirv-testnet"
	prChain  = "knirv-oracle-1"
	prOwner  = "knirv1testowneraddress"
	prHash   = strings.Repeat("ab", 32)
	prRoot   = strings.Repeat("cd", 32)
	prDecide = time.Unix(1765000000, 0)
)

func prHead() promotion.HeadRef {
	return promotion.HeadRef{NetworkID: prNet, OracleChainID: prChain, Epoch: 7, Seq: 1234, Hash: prHash, StateRoot: prRoot}
}

func prRecord(t *testing.T) promotion.Record {
	t.Helper()
	r, err := promotion.NewRecord(prNet, prChain, prOwner, 7, 1234, prHash, prRoot, prDecide, promotion.DefaultVetoWindow)
	if err != nil {
		t.Fatalf("NewRecord: %v", err)
	}
	return r
}

type prVerifier struct {
	mu   sync.Mutex
	err  error
	seen []promotion.HeadRef
}

func (v *prVerifier) VerifyPromotionQuorum(_ promotion.Record, base promotion.HeadRef) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.seen = append(v.seen, base)
	return v.err
}

type prEnv struct {
	dir       string
	mode      string
	persisted uint64
	headErr   error
	now       time.Time
}

func (e *prEnv) deps() promotionDeps {
	return promotionDeps{
		dir:            e.dir,
		networkID:      prNet,
		chainID:        prChain,
		mode:           e.mode,
		persistedEpoch: func() uint64 { return e.persisted },
		verifiedHead: func() (promotion.HeadRef, error) {
			if e.headErr != nil {
				return promotion.HeadRef{}, e.headErr
			}
			return prHead(), nil
		},
		now: func() time.Time { return e.now },
	}
}

func newPrEnv(t *testing.T, mode string) *prEnv {
	return &prEnv{dir: t.TempDir(), mode: mode, persisted: 7, now: prDecide.Add(time.Minute)}
}

func prRuntime(t *testing.T, e *prEnv) *promotionRuntime {
	t.Helper()
	p, err := newPromotionRuntime(e.deps())
	if err != nil {
		t.Fatalf("newPromotionRuntime: %v", err)
	}
	return p
}

func storedRecord(t *testing.T, dir string) *promotion.Record {
	t.Helper()
	rec, err := promotion.ReadRecord(dir)
	if err != nil {
		t.Fatalf("ReadRecord: %v", err)
	}
	return rec
}

func TestPromotionSubmitRefusedWithoutQuorumVerifier(t *testing.T) {
	e := newPrEnv(t, ModeStandby)
	p := prRuntime(t, e)
	if err := p.Submit(prRecord(t)); !errors.Is(err, ErrNoValidatorSet) {
		t.Fatalf("no verifier: got %v, want ErrNoValidatorSet", err)
	}
	if rec := storedRecord(t, e.dir); rec != nil {
		t.Fatalf("a record was stored without a quorum verifier: %+v", rec)
	}
}

func TestPromotionSubmitStoresDurableRecord(t *testing.T) {
	e := newPrEnv(t, ModeStandby)
	p := prRuntime(t, e)
	v := &prVerifier{}
	p.SetQuorumVerifier(v)
	r := prRecord(t)
	if err := p.Submit(r); err != nil {
		t.Fatalf("submit: %v", err)
	}
	got := storedRecord(t, e.dir)
	if got == nil || got.ToEpoch != 8 || got.State() != promotion.StatePending {
		t.Fatalf("record not durable: %+v", got)
	}
	if len(v.seen) != 1 || v.seen[0] != prHead() {
		t.Fatalf("verifier saw %+v, want the verified head", v.seen)
	}
	st := p.Status()
	if st.State != "pending" || st.Action != string(promotion.ActionVetoWindow) || st.ReadyToSwap {
		t.Fatalf("status after submit = %+v, want pending veto_window not ready", st)
	}
}

func TestPromotionSubmitRefusedOnActive(t *testing.T) {
	e := newPrEnv(t, ModeActive)
	p := prRuntime(t, e)
	p.SetQuorumVerifier(&prVerifier{})
	if err := p.Submit(prRecord(t)); !errors.Is(err, ErrPromotionNotStandby) {
		t.Fatalf("submit on an active node: got %v, want ErrPromotionNotStandby", err)
	}
	if rec := storedRecord(t, e.dir); rec != nil {
		t.Fatalf("an active node stored a promotion record: %+v", rec)
	}
}

func TestPromotionSubmitRefusedWhenDiverged(t *testing.T) {
	e := newPrEnv(t, ModeStandby)
	e.headErr = errors.New("mirror is diverged")
	p := prRuntime(t, e)
	p.SetQuorumVerifier(&prVerifier{})
	if err := p.Submit(prRecord(t)); !errors.Is(err, ErrPromotionDiverged) {
		t.Fatalf("diverged mirror: got %v, want ErrPromotionDiverged", err)
	}
	if rec := storedRecord(t, e.dir); rec != nil {
		t.Fatalf("a diverged standby stored a record: %+v", rec)
	}
}

func TestPromotionSubmitRefusesQuorumFailure(t *testing.T) {
	e := newPrEnv(t, ModeStandby)
	p := prRuntime(t, e)
	p.SetQuorumVerifier(&prVerifier{err: errors.New("below 2/3 of stake")})
	if err := p.Submit(prRecord(t)); err == nil || !strings.Contains(err.Error(), "quorum refused") {
		t.Fatalf("quorum failure: got %v, want a quorum refusal", err)
	}
	if rec := storedRecord(t, e.dir); rec != nil {
		t.Fatalf("a record without quorum was stored: %+v", rec)
	}
}

func TestPromotionSubmitRefusesReplay(t *testing.T) {
	e := newPrEnv(t, ModeStandby)
	p := prRuntime(t, e)
	p.SetQuorumVerifier(&prVerifier{})
	r, err := promotion.NewRecord(prNet, prChain, prOwner, 7, 1200, prHash, prRoot, prDecide, promotion.DefaultVetoWindow)
	if err != nil {
		t.Fatal(err)
	}
	if err := p.Submit(r); !errors.Is(err, promotion.ErrReplay) {
		t.Fatalf("replay of an older base: got %v, want ErrReplay", err)
	}
	if rec := storedRecord(t, e.dir); rec != nil {
		t.Fatalf("a replayed record was stored: %+v", rec)
	}
}

func TestPromotionSubmitRefusesSecondPending(t *testing.T) {
	e := newPrEnv(t, ModeStandby)
	p := prRuntime(t, e)
	p.SetQuorumVerifier(&prVerifier{})
	if err := p.Submit(prRecord(t)); err != nil {
		t.Fatal(err)
	}
	if err := p.Submit(prRecord(t)); !errors.Is(err, promotion.ErrPromotionPending) {
		t.Fatalf("second submit while pending: got %v, want ErrPromotionPending", err)
	}
}

// withAdoption turns the adoption seam on for one test (the adoption unit will
// set it for real).
func withAdoption(t *testing.T) {
	t.Helper()
	activeAdoptionAvailable = true
	t.Cleanup(func() { activeAdoptionAvailable = false })
}

func TestPromotionReadyToSwapOnlyAfterDeadline(t *testing.T) {
	withAdoption(t)
	e := newPrEnv(t, ModeStandby)
	p := prRuntime(t, e)
	p.SetQuorumVerifier(&prVerifier{})
	r := prRecord(t)
	if err := p.Submit(r); err != nil {
		t.Fatal(err)
	}
	e.now = time.Unix(r.VetoDeadlineUnix-1, 0)
	if st := p.Status(); st.ReadyToSwap || st.Action != string(promotion.ActionVetoWindow) {
		t.Fatalf("ready_to_swap before the deadline: %+v", st)
	}
	e.now = time.Unix(r.VetoDeadlineUnix, 0)
	st := p.Status()
	if !st.ReadyToSwap || st.Action != string(promotion.ActionPending) || st.Epoch != 7 {
		t.Fatalf("at the deadline: %+v, want promotion_pending at 7 and ready_to_swap", st)
	}
	// A restart keeps the same deadline (v2-b): a fresh runtime reads the record.
	e.now = time.Unix(r.VetoDeadlineUnix-1, 0)
	if st := prRuntime(t, e).Status(); st.ReadyToSwap || st.VetoDeadlineUnix != r.VetoDeadlineUnix {
		t.Fatalf("after restart: %+v, want the same deadline and not ready", st)
	}
}

func TestPromotionCancelMarksAborted(t *testing.T) {
	e := newPrEnv(t, ModeStandby)
	p := prRuntime(t, e)
	p.SetQuorumVerifier(&prVerifier{})
	r := prRecord(t)
	if err := p.Submit(r); err != nil {
		t.Fatal(err)
	}
	if err := p.Cancel("operator saw the old active recover"); err != nil {
		t.Fatalf("cancel: %v", err)
	}
	got := storedRecord(t, e.dir)
	if got == nil || got.State() != promotion.StateAborted {
		t.Fatalf("cancel not durable: %+v", got)
	}
	if st := p.Status(); st.State != "aborted" || st.ReadyToSwap {
		t.Fatalf("status after cancel = %+v", st)
	}
	// The same decision cannot be replayed after the cancel (E1 admitAfter).
	if err := p.Submit(r); !errors.Is(err, promotion.ErrReplay) {
		t.Fatalf("replayed cancelled decision: got %v, want ErrReplay", err)
	}
	if err := p.Cancel(""); !errors.Is(err, ErrPromotionNothingPending) {
		t.Fatalf("second cancel: got %v, want ErrPromotionNothingPending", err)
	}
}

func TestPromotionCancelRefusedOnActive(t *testing.T) {
	e := newPrEnv(t, ModeActive)
	p := prRuntime(t, e)
	if err := p.Cancel("x"); !errors.Is(err, ErrPromotionNotStandby) {
		t.Fatalf("cancel on active: got %v, want ErrPromotionNotStandby", err)
	}
}

// writeRecordAs stores a record directly, as a previous run would have left it.
func writeRecordAs(t *testing.T, dir string, r promotion.Record) {
	t.Helper()
	if err := promotion.WriteRecord(dir, r); err != nil {
		t.Fatalf("WriteRecord: %v", err)
	}
}

func TestActiveStartRefusedOnSignFirst(t *testing.T) {
	e := newPrEnv(t, ModeActive)
	r := prRecord(t)
	writeRecordAs(t, e.dir, r)
	e.now = time.Unix(r.VetoDeadlineUnix+60, 0)
	if _, err := newPromotionRuntime(e.deps()); !errors.Is(err, ErrPromotionAdoptionMissing) {
		t.Fatalf("sign_first on active: got %v, want ErrPromotionAdoptionMissing", err)
	}
}

func TestActiveStartRefusedInsideVetoWindow(t *testing.T) {
	e := newPrEnv(t, ModeActive)
	r := prRecord(t)
	writeRecordAs(t, e.dir, r)
	e.now = time.Unix(r.VetoDeadlineUnix-60, 0)
	if _, err := newPromotionRuntime(e.deps()); !errors.Is(err, ErrPromotionVetoWindowActive) {
		t.Fatalf("active role inside the veto window: got %v, want ErrPromotionVetoWindowActive", err)
	}
}

func TestActiveStartContinuesOnFinishedRecords(t *testing.T) {
	e := newPrEnv(t, ModeActive)
	r := prRecord(t)
	r.PromotedAtUnix = r.VetoDeadlineUnix
	writeRecordAs(t, e.dir, r)
	e.persisted = 7
	p, err := newPromotionRuntime(e.deps())
	if err != nil {
		t.Fatalf("promoted record on active: %v", err)
	}
	if st := p.Status(); st.Action != string(promotion.ActionContinue) || st.Epoch != 8 {
		t.Fatalf("promoted record: %+v, want continue at 8 (the record wins, n2)", st)
	}
	e2 := newPrEnv(t, ModeActive)
	a := prRecord(t)
	a.AbortedAtUnix, a.AbortReason = a.DecidedAtUnix+1, "operator cancel"
	writeRecordAs(t, e2.dir, a)
	if _, err := newPromotionRuntime(e2.deps()); err != nil {
		t.Fatalf("aborted record below its to_epoch on active: %v", err)
	}
}

func TestAbortedRecordWithHeadAtToEpochRefused(t *testing.T) {
	e := newPrEnv(t, ModeActive)
	a := prRecord(t)
	a.AbortedAtUnix, a.AbortReason = a.DecidedAtUnix+1, "operator cancel"
	writeRecordAs(t, e.dir, a)
	e.persisted = a.ToEpoch
	if _, err := newPromotionRuntime(e.deps()); !errors.Is(err, ErrPromotionInconsistent) {
		t.Fatalf("aborted with head at to_epoch: got %v, want ErrPromotionInconsistent", err)
	}
	// A standby starts (it never signs) and reports the inconsistency.
	e.mode = ModeStandby
	p, err := newPromotionRuntime(e.deps())
	if err != nil {
		t.Fatalf("standby start: %v", err)
	}
	if st := p.Status(); !strings.Contains(st.Error, "promotion_inconsistent") || st.ReadyToSwap {
		t.Fatalf("standby status = %+v, want the inconsistency reported", st)
	}
}

func TestStandbyReportsForeignNetworkRecord(t *testing.T) {
	e := newPrEnv(t, ModeStandby)
	writeRecordAs(t, e.dir, prRecord(t))
	other := &prEnv{dir: e.dir, mode: ModeStandby, persisted: 7, now: e.now}
	d := other.deps()
	d.networkID = "other-net"
	p, err := newPromotionRuntime(d)
	if err != nil {
		t.Fatalf("standby start with a foreign record: %v", err)
	}
	if st := p.Status(); st.Error == "" || st.ReadyToSwap {
		t.Fatalf("a foreign-network record must be reported, never ready: %+v", st)
	}
}

func TestPromotionConcurrentSubmitOneWins(t *testing.T) {
	e := newPrEnv(t, ModeStandby)
	p := prRuntime(t, e)
	p.SetQuorumVerifier(&prVerifier{})
	r := prRecord(t)
	const n = 16
	var wg sync.WaitGroup
	start := make(chan struct{})
	errs := make([]error, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			errs[i] = p.Submit(r)
		}(i)
	}
	close(start)
	wg.Wait()
	ok := 0
	for _, err := range errs {
		switch {
		case err == nil:
			ok++
		case errors.Is(err, promotion.ErrPromotionPending):
		default:
			t.Fatalf("concurrent submit: unexpected %v", err)
		}
	}
	if ok != 1 {
		t.Fatalf("concurrent submit: %d writers succeeded, want exactly 1", ok)
	}
	if storedRecord(t, e.dir) == nil {
		t.Fatal("concurrent submit: no record stored")
	}
}

// TestPromotionNotReadyWhileAdoptionMissing: V t2f R1. A pending record past its
// deadline would resume on the active as sign_first, which the active refuses
// (ErrPromotionAdoptionMissing). So while adoption is not built the standby never
// reports ready_to_swap, and the launcher preflight refuses the swap.
func TestPromotionNotReadyWhileAdoptionMissing(t *testing.T) {
	e := newPrEnv(t, ModeStandby)
	p := prRuntime(t, e)
	p.SetQuorumVerifier(&prVerifier{})
	r := prRecord(t)
	if err := p.Submit(r); err != nil {
		t.Fatal(err)
	}
	e.now = time.Unix(r.VetoDeadlineUnix, 0)
	st := p.Status()
	if st.ReadyToSwap {
		t.Fatalf("pending past the deadline is ready while adoption is missing: %+v", st)
	}
	if st.Action != string(promotion.ActionPending) || !strings.Contains(st.Error, "promotion_adoption_missing") {
		t.Fatalf("status = %+v, want promotion_pending with the promotion_adoption_missing error", st)
	}
}

// prVetoKey is a synthetic owner veto key: a fixed scalar and the compressed
// public key learned through one SDK canonical signature (no key material).
func prVetoKey(t *testing.T, seed byte) ([]byte, string) {
	t.Helper()
	priv := bytes.Repeat([]byte{seed}, 32)
	msg, err := signing.SignMessage(priv, signing.MessageEnvelope{
		SchemaVersion: signing.MessageSchemaVersion, Domain: signing.OracleDomain, Purpose: promotion.PurposeVeto,
		ChainID: prChain, Nonce: "probe", IssuedAtUnix: prDecide.Unix(), ExpiresAtUnix: prDecide.Add(time.Hour).Unix(),
		Payload: []byte("probe"),
	})
	if err != nil {
		t.Fatalf("SignMessage: %v", err)
	}
	return priv, hex.EncodeToString(msg.PublicKey)
}

// TestVetoBeforeSwapStopsReadiness: an owner veto received inside the window
// aborts the pending record. At the deadline the pre-swap re-read then reports
// it aborted and never ready_to_swap, also after a restart. The control runtime
// with no veto is ready at the same instant, so the refusal comes from the veto.
func TestVetoBeforeSwapStopsReadiness(t *testing.T) {
	withAdoption(t)
	ownerPriv, ownerPub := prVetoKey(t, 0x11)
	_, rootPub := prVetoKey(t, 0x22)

	e := newPrEnv(t, ModeStandby)
	p := prRuntime(t, e)
	p.SetQuorumVerifier(&prVerifier{})
	r := prRecord(t)
	if err := p.Submit(r); err != nil {
		t.Fatal(err)
	}
	p.SetVetoKey(promotion.VetoKey{KeyEpoch: 0, Key: ownerPub}, rootPub)
	h, err := promotion.RecordHash(r)
	if err != nil {
		t.Fatal(err)
	}
	msg, err := promotion.SignVeto(ownerPriv, promotion.PromotionVeto{
		Schema: promotion.VetoSchema, NetworkID: prNet, OracleChainID: prChain,
		PromotionRecordHash: h, ToEpoch: r.ToEpoch, Nonce: "veto-pre-swap",
	}, "env-veto-pre-swap", prDecide, prDecide.Add(time.Hour))
	if err != nil {
		t.Fatalf("SignVeto: %v", err)
	}
	e.now = time.Unix(r.VetoDeadlineUnix-1, 0)
	if err := p.SubmitVeto(msg); err != nil {
		t.Fatalf("owner veto inside the window refused: %v", err)
	}

	e.now = time.Unix(r.VetoDeadlineUnix, 0)
	st := p.Status()
	if st.ReadyToSwap || st.State != "aborted" || st.AbortReason != "owner veto" {
		t.Fatalf("pre-swap read after veto: %+v, want aborted by owner veto and not ready", st)
	}
	if st := prRuntime(t, e).Status(); st.ReadyToSwap || st.State != "aborted" {
		t.Fatalf("after restart: %+v, want aborted and not ready", st)
	}

	ec := newPrEnv(t, ModeStandby)
	pc := prRuntime(t, ec)
	pc.SetQuorumVerifier(&prVerifier{})
	rc := prRecord(t)
	if err := pc.Submit(rc); err != nil {
		t.Fatal(err)
	}
	ec.now = time.Unix(rc.VetoDeadlineUnix, 0)
	if st := pc.Status(); !st.ReadyToSwap {
		t.Fatalf("control without veto: %+v, want ready_to_swap at the deadline", st)
	}
}
