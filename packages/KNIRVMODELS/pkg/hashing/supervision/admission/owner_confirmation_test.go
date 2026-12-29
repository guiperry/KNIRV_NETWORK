package admission

import (
	"crypto/hmac"
	"crypto/sha256"
	"errors"
	"testing"
	"time"

	"knirvmodels/pkg/hashing/schema"
)

// T-881 AT1.1 tests. The verifier is a test double: an HMAC over override_id. It stands
// in for the injected OwnerConfirmationVerifier; the canonical SDK verifier is T-1009.

type hmacOwnerVerifier struct{ key []byte }

func (h hmacOwnerVerifier) mac(ov *schema.OwnerOverride) []byte {
	m := hmac.New(sha256.New, h.key)
	m.Write([]byte(ov.OverrideID))
	return m.Sum(nil)
}

func (h hmacOwnerVerifier) sign(ov *schema.OwnerOverride) OwnerSignature {
	return OwnerSignature{Signer: "owner", Signature: h.mac(ov)}
}

func (h hmacOwnerVerifier) VerifyOwnerSignature(ov *schema.OwnerOverride, sig OwnerSignature, _ time.Time) error {
	if !hmac.Equal(h.mac(ov), sig.Signature) {
		return errors.New("test double: signature does not match override_id")
	}
	return nil
}

var testNow = time.Unix(1_800_000_000, 0)

func ownerOverrideFixture() *schema.OwnerOverride {
	ov := &schema.OwnerOverride{
		SchemaVersion:      schema.SupervisionSchemaVersion,
		AnchorEpisodeID:    "ep-anchor-1",
		Rejected:           schema.OverrideDecision{Action: "approve", NextPhase: "build"},
		Chosen:             schema.OverrideDecision{Action: "revise", NextPhase: "plan"},
		Reason:             "plan was missing the rollback step",
		LabelSource:        schema.LabelSourceHumanReview,
		ConfirmationDigest: "sha256:confirm-1",
		DVEID:              "dve-1",
		CortexID:           "cortex-owner",
	}
	ov.Review.Status = schema.ReviewStatusApproved
	ov.Review.RubricVersion = schema.OwnerConfirmationRubricV1
	ov.Review.Reviewer = ov.CortexID
	ov.OverrideID = ov.ComputeOwnerOverrideID()
	return ov
}

// relabel recomputes override_id after a field change, as a forger would.
func relabel(ov *schema.OwnerOverride) *schema.OwnerOverride {
	ov.OverrideID = ov.ComputeOwnerOverrideID()
	return ov
}

func contrastInput(ov *schema.OwnerOverride, c Confirmation) Input {
	o := schema.OutcomeLabel{
		Verified:      true,
		TestsPassed:   true,
		HumanOverride: true,
		Override:      &schema.OverrideInfo{HumanAction: ov.Chosen.Action, HumanNextPhase: string(ov.Chosen.NextPhase), VTScope: schema.OverrideVTScopeHumanPath},
	}
	return Input{Outcome: o, Confirmation: &c}
}

func admitted(ov *schema.OwnerOverride, c Confirmation) Class {
	cl, _ := Classify(contrastInput(ov, c))
	return cl
}

func TestOwnerSignedCorrectionAdmits(t *testing.T) {
	ov := ownerOverrideFixture()
	v := hmacOwnerVerifier{key: []byte("k1")}
	cf, err := VerifyOwnerConfirmation(v, ov, v.sign(ov), testNow)
	if err != nil || !cf.Valid || cf.Class != ClassContrast {
		t.Fatalf("valid owner signature: confirmation=%+v err=%v, want Valid contrast", cf, err)
	}
	if cl, why := Classify(contrastInput(ov, cf)); cl != ClassContrast || why != ReasonOwnerOverride {
		t.Fatalf("signed correction classified %q/%q, want contrast/owner_override", cl, why)
	}
}

func TestNoVerifierFailsClosed(t *testing.T) {
	ov := ownerOverrideFixture()
	v := hmacOwnerVerifier{key: []byte("k1")}
	cf, err := VerifyOwnerConfirmation(nil, ov, v.sign(ov), testNow)
	if !errors.Is(err, ErrNoOwnerVerifier) || cf.Valid {
		t.Fatalf("no verifier: confirmation=%+v err=%v, want invalid with ErrNoOwnerVerifier", cf, err)
	}
	if admitted(ov, cf) != ClassNone {
		t.Fatal("override admitted with no verifier configured")
	}
}

func TestUnsignedCorrectionDoesNotTrain(t *testing.T) {
	ov := ownerOverrideFixture()
	cf, err := VerifyOwnerConfirmation(hmacOwnerVerifier{key: []byte("k1")}, ov, OwnerSignature{}, testNow)
	if err == nil || cf.Valid {
		t.Fatalf("unsigned override: confirmation=%+v err=%v, want invalid with error", cf, err)
	}
	if admitted(ov, cf) != ClassNone {
		t.Fatal("unsigned override admitted")
	}
}

func TestFlippedSignatureBitDoesNotTrain(t *testing.T) {
	ov := ownerOverrideFixture()
	v := hmacOwnerVerifier{key: []byte("k1")}
	sig := v.sign(ov)
	sig.Signature = append([]byte(nil), sig.Signature...)
	sig.Signature[0] ^= 0x01
	cf, err := VerifyOwnerConfirmation(v, ov, sig, testNow)
	if err == nil || cf.Valid || !errors.Is(err, ErrOwnerSignatureRejected) {
		t.Fatalf("bad signature bit: confirmation=%+v err=%v, want ErrOwnerSignatureRejected", cf, err)
	}
}

func TestAlteredNoteWithOldSignatureDoesNotTrain(t *testing.T) {
	v := hmacOwnerVerifier{key: []byte("k1")}
	old := ownerOverrideFixture()
	sig := v.sign(old)
	ov := relabel(ownerOverrideFixture())
	ov.Reason = "a different note, same choice"
	ov = relabel(ov)
	cf, err := VerifyOwnerConfirmation(v, ov, sig, testNow)
	if err == nil || cf.Valid {
		t.Fatalf("altered note with old signature: confirmation=%+v err=%v, want invalid", cf, err)
	}
}

func TestAlteredChoiceWithOldSignatureDoesNotTrain(t *testing.T) {
	v := hmacOwnerVerifier{key: []byte("k1")}
	sig := v.sign(ownerOverrideFixture())
	ov := ownerOverrideFixture()
	ov.Chosen.NextPhase = "build"
	ov = relabel(ov)
	cf, err := VerifyOwnerConfirmation(v, ov, sig, testNow)
	if err == nil || cf.Valid {
		t.Fatalf("altered choice with old signature: confirmation=%+v err=%v, want invalid", cf, err)
	}
}

func TestWrongKeyDoesNotTrain(t *testing.T) {
	ov := ownerOverrideFixture()
	sig := hmacOwnerVerifier{key: []byte("k1")}.sign(ov)
	cf, err := VerifyOwnerConfirmation(hmacOwnerVerifier{key: []byte("k2")}, ov, sig, testNow)
	if err == nil || cf.Valid {
		t.Fatalf("signature from another key: confirmation=%+v err=%v, want invalid", cf, err)
	}
}

func TestReplayedSignatureOnOtherEpisodeDoesNotTrain(t *testing.T) {
	v := hmacOwnerVerifier{key: []byte("k1")}
	sig := v.sign(ownerOverrideFixture())
	replay := ownerOverrideFixture()
	replay.AnchorEpisodeID = "ep-anchor-2"
	replay = relabel(replay)
	cf, err := VerifyOwnerConfirmation(v, replay, sig, testNow)
	if err == nil || cf.Valid {
		t.Fatalf("replayed signature on other episode: confirmation=%+v err=%v, want invalid", cf, err)
	}
}

func TestSignedStopOverrideNeverAdmitted(t *testing.T) {
	v := hmacOwnerVerifier{key: []byte("k1")}
	ov := ownerOverrideFixture()
	ov.Chosen.Action = "stop"
	ov = relabel(ov)
	cf, err := VerifyOwnerConfirmation(v, ov, v.sign(ov), testNow)
	if err == nil || cf.Valid {
		t.Fatalf("signed stop: confirmation=%+v err=%v, want invalid", cf, err)
	}
	if admitted(ov, cf) != ClassNone {
		t.Fatal("signed stop admitted")
	}
}

func TestNilOverrideFailsClosed(t *testing.T) {
	cf, err := VerifyOwnerConfirmation(hmacOwnerVerifier{key: []byte("k1")}, nil, OwnerSignature{}, testNow)
	if err == nil || cf.Valid {
		t.Fatalf("nil override: confirmation=%+v err=%v, want invalid", cf, err)
	}
}

// A verified confirmation is always contrast-class; the owner signature cannot make gold.
func TestVerifiedConfirmationIsContrastOnly(t *testing.T) {
	v := hmacOwnerVerifier{key: []byte("k1")}
	ov := ownerOverrideFixture()
	cf, err := VerifyOwnerConfirmation(v, ov, v.sign(ov), testNow)
	if err != nil || cf.Class != ClassContrast {
		t.Fatalf("verified confirmation class %q err %v, want contrast", cf.Class, err)
	}
	gold := Confirmation{Valid: true, Class: ClassGold}
	if admitted(ov, gold) == ClassGold {
		t.Fatal("a gold-class confirmation admitted an override as gold")
	}
}
