package workflowrec

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func granted() Consent {
	return Consent{Scope: ConsentScope, Granted: true}
}

func newTestRecorder(t *testing.T) (*Recorder, string) {
	t.Helper()
	r, dir, _ := newTestRecorderKeys(t)
	return r, dir
}

// newTestRecorderKeys uses an in-memory key provider, so no key touches disk.
func newTestRecorderKeys(t *testing.T) (*Recorder, string, *fakeKeys) {
	t.Helper()
	dir := t.TempDir()
	fk := &fakeKeys{}
	r, err := NewRecorderWithKeys(dir, nil, fk)
	if err != nil {
		t.Fatalf("NewRecorderWithKeys: %v", err)
	}
	return r, dir, fk
}

func TestNoRecordingWithoutExplicitStart(t *testing.T) {
	r, dir := newTestRecorder(t)

	if err := r.Observe(Context{}, "click", "open file"); !errors.Is(err, ErrNotRecording) {
		t.Fatalf("Record before Start: want ErrNotRecording, got %v", err)
	}
	if _, err := r.Stop(); !errors.Is(err, ErrNotRecording) {
		t.Fatalf("Stop before Start: want ErrNotRecording, got %v", err)
	}
	if _, err := r.Start(Consent{Scope: ConsentScope, Granted: false}, "x"); !errors.Is(err, ErrNoConsent) {
		t.Fatalf("Start without grant: want ErrNoConsent, got %v", err)
	}
	if _, err := r.Start(Consent{Scope: "other", Granted: true}, "x"); !errors.Is(err, ErrNoConsent) {
		t.Fatalf("Start with wrong scope: want ErrNoConsent, got %v", err)
	}
	if r.Active() {
		t.Fatal("recorder active without consent")
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("expected no stored files, got %d", len(entries))
	}
}

func TestRedactionBeforeStorage(t *testing.T) {
	r, dir := newTestRecorder(t)
	id, err := r.Start(granted(), "redaction check")
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	secret := "password=hunter2 mail alice@example.com key sk-abcdefghijklmnopqrstuv"
	if err := r.Observe(Context{}, "type", secret); err != nil {
		t.Fatalf("Record: %v", err)
	}
	if _, err := r.Stop(); err != nil {
		t.Fatalf("Stop: %v", err)
	}

	raw, err := os.ReadFile(filepath.Join(dir, id+".json"))
	if err != nil {
		t.Fatal(err)
	}
	for _, leaked := range []string{"hunter2", "alice@example.com", "sk-abcdefghijklmnopqrstuv"} {
		if strings.Contains(string(raw), leaked) {
			t.Fatalf("stored file leaks %q", leaked)
		}
	}
	rec, err := r.Load(id)
	if err != nil {
		t.Fatal(err)
	}
	if rec.Redactions < 3 {
		t.Fatalf("want at least 3 redactions, got %d", rec.Redactions)
	}
}

func TestLabelRedactedBeforeStorage(t *testing.T) {
	r, dir := newTestRecorder(t)
	id, err := r.Start(granted(), "login password=hunter2 alice@example.com")
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	if err := r.Observe(Context{}, "click", "open login"); err != nil {
		t.Fatalf("Record: %v", err)
	}
	if _, err := r.Stop(); err != nil {
		t.Fatalf("Stop: %v", err)
	}

	raw, err := os.ReadFile(filepath.Join(dir, id+".json"))
	if err != nil {
		t.Fatal(err)
	}
	for _, leaked := range []string{"hunter2", "alice@example.com"} {
		if strings.Contains(string(raw), leaked) {
			t.Fatalf("stored label leaks %q", leaked)
		}
	}
	rec, err := r.Load(id)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(rec.Label, "hunter2") || strings.Contains(rec.Label, "alice@example.com") {
		t.Fatalf("loaded label not redacted: %q", rec.Label)
	}
	if rec.Redactions < 2 {
		t.Fatalf("want at least 2 redactions from label, got %d", rec.Redactions)
	}
}

func TestKindRedactedBeforeStorage(t *testing.T) {
	r, dir := newTestRecorder(t)
	id, err := r.Start(granted(), "kind check")
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	if err := r.Observe(Context{}, "sk-abcdefghijklmnopqrstuv", "open settings"); err != nil {
		t.Fatalf("Record: %v", err)
	}
	if _, err := r.Stop(); err != nil {
		t.Fatalf("Stop: %v", err)
	}

	raw, err := os.ReadFile(filepath.Join(dir, id+".json"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "sk-abcdefghijklmnopqrstuv") {
		t.Fatal("stored kind leaks the key")
	}
	rec, err := r.Load(id)
	if err != nil {
		t.Fatal(err)
	}
	if rec.Redactions < 1 {
		t.Fatalf("want at least 1 redaction from kind, got %d", rec.Redactions)
	}
}

func TestConsentGrantedAtRecorded(t *testing.T) {
	r, _ := newTestRecorder(t)
	grantedAt := time.Date(2026, 12, 18, 9, 0, 0, 0, time.UTC)
	id, err := r.Start(Consent{Scope: ConsentScope, Granted: true, GrantedAt: grantedAt}, "consent check")
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	if _, err := r.Stop(); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	rec, err := r.Load(id)
	if err != nil {
		t.Fatal(err)
	}
	if !rec.ConsentGrantedAt.Equal(grantedAt) {
		t.Fatalf("ConsentGrantedAt: want %v, got %v", grantedAt, rec.ConsentGrantedAt)
	}
}

func TestExportRequiresReview(t *testing.T) {
	r, _ := newTestRecorder(t)
	id, err := r.Start(granted(), "review check")
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	if err := r.Observe(Context{}, "click", "open settings"); err != nil {
		t.Fatalf("Record: %v", err)
	}
	if _, err := r.Stop(); err != nil {
		t.Fatalf("Stop: %v", err)
	}

	if _, err := r.Export(id); !errors.Is(err, ErrNotReviewed) {
		t.Fatalf("Export before review: want ErrNotReviewed, got %v", err)
	}
	pending, err := r.ListPending()
	if err != nil || len(pending) != 1 {
		t.Fatalf("ListPending: got %v, %v", pending, err)
	}
	if err := r.Review(id, true); err != nil {
		t.Fatalf("Review approve: %v", err)
	}
	if err := r.Review(id, false); !errors.Is(err, ErrNotPending) {
		t.Fatalf("second Review: want ErrNotPending, got %v", err)
	}
	if _, err := r.Export(id); err != nil {
		t.Fatalf("Export after approval: %v", err)
	}
}

func TestRejectedRecordingNeverExports(t *testing.T) {
	r, _ := newTestRecorder(t)
	id, err := r.Start(granted(), "reject check")
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	if _, err := r.Stop(); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	if err := r.Review(id, false); err != nil {
		t.Fatalf("Review reject: %v", err)
	}
	if _, err := r.Export(id); !errors.Is(err, ErrNotReviewed) {
		t.Fatalf("Export after reject: want ErrNotReviewed, got %v", err)
	}
}

func TestBadIDRejected(t *testing.T) {
	r, _ := newTestRecorder(t)
	if _, err := r.Load("../etc/passwd"); !errors.Is(err, ErrBadID) {
		t.Fatalf("Load traversal id: want ErrBadID, got %v", err)
	}
	if err := r.Review("..", true); !errors.Is(err, ErrBadID) {
		t.Fatalf("Review bad id: want ErrBadID, got %v", err)
	}
}

func TestSecondStartRefused(t *testing.T) {
	r, _ := newTestRecorder(t)
	if _, err := r.Start(granted(), "one"); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if _, err := r.Start(granted(), "two"); !errors.Is(err, ErrAlreadyRecording) {
		t.Fatalf("second Start: want ErrAlreadyRecording, got %v", err)
	}
}
