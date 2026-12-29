package workflowrec

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// A password field value never appears in the store (acceptance, T-675).
func TestPasswordFieldNeverStored(t *testing.T) {
	r, dir := newTestRecorder(t)
	id, err := r.Start(granted(), "login")
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	if err := r.Observe(Context{App: "browser", PasswordField: true}, "type", "hunter2-pw"); err != nil {
		t.Fatalf("Observe: %v", err)
	}
	if err := r.Observe(Context{App: "browser"}, "type", "visible text"); err != nil {
		t.Fatalf("Observe plain: %v", err)
	}
	if _, err := r.Stop(); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	raw, err := os.ReadFile(filepath.Join(dir, id+".json"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "hunter2") {
		t.Fatal("password field value reached the stored file")
	}
	rec, err := r.Load(id)
	if err != nil {
		t.Fatal(err)
	}
	dump, _ := json.Marshal(rec)
	if strings.Contains(string(dump), "hunter2") {
		t.Fatalf("password field value in loaded record: %s", dump)
	}
	if rec.Dropped != 1 || len(rec.Events) != 1 {
		t.Fatalf("dropped %d events %d; want 1 dropped, 1 stored", rec.Dropped, len(rec.Events))
	}
}

func TestPrivateWindowAndExcludedAppDropped(t *testing.T) {
	r, _ := newTestRecorder(t)
	r.SetExcludedApps("KeePass", "  Bank App ")
	id, err := r.Start(granted(), "windows")
	if err != nil {
		t.Fatal(err)
	}
	must := func(ctx Context, text string) {
		t.Helper()
		if err := r.Observe(ctx, "click", text); err != nil {
			t.Fatalf("Observe(%q): %v", text, err)
		}
	}
	must(Context{App: "browser", Private: true}, "private-window-text")
	must(Context{App: "keepass"}, "vault-entry")
	must(Context{App: "BANK APP"}, "account-balance")
	must(Context{App: "editor"}, "kept-text")
	if _, err := r.Stop(); err != nil {
		t.Fatal(err)
	}
	rec, err := r.Load(id)
	if err != nil {
		t.Fatal(err)
	}
	dump, _ := json.Marshal(rec)
	for _, leaked := range []string{"private-window-text", "vault-entry", "account-balance"} {
		if strings.Contains(string(dump), leaked) {
			t.Fatalf("dropped observation %q was stored", leaked)
		}
	}
	if !strings.Contains(string(dump), "kept-text") {
		t.Fatal("ordinary observation was not stored")
	}
	if rec.Dropped != 3 {
		t.Fatalf("dropped %d; want 3", rec.Dropped)
	}
}

func TestPauseDropsObservationsAndRefusesStart(t *testing.T) {
	r, _ := newTestRecorder(t)
	r.Pause()
	if !r.Paused() {
		t.Fatal("Paused() false after Pause")
	}
	if _, err := r.Start(granted(), "paused"); !errors.Is(err, ErrPaused) {
		t.Fatalf("Start while paused: %v; want ErrPaused", err)
	}
	r.Resume()
	id, err := r.Start(granted(), "resumed")
	if err != nil {
		t.Fatalf("Start after resume: %v", err)
	}
	r.Pause()
	if err := r.Observe(Context{}, "click", "while-paused"); err != nil {
		t.Fatalf("Record while paused: %v", err)
	}
	r.Resume()
	if err := r.Observe(Context{}, "click", "after-resume"); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Stop(); err != nil {
		t.Fatal(err)
	}
	rec, err := r.Load(id)
	if err != nil {
		t.Fatal(err)
	}
	dump, _ := json.Marshal(rec)
	if strings.Contains(string(dump), "while-paused") {
		t.Fatal("observation captured during pause was stored")
	}
	if len(rec.Events) != 1 || rec.Dropped != 1 {
		t.Fatalf("events %d dropped %d; want 1 and 1", len(rec.Events), rec.Dropped)
	}
}

func TestPauseKeepsActiveRecordingStoppable(t *testing.T) {
	r, _ := newTestRecorder(t)
	id, err := r.Start(granted(), "pause midway")
	if err != nil {
		t.Fatal(err)
	}
	r.Pause()
	if _, err := r.Stop(); err != nil {
		t.Fatalf("Stop while paused: %v", err)
	}
	if _, err := r.Load(id); err != nil {
		t.Fatalf("Load after stop while paused: %v", err)
	}
}

func TestEventCapRefusesFurtherEvents(t *testing.T) {
	r, _ := newTestRecorder(t)
	r.maxEvents = 2
	if _, err := r.Start(granted(), "cap"); err != nil {
		t.Fatal(err)
	}
	if err := r.Observe(Context{}, "a", "1"); err != nil {
		t.Fatal(err)
	}
	if err := r.Observe(Context{}, "a", "2"); err != nil {
		t.Fatal(err)
	}
	if err := r.Observe(Context{}, "a", "3"); !errors.Is(err, ErrCapExceeded) {
		t.Fatalf("third event: %v; want ErrCapExceeded", err)
	}
}

func TestByteCapRefusesOversizeEvent(t *testing.T) {
	r, _ := newTestRecorder(t)
	r.maxBytes = 16
	if _, err := r.Start(granted(), "bytes"); err != nil {
		t.Fatal(err)
	}
	if err := r.Observe(Context{}, "k", strings.Repeat("x", 64)); !errors.Is(err, ErrCapExceeded) {
		t.Fatalf("oversize event: %v; want ErrCapExceeded", err)
	}
}

func TestRecordingsEncryptedAtRest(t *testing.T) {
	r, dir := newTestRecorder(t)
	id, err := r.Start(granted(), "at rest")
	if err != nil {
		t.Fatal(err)
	}
	if err := r.Observe(Context{}, "click", "quietmarker-123 ordinary words"); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Stop(); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(dir, id+".json"))
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"quietmarker", "ordinary words", "at rest", "\"events\""} {
		if strings.Contains(string(raw), p) {
			t.Fatalf("stored file holds plaintext %q", p)
		}
	}
	info, err := os.Stat(filepath.Join(dir, storeKeyFileName))
	if err != nil {
		t.Fatalf("store key missing: %v", err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("store key mode %o; want 0600", info.Mode().Perm())
	}
	if _, err := r.Load(id); err != nil {
		t.Fatalf("Load: %v", err)
	}
}

func TestWrongKeyCannotRead(t *testing.T) {
	r, dir := newTestRecorder(t)
	id, err := r.Start(granted(), "key")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.Stop(); err != nil {
		t.Fatal(err)
	}
	other := make([]byte, storeKeySize)
	for i := range other {
		other[i] = byte(i + 1)
	}
	if err := os.WriteFile(filepath.Join(dir, storeKeyFileName), other, 0o600); err != nil {
		t.Fatal(err)
	}
	r.key = nil
	if _, err := r.Load(id); !errors.Is(err, ErrDecrypt) {
		t.Fatalf("Load with wrong key: %v; want ErrDecrypt", err)
	}
}

func TestLoadDoesNotCreateKey(t *testing.T) {
	r, dir := newTestRecorder(t)
	if _, err := r.Load(strings.Repeat("a", 32)); err == nil {
		t.Fatal("Load of missing recording succeeded")
	}
	if _, err := os.Stat(filepath.Join(dir, storeKeyFileName)); !os.IsNotExist(err) {
		t.Fatalf("read path created a store key: %v", err)
	}
}

func TestDeleteAllRemovesRecordsAndAdapters(t *testing.T) {
	r, dir := newTestRecorder(t)
	var removed []string
	r.AddAdapterRemover(func(id string) error {
		removed = append(removed, id)
		return nil
	})
	var ids []string
	for i := 0; i < 2; i++ {
		id, err := r.Start(granted(), "one")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := r.Stop(); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	if _, err := r.Start(granted(), "still active"); err != nil {
		t.Fatal(err)
	}
	if err := r.DeleteAll(); err != nil {
		t.Fatalf("DeleteAll: %v", err)
	}
	if r.Active() {
		t.Fatal("active recording survived DeleteAll")
	}
	if len(removed) != 2 {
		t.Fatalf("adapter removers ran for %v; want both recordings", removed)
	}
	for _, id := range ids {
		if _, err := os.Stat(filepath.Join(dir, id+".json")); !os.IsNotExist(err) {
			t.Fatalf("recording %s still on disk: %v", id, err)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, storeKeyFileName)); !os.IsNotExist(err) {
		t.Fatalf("store key still on disk: %v", err)
	}
	pending, err := r.ListPending()
	if err != nil || len(pending) != 0 {
		t.Fatalf("ListPending after delete: %v, %v", pending, err)
	}
}

func TestDeleteKeepsRecordWhenAdapterRemovalFails(t *testing.T) {
	r, dir := newTestRecorder(t)
	r.AddAdapterRemover(func(id string) error { return errors.New("adapter busy") })
	id, err := r.Start(granted(), "stuck")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.Stop(); err != nil {
		t.Fatal(err)
	}
	if err := r.DeleteAll(); err == nil {
		t.Fatal("DeleteAll returned nil despite adapter failure")
	}
	if _, err := os.Stat(filepath.Join(dir, id+".json")); err != nil {
		t.Fatalf("recording removed although its adapter was not: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, storeKeyFileName)); err != nil {
		t.Fatalf("store key removed while a recording remains: %v", err)
	}
}

func TestPurgeExpiredRemovesOnlyOldRecordings(t *testing.T) {
	r, _ := newTestRecorder(t)
	base := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	clock := base
	r.now = func() time.Time { return clock }
	if err := r.SetRetention(24 * time.Hour); err != nil {
		t.Fatal(err)
	}
	oldID, err := r.Start(granted(), "old")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.Stop(); err != nil {
		t.Fatal(err)
	}
	clock = base.Add(48 * time.Hour)
	newID, err := r.Start(granted(), "new")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.Stop(); err != nil {
		t.Fatal(err)
	}
	n, err := r.PurgeExpired()
	if err != nil {
		t.Fatalf("PurgeExpired: %v", err)
	}
	if n != 1 {
		t.Fatalf("purged %d; want 1", n)
	}
	if _, err := r.Load(oldID); err == nil {
		t.Fatal("expired recording still loadable")
	}
	if _, err := r.Load(newID); err != nil {
		t.Fatalf("fresh recording removed: %v", err)
	}
}

func TestSetRetentionRejectsNonPositive(t *testing.T) {
	r, _ := newTestRecorder(t)
	if err := r.SetRetention(0); err == nil {
		t.Fatal("zero retention accepted")
	}
}

// Regression for the Record() bypass (T-675 CHANGES 2): the only exported write
// path is Observe, and a password field or private window is dropped even when
// the caller passes no app name and no other context.
func TestEmptyContextCannotBypassDrops(t *testing.T) {
	r, _ := newTestRecorder(t)
	if _, err := r.Start(granted(), "bypass"); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if err := r.Observe(Context{PasswordField: true}, "type", "bypass-secret"); err != nil {
		t.Fatalf("Observe password: %v", err)
	}
	if err := r.Observe(Context{Private: true}, "type", "bypass-private"); err != nil {
		t.Fatalf("Observe private: %v", err)
	}
	id, err := r.Stop()
	if err != nil {
		t.Fatalf("Stop: %v", err)
	}
	rec, err := r.Load(id)
	if err != nil {
		t.Fatal(err)
	}
	if len(rec.Events) != 0 || rec.Dropped != 2 {
		t.Fatalf("events %d dropped %d; want 0 stored, 2 dropped", len(rec.Events), rec.Dropped)
	}
	dump, _ := json.Marshal(rec)
	if strings.Contains(string(dump), "bypass-secret") || strings.Contains(string(dump), "bypass-private") {
		t.Fatalf("dropped text reached the recording: %s", dump)
	}
}
