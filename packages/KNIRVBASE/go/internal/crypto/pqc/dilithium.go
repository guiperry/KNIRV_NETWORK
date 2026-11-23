package pqc

import (
	"bytes"
	"fmt"

	"github.com/cloudflare/circl/sign"
	"github.com/cloudflare/circl/sign/mldsa/mldsa65"
)

// mldsaSeedLen is the length of the FIPS 204 ML-DSA-65 key seed. The Rust core
// stores this seed as mldsa_private_key and derives the public key from it.
const mldsaSeedLen = mldsa65.SeedSize

// expandDilithiumSeed derives the ML-DSA-65 key pair from a 32-byte seed (FIPS 204
// KeyGen) and returns the public key and the full secret key as bytes. If wantPub
// is non-empty it must equal the derived public key; a mismatch is refused.
func expandDilithiumSeed(seed, wantPub []byte) (pubBytes, privBytes []byte, err error) {
	if len(seed) != mldsaSeedLen {
		return nil, nil, fmt.Errorf("ML-DSA-65 seed must be %d bytes, got %d", mldsaSeedLen, len(seed))
	}
	var s [mldsaSeedLen]byte
	copy(s[:], seed)
	pk, sk := mldsa65.NewKeyFromSeed(&s)
	if pubBytes, err = pk.MarshalBinary(); err != nil {
		return nil, nil, fmt.Errorf("marshal derived ML-DSA-65 public key: %w", err)
	}
	if privBytes, err = sk.MarshalBinary(); err != nil {
		return nil, nil, fmt.Errorf("marshal derived ML-DSA-65 private key: %w", err)
	}
	if len(wantPub) > 0 && !bytes.Equal(wantPub, pubBytes) {
		return nil, nil, fmt.Errorf("mldsa_public_key does not match the mldsa_private_key seed")
	}
	return pubBytes, privBytes, nil
}

// DilithiumKeyPair represents a ML-DSA-65 (FIPS 204; formerly Dilithium-3) key pair
type DilithiumKeyPair struct {
	PublicKey  sign.PublicKey
	PrivateKey sign.PrivateKey
	Scheme     sign.Scheme
}

// GenerateDilithiumKeyPair generates a new ML-DSA-65 (FIPS 204; formerly Dilithium-3) key pair
func GenerateDilithiumKeyPair() (*DilithiumKeyPair, error) {
	scheme := mldsa65.Scheme()
	publicKey, privateKey, err := scheme.GenerateKey()
	if err != nil {
		return nil, fmt.Errorf("failed to generate Dilithium key pair: %w", err)
	}

	return &DilithiumKeyPair{
		PublicKey:  publicKey,
		PrivateKey: privateKey,
		Scheme:     scheme,
	}, nil
}

// DilithiumSign signs a message using ML-DSA-65 (FIPS 204; formerly Dilithium-3)
func DilithiumSign(privateKey sign.PrivateKey, message []byte) ([]byte, error) {
	scheme := mldsa65.Scheme()
	signature := scheme.Sign(privateKey, message, nil)
	return signature, nil
}

// DilithiumVerify verifies a signature using ML-DSA-65 (FIPS 204; formerly Dilithium-3)
func DilithiumVerify(publicKey sign.PublicKey, message []byte, signature []byte) bool {
	scheme := mldsa65.Scheme()
	return scheme.Verify(publicKey, message, signature, nil)
}

// MarshalPublicKey converts a public key to bytes
func (kp *DilithiumKeyPair) MarshalPublicKey() ([]byte, error) {
	return kp.PublicKey.MarshalBinary()
}

// MarshalPrivateKey converts a private key to bytes
func (kp *DilithiumKeyPair) MarshalPrivateKey() ([]byte, error) {
	return kp.PrivateKey.MarshalBinary()
}

// UnmarshalPublicKey converts bytes to a public key
func UnmarshalDilithiumPublicKey(data []byte) (sign.PublicKey, error) {
	scheme := mldsa65.Scheme()
	return scheme.UnmarshalBinaryPublicKey(data)
}

// UnmarshalPrivateKey converts bytes to a private key
func UnmarshalDilithiumPrivateKey(data []byte) (sign.PrivateKey, error) {
	scheme := mldsa65.Scheme()
	return scheme.UnmarshalBinaryPrivateKey(data)
}
