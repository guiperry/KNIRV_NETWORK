package promotion

import (
	"errors"
	"testing"
	"time"

	"github.com/guiperry/knirv-sdk-go/signing"
)

// T-222 E3 owner veto tests (design §11.2 R5; OQ-44 = A, OQ-46 = A). Synthetic
// keys only (newVetoKey, crypto/rand). The record is pending: decided at
// testDecid with the default 15 minute window, so the deadline is testDecid+900.

// vetoAt is inside the window, after decided_at.
var vetoAt = testDecid.Add(60 * time.Second)

func vetoPayloadFor(t *testing.T, rec Record, toEpoch uint64, nonce string) PromotionVeto {
	t.Helper()
	h, err := RecordHash(rec)
	if err != nil {
		t.Fatalf("RecordHash: %v", err)
	}
	return PromotionVeto{
		Schema:              VetoSchema,
		NetworkID:           rec.NetworkID,
		OracleChainID:       rec.OracleChainID,
		PromotionRecordHash: h,
		ToEpoch:             toEpoch,
		Nonce:               nonce,
	}
}

func signVetoFor(t *testing.T, priv []byte, v PromotionVeto) signing.SignedMessage {
	t.Helper()
	msg, err := SignVeto(priv, v, "env-"+v.Nonce, vetoBase, vetoBase.Add(time.Hour))
	if err != nil {
		t.Fatalf("SignVeto: %v", err)
	}
	return msg
}

// TestVetoFromRootRoleKeyIgnored: a veto signed by the root role key is refused
// (the old active holds the root key through its AppRole and must not be able
// to veto every window). An owner-signed veto for the same record is accepted,
// so the refusal is the signer check and not a broken fixture.
func TestVetoFromRootRoleKeyIgnored(t *testing.T) {
	root := newVetoKey(t)
	owner := newVetoKey(t)
	rec := validRecord(t)
	vk := VetoKey{KeyEpoch: 0, Key: owner.pub}

	rootSigned := signVetoFor(t, root.priv, vetoPayloadFor(t, rec, rec.ToEpoch, "veto-root"))
	err := VerifyVeto(rec, rootSigned, vk, root.pub, vetoAt, NewVetoLedger())
	if !errors.Is(err, ErrVetoNotOwner) {
		t.Fatalf("root-signed veto: got %v, want ErrVetoNotOwner", err)
	}

	ownerSigned := signVetoFor(t, owner.priv, vetoPayloadFor(t, rec, rec.ToEpoch, "veto-owner"))
	if err := VerifyVeto(rec, ownerSigned, vk, root.pub, vetoAt, NewVetoLedger()); err != nil {
		t.Fatalf("owner-signed veto refused: %v", err)
	}

	// A veto key equal to the root key is never a veto key (§16.1).
	rootAsVeto := VetoKey{KeyEpoch: 0, Key: root.pub}
	if err := VerifyVeto(rec, rootSigned, rootAsVeto, root.pub, vetoAt, NewVetoLedger()); !errors.Is(err, ErrVetoKeyIsRoot) {
		t.Fatalf("root key as veto key: got %v, want ErrVetoKeyIsRoot", err)
	}
}

// TestVetoBoundToRecordHash: a veto binds to one record hash and one to_epoch.
// A veto for another decision (same network, chain and epoch, different
// decided_at) or for another to_epoch is refused.
func TestVetoBoundToRecordHash(t *testing.T) {
	owner := newVetoKey(t)
	vk := VetoKey{KeyEpoch: 0, Key: owner.pub}
	rec := validRecord(t)
	other, err := NewRecord(testNet, testChain, testOwner, 7, 1234, testHash, testRoot, testDecid.Add(time.Second), DefaultVetoWindow)
	if err != nil {
		t.Fatalf("NewRecord: %v", err)
	}

	forOther := signVetoFor(t, owner.priv, vetoPayloadFor(t, other, other.ToEpoch, "veto-other"))
	if err := VerifyVeto(rec, forOther, vk, "", vetoAt, NewVetoLedger()); !errors.Is(err, ErrVetoBinding) {
		t.Fatalf("veto for another record: got %v, want ErrVetoBinding", err)
	}

	wrongEpoch := signVetoFor(t, owner.priv, vetoPayloadFor(t, rec, rec.ToEpoch+1, "veto-epoch"))
	if err := VerifyVeto(rec, wrongEpoch, vk, "", vetoAt, NewVetoLedger()); !errors.Is(err, ErrVetoBinding) {
		t.Fatalf("veto for another to_epoch: got %v, want ErrVetoBinding", err)
	}

	bound := signVetoFor(t, owner.priv, vetoPayloadFor(t, rec, rec.ToEpoch, "veto-bound"))
	if err := VerifyVeto(rec, bound, vk, "", vetoAt, NewVetoLedger()); err != nil {
		t.Fatalf("bound veto refused: %v", err)
	}
}

// TestVetoReplayIgnored: an accepted veto's nonce is spent. The same veto
// presented again is refused, and so is a fresh veto reusing the nonce.
func TestVetoReplayIgnored(t *testing.T) {
	owner := newVetoKey(t)
	vk := VetoKey{KeyEpoch: 0, Key: owner.pub}
	rec := validRecord(t)
	ledger := NewVetoLedger()

	msg := signVetoFor(t, owner.priv, vetoPayloadFor(t, rec, rec.ToEpoch, "veto-once"))
	if err := VerifyVeto(rec, msg, vk, "", vetoAt, ledger); err != nil {
		t.Fatalf("first veto refused: %v", err)
	}
	if err := VerifyVeto(rec, msg, vk, "", vetoAt, ledger); !errors.Is(err, ErrVetoReplay) {
		t.Fatalf("replayed veto: got %v, want ErrVetoReplay", err)
	}
	reuse := signVetoFor(t, owner.priv, vetoPayloadFor(t, rec, rec.ToEpoch, "veto-once"))
	if err := VerifyVeto(rec, reuse, vk, "", vetoAt, ledger); !errors.Is(err, ErrVetoReplay) {
		t.Fatalf("fresh veto with a spent nonce: got %v, want ErrVetoReplay", err)
	}
}

// TestVetoAfterDeadlineIgnored: at the deadline the window is closed and the
// quorum alone decides, so a late veto is refused.
func TestVetoAfterDeadlineIgnored(t *testing.T) {
	owner := newVetoKey(t)
	vk := VetoKey{KeyEpoch: 0, Key: owner.pub}
	rec := validRecord(t)
	late := signVetoFor(t, owner.priv, vetoPayloadFor(t, rec, rec.ToEpoch, "veto-late"))
	at := time.Unix(rec.VetoDeadlineUnix, 0)
	if err := VerifyVeto(rec, late, vk, "", at, NewVetoLedger()); !errors.Is(err, ErrVetoTooLate) {
		t.Fatalf("veto at the deadline: got %v, want ErrVetoTooLate", err)
	}
}

// TestNoVetoOnGenesisWithoutVetoKey: a network whose genesis carries no
// owner_veto_key has no veto key (OQ-46 = A): the chain yields ErrNoVetoKey and
// an owner-signed veto is refused with ErrNoVetoKey (D degrades to B).
func TestNoVetoOnGenesisWithoutVetoKey(t *testing.T) {
	root := newVetoKey(t)
	owner := newVetoKey(t)
	rec := validRecord(t)

	if _, err := ChainVetoKey(testNet, testChain, "", root.pub, nil); !errors.Is(err, ErrNoVetoKey) {
		t.Fatalf("no genesis veto key: got %v, want ErrNoVetoKey", err)
	}
	msg := signVetoFor(t, owner.priv, vetoPayloadFor(t, rec, rec.ToEpoch, "veto-none"))
	if err := VerifyVeto(rec, msg, VetoKey{}, root.pub, vetoAt, NewVetoLedger()); !errors.Is(err, ErrNoVetoKey) {
		t.Fatalf("veto with no veto key held: got %v, want ErrNoVetoKey", err)
	}
}
