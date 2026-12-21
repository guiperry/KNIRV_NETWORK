package ledger

import "testing"

// T-354: a revocation drops the attester, keeps the address revoked for good
// (no enrollment applies after it), and is applied once per address.
func TestApplyBootnodeRevokeDropsAndBlocksEnroll(t *testing.T) {
	s := NewState()
	a := BootnodeAttester{Address: "knirv1boot", PublicKey: "02aa", Operator: "op", EnrollNonce: "n1", EnrolledAtUnix: 10}
	keep := BootnodeAttester{Address: "knirv1keep", PublicKey: "02bb", Operator: "op", EnrollNonce: "n2", EnrolledAtUnix: 10}
	for _, x := range []BootnodeAttester{a, keep} {
		if err := applyRaw(t, s, KindBootnodeAttester, x); err != nil {
			t.Fatal(err)
		}
	}
	rv := BootnodeRevocation{Address: "knirv1boot", RevokeNonce: "r1", Reason: "leak", RevokedAtUnix: 20}
	if err := applyRaw(t, s, KindBootnodeRevoke, rv); err != nil {
		t.Fatal(err)
	}
	if _, ok := s.Attesters["knirv1boot"]; ok {
		t.Fatal("revoked attester still in the attesters")
	}
	if _, ok := s.Attesters["knirv1keep"]; !ok {
		t.Fatal("revocation dropped another attester")
	}
	if s.RevokedAttesters["knirv1boot"] != rv {
		t.Fatalf("revoked = %+v", s.RevokedAttesters)
	}
	again := a
	again.EnrollNonce = "n3"
	if err := applyRaw(t, s, KindBootnodeAttester, again); err == nil {
		t.Fatal("an enrollment of a revoked address was applied")
	}
	if err := applyRaw(t, s, KindBootnodeRevoke, BootnodeRevocation{Address: "knirv1boot", RevokeNonce: "r2"}); err == nil {
		t.Fatal("a second revocation of the same address was applied")
	}
	if err := applyRaw(t, s, KindBootnodeRevoke, BootnodeRevocation{Address: "knirv1x"}); err == nil {
		t.Fatal("a revocation without a nonce was applied")
	}
	c := s.Clone()
	if _, ok := c.RevokedAttesters["knirv1boot"]; !ok {
		t.Fatal("Clone lost the revoked attesters")
	}
}
