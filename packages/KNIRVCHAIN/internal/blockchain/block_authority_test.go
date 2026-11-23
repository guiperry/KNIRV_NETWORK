package blockchain

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"math/big"
	"strings"
	"sync/atomic"
	"testing"

	knirvsigning "github.com/guiperry/knirv-sdk-go/signing"
)

// Golden values captured from the pre-StageB1 tree (block.go without the
// proposer fields). They pin the wire form and the hash of a block that does
// not use the new fields.
const goldenBlockJSON = `{"block_number":7,"prevHash":"cHJldg==","timestamp":123,"nonce":9,"transactions":[{"from":"a","to":"b","value":1,"data":null,"status":"","timestamp":0,"transaction_hash":"tx-1","signature":null,"fee":0,"verified":false}],"hash":"AQID","proposer_address":"knirv1author","header":{"height":7,"timestamp":123,"version":1,"tx_root":[0,0,0,0,0,0,0,0,0,0,0,0,0,0,0,0,0,0,0,0,0,0,0,0,0,0,0,0,0,0,0,0],"accum_root":[0,0,0,0,0,0,0,0,0,0,0,0,0,0,0,0,0,0,0,0,0,0,0,0,0,0,0,0,0,0,0,0]}}`

const goldenBlockHash = "f1718f1bf505caed2eca6998c678ce479246dba58a3b80952ca6f5e137cca0b6"

func goldenFixtureBlock() *Block {
	return &Block{
		BlockNumber:     7,
		PrevHash:        []byte("prev"),
		Timestamp:       123,
		Nonce:           9,
		ProposerAddress: "knirv1author",
		Transactions:    []*Transaction{{From: "a", To: "b", Value: 1, TransactionHash: "tx-1"}},
		BlockHash:       []byte{1, 2, 3},
		Header:          BlockHeader{Height: 7, Timestamp: 123, Version: 1},
	}
}

// TestBlockHashGoldenUnchangedByProposerFields: the proposer fields must not
// change the JSON or the hash of a block that leaves them empty, and must not
// be part of Hash() even when set.
func TestBlockHashGoldenUnchangedByProposerFields(t *testing.T) {
	b := goldenFixtureBlock()
	out, err := json.Marshal(b)
	if err != nil {
		t.Fatal(err)
	}
	if string(out) != goldenBlockJSON {
		t.Fatalf("JSON of block without proposer fields changed:\n got %s\nwant %s", out, goldenBlockJSON)
	}
	if got := hex.EncodeToString(b.Hash()); got != goldenBlockHash {
		t.Fatalf("hash changed: got %s want %s", got, goldenBlockHash)
	}

	b.ProposerPubKey = bytes.Repeat([]byte{0x02}, proposerPubKeyLen)
	b.ProposerSig = bytes.Repeat([]byte{0x07}, proposerSigLen)
	if got := hex.EncodeToString(b.Hash()); got != goldenBlockHash {
		t.Fatalf("setting proposer fields changed Hash(): got %s want %s", got, goldenBlockHash)
	}
	withFields, err := json.Marshal(b)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(withFields), `"proposer_pubkey"`) || !strings.Contains(string(withFields), `"proposer_sig"`) {
		t.Fatalf("set proposer fields are not serialised: %s", withFields)
	}
}

func TestDeepCopyKeepsProposerFieldsAndNilStaysNil(t *testing.T) {
	b := goldenFixtureBlock()
	c := b.DeepCopy()
	if c.ProposerPubKey != nil || c.ProposerSig != nil {
		t.Fatal("DeepCopy turned nil proposer fields into non-nil")
	}
	b.ProposerPubKey = []byte{1, 2, 3}
	b.ProposerSig = []byte{4, 5, 6}
	c = b.DeepCopy()
	if !bytes.Equal(c.ProposerPubKey, b.ProposerPubKey) || !bytes.Equal(c.ProposerSig, b.ProposerSig) {
		t.Fatal("DeepCopy dropped proposer fields")
	}
	c.ProposerSig[0] = 9
	if b.ProposerSig[0] == 9 {
		t.Fatal("DeepCopy aliases the proposer signature slice")
	}
}

// testKey returns a deterministic 32-byte secp256k1 private scalar for label.
// TESTS ONLY. SHA-256 output is a valid scalar with overwhelming probability.
func testKey(label string) []byte {
	sum := sha256.Sum256([]byte("knirv-block-authority-test:" + label))
	return sum[:]
}

// signProposerForTest signs b as proposer with priv, through the SDK. The
// address and public key come from the SDK signer. The address is part of
// Hash(), so it is set before the final signature is made. TESTS ONLY:
// production code must not hold proposer key material in this stage.
func signProposerForTest(t *testing.T, b *Block, priv []byte) {
	t.Helper()
	// The public key and address do not depend on the payload. Sign a
	// placeholder to learn them, then sign the real block hash.
	probe, err := knirvsigning.SignMessage(priv, proposerEnvelope(make([]byte, 32)))
	if err != nil {
		t.Fatalf("sign probe: %v", err)
	}
	b.ProposerAddress = probe.Address
	b.ProposerPubKey = probe.PublicKey
	_, _, sig, err := signProposerForTestDigest(priv, b.Hash())
	if err != nil {
		t.Fatalf("sign: %v", err)
	}
	b.ProposerSig = sig
}

// signProposerForTestDigest signs the proposer envelope for hash with priv.
func signProposerForTestDigest(priv []byte, hash []byte) (pub []byte, address string, sig []byte, err error) {
	signed, err := knirvsigning.SignMessage(priv, proposerEnvelope(hash))
	if err != nil {
		return nil, "", nil, err
	}
	return signed.PublicKey, signed.Address, signed.Signature, nil
}

func signedFixture(t *testing.T, priv []byte) *Block {
	t.Helper()
	b := NewBlock([]byte("prev-hash"), 42, 5)
	b.Timestamp = 1700000000
	tx := NewTransaction("knirv1sender", "knirv1recipient", 10, []byte("payload"))
	tx.TransactionHash = "tx-authority"
	b.Transactions = []*Transaction{tx}
	signProposerForTest(t, b, priv)
	return b
}

// newKey returns a deterministic test key. Each call with a fresh label gives
// a distinct key.
func newKey(t *testing.T) []byte {
	t.Helper()
	return testKey(t.Name() + fmt.Sprint(keyCounter.Add(1)))
}

var keyCounter atomic.Int64

func TestProposerSignatureRoundTrip(t *testing.T) {
	priv := newKey(t)
	b := signedFixture(t, priv)
	if err := verifyProposerSignature(b); err != nil {
		t.Fatalf("valid signature rejected: %v", err)
	}
}

func TestProposerSignatureWrongKeyIsRejected(t *testing.T) {
	signer, other := newKey(t), newKey(t)
	b := signedFixture(t, signer)
	// Keep signer's public key and address, replace the signature with one
	// made by a different key over the same hash.
	_, _, sig, err := signProposerForTestDigest(other, b.Hash())
	if err != nil {
		t.Fatal(err)
	}
	b.ProposerSig = sig
	if err := verifyProposerSignature(b); !errors.Is(err, ErrProposerSignatureUnverified) {
		t.Fatalf("wrong-key signature: got %v, want ErrProposerSignatureUnverified", err)
	}
}

func TestProposerAddressMismatchIsRejected(t *testing.T) {
	signer, victim := newKey(t), newKey(t)
	b := signedFixture(t, signer)
	victimPub, err := knirvsigning.SignMessage(victim, proposerEnvelope(make([]byte, 32)))
	if err != nil {
		t.Fatal(err)
	}
	victimAddr := victimPub.Address
	b.ProposerAddress = victimAddr
	if err := verifyProposerSignature(b); !errors.Is(err, ErrProposerAddressMismatch) {
		t.Fatalf("address mismatch: got %v, want ErrProposerAddressMismatch", err)
	}
}

func TestProposerAddressCaseFollowsBlockAuthorDigest(t *testing.T) {
	priv := newKey(t)
	b := signedFixture(t, priv)
	before := b.Hash()
	b.ProposerAddress = "  " + strings.ToUpper(b.ProposerAddress) + " "
	if !bytes.Equal(before, b.Hash()) {
		t.Fatal("test premise: case/whitespace variant should hash identically (BlockAuthorDigest normalises)")
	}
	if err := verifyProposerSignature(b); err != nil {
		t.Fatalf("normalised address variant rejected: %v", err)
	}
}

func TestProposerSignatureDetectsTamperedContent(t *testing.T) {
	cases := map[string]func(b *Block){
		"tx body (value)": func(b *Block) { b.Transactions[0].Value++ },
		"tx recipient":    func(b *Block) { b.Transactions[0].To = "knirv1thief" },
		"nonce":           func(b *Block) { b.Nonce++ },
		"prev hash":       func(b *Block) { b.PrevHash = []byte("other-prev") },
		"block number":    func(b *Block) { b.BlockNumber++ },
		"timestamp":       func(b *Block) { b.Timestamp++ },
	}
	for name, tamper := range cases {
		t.Run(name, func(t *testing.T) {
			b := signedFixture(t, newKey(t))
			tamper(b)
			if err := verifyProposerSignature(b); !errors.Is(err, ErrProposerSignatureUnverified) {
				t.Fatalf("tampered %s: got %v, want ErrProposerSignatureUnverified", name, err)
			}
		})
	}
}

func TestProposerSignatureFieldErrors(t *testing.T) {
	priv := newKey(t)

	t.Run("nil block", func(t *testing.T) {
		if err := verifyProposerSignature(nil); err == nil {
			t.Fatal("nil block accepted")
		}
	})
	t.Run("missing pubkey", func(t *testing.T) {
		b := signedFixture(t, priv)
		b.ProposerPubKey = nil
		if err := verifyProposerSignature(b); !errors.Is(err, ErrProposerPubKeyInvalid) {
			t.Fatalf("got %v, want ErrProposerPubKeyInvalid", err)
		}
	})
	t.Run("pubkey wrong length", func(t *testing.T) {
		b := signedFixture(t, priv)
		b.ProposerPubKey = b.ProposerPubKey[:32]
		if err := verifyProposerSignature(b); !errors.Is(err, ErrProposerPubKeyInvalid) {
			t.Fatalf("got %v, want ErrProposerPubKeyInvalid", err)
		}
	})
	t.Run("pubkey not a compressed point", func(t *testing.T) {
		b := signedFixture(t, priv)
		bad := bytes.Repeat([]byte{0x04}, proposerPubKeyLen) // 0x04 is the uncompressed prefix, wrong length for a 33-byte key
		b.ProposerPubKey = bad
		if err := verifyProposerSignature(b); !errors.Is(err, ErrProposerPubKeyInvalid) {
			t.Fatalf("got %v, want ErrProposerPubKeyInvalid", err)
		}
	})
	t.Run("missing signature", func(t *testing.T) {
		b := signedFixture(t, priv)
		b.ProposerSig = nil
		if err := verifyProposerSignature(b); !errors.Is(err, ErrProposerSigMissing) {
			t.Fatalf("got %v, want ErrProposerSigMissing", err)
		}
	})
	t.Run("short signature", func(t *testing.T) {
		b := signedFixture(t, priv)
		b.ProposerSig = b.ProposerSig[:proposerSigLen-1]
		if err := verifyProposerSignature(b); !errors.Is(err, ErrProposerSigInvalidLength) {
			t.Fatalf("got %v, want ErrProposerSigInvalidLength", err)
		}
	})
	t.Run("unsigned block has no proposer", func(t *testing.T) {
		b := NewBlock([]byte("prev"), 0, 1)
		b.ProposerAddress = "knirv1author"
		if err := verifyProposerSignature(b); err == nil {
			t.Fatal("block without key or signature accepted")
		}
	})
}

// A proposer signature made under any other domain label, purpose, chain id or
// nonce must be rejected, even by the same key over the same block hash.
func TestProposerSignatureWrongDomainLabelIsRejected(t *testing.T) {
	priv := newKey(t)
	cases := map[string]knirvsigning.MessageEnvelope{
		"other domain": func() knirvsigning.MessageEnvelope {
			e := proposerEnvelope(make([]byte, 0))
			e.Domain = "knirv:other:v1"
			return e
		}(),
		"oracle domain (reserved, other chain)": func() knirvsigning.MessageEnvelope {
			e := proposerEnvelope(make([]byte, 0))
			e.Domain = knirvsigning.OracleDomain
			return e
		}(),
		"legacy temporary domain": func() knirvsigning.MessageEnvelope {
			e := proposerEnvelope(make([]byte, 0))
			e.Domain = legacyProposerSigDomain
			return e
		}(),
		"other purpose": func() knirvsigning.MessageEnvelope {
			e := proposerEnvelope(make([]byte, 0))
			e.Purpose = "bond-hold"
			return e
		}(),
		"other chain id": func() knirvsigning.MessageEnvelope {
			e := proposerEnvelope(make([]byte, 0))
			e.ChainID = "other-chain"
			return e
		}(),
		"other nonce": func() knirvsigning.MessageEnvelope {
			e := proposerEnvelope(make([]byte, 0))
			e.Nonce = "replay"
			return e
		}(),
	}
	for name, env := range cases {
		t.Run(name, func(t *testing.T) {
			b := signedFixture(t, priv)
			env.Payload = b.Hash()
			signed, err := knirvsigning.SignMessage(priv, env)
			if err != nil {
				t.Fatalf("sign foreign envelope: %v", err)
			}
			b.ProposerSig = signed.Signature
			if err := verifyProposerSignature(b); !errors.Is(err, ErrProposerSignatureUnverified) {
				t.Fatalf("%s: got %v, want ErrProposerSignatureUnverified", name, err)
			}
		})
	}
}

// legacyProposerSigDomain is the temporary domain label used before the SDK
// reserved knirv.chain domain existed. Test-only: it proves that no signature
// made under it is accepted (no downgrade path).
const legacyProposerSigDomain = "knirv:block-proposer:v1"

// A signature made under the legacy temporary domain, with the same purpose,
// chain id and nonce, must be rejected by the new verifier. The new purpose
// verifies (TestProposerSignatureRoundTrip).
func TestProposerLegacyTemporaryDomainSignatureRejected(t *testing.T) {
	priv := newKey(t)
	b := signedFixture(t, priv)
	if err := verifyProposerSignature(b); err != nil {
		t.Fatalf("new-domain signature must verify: %v", err)
	}
	legacy := proposerEnvelope(b.Hash())
	legacy.Domain = legacyProposerSigDomain
	signed, err := knirvsigning.SignMessage(priv, legacy)
	if err != nil {
		t.Fatalf("sign legacy envelope: %v", err)
	}
	b.ProposerSig = signed.Signature
	if err := verifyProposerSignature(b); !errors.Is(err, ErrProposerSignatureUnverified) {
		t.Fatalf("legacy domain signature: got %v, want ErrProposerSignatureUnverified", err)
	}
}

// The domain label, purpose, chain id and nonce must be the pinned constants
// and must appear in the bytes the SDK signs. Without this, a label removed on
// both the signing and verifying side would pass every other test.
func TestProposerDomainLabelIsPinnedInSignedBytes(t *testing.T) {
	env := proposerEnvelope(make([]byte, 32))
	// Literal pins: these are the SDK table values in core/src/signing.rs.
	if knirvsigning.ChainDomain != "knirv.chain" || knirvsigning.PurposeBlockProposer != "block-proposer" {
		t.Fatalf("SDK reserved block-proposer domain changed: %q / %q",
			knirvsigning.ChainDomain, knirvsigning.PurposeBlockProposer)
	}
	if env.Domain != "knirv.chain" || env.Purpose != "block-proposer" ||
		env.ChainID != "knirvchain" || env.Nonce != "block-proposer:v1" {
		t.Fatalf("proposer envelope constants changed: %+v", env)
	}
	raw, err := knirvsigning.MarshalMessageEnvelope(env)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(raw, []byte(env.Domain)) {
		t.Fatal("domain label is not in the signed envelope bytes")
	}
}

// A signature over a different digest (the payload is not this block's hash)
// must not verify.
func TestProposerSignatureOverWrongDigestIsRejected(t *testing.T) {
	priv := newKey(t)
	b := signedFixture(t, priv)
	other := NewBlock([]byte("prev-hash"), 43, 5)
	_, _, sig, err := signProposerForTestDigest(priv, other.Hash())
	if err != nil {
		t.Fatal(err)
	}
	b.ProposerSig = sig
	if err := verifyProposerSignature(b); !errors.Is(err, ErrProposerSignatureUnverified) {
		t.Fatalf("signature over another block's hash: got %v, want ErrProposerSignatureUnverified", err)
	}
}

// Malleability: for a valid signature (r, s), the twin (r, n-s) is the same
// signature with the high S value. The SDK (k256 prehash verification) rejects
// the high-S form, so the block's signature is non-malleable. This test pins
// that. See reports/DIRECT_BlockSigSDK.md.
func TestProposerSignatureHighSIsRejected(t *testing.T) {
	priv := newKey(t)
	b := signedFixture(t, priv)
	if err := verifyProposerSignature(b); err != nil {
		t.Fatalf("premise: valid signature rejected: %v", err)
	}
	n, _ := new(big.Int).SetString("FFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFEBAAEDCE6AF48A03BBFD25E8CD0364141", 16)
	s := new(big.Int).SetBytes(b.ProposerSig[32:])
	high := new(big.Int).Sub(n, s)
	twin := append([]byte(nil), b.ProposerSig...)
	copy(twin[32:], high.FillBytes(make([]byte, 32)))
	b.ProposerSig = twin
	if err := verifyProposerSignature(b); !errors.Is(err, ErrProposerSignatureUnverified) {
		t.Fatalf("high-S twin: got %v, want ErrProposerSignatureUnverified", err)
	}
}

// Malformed key or signature bytes must return an error and never panic.
func TestProposerMalformedInputsNeverPanic(t *testing.T) {
	priv := newKey(t)
	valid := signedFixture(t, priv)
	pubs := [][]byte{
		bytes.Repeat([]byte{0x00}, proposerPubKeyLen),
		bytes.Repeat([]byte{0xff}, proposerPubKeyLen),
		append([]byte{0x02}, bytes.Repeat([]byte{0xff}, 32)...),
		append([]byte{0x05}, bytes.Repeat([]byte{0x01}, 32)...),
	}
	sigs := [][]byte{
		bytes.Repeat([]byte{0x00}, proposerSigLen),
		bytes.Repeat([]byte{0xff}, proposerSigLen),
		bytes.Repeat([]byte{0x01}, proposerSigLen),
	}
	for i, pub := range pubs {
		for j, sig := range sigs {
			b := signedFixture(t, priv)
			b.ProposerPubKey = pub
			b.ProposerSig = sig
			func() {
				defer func() {
					if r := recover(); r != nil {
						t.Fatalf("pub[%d] sig[%d] panicked: %v", i, j, r)
					}
				}()
				if err := verifyProposerSignature(b); err == nil {
					t.Fatalf("pub[%d] sig[%d] accepted", i, j)
				}
			}()
		}
	}
	// Unchanged valid block still verifies after the probes.
	if err := verifyProposerSignature(valid); err != nil {
		t.Fatalf("valid block rejected after malformed probes: %v", err)
	}
}

// The activation gate is off at every height. The real activation mechanism
// is an owner decision; this test pins the inert default.
func TestProposerAuthGateIsOffAtEveryHeight(t *testing.T) {
	for _, h := range []uint64{0, 1, 1000, 1 << 32, math.MaxUint64} {
		if proposerAuthEnforcedAt(h) {
			t.Fatalf("proposerAuthEnforcedAt(%d) = true; StageB1 must be inert", h)
		}
	}
}
