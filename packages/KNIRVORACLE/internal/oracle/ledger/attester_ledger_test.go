package ledger

import "testing"

// T-232 I1a: one enrollment nonce enrolls once, and a re-enrollment of the same
// address with a new nonce replaces its record.
func TestApplyBootnodeAttesterNonceOnce(t *testing.T) {
	s := NewState()
	a := BootnodeAttester{Address: "knirv1boot", PublicKey: "02aa", Operator: "op", EnrollNonce: "n1", EnrolledAtUnix: 10}
	if err := applyRaw(t, s, KindBootnodeAttester, a); err != nil {
		t.Fatal(err)
	}
	other := a
	other.Address = "knirv1other"
	if err := applyRaw(t, s, KindBootnodeAttester, other); err == nil {
		t.Fatal("a second record with the same enroll nonce was applied")
	}
	again := a
	again.EnrollNonce = "n2"
	if err := applyRaw(t, s, KindBootnodeAttester, again); err != nil {
		t.Fatal(err)
	}
	if len(s.Attesters) != 1 || s.Attesters["knirv1boot"].EnrollNonce != "n2" {
		t.Fatalf("attesters = %+v", s.Attesters)
	}
	if err := applyRaw(t, s, KindBootnodeAttester, BootnodeAttester{Address: "x", PublicKey: "02"}); err == nil {
		t.Fatal("a record without an enroll nonce was applied")
	}
}

// T-232 I1a E3: a consumed nonce key is refused until its window closes, then
// dropped; a batch with one used key applies nothing.
func TestApplySignedNonceRefusesReuseAndPrunes(t *testing.T) {
	s := NewState()
	if err := applyRaw(t, s, KindSignedNonce, SignedNonce{Keys: []string{"a", "b"}, ExpiresAtUnix: 100, NowUnix: 50}); err != nil {
		t.Fatal(err)
	}
	if err := applyRaw(t, s, KindSignedNonce, SignedNonce{Keys: []string{"c", "a"}, ExpiresAtUnix: 120, NowUnix: 60}); err == nil {
		t.Fatal("a reused key inside its window was applied")
	}
	if _, ok := s.SignedNonces["c"]; ok {
		t.Fatal("a refused record consumed c")
	}
	if err := applyRaw(t, s, KindSignedNonce, SignedNonce{Keys: []string{"a"}, ExpiresAtUnix: 300, NowUnix: 200}); err != nil {
		t.Fatalf("key after its window: %v", err)
	}
	if _, ok := s.SignedNonces["b"]; ok {
		t.Fatal("an expired key was not pruned")
	}
	if s.SignedNonces["a"] != 300 {
		t.Fatalf("a = %d, want 300", s.SignedNonces["a"])
	}
	if err := applyRaw(t, s, KindSignedNonce, SignedNonce{ExpiresAtUnix: 1}); err == nil {
		t.Fatal("an empty key set was applied")
	}
}
