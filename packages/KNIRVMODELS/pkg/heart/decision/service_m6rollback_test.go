package decision

// M6 scratch tests (DIRECT_M6Gate): restore-previous-adapter rollback.

import (
	"crypto/sha256"
	"encoding/hex"
	"testing"
)

func m6Hash(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// Rule 5: restore reinstalls the adapter that served before the last SetAdapter.
func TestM6RestorePreviousAdapterRollsBackLastSet(t *testing.T) {
	svc := NewService(t.TempDir())
	a := testAdapter(t, "m6-a", 1.0, adapterRoles4...)
	b := testAdapter(t, "m6-b", 1.0, adapterRoles4...)
	if err := svc.SetAdapter(a); err != nil {
		t.Fatal(err)
	}
	if err := svc.SetAdapter(b); err != nil {
		t.Fatal(err)
	}
	if err := svc.RestorePreviousAdapter(); err != nil {
		t.Fatal(err)
	}
	if svc.adapterHash != m6Hash(a) {
		t.Fatalf("restore did not reinstall the previous adapter")
	}
}

// Rule 6: restoring after a clear brings the cleared adapter back; a restore with
// nothing to undo is refused, including a second restore in a row.
func TestM6RestoreAfterClearAndNothingToUndo(t *testing.T) {
	svc := NewService(t.TempDir())
	if err := svc.RestorePreviousAdapter(); err != ErrNoPreviousAdapter {
		t.Fatalf("fresh service restore: %v want ErrNoPreviousAdapter", err)
	}
	a := testAdapter(t, "m6-c", 1.0, adapterRoles4...)
	if err := svc.SetAdapter(a); err != nil {
		t.Fatal(err)
	}
	if err := svc.SetAdapter(nil); err != nil {
		t.Fatal(err)
	}
	if err := svc.RestorePreviousAdapter(); err != nil {
		t.Fatal(err)
	}
	if svc.adapterHash != m6Hash(a) {
		t.Fatal("restore after clear did not bring the adapter back")
	}
	if err := svc.RestorePreviousAdapter(); err != ErrNoPreviousAdapter {
		t.Fatalf("second restore: %v want ErrNoPreviousAdapter", err)
	}
}

// Rule 7: a refused adapter never becomes the rollback target.
func TestM6RejectedAdapterIsNotARollbackTarget(t *testing.T) {
	svc := NewService(t.TempDir())
	a := testAdapter(t, "m6-d", 1.0, adapterRoles4...)
	b := testAdapter(t, "m6-e", 1.0, adapterRoles4...)
	if err := svc.SetAdapter(a); err != nil {
		t.Fatal(err)
	}
	if err := svc.SetAdapter([]byte("null")); err == nil {
		t.Fatal("null adapter must be refused")
	}
	if svc.adapterHash != m6Hash(a) {
		t.Fatal("refused adapter changed the serving adapter")
	}
	if err := svc.SetAdapter(b); err != nil {
		t.Fatal(err)
	}
	if err := svc.RestorePreviousAdapter(); err != nil {
		t.Fatal(err)
	}
	if svc.adapterHash != m6Hash(a) {
		t.Fatal("rollback target was not the adapter served before the last accepted set")
	}
}
