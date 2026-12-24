package promotion

import (
	"errors"
	"testing"
	"time"
)

func pendingRecord(t *testing.T) *Record {
	t.Helper()
	r := validRecord(t)
	return &r
}

func afterDeadline(r *Record) time.Time { return time.Unix(r.VetoDeadlineUnix, 0) }

func TestResumeNoRecord(t *testing.T) {
	d, err := Resume(nil, 0, testNet, testChain, RoleActive, testDecid)
	if err != nil || d.Action != ActionContinue || d.Epoch != 1 {
		t.Fatalf("genesis: %+v %v, want continue at 1", d, err)
	}
	d, err = Resume(nil, 7, testNet, testChain, RoleStandby, testDecid)
	if err != nil || d.Action != ActionContinue || d.Epoch != 7 {
		t.Fatalf("no record: %+v %v, want continue at 7", d, err)
	}
	if _, err := Resume(nil, 7, testNet, testChain, Role("oracle-admin"), testDecid); err == nil {
		t.Fatal("unknown role accepted")
	}
}

// Design T4: crash after promotion.json, before the first head. A restart in
// the active role signs epoch N+1, and once that head exists, never again.
func TestResumeAfterRecordBeforeFirstHeadSignsOnce(t *testing.T) {
	r := pendingRecord(t)
	d, err := Resume(r, 7, testNet, testChain, RoleActive, afterDeadline(r))
	if err != nil || d.Action != ActionSignFirst || d.Epoch != 8 {
		t.Fatalf("first resume: %+v %v, want sign_first at 8", d, err)
	}
	d, err = Resume(r, 8, testNet, testChain, RoleActive, afterDeadline(r).Add(time.Hour))
	if err != nil || d.Action != ActionContinue || d.Epoch != 8 {
		t.Fatalf("second resume: %+v %v, want continue at 8", d, err)
	}
}

// Design T5: the N+1 head was written but the promoted marker was lost. No
// second bump, in either role.
func TestResumeAfterHeadMarkerLostNoSecondBump(t *testing.T) {
	r := pendingRecord(t)
	for _, role := range []Role{RoleActive, RoleStandby} {
		d, err := Resume(r, 8, testNet, testChain, role, afterDeadline(r))
		if err != nil || d.Action != ActionContinue || d.Epoch != 8 {
			t.Fatalf("%s: %+v %v, want continue at 8", role, d, err)
		}
	}
}

// §3.8: a record whose swap did not happen (still the standby role) never
// signs; it reports promotion_pending.
func TestResumeStandbyRoleNeverSigns(t *testing.T) {
	r := pendingRecord(t)
	d, err := Resume(r, 7, testNet, testChain, RoleStandby, afterDeadline(r).Add(time.Minute))
	if err != nil || d.Action != ActionPending || d.Epoch != 7 {
		t.Fatalf("standby: %+v %v, want promotion_pending at 7", d, err)
	}
}

// v2-b: the veto window resumes with the same deadline after a restart; never
// a fresh window and never an early swap, whatever role the node holds.
func TestVetoWindowResumesAfterRestart(t *testing.T) {
	r := pendingRecord(t)
	deadline := time.Unix(r.VetoDeadlineUnix, 0)
	for _, role := range []Role{RoleStandby, RoleActive} {
		d, err := Resume(r, 7, testNet, testChain, role, deadline.Add(-time.Second))
		if err != nil || d.Action != ActionVetoWindow || d.Epoch != 7 || !d.Deadline.Equal(deadline) {
			t.Fatalf("%s before deadline: %+v %v, want veto_window at 7 until %s", role, d, err, deadline)
		}
	}
	d, err := Resume(r, 7, testNet, testChain, RoleActive, deadline)
	if err != nil || d.Action != ActionSignFirst {
		t.Fatalf("at the deadline: %+v %v, want sign_first", d, err)
	}
}

// n2: promotion.json is fsynced and wins over the head file, which is not.
func TestResumePromotedRecordWinsOverHeadFile(t *testing.T) {
	r := pendingRecord(t)
	r.PromotedAtUnix = r.VetoDeadlineUnix
	d, err := Resume(r, 7, testNet, testChain, RoleActive, afterDeadline(r))
	if err != nil || d.Action != ActionContinue || d.Epoch != 8 {
		t.Fatalf("head file behind the record: %+v %v, want continue at 8", d, err)
	}
	d, err = Resume(r, 9, testNet, testChain, RoleActive, afterDeadline(r))
	if err != nil || d.Epoch != 9 {
		t.Fatalf("head file ahead of an old record: %+v %v, want 9", d, err)
	}
}

func TestResumeRefusesStaleAndAheadRecords(t *testing.T) {
	r := pendingRecord(t)
	if _, err := Resume(r, 9, testNet, testChain, RoleActive, afterDeadline(r)); !errors.Is(err, ErrStaleRecord) {
		t.Fatalf("pending record below the head: got %v", err)
	}
	if _, err := Resume(r, 6, testNet, testChain, RoleActive, afterDeadline(r)); !errors.Is(err, ErrRecordAhead) {
		t.Fatalf("pending record ahead of the head: got %v", err)
	}
	if _, err := Resume(r, 0, testNet, testChain, RoleActive, afterDeadline(r)); !errors.Is(err, ErrRecordAhead) {
		t.Fatalf("pending record on an empty node: got %v", err)
	}
}

func TestResumeAbortedNoBump(t *testing.T) {
	r := pendingRecord(t)
	r.AbortedAtUnix, r.AbortReason = r.DecidedAtUnix+5, "operator cancel"
	d, err := Resume(r, 7, testNet, testChain, RoleActive, afterDeadline(r))
	if err != nil || d.Action != ActionContinue || d.Epoch != 7 {
		t.Fatalf("aborted: %+v %v, want continue at 7", d, err)
	}
}

func TestResumeWrongNetworkOrInvalidRecordRefused(t *testing.T) {
	r := pendingRecord(t)
	if _, err := Resume(r, 7, "other", testChain, RoleActive, afterDeadline(r)); !errors.Is(err, ErrWrongNetwork) {
		t.Fatalf("other network: got %v", err)
	}
	if _, err := Resume(r, 7, testNet, "other", RoleActive, afterDeadline(r)); !errors.Is(err, ErrWrongNetwork) {
		t.Fatalf("other chain: got %v", err)
	}
	bad := *r
	bad.ToEpoch = 10
	if _, err := Resume(&bad, 7, testNet, testChain, RoleActive, afterDeadline(r)); !errors.Is(err, ErrInvalidRecord) {
		t.Fatalf("invalid record: got %v", err)
	}
}
