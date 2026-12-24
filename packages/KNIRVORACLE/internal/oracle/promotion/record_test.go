package promotion

import (
	"errors"
	"strings"
	"testing"
	"time"
)

const (
	testNet   = "knirv-testnet"
	testChain = "knirv-oracle-1"
	testOwner = "knirv1testowneraddress"
)

var (
	testHash  = strings.Repeat("ab", 32)
	testRoot  = strings.Repeat("cd", 32)
	testDecid = time.Unix(1765000000, 0)
)

func validRecord(t *testing.T) Record {
	t.Helper()
	r, err := NewRecord(testNet, testChain, testOwner, 7, 1234, testHash, testRoot, testDecid, DefaultVetoWindow)
	if err != nil {
		t.Fatalf("NewRecord: %v", err)
	}
	r.Authorisation.Signatures = []QuorumSignature{
		{Address: "knirv1validatora", PublicKey: "cHVi", Envelope: "ZW52", Signature: "c2ln"},
		{Address: "knirv1validatorb", PublicKey: "cHVi", Envelope: "ZW52", Signature: "c2ln"},
	}
	return r
}

func wantInvalid(t *testing.T, r Record, why string) {
	t.Helper()
	err := r.Validate()
	if err == nil {
		t.Fatalf("%s: record accepted", why)
	}
	if !errors.Is(err, ErrInvalidRecord) {
		t.Fatalf("%s: error %v does not wrap ErrInvalidRecord", why, err)
	}
}

func TestPromotionRecordGoldenEncoding(t *testing.T) {
	r, err := NewRecord(testNet, testChain, testOwner, 7, 1234, testHash, testRoot, testDecid, DefaultVetoWindow)
	if err != nil {
		t.Fatal(err)
	}
	got, err := Encode(r)
	if err != nil {
		t.Fatal(err)
	}
	want := `{"schema":"knirv.oracle.promotion.v1","network_id":"knirv-testnet","oracle_chain_id":"knirv-oracle-1",` +
		`"from_epoch":7,"to_epoch":8,"owner_address":"knirv1testowneraddress",` +
		`"base_head_hash":"` + testHash + `","base_head_seq":1234,"state_root":"` + testRoot + `",` +
		`"decided_at_unix":1765000000,"veto_window_seconds":900,"veto_deadline_unix":1765000900,` +
		`"authorisation":{"kind":"quorum","signatures":[]}}` + "\n"
	if string(got) != want {
		t.Fatalf("golden mismatch:\n got %s\nwant %s", got, want)
	}
	back, err := Decode(got)
	if err != nil {
		t.Fatalf("Decode(golden): %v", err)
	}
	again, err := Encode(back)
	if err != nil || string(again) != want {
		t.Fatalf("round trip changed bytes: %v\n%s", err, again)
	}
}

func TestRecordToEpochIsFromPlusOne(t *testing.T) {
	r := validRecord(t)
	if err := r.Validate(); err != nil {
		t.Fatalf("valid record refused: %v", err)
	}
	if r.ToEpoch != 8 {
		t.Fatalf("NewRecord to_epoch = %d, want 8", r.ToEpoch)
	}
	for _, to := range []uint64{7, 9, 10, 0} {
		bad := r
		bad.ToEpoch = to
		wantInvalid(t, bad, "to_epoch skip or reuse")
	}
	if _, err := NewRecord(testNet, testChain, testOwner, ^uint64(0), 1, testHash, testRoot, testDecid, DefaultVetoWindow); err == nil {
		t.Fatal("from_epoch MaxUint64 accepted")
	}
}

func TestRecordEpochZeroRefused(t *testing.T) {
	r := validRecord(t)
	r.FromEpoch, r.ToEpoch = 0, 1
	err := r.Validate()
	if !errors.Is(err, ErrEpochZero) || !errors.Is(err, ErrInvalidRecord) {
		t.Fatalf("epoch 0: got %v, want ErrEpochZero inside ErrInvalidRecord", err)
	}
}

func TestRecordVetoWindowBounds(t *testing.T) {
	for _, tc := range []struct {
		window time.Duration
		ok     bool
	}{
		{0, false},
		{time.Second, false},
		{4 * time.Minute, false},
		{MinVetoWindow, true},
		{DefaultVetoWindow, true},
		{MaxVetoWindow, true},
		{61 * time.Minute, false},
	} {
		_, err := NewRecord(testNet, testChain, testOwner, 7, 1234, testHash, testRoot, testDecid, tc.window)
		if (err == nil) != tc.ok {
			t.Fatalf("window %s: err=%v, want ok=%v", tc.window, err, tc.ok)
		}
	}
	r := validRecord(t)
	r.VetoWindowSeconds, r.VetoDeadlineUnix = 0, r.DecidedAtUnix
	wantInvalid(t, r, "window 0 (would turn D into B)")
	r = validRecord(t)
	r.VetoWindowSeconds, r.VetoDeadlineUnix = -900, r.DecidedAtUnix-900
	wantInvalid(t, r, "negative window")
}

func TestRecordVetoDeadlineMustMatch(t *testing.T) {
	r := validRecord(t)
	r.VetoDeadlineUnix--
	wantInvalid(t, r, "deadline earlier than decided+window")
	r = validRecord(t)
	r.DecidedAtUnix, r.VetoDeadlineUnix = 0, r.VetoWindowSeconds
	wantInvalid(t, r, "decided_at 0")
	r = validRecord(t)
	r.DecidedAtUnix = 1<<63 - 1
	r.VetoDeadlineUnix = r.DecidedAtUnix + r.VetoWindowSeconds
	wantInvalid(t, r, "decided_at overflowing the deadline")
}

func TestRecordRequiredFieldsAndHashes(t *testing.T) {
	base := validRecord(t)
	mut := map[string]func(*Record){
		"schema":          func(r *Record) { r.Schema = "knirv.oracle.promotion.v2" },
		"network empty":   func(r *Record) { r.NetworkID = "" },
		"chain empty":     func(r *Record) { r.OracleChainID = "" },
		"owner empty":     func(r *Record) { r.OwnerAddress = "" },
		"owner space":     func(r *Record) { r.OwnerAddress = "knirv1 x" },
		"owner long":      func(r *Record) { r.OwnerAddress = strings.Repeat("a", MaxIDLen+1) },
		"base hash upper": func(r *Record) { r.BaseHeadHash = strings.ToUpper(testHash) },
		"base hash short": func(r *Record) { r.BaseHeadHash = testHash[:62] },
		"base hash empty": func(r *Record) { r.BaseHeadHash = "" },
		"state root junk": func(r *Record) { r.StateRoot = strings.Repeat("zz", 32) },
		"base seq zero":   func(r *Record) { r.BaseHeadSeq = 0 },
	}
	for name, f := range mut {
		r := base
		f(&r)
		wantInvalid(t, r, name)
	}
}

func TestRecordAuthorisationShape(t *testing.T) {
	r := validRecord(t)
	r.Authorisation.Kind = "owner"
	wantInvalid(t, r, "kind owner")
	r = validRecord(t)
	r.Authorisation.Signatures = nil
	wantInvalid(t, r, "nil signatures")
	r = validRecord(t)
	r.Authorisation.Signatures[1].Address = r.Authorisation.Signatures[0].Address
	wantInvalid(t, r, "duplicate signer counts twice")
	r = validRecord(t)
	r.Authorisation.Signatures[0].Signature = ""
	wantInvalid(t, r, "empty signature")
	r = validRecord(t)
	r.Authorisation.Signatures = make([]QuorumSignature, MaxSignatures+1)
	wantInvalid(t, r, "too many signatures")
}

func TestRecordLifecycleMarkers(t *testing.T) {
	r := validRecord(t)
	if r.State() != StatePending {
		t.Fatalf("state %s, want pending", r.State())
	}
	p := r
	p.PromotedAtUnix = r.VetoDeadlineUnix
	if err := p.Validate(); err != nil || p.State() != StatePromoted {
		t.Fatalf("promoted at the deadline: %v %s", err, p.State())
	}
	early := r
	early.PromotedAtUnix = r.VetoDeadlineUnix - 1
	wantInvalid(t, early, "promoted before the veto deadline")
	both := p
	both.AbortedAtUnix, both.AbortReason = r.DecidedAtUnix+1, "operator cancel"
	wantInvalid(t, both, "promoted and aborted")
	a := r
	a.AbortedAtUnix = r.DecidedAtUnix + 1
	wantInvalid(t, a, "aborted without reason")
	a.AbortReason = "operator cancel"
	if err := a.Validate(); err != nil || a.State() != StateAborted {
		t.Fatalf("aborted: %v %s", err, a.State())
	}
	reasonOnly := r
	reasonOnly.AbortReason = "x"
	wantInvalid(t, reasonOnly, "reason without abort")
}

func TestRecordDecodeStrict(t *testing.T) {
	good, err := Encode(validRecord(t))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Decode(good); err != nil {
		t.Fatalf("good record refused: %v", err)
	}
	unknown := strings.Replace(string(good), `"schema":`, `"grant":"x","schema":`, 1)
	if _, err := Decode([]byte(unknown)); !errors.Is(err, ErrInvalidRecord) {
		t.Fatalf("unknown field: got %v", err)
	}
	if _, err := Decode(append(good, []byte("{}")...)); !errors.Is(err, ErrInvalidRecord) {
		t.Fatalf("trailing data: got %v", err)
	}
	big := make([]byte, MaxRecordBytes+1)
	if _, err := Decode(big); !errors.Is(err, ErrInvalidRecord) {
		t.Fatalf("oversize: got %v", err)
	}
	bad := strings.Replace(string(good), `"to_epoch":8`, `"to_epoch":9`, 1)
	if _, err := Decode([]byte(bad)); !errors.Is(err, ErrInvalidRecord) {
		t.Fatalf("decoded record not validated: got %v", err)
	}
}

func TestSigningPayloadIgnoresSignaturesAndMarkers(t *testing.T) {
	r := validRecord(t)
	want, err := r.SigningPayload()
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(want), "knirv1validatora") {
		t.Fatalf("signing payload carries a signature: %s", want)
	}
	r2 := r
	r2.Authorisation.Signatures = r.Authorisation.Signatures[:1]
	r2.PromotedAtUnix = r.VetoDeadlineUnix
	got, err := r2.SigningPayload()
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(want) {
		t.Fatalf("payload changed with signatures/markers:\n%s\n%s", got, want)
	}
	r3 := r
	r3.ToEpoch, r3.FromEpoch = 9, 8
	other, _ := r3.SigningPayload()
	if string(other) == string(want) {
		t.Fatal("payload does not bind the epochs")
	}
}

func curHead() HeadRef {
	return HeadRef{NetworkID: testNet, OracleChainID: testChain, Epoch: 7, Seq: 1234, Hash: testHash, StateRoot: testRoot}
}

func TestAdmitRefusesSecondPendingPromotion(t *testing.T) {
	r := validRecord(t)
	if err := Admit(r, nil, curHead()); err != nil {
		t.Fatalf("first promotion refused: %v", err)
	}
	pending := validRecord(t)
	if err := Admit(r, &pending, curHead()); !errors.Is(err, ErrPromotionPending) {
		t.Fatalf("second promotion while pending: got %v, want ErrPromotionPending", err)
	}
	aborted := validRecord(t)
	aborted.AbortedAtUnix, aborted.AbortReason = aborted.DecidedAtUnix+1, "operator cancel"
	later := laterDecision(t, 7, 1234, testHash, testRoot)
	if err := Admit(later, &aborted, curHead()); err != nil {
		t.Fatalf("a later promotion after an aborted one refused: %v", err)
	}
	marked := r
	marked.PromotedAtUnix = r.VetoDeadlineUnix
	if err := Admit(marked, nil, curHead()); !errors.Is(err, ErrInvalidRecord) {
		t.Fatalf("an already-promoted record admitted as new: %v", err)
	}
}

func TestAdmitRefusesReplayedRecord(t *testing.T) {
	r := validRecord(t)
	for name, f := range map[string]func(*HeadRef){
		"head hash":  func(h *HeadRef) { h.Hash = strings.Repeat("ef", 32) },
		"head seq":   func(h *HeadRef) { h.Seq = 1235 },
		"epoch":      func(h *HeadRef) { h.Epoch = 8 },
		"state root": func(h *HeadRef) { h.StateRoot = strings.Repeat("01", 32) },
	} {
		h := curHead()
		f(&h)
		if err := Admit(r, nil, h); !errors.Is(err, ErrReplay) {
			t.Fatalf("%s differs: got %v, want ErrReplay", name, err)
		}
	}
	h := curHead()
	h.NetworkID = "other"
	if err := Admit(r, nil, h); !errors.Is(err, ErrWrongNetwork) {
		t.Fatalf("other network: got %v", err)
	}
	h = curHead()
	h.Epoch = 0
	if err := Admit(r, nil, h); !errors.Is(err, ErrEpochZero) {
		t.Fatalf("head epoch 0: got %v", err)
	}
}

// laterDecision is a pending record decided one minute after testDecid.
func laterDecision(t *testing.T, from, seq uint64, hash, root string) Record {
	t.Helper()
	r, err := NewRecord(testNet, testChain, testOwner, from, seq, hash, root, testDecid.Add(time.Minute), DefaultVetoWindow)
	if err != nil {
		t.Fatalf("NewRecord: %v", err)
	}
	r.Authorisation.Signatures = []QuorumSignature{{Address: "knirv1validatora", PublicKey: "cHVi", Envelope: "ZW52", Signature: "c2ln"}}
	return r
}

// V R1: the fsynced promoted record wins over a lagging head file, so a new
// record from below the promoted epoch is refused (no epoch minted twice);
// the next promotion from the promoted epoch is admitted.
func TestAdmitRefusesBelowPromotedRecord(t *testing.T) {
	promoted := validRecord(t)
	promoted.PromotedAtUnix = promoted.VetoDeadlineUnix
	again := laterDecision(t, 7, 1234, testHash, testRoot)
	if err := Admit(again, &promoted, curHead()); !errors.Is(err, ErrStaleRecord) {
		t.Fatalf("below a promoted record: got %v, want ErrStaleRecord", err)
	}
	hash8, root8 := strings.Repeat("12", 32), strings.Repeat("34", 32)
	next := laterDecision(t, 8, 1300, hash8, root8)
	head8 := HeadRef{NetworkID: testNet, OracleChainID: testChain, Epoch: 8, Seq: 1300, Hash: hash8, StateRoot: root8}
	if err := Admit(next, &promoted, head8); err != nil {
		t.Fatalf("next promotion 8->9 after a promoted 7->8 refused: %v", err)
	}
	other := promoted
	other.NetworkID = "other"
	if err := Admit(next, &other, head8); !errors.Is(err, ErrWrongNetwork) {
		t.Fatalf("stored record for another network: got %v, want ErrWrongNetwork", err)
	}
}

// V N1: a replayed copy of an aborted decision cannot restart; a later decision
// on the same head can, and a record below the aborted base cannot.
func TestAdmitRefusesReplayedAbortedDecision(t *testing.T) {
	r := validRecord(t)
	aborted := r
	aborted.AbortedAtUnix, aborted.AbortReason = r.DecidedAtUnix+1, "operator cancel"
	if err := Admit(r, &aborted, curHead()); !errors.Is(err, ErrReplay) {
		t.Fatalf("replayed aborted decision: got %v, want ErrReplay", err)
	}
	if err := Admit(laterDecision(t, 7, 1234, testHash, testRoot), &aborted, curHead()); err != nil {
		t.Fatalf("later decision after an abort refused: %v", err)
	}
	high := aborted
	high.FromEpoch, high.ToEpoch = 9, 10
	if err := Admit(laterDecision(t, 7, 1234, testHash, testRoot), &high, curHead()); !errors.Is(err, ErrStaleRecord) {
		t.Fatalf("below an aborted record: got %v, want ErrStaleRecord", err)
	}
}
