package oracle

import (
	"encoding/hex"
	"testing"

	"github.com/guiperry/knirv-sdk-go/signing"
	"github.com/knirvcorp/knirvoracle/internal/oracle/registry"
	"github.com/knirvcorp/knirvoracle/internal/oracle/types"
)

// The launcher marks its root authority record ExemptBond=true and posts a zero
// bond. The Oracle honours that only when the same root key was bootstrapped as a
// trusted root operator (root.key handoff). This test pins that contract so a
// future change cannot silently turn every zero-bond root record into a rejection.
func authorityRootKeyForTest(t *testing.T) (signing.RemoteSigner, string) {
	t.Helper()
	useAuthorityCore(t)
	key := make([]byte, 32)
	key[31] = 9
	signer, err := signing.NewLocalSigner(key)
	if err != nil {
		t.Fatal(err)
	}
	return signer, hex.EncodeToString(key)
}

func authorityRootRegistrationForTest(signer signing.RemoteSigner) *types.ChainRegistration {
	address := signer.Address()
	return &types.ChainRegistration{
		ChainID:     registry.AuthorityChainPrefix + address,
		Bond:        0,
		QuorumNumer: 1,
		QuorumDenom: 1,
		Authors:     []types.RegisteredAuthor{{Address: address, Weight: 1}},
	}
}

func TestRootBondExemptionMatchesLauncherRootIdentity(t *testing.T) {
	signer, privHex := authorityRootKeyForTest(t)
	r := registry.New()

	ordinary := &types.ChainRegistration{
		ChainID:     registry.AuthorityChainPrefix + "ordinary",
		QuorumNumer: 1,
		QuorumDenom: 1,
		Authors:     []types.RegisteredAuthor{{Address: "ordinary", Weight: 1}},
	}
	if err := r.Register(ordinary); err == nil {
		t.Fatal("ordinary zero-bond authority chain was accepted")
	}

	// This is the Oracle-side bootstrap path fed by the same root.key used by the
	// launcher when it signs the ExemptBond=true registry record.
	if err := bootstrapRootAuthorityOperator(r, privHex); err != nil {
		t.Fatal(err)
	}
	reg := authorityRootRegistrationForTest(signer)
	if err := r.Register(reg); err != nil {
		t.Fatalf("bootstrapped root authority must be bond-exempt: %v", err)
	}
	if got, min := reg.Bond, r.MinAuthorityBond(); got != 0 || min != registry.DefaultAuthorityMinBond {
		t.Fatalf("root bond=%d min=%d; exemption must not lower the global minimum", got, min)
	}
}

func TestRootBondExemptionRequiresTrustedRootOperator(t *testing.T) {
	signer, _ := authorityRootKeyForTest(t)
	rootReg := authorityRootRegistrationForTest(signer)

	withoutOperator := registry.New()
	if err := withoutOperator.Register(rootReg); err == nil {
		t.Fatal("zero-bond root authority accepted without a trusted root operator")
	}

	mismatched := registry.New()
	if err := mismatched.SetOperator(registry.OperatorEntry{
		Address:     "knirv1not-the-launcher-root",
		Kind:        "root",
		LongTermPub: signer.PublicKey(),
		Scopes:      []string{"knirv1not-the-launcher-root"},
	}); err != nil {
		t.Fatal(err)
	}
	if err := mismatched.Register(rootReg); err == nil {
		t.Fatal("zero-bond root authority accepted with a mismatched root operator")
	}
}
