package promotion

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/guiperry/knirv-sdk-go/signing"
)

// vetoBase is a fixed past instant: rotation envelopes expire an hour later,
// long before any test runs, so the chain must verify at issued-at (§14.1).
var vetoBase = time.Unix(1765000000, 0)

type vkey struct {
	priv []byte
	pub  string
}

// newVetoKey makes a synthetic key from crypto/rand and learns its compressed
// public key through one SDK canonical signature.
func newVetoKey(t *testing.T) vkey {
	t.Helper()
	priv := make([]byte, 32)
	if _, err := rand.Read(priv); err != nil {
		t.Fatal(err)
	}
	msg, err := signing.SignMessage(priv, signing.MessageEnvelope{
		SchemaVersion: signing.MessageSchemaVersion, Domain: signing.OracleDomain, Purpose: PurposeVetoKeyRotate,
		ChainID: testChain, Nonce: "probe", IssuedAtUnix: vetoBase.Unix(), ExpiresAtUnix: vetoBase.Add(time.Hour).Unix(),
		Payload: []byte("probe"),
	})
	if err != nil {
		t.Fatalf("SignMessage: %v", err)
	}
	return vkey{priv: priv, pub: hex.EncodeToString(msg.PublicKey)}
}

func rotation(old, next string, epoch uint64) VetoKeyRotation {
	return VetoKeyRotation{Schema: VetoKeyRotationSchema, NetworkID: testNet, OracleChainID: testChain,
		OldKey: old, NewKey: next, KeyEpoch: epoch, Nonce: "rot-" + next[:8]}
}

func signRot(t *testing.T, signer vkey, r VetoKeyRotation) signing.SignedMessage {
	t.Helper()
	msg, err := SignVetoKeyRotation(signer.priv, r, "env-"+r.Nonce, vetoBase, vetoBase.Add(time.Hour))
	if err != nil {
		t.Fatalf("SignVetoKeyRotation: %v", err)
	}
	return msg
}

type vetoFixture struct {
	root, k0, k1, k2 vkey
	chain            []signing.SignedMessage
}

func newVetoFixture(t *testing.T) vetoFixture {
	t.Helper()
	f := vetoFixture{root: newVetoKey(t), k0: newVetoKey(t), k1: newVetoKey(t), k2: newVetoKey(t)}
	f.chain = []signing.SignedMessage{
		signRot(t, f.k0, rotation(f.k0.pub, f.k1.pub, 1)),
		signRot(t, f.k1, rotation(f.k1.pub, f.k2.pub, 2)),
	}
	return f
}

func TestVetoKeyChainFromGenesis(t *testing.T) {
	f := newVetoFixture(t)
	got, err := ChainVetoKey(testNet, testChain, f.k0.pub, f.root.pub, nil)
	if err != nil || got != (VetoKey{KeyEpoch: 0, Key: f.k0.pub}) {
		t.Fatalf("genesis only: got %+v, %v", got, err)
	}
	got, err = ChainVetoKey(testNet, testChain, f.k0.pub, f.root.pub, f.chain)
	if err != nil || got != (VetoKey{KeyEpoch: 2, Key: f.k2.pub}) {
		t.Fatalf("two rotations: got %+v, %v", got, err)
	}
}

// OQ-46 = A: a genesis without owner_veto_key means no veto key, and nothing
// can install one later.
func TestNoGenesisVetoKeyMeansNoVeto(t *testing.T) {
	f := newVetoFixture(t)
	if _, err := ChainVetoKey(testNet, testChain, "", f.root.pub, nil); !errors.Is(err, ErrNoVetoKey) {
		t.Fatalf("no genesis key: err=%v, want ErrNoVetoKey", err)
	}
	if _, err := ChainVetoKey(testNet, testChain, "", f.root.pub, f.chain); !errors.Is(err, ErrVetoKeyChain) {
		t.Fatalf("no genesis key: rotations accepted as an install: err=%v", err)
	}
}

// A rotation signed by any key but the current one is ignored (§13.1).
func TestVetoKeyRotationSignedByCurrentKeyOnly(t *testing.T) {
	f := newVetoFixture(t)
	other := newVetoKey(t)
	cases := map[string]signing.SignedMessage{
		"other signer, old_key current": signRot(t, other, rotation(f.k0.pub, f.k1.pub, 1)),
		"other signer, old_key self":    signRot(t, other, rotation(other.pub, f.k1.pub, 1)),
		"current signer, old_key other": signRot(t, f.k0, rotation(other.pub, f.k1.pub, 1)),
	}
	for name, msg := range cases {
		if _, err := ChainVetoKey(testNet, testChain, f.k0.pub, f.root.pub, []signing.SignedMessage{msg}); !errors.Is(err, ErrVetoKeyChain) {
			t.Fatalf("%s: rotation accepted: err=%v", name, err)
		}
	}
}

// §16.1: the Oracle root key is never the veto key, at genesis or by rotation.
func TestVetoKeyChainRefusesRootKey(t *testing.T) {
	f := newVetoFixture(t)
	if _, err := ChainVetoKey(testNet, testChain, f.root.pub, f.root.pub, nil); !errors.Is(err, ErrVetoKeyIsRoot) {
		t.Fatalf("genesis veto key == root: err=%v", err)
	}
	toRoot := signRot(t, f.k0, rotation(f.k0.pub, f.root.pub, 1))
	if _, err := ChainVetoKey(testNet, testChain, f.k0.pub, f.root.pub, []signing.SignedMessage{toRoot}); !errors.Is(err, ErrVetoKeyIsRoot) {
		t.Fatalf("rotation to the root key: err=%v", err)
	}
	if _, err := ChainVetoKey(testNet, testChain, f.k0.pub, "", nil); err == nil {
		t.Fatal("no root key given: chain accepted")
	}
}

func TestVetoKeyEpochRisesByExactlyOne(t *testing.T) {
	f := newVetoFixture(t)
	for _, epoch := range []uint64{0, 2} {
		msg := signRot(t, f.k0, rotation(f.k0.pub, f.k1.pub, epoch))
		if _, err := ChainVetoKey(testNet, testChain, f.k0.pub, f.root.pub, []signing.SignedMessage{msg}); !errors.Is(err, ErrVetoKeyChain) {
			t.Fatalf("key_epoch %d after 0: rotation accepted: err=%v", epoch, err)
		}
	}
	same := signRot(t, f.k0, rotation(f.k0.pub, f.k0.pub, 1))
	if _, err := ChainVetoKey(testNet, testChain, f.k0.pub, f.root.pub, []signing.SignedMessage{same}); !errors.Is(err, ErrVetoKeyChain) {
		t.Fatalf("new_key == old_key: rotation accepted: err=%v", err)
	}
}

// The rotation is bound to its purpose (OQ-44 = A), network, chain and
// canonical payload bytes.
func TestVetoKeyRotationBoundToPurposeAndNetwork(t *testing.T) {
	f := newVetoFixture(t)
	r := rotation(f.k0.pub, f.k1.pub, 1)
	payload, err := r.Payload()
	if err != nil {
		t.Fatal(err)
	}
	sign := func(purpose, chain string, body []byte) signing.SignedMessage {
		msg, err := signing.SignMessage(f.k0.priv, signing.MessageEnvelope{
			SchemaVersion: signing.MessageSchemaVersion, Domain: signing.OracleDomain, Purpose: purpose,
			ChainID: chain, Nonce: "env-x", IssuedAtUnix: vetoBase.Unix(), ExpiresAtUnix: vetoBase.Add(time.Hour).Unix(),
			Payload: body,
		})
		if err != nil {
			t.Fatalf("SignMessage: %v", err)
		}
		return msg
	}
	otherNet := r
	otherNet.NetworkID = "knirv-othernet"
	otherNetPayload, _ := otherNet.Payload()
	cases := map[string]signing.SignedMessage{
		"wrong purpose":     sign(signing.PurposeOracleMint, testChain, payload),
		"wrong env chain":   sign(PurposeVetoKeyRotate, "knirv-oracle-2", payload),
		"other network":     sign(PurposeVetoKeyRotate, testChain, otherNetPayload),
		"non-canonical":     sign(PurposeVetoKeyRotate, testChain, []byte(" "+string(payload))),
		"unknown field":     sign(PurposeVetoKeyRotate, testChain, []byte(strings.TrimSuffix(string(payload), "}")+`,"x":1}`)),
		"wrong schema name": sign(PurposeVetoKeyRotate, testChain, []byte(strings.Replace(string(payload), VetoKeyRotationSchema, "knirv.oracle.promotion-veto-key.v2", 1))),
	}
	for name, msg := range cases {
		if _, err := ChainVetoKey(testNet, testChain, f.k0.pub, f.root.pub, []signing.SignedMessage{msg}); !errors.Is(err, ErrVetoKeyChain) {
			t.Fatalf("%s: rotation accepted: err=%v", name, err)
		}
	}
	if _, err := ChainVetoKey(testNet, testChain, f.k0.pub, f.root.pub, []signing.SignedMessage{sign(PurposeVetoKeyRotate, testChain, payload)}); err != nil {
		t.Fatalf("control: the well-formed rotation was refused: %v", err)
	}
}

// A rotation is chain history: it verifies at its own issued-at long after its
// envelope window has closed.
func TestVetoKeyRotationVerifiesAfterEnvelopeWindow(t *testing.T) {
	f := newVetoFixture(t)
	if time.Now().Before(vetoBase.Add(2 * time.Hour)) {
		t.Fatal("fixture: vetoBase must be in the past")
	}
	if _, err := ChainVetoKey(testNet, testChain, f.k0.pub, f.root.pub, f.chain); err != nil {
		t.Fatalf("old rotation refused after its window: %v", err)
	}
}

// §14.1 R9 (design test; mutant M15): a shorter chain or a same-epoch fork is
// refused against the persisted veto-key high-water, across a restart.
func TestVetoKeyChainRollbackRefused(t *testing.T) {
	f := newVetoFixture(t)
	dir := t.TempDir()
	h, err := OpenHighWater(dir, testNet, testChain)
	if err != nil {
		t.Fatal(err)
	}
	full, err := ChainVetoKey(testNet, testChain, f.k0.pub, f.root.pub, f.chain)
	if err != nil {
		t.Fatal(err)
	}
	if err := h.RaiseVetoKey(full); err != nil {
		t.Fatalf("raise to %+v: %v", full, err)
	}
	h, err = OpenHighWater(dir, testNet, testChain)
	if err != nil || h.VetoKey() != full {
		t.Fatalf("reopen: veto key %+v, %v", h.VetoKey(), err)
	}
	short, err := ChainVetoKey(testNet, testChain, f.k0.pub, f.root.pub, f.chain[:1])
	if err != nil {
		t.Fatal(err)
	}
	k3 := newVetoKey(t)
	fork, err := ChainVetoKey(testNet, testChain, f.k0.pub, f.root.pub,
		[]signing.SignedMessage{f.chain[0], signRot(t, f.k1, rotation(f.k1.pub, k3.pub, 2))})
	if err != nil {
		t.Fatal(err)
	}
	for name, vk := range map[string]VetoKey{"shorter chain": short, "same-epoch fork": fork} {
		if err := h.CheckVetoKey(vk); !errors.Is(err, ErrVetoKeyRollback) {
			t.Fatalf("%s: check accepted %+v: %v", name, vk, err)
		}
		if err := h.RaiseVetoKey(vk); !errors.Is(err, ErrVetoKeyRollback) {
			t.Fatalf("%s: raise accepted %+v: %v", name, vk, err)
		}
		if h.VetoKey() != full {
			t.Fatalf("%s: high-water moved to %+v", name, h.VetoKey())
		}
	}
	if err := h.RaiseVetoKey(full); err != nil {
		t.Fatalf("same key again: %v", err)
	}
}

// The epoch and the veto key share one file: raising either keeps the other.
func TestHighWaterVetoKeyPersistsWithEpoch(t *testing.T) {
	f := newVetoFixture(t)
	dir := t.TempDir()
	h, err := OpenHighWater(dir, testNet, testChain)
	if err != nil {
		t.Fatal(err)
	}
	vk := VetoKey{KeyEpoch: 0, Key: f.k0.pub}
	if err := h.RaiseVetoKey(vk); err != nil {
		t.Fatalf("raise veto key on an empty high-water: %v", err)
	}
	if err := h.Raise(3); err != nil {
		t.Fatal(err)
	}
	h, err = OpenHighWater(dir, testNet, testChain)
	if err != nil {
		t.Fatal(err)
	}
	if h.Epoch() != 3 || h.VetoKey() != vk {
		t.Fatalf("epoch raise lost the veto key: epoch %d, veto key %+v", h.Epoch(), h.VetoKey())
	}
	next := VetoKey{KeyEpoch: 2, Key: f.k2.pub}
	if err := h.RaiseVetoKey(next); err != nil {
		t.Fatal(err)
	}
	h, err = OpenHighWater(dir, testNet, testChain)
	if err != nil {
		t.Fatal(err)
	}
	if h.Epoch() != 3 || h.VetoKey() != next {
		t.Fatalf("veto key raise lost the epoch: epoch %d, veto key %+v", h.Epoch(), h.VetoKey())
	}
}

func TestHighWaterVetoKeyCorruptRefused(t *testing.T) {
	f := newVetoFixture(t)
	head := `{"schema":"knirv.oracle.epoch-high-water.v2","network_id":"knirv-testnet","oracle_chain_id":"knirv-oracle-1","epoch":3`
	for name, body := range map[string]string{
		"epoch without key": head + `,"veto_key_epoch":2}`,
		"uppercase key":     head + `,"veto_key":"` + strings.ToUpper(f.k0.pub) + `"}`,
		"short key":         head + `,"veto_key":"` + f.k0.pub[:64] + `"}`,
		"old v1 schema":     strings.Replace(head, ".v2", ".v1", 1) + `}`,
	} {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, HighWaterFile), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := OpenHighWater(dir, testNet, testChain); err == nil {
			t.Fatalf("%s: corrupt veto high-water opened", name)
		}
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, HighWaterFile), []byte(head+`,"veto_key":"`+f.k0.pub+`"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenHighWater(dir, testNet, testChain); err != nil {
		t.Fatalf("control: a well-formed v2 file refused: %v", err)
	}
}
