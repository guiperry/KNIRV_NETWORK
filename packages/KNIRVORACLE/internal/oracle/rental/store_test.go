package rental

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func tmpStore(t *testing.T) *Store {
	t.Helper()
	p := filepath.Join(t.TempDir(), "rentals.json")
	s, err := Open(p)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	return s
}

// TestCreateCancelSurvivesRestart proves a rental created before a restart is
// still cancellable afterwards, and that its hold cannot be reused (Q409).
func TestCreateCancelSurvivesRestart(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "rentals.json")

	first, err := Open(p)
	if err != nil {
		t.Fatalf("open1: %v", err)
	}
	if err := first.Create("r1", "hold-1", "op1", time.Unix(1000, 0)); err != nil {
		t.Fatalf("create: %v", err)
	}
	// Simulate a restart: a brand-new Store opens the same path.
	restarted, err := Open(p)
	if err != nil {
		t.Fatalf("open2 (restart): %v", err)
	}
	r, err := restarted.Get("r1")
	if err != nil {
		t.Fatalf("get after restart: %v", err)
	}
	if r.Status != StatusActive {
		t.Fatalf("expected active after restart, got %s", r.Status)
	}
	if !restarted.HoldInUse("hold-1") {
		t.Fatalf("hold should still be in use after restart")
	}
	// Cancel after restart.
	if err := restarted.Cancel("r1", time.Unix(2000, 0)); err != nil {
		t.Fatalf("cancel after restart: %v", err)
	}
	// The hold is released (no longer active) but must remain marked used so it
	// can never back a second rental.
	if restarted.HoldInUse("hold-1") {
		t.Fatalf("hold should be released (not active) after cancel")
	}
	if !restarted.HoldUsed("hold-1") {
		t.Fatalf("hold must stay marked used after cancel")
	}
	// The hold cannot be reused by a second rental.
	if err := restarted.Create("r2", "hold-1", "op2", time.Unix(2001, 0)); !errors.Is(err, ErrHoldInUse) {
		t.Fatalf("expected hold reuse to be rejected with ErrHoldInUse, got %v", err)
	}
	// Cancel is idempotent: released exactly once (no error, no double release).
	if err := restarted.Cancel("r1", time.Unix(2002, 0)); err != nil {
		t.Fatalf("idempotent cancel: %v", err)
	}
	r2, err := restarted.Get("r1")
	if err != nil {
		t.Fatalf("get cancelled: %v", err)
	}
	if r2.Status != StatusCancelled {
		t.Fatalf("expected cancelled, got %s", r2.Status)
	}
	if r2.ReleasedAt != 2000 {
		t.Fatalf("expected single release time 2000, got %d", r2.ReleasedAt)
	}
}

// TestFileModeAfterSave proves the persisted file and its directory are not
// world- or group-accessible (F1, check 7). A rental file holds operator, hold
// id and timestamps that must stay private to the owner.
func TestFileModeAfterSave(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "sub", "rentals.json")

	s, err := Open(p)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	if err := s.Create("r1", "hold-1", "op1", time.Unix(1000, 0)); err != nil {
		t.Fatalf("create: %v", err)
	}

	fi, err := os.Stat(p)
	if err != nil {
		t.Fatalf("stat file: %v", err)
	}
	if mode := fi.Mode().Perm(); mode != 0o600 {
		t.Fatalf("rental file mode = %o, want 600", mode)
	}

	di, err := os.Stat(filepath.Dir(p))
	if err != nil {
		t.Fatalf("stat dir: %v", err)
	}
	if mode := di.Mode().Perm(); mode != 0o700 {
		t.Fatalf("rental dir mode = %o, want 700", mode)
	}
}

func TestCreateRejectsDuplicateID(t *testing.T) {
	s := tmpStore(t)
	now := time.Unix(1, 0)
	if err := s.Create("r1", "h1", "op", now); err != nil {
		t.Fatalf("create: %v", err)
	}
	if err := s.Create("r1", "h2", "op", now); err == nil {
		t.Fatalf("expected duplicate id rejection")
	}
}

func TestCancelUnknown(t *testing.T) {
	s := tmpStore(t)
	if err := s.Cancel("nope", time.Unix(1, 0)); err == nil {
		t.Fatalf("expected unknown rental error")
	}
}

// fakeEnder stands in for the token: it records each EndRental call and can be
// told to fail, like a ledger that refuses the write.
type fakeEnder struct {
	calls []string
	fail  error
}

func (f *fakeEnder) EndRental(holdID, spendHoldID string, now time.Time) error {
	f.calls = append(f.calls, holdID+"|"+spendHoldID)
	return f.fail
}

// TestEndPassesTheLinkedSpendHoldAndMarksEnded proves the link: End hands the
// token the rental's deposit hold AND the spend hold recorded for it, then
// records the rental as ended.
func TestEndPassesTheLinkedSpendHoldAndMarksEnded(t *testing.T) {
	s := tmpStore(t)
	if err := s.CreateWithSpendHold("r1", "rental:dep-1", "spend:conn-1", "op1", time.Unix(1000, 0)); err != nil {
		t.Fatalf("create: %v", err)
	}
	tok := &fakeEnder{}
	if err := s.End("r1", tok, time.Unix(2000, 0)); err != nil {
		t.Fatalf("end: %v", err)
	}
	if len(tok.calls) != 1 || tok.calls[0] != "rental:dep-1|spend:conn-1" {
		t.Fatalf("token calls = %v, want one call with the deposit and the linked spend hold", tok.calls)
	}
	r, err := s.Get("r1")
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if r.Status != StatusEnded || r.ReleasedAt != 2000 {
		t.Fatalf("rental = %+v, want status ended, released at 2000", r)
	}
	if s.HoldInUse("rental:dep-1") {
		t.Fatalf("deposit hold should not be active after end")
	}
}

// TestEndWithoutSpendHoldPassesEmptyLink proves a rental made with Create (no
// spend hold) ends with an empty spend hold id.
func TestEndWithoutSpendHoldPassesEmptyLink(t *testing.T) {
	s := tmpStore(t)
	if err := s.Create("r1", "rental:dep-1", "op1", time.Unix(1000, 0)); err != nil {
		t.Fatalf("create: %v", err)
	}
	tok := &fakeEnder{}
	if err := s.End("r1", tok, time.Unix(2000, 0)); err != nil {
		t.Fatalf("end: %v", err)
	}
	if len(tok.calls) != 1 || tok.calls[0] != "rental:dep-1|" {
		t.Fatalf("token calls = %v, want one call with an empty spend hold id", tok.calls)
	}
}

// TestEndTokenFailureLeavesRentalActiveThenRetrySucceeds proves the order: when
// the token step fails the rental is NOT marked ended (on disk either), and a
// retry ends it.
func TestEndTokenFailureLeavesRentalActiveThenRetrySucceeds(t *testing.T) {
	p := filepath.Join(t.TempDir(), "rentals.json")
	s, err := Open(p)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	if err := s.CreateWithSpendHold("r1", "rental:dep-1", "spend:conn-1", "op1", time.Unix(1000, 0)); err != nil {
		t.Fatalf("create: %v", err)
	}
	boom := errors.New("ledger refused the write")
	tok := &fakeEnder{fail: boom}
	if err := s.End("r1", tok, time.Unix(2000, 0)); !errors.Is(err, boom) {
		t.Fatalf("end: want the token error, got %v", err)
	}
	r, _ := s.Get("r1")
	if r.Status != StatusActive || r.ReleasedAt != 0 {
		t.Fatalf("rental after failed end = %+v, want still active", r)
	}
	if !s.HoldInUse("rental:dep-1") {
		t.Fatalf("deposit hold should still be active after a failed end")
	}
	reopened, err := Open(p)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	if rr, _ := reopened.Get("r1"); rr.Status != StatusActive {
		t.Fatalf("rental on disk after failed end = %s, want active", rr.Status)
	}

	tok.fail = nil
	if err := s.End("r1", tok, time.Unix(3000, 0)); err != nil {
		t.Fatalf("retry end: %v", err)
	}
	r, _ = s.Get("r1")
	if r.Status != StatusEnded || r.ReleasedAt != 3000 {
		t.Fatalf("rental after retry = %+v, want ended at 3000", r)
	}
}

// TestEndSaveFailureRollsBackThenRetrySucceeds covers the other half: the token
// step succeeded but the record could not be saved. End reports the error and
// keeps the rental active, so a retry is not skipped; the retry asks the token
// again (a no-op there) and saves the record.
func TestEndSaveFailureRollsBackThenRetrySucceeds(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "rentals.json")
	s, err := Open(p)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	if err := s.CreateWithSpendHold("r1", "rental:dep-1", "spend:conn-1", "op1", time.Unix(1000, 0)); err != nil {
		t.Fatalf("create: %v", err)
	}
	// Point the store below a regular file so the save cannot succeed.
	blocker := filepath.Join(dir, "blocker")
	if err := os.WriteFile(blocker, []byte("x"), 0o600); err != nil {
		t.Fatalf("write blocker: %v", err)
	}
	s.path = filepath.Join(blocker, "rentals.json")
	tok := &fakeEnder{}
	if err := s.End("r1", tok, time.Unix(2000, 0)); err == nil {
		t.Fatalf("expected end to fail when the record cannot be saved")
	}
	r, _ := s.Get("r1")
	if r.Status != StatusActive || r.ReleasedAt != 0 {
		t.Fatalf("rental after failed save = %+v, want rolled back to active", r)
	}
	if !s.HoldInUse("rental:dep-1") {
		t.Fatalf("deposit hold should be active again after the rollback")
	}

	s.path = p
	if err := s.End("r1", tok, time.Unix(3000, 0)); err != nil {
		t.Fatalf("retry end: %v", err)
	}
	if len(tok.calls) != 2 {
		t.Fatalf("token calls = %d, want 2 (the retry asks the token again)", len(tok.calls))
	}
	reopened, err := Open(p)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	rr, _ := reopened.Get("r1")
	if rr.Status != StatusEnded || rr.ReleasedAt != 3000 {
		t.Fatalf("rental on disk after retry = %+v, want ended at 3000", rr)
	}
}

// TestEndIdempotent proves a second End changes nothing in the store: same
// status, same single release time. It still asks the token, whose EndRental is
// itself a no-op the second time.
func TestEndIdempotent(t *testing.T) {
	s := tmpStore(t)
	if err := s.CreateWithSpendHold("r1", "rental:dep-1", "spend:conn-1", "op1", time.Unix(1000, 0)); err != nil {
		t.Fatalf("create: %v", err)
	}
	tok := &fakeEnder{}
	if err := s.End("r1", tok, time.Unix(2000, 0)); err != nil {
		t.Fatalf("end: %v", err)
	}
	if err := s.End("r1", tok, time.Unix(2500, 0)); err != nil {
		t.Fatalf("second end: %v", err)
	}
	r, _ := s.Get("r1")
	if r.Status != StatusEnded || r.ReleasedAt != 2000 {
		t.Fatalf("rental after second end = %+v, want ended with the single release time 2000", r)
	}
	if len(tok.calls) != 2 {
		t.Fatalf("token calls = %d, want 2", len(tok.calls))
	}
}

// TestEndAfterCancelStillReleases proves a rental that was only cancelled (Cancel
// moves no money) can still be ended: End asks the token to release, and the
// record keeps its cancelled status and release time.
func TestEndAfterCancelStillReleases(t *testing.T) {
	s := tmpStore(t)
	if err := s.CreateWithSpendHold("r1", "rental:dep-1", "spend:conn-1", "op1", time.Unix(1000, 0)); err != nil {
		t.Fatalf("create: %v", err)
	}
	if err := s.Cancel("r1", time.Unix(1500, 0)); err != nil {
		t.Fatalf("cancel: %v", err)
	}
	tok := &fakeEnder{}
	if err := s.End("r1", tok, time.Unix(2000, 0)); err != nil {
		t.Fatalf("end after cancel: %v", err)
	}
	if len(tok.calls) != 1 || tok.calls[0] != "rental:dep-1|spend:conn-1" {
		t.Fatalf("token calls = %v, want one release call", tok.calls)
	}
	r, _ := s.Get("r1")
	if r.Status != StatusCancelled || r.ReleasedAt != 1500 {
		t.Fatalf("rental = %+v, want still cancelled at 1500", r)
	}
}

func TestEndUnknownRental(t *testing.T) {
	s := tmpStore(t)
	tok := &fakeEnder{}
	if err := s.End("nope", tok, time.Unix(1, 0)); !errors.Is(err, ErrUnknownRental) {
		t.Fatalf("want ErrUnknownRental, got %v", err)
	}
	if len(tok.calls) != 0 {
		t.Fatalf("token was called for an unknown rental")
	}
}

// TestSpendHoldLinkSurvivesRestartAndCannotBeReused proves the link is persisted
// and that a spend hold, like a deposit hold, backs at most one rental.
func TestSpendHoldLinkSurvivesRestartAndCannotBeReused(t *testing.T) {
	p := filepath.Join(t.TempDir(), "rentals.json")
	first, err := Open(p)
	if err != nil {
		t.Fatalf("open1: %v", err)
	}
	if err := first.CreateWithSpendHold("r1", "rental:dep-1", "spend:conn-1", "op1", time.Unix(1000, 0)); err != nil {
		t.Fatalf("create: %v", err)
	}
	restarted, err := Open(p)
	if err != nil {
		t.Fatalf("open2 (restart): %v", err)
	}
	r, err := restarted.Get("r1")
	if err != nil {
		t.Fatalf("get after restart: %v", err)
	}
	if r.SpendHoldID != "spend:conn-1" {
		t.Fatalf("spend hold link after restart = %q, want spend:conn-1", r.SpendHoldID)
	}
	if err := restarted.CreateWithSpendHold("r2", "rental:dep-2", "spend:conn-1", "op2", time.Unix(1001, 0)); !errors.Is(err, ErrHoldInUse) {
		t.Fatalf("reusing a linked spend hold: want ErrHoldInUse, got %v", err)
	}
	if _, err := restarted.Get("r2"); !errors.Is(err, ErrUnknownRental) {
		t.Fatalf("rejected rental r2 must not be recorded, got %v", err)
	}
	tok := &fakeEnder{}
	if err := restarted.End("r1", tok, time.Unix(2000, 0)); err != nil {
		t.Fatalf("end after restart: %v", err)
	}
	if len(tok.calls) != 1 || tok.calls[0] != "rental:dep-1|spend:conn-1" {
		t.Fatalf("token calls after restart = %v, want the persisted link", tok.calls)
	}
}

func TestCreateWithSpendHoldRejectsDepositHoldAsSpendHold(t *testing.T) {
	s := tmpStore(t)
	if err := s.CreateWithSpendHold("r1", "rental:dep-1", "rental:dep-1", "op1", time.Unix(1, 0)); err == nil {
		t.Fatalf("expected a spend hold id equal to the deposit hold id to be rejected")
	}
	if _, err := s.Get("r1"); !errors.Is(err, ErrUnknownRental) {
		t.Fatalf("rejected rental must not be recorded, got %v", err)
	}
}

// pointSaveAtBlocker makes the next persistLocked fail by pointing the store
// below a regular file, so the snapshot directory cannot be created.
func pointSaveAtBlocker(t *testing.T, s *Store) string {
	t.Helper()
	dir := t.TempDir()
	blocker := filepath.Join(dir, "blocker")
	if err := os.WriteFile(blocker, []byte("x"), 0o600); err != nil {
		t.Fatalf("write blocker: %v", err)
	}
	prev := s.path
	s.path = filepath.Join(blocker, "rentals.json")
	return prev
}

// TestCreateSaveFailureLeavesMemoryUnchanged proves a failed persist during
// Create does not leave the new rental (or its holds) in memory: the caller sees
// the error and the in-memory state still matches what is on disk.
func TestCreateSaveFailureLeavesMemoryUnchanged(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "rentals.json")
	s, err := Open(p)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	if err := s.Create("r0", "hold-0", "op0", time.Unix(1000, 0)); err != nil {
		t.Fatalf("seed create: %v", err)
	}

	prev := s.path
	_ = pointSaveAtBlocker(t, s)
	defer func() { s.path = prev }()

	if err := s.Create("r1", "hold-1", "op1", time.Unix(2000, 0)); err == nil {
		t.Fatalf("expected create to fail when the record cannot be saved")
	}
	if _, err := s.Get("r1"); !errors.Is(err, ErrUnknownRental) {
		t.Fatalf("failed create must not be recorded in memory, got %v", err)
	}
	if s.HoldInUse("hold-1") {
		t.Fatalf("hold of a failed create must not be in use")
	}
	if s.HoldUsed("hold-1") {
		t.Fatalf("hold of a failed create must not be marked used")
	}
	// The pre-existing rental is untouched.
	r0, err := s.Get("r0")
	if err != nil || r0.Status != StatusActive {
		t.Fatalf("existing rental changed: %+v, %v", r0, err)
	}
	if !s.HoldInUse("hold-0") {
		t.Fatalf("existing hold should still be in use")
	}
}

// TestCancelSaveFailureLeavesMemoryUnchanged proves a failed persist during
// Cancel rolls the in-memory record and hold binding back, so memory never
// diverges from the still-active rental on disk.
func TestCancelSaveFailureLeavesMemoryUnchanged(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "rentals.json")
	s, err := Open(p)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	if err := s.Create("r1", "hold-1", "op1", time.Unix(1000, 0)); err != nil {
		t.Fatalf("create: %v", err)
	}

	prev := s.path
	_ = pointSaveAtBlocker(t, s)
	defer func() { s.path = prev }()

	if err := s.Cancel("r1", time.Unix(2000, 0)); err == nil {
		t.Fatalf("expected cancel to fail when the record cannot be saved")
	}
	r, err := s.Get("r1")
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if r.Status != StatusActive || r.ReleasedAt != 0 {
		t.Fatalf("rental after failed cancel = %+v, want still active", r)
	}
	if !s.HoldInUse("hold-1") {
		t.Fatalf("hold should still be in use after a failed cancel")
	}
	// The version on disk is still active too.
	reopened, err := Open(p)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	if rr, _ := reopened.Get("r1"); rr.Status != StatusActive {
		t.Fatalf("rental on disk after failed cancel = %s, want active", rr.Status)
	}
}

// TestCancelSurvivesRestartReopen proves cancel is durable: after Cancel, a
// brand-new Store opening the same path sees the cancelled status, the single
// release time, a released (not active) but still-used hold, and still rejects
// reusing that hold. It fails if the cancel persist is dropped.
func TestCancelSurvivesRestartReopen(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "rentals.json")

	first, err := Open(p)
	if err != nil {
		t.Fatalf("open1: %v", err)
	}
	if err := first.Create("r1", "hold-1", "op1", time.Unix(1000, 0)); err != nil {
		t.Fatalf("create: %v", err)
	}
	if err := first.Cancel("r1", time.Unix(2000, 0)); err != nil {
		t.Fatalf("cancel: %v", err)
	}

	restarted, err := Open(p)
	if err != nil {
		t.Fatalf("open2 (restart): %v", err)
	}
	r, err := restarted.Get("r1")
	if err != nil {
		t.Fatalf("get after restart: %v", err)
	}
	if r.Status != StatusCancelled {
		t.Fatalf("status after restart = %s, want cancelled", r.Status)
	}
	if r.ReleasedAt != 2000 {
		t.Fatalf("released at after restart = %d, want 2000", r.ReleasedAt)
	}
	if restarted.HoldInUse("hold-1") {
		t.Fatalf("hold should not be active after restarting a cancelled rental")
	}
	if !restarted.HoldUsed("hold-1") {
		t.Fatalf("hold must stay marked used after restart")
	}
	if err := restarted.Create("r2", "hold-1", "op2", time.Unix(2001, 0)); !errors.Is(err, ErrHoldInUse) {
		t.Fatalf("expected hold reuse to still be rejected after restart with ErrHoldInUse, got %v", err)
	}
}

// TestPersistFileSyncFailureLeavesPreviousSnapshot proves the durable write only
// publishes after the temp file is flushed: when the file fsync fails the rename
// never runs, the previous snapshot stays readable on disk, and Create's rollback
// keeps memory equal to disk.
func TestPersistFileSyncFailureLeavesPreviousSnapshot(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "rentals.json")
	s, err := Open(p)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	if err := s.Create("r0", "hold-0", "op0", time.Unix(1000, 0)); err != nil {
		t.Fatalf("seed create: %v", err)
	}

	boom := errors.New("fsync refused")
	prev := fsyncFileFn
	fsyncFileFn = func(*os.File) error { return boom }
	defer func() { fsyncFileFn = prev }()

	if err := s.Create("r1", "hold-1", "op1", time.Unix(2000, 0)); !errors.Is(err, boom) {
		t.Fatalf("create: want the fsync error, got %v", err)
	}
	if _, err := s.Get("r1"); !errors.Is(err, ErrUnknownRental) {
		t.Fatalf("failed create must not be recorded in memory, got %v", err)
	}
	if s.HoldInUse("hold-1") || s.HoldUsed("hold-1") {
		t.Fatalf("holds of a failed create must not stay bound")
	}
	if _, err := os.Stat(p + ".tmp"); !os.IsNotExist(err) {
		t.Fatalf("failed create must not leave a temp file behind, stat err = %v", err)
	}

	reopened, err := Open(p)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	if r0, err := reopened.Get("r0"); err != nil || r0.Status != StatusActive {
		t.Fatalf("previous snapshot damaged: rental %+v, err %v", r0, err)
	}
	if _, err := reopened.Get("r1"); !errors.Is(err, ErrUnknownRental) {
		t.Fatalf("failed create leaked to disk, got %v", err)
	}
}

// TestPersistFlushesFileThenDirectoryBeforeRename proves a successful persist
// fsyncs the temp file and the directory and only then renames the temp file over
// the snapshot.
func TestPersistFlushesFileThenDirectoryBeforeRename(t *testing.T) {
	s := tmpStore(t)

	var events []string
	prevFile, prevOpen, prevDir, prevRename := fsyncFileFn, openDirFn, fsyncDirFn, renameFn
	fsyncFileFn = func(f *os.File) error { events = append(events, "file"); return f.Sync() }
	openDirFn = func(dir string) (*os.File, error) { events = append(events, "opendir"); return os.Open(dir) }
	fsyncDirFn = func(d *os.File) error { events = append(events, "dir"); return d.Sync() }
	renameFn = func(oldpath, newpath string) error {
		events = append(events, "rename")
		return os.Rename(oldpath, newpath)
	}
	defer func() { fsyncFileFn, openDirFn, fsyncDirFn, renameFn = prevFile, prevOpen, prevDir, prevRename }()

	if err := s.Create("r1", "hold-1", "op1", time.Unix(1000, 0)); err != nil {
		t.Fatalf("create: %v", err)
	}
	want := []string{"file", "opendir", "dir", "rename"}
	if len(events) != len(want) {
		t.Fatalf("persist steps = %v, want %v", events, want)
	}
	for i := range want {
		if events[i] != want[i] {
			t.Fatalf("persist steps = %v, want %v", events, want)
		}
	}
}

// TestCancelAfterEndIsNoOp proves an ended rental is terminal: a late Cancel
// leaves the ended status, the original release time and the released hold,
// stays unchanged on a second call and survives a reopen.
func TestCancelAfterEndIsNoOp(t *testing.T) {
	p := filepath.Join(t.TempDir(), "rentals.json")
	s, err := Open(p)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	if err := s.CreateWithSpendHold("r1", "rental:dep-1", "spend:conn-1", "op1", time.Unix(1000, 0)); err != nil {
		t.Fatalf("create: %v", err)
	}
	tok := &fakeEnder{}
	if err := s.End("r1", tok, time.Unix(2000, 0)); err != nil {
		t.Fatalf("end: %v", err)
	}

	if err := s.Cancel("r1", time.Unix(2500, 0)); err != nil {
		t.Fatalf("cancel after end: %v", err)
	}
	r, err := s.Get("r1")
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if r.Status != StatusEnded || r.ReleasedAt != 2000 {
		t.Fatalf("rental after late cancel = %+v, want ended at 2000", r)
	}
	if s.HoldInUse("rental:dep-1") {
		t.Fatalf("ended rental must not be active after a late cancel")
	}
	if err := s.Cancel("r1", time.Unix(2600, 0)); err != nil {
		t.Fatalf("second cancel after end: %v", err)
	}
	if r, _ := s.Get("r1"); r.Status != StatusEnded || r.ReleasedAt != 2000 {
		t.Fatalf("rental after second late cancel = %+v, want unchanged ended at 2000", r)
	}

	reopened, err := Open(p)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	rr, err := reopened.Get("r1")
	if err != nil {
		t.Fatalf("get after reopen: %v", err)
	}
	if rr.Status != StatusEnded || rr.ReleasedAt != 2000 {
		t.Fatalf("rental after reopen = %+v, want ended at 2000", rr)
	}
}

// TestCancelAfterEndNeverWrites proves a late Cancel on an ended rental does not
// even attempt a disk write, so a failing path cannot corrupt the ended state. A
// blocker path is staged; Cancel still returns nil and the ended record survives.
func TestCancelAfterEndNeverWrites(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "rentals.json")
	s, err := Open(p)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	if err := s.CreateWithSpendHold("r1", "rental:dep-1", "spend:conn-1", "op1", time.Unix(1000, 0)); err != nil {
		t.Fatalf("create: %v", err)
	}
	tok := &fakeEnder{}
	if err := s.End("r1", tok, time.Unix(2000, 0)); err != nil {
		t.Fatalf("end: %v", err)
	}

	prev := s.path
	_ = pointSaveAtBlocker(t, s)
	defer func() { s.path = prev }()

	if err := s.Cancel("r1", time.Unix(2500, 0)); err != nil {
		t.Fatalf("cancel after end on an unwritable path must not write, got %v", err)
	}
	r, err := s.Get("r1")
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if r.Status != StatusEnded || r.ReleasedAt != 2000 {
		t.Fatalf("rental after failed-path late cancel = %+v, want ended at 2000", r)
	}

	s.path = prev
	reopened, err := Open(p)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	if rr, err := reopened.Get("r1"); err != nil || rr.Status != StatusEnded || rr.ReleasedAt != 2000 {
		t.Fatalf("ended state after reopen = %+v, %v", rr, err)
	}
}

// TestCreateWithSpendHoldSaveFailureReleasesSpendHold proves a failed persist on a
// rental with a spend hold releases BOTH the deposit hold and the spend hold, so
// neither stays marked used and the same spend hold can back a later rental.
func TestCreateWithSpendHoldSaveFailureReleasesSpendHold(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "rentals.json")
	s, err := Open(p)
	if err != nil {
		t.Fatalf("open: %v", err)
	}

	prev := s.path
	_ = pointSaveAtBlocker(t, s)
	defer func() { s.path = prev }()

	if err := s.CreateWithSpendHold("r1", "rental:dep-1", "spend:conn-1", "op1", time.Unix(2000, 0)); err == nil {
		t.Fatalf("expected create to fail when the record cannot be saved")
	}
	if _, err := s.Get("r1"); !errors.Is(err, ErrUnknownRental) {
		t.Fatalf("failed create must not be recorded in memory, got %v", err)
	}
	if s.HoldInUse("rental:dep-1") {
		t.Fatalf("deposit hold of a failed create must not be in use")
	}
	if s.HoldUsed("rental:dep-1") {
		t.Fatalf("deposit hold of a failed create must not be marked used")
	}
	if s.HoldUsed("spend:conn-1") {
		t.Fatalf("spend hold of a failed create must be released, still marked used")
	}

	s.path = prev
	// The released spend hold can back a later rental.
	if err := s.CreateWithSpendHold("r2", "rental:dep-2", "spend:conn-1", "op2", time.Unix(2001, 0)); err != nil {
		t.Fatalf("spend hold should be reusable after the failed create was rolled back: %v", err)
	}
}
