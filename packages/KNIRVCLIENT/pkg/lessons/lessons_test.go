package lessons

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"knirv-installer/pkg/profile"
)

func newStores(t *testing.T, ids ...string) (*profile.Store, *Store) {
	t.Helper()
	ps, err := profile.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range ids {
		if _, err := ps.Create(profile.Profile{ID: id, Owner: "owner-1", Name: id}); err != nil {
			t.Fatalf("create profile %s: %v", id, err)
		}
	}
	ls, err := Open(ps)
	if err != nil {
		t.Fatal(err)
	}
	return ps, ls
}

func lessonPath(t *testing.T, ps *profile.Store, profileID, id string) string {
	t.Helper()
	data, err := ps.DataDir(profileID)
	if err != nil {
		t.Fatal(err)
	}
	return filepath.Join(data, lessonsDirName, id+".json")
}

func TestCreateListGetEdit(t *testing.T) {
	_, ls := newStores(t, "work")
	l, err := ls.Create("work", "  Prefer short answers  ", "chat")
	if err != nil {
		t.Fatal(err)
	}
	if l.Text != "Prefer short answers" || l.ProfileID != "work" || l.Excluded {
		t.Fatalf("unexpected lesson %+v", l)
	}
	got, err := ls.Get("work", l.ID)
	if err != nil || got.Text != l.Text || got.Source != "chat" {
		t.Fatalf("get = %+v, %v", got, err)
	}
	list, err := ls.List("work")
	if err != nil || len(list) != 1 {
		t.Fatalf("list = %d, %v", len(list), err)
	}
	edited, err := ls.Edit("work", l.ID, "Prefer long answers")
	if err != nil || edited.Text != "Prefer long answers" {
		t.Fatalf("edit = %+v, %v", edited, err)
	}
	got, err = ls.Get("work", l.ID)
	if err != nil || got.Text != "Prefer long answers" {
		t.Fatalf("get after edit = %+v, %v", got, err)
	}
	if got.UpdatedAt.Before(got.CreatedAt) {
		t.Fatalf("updated before created")
	}
}

func TestDeletedLessonGoneFromDiskAndExport(t *testing.T) {
	ps, ls := newStores(t, "work")
	keep, _ := ls.Create("work", "keep this", "")
	gone, _ := ls.Create("work", "delete this UNIQUE-DELETE-MARK", "")
	if err := ls.Delete("work", gone.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(lessonPath(t, ps, "work", gone.ID)); !os.IsNotExist(err) {
		t.Fatalf("deleted record still on disk: %v", err)
	}
	raw, err := ls.Export("work")
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(raw, []byte(gone.ID)) || bytes.Contains(raw, []byte("UNIQUE-DELETE-MARK")) {
		t.Fatalf("deleted record present in export")
	}
	if !bytes.Contains(raw, []byte(keep.ID)) {
		t.Fatalf("kept record missing from export")
	}
	if _, err := ls.Get("work", gone.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("get deleted = %v, want ErrNotFound", err)
	}
	if err := ls.Delete("work", gone.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("second delete = %v, want ErrNotFound", err)
	}
}

func TestExcludedLessonNotInExport(t *testing.T) {
	ps, ls := newStores(t, "work")
	a, _ := ls.Create("work", "lesson a", "")
	b, _ := ls.Create("work", "lesson b", "")
	if _, err := ls.SetExcluded("work", a.ID, true); err != nil {
		t.Fatal(err)
	}
	list, _ := ls.List("work")
	if len(list) != 2 {
		t.Fatalf("excluded lesson dropped from list: %d", len(list))
	}
	raw, err := ls.Export("work")
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(raw, []byte(a.ID)) {
		t.Fatalf("excluded record present in export")
	}
	if !bytes.Contains(raw, []byte(b.ID)) {
		t.Fatalf("included record missing from export")
	}
	if _, err := os.Stat(lessonPath(t, ps, "work", a.ID)); err != nil {
		t.Fatalf("exclude must keep the file on disk: %v", err)
	}
	if _, err := ls.SetExcluded("work", a.ID, false); err != nil {
		t.Fatal(err)
	}
	raw, _ = ls.Export("work")
	if !bytes.Contains(raw, []byte(a.ID)) {
		t.Fatalf("re-included record missing from export")
	}
}

func TestExportShape(t *testing.T) {
	_, ls := newStores(t, "work")
	raw, err := ls.Export("work")
	if err != nil {
		t.Fatal(err)
	}
	var doc Export
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("export not JSON: %v", err)
	}
	if doc.ProfileID != "work" || doc.Lessons == nil || len(doc.Lessons) != 0 {
		t.Fatalf("empty export = %+v", doc)
	}
}

func TestTwoProfilesShareNoLessons(t *testing.T) {
	ps, ls := newStores(t, "work", "home")
	w, _ := ls.Create("work", "work only", "")
	if list, _ := ls.List("home"); len(list) != 0 {
		t.Fatalf("home sees %d work lessons", len(list))
	}
	if _, err := ls.Get("home", w.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("cross-profile get = %v, want ErrNotFound", err)
	}
	if _, err := ls.Edit("home", w.ID, "x"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("cross-profile edit = %v, want ErrNotFound", err)
	}
	if err := ls.Delete("home", w.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("cross-profile delete = %v, want ErrNotFound", err)
	}
	raw, _ := ls.Export("home")
	if bytes.Contains(raw, []byte(w.ID)) {
		t.Fatalf("work lesson in home export")
	}
	if _, err := os.Stat(lessonPath(t, ps, "work", w.ID)); err != nil {
		t.Fatalf("work record damaged by home ops: %v", err)
	}
}

func TestTraversalRefused(t *testing.T) {
	_, ls := newStores(t, "work", "home")
	bad := []string{"../home", "../../etc", "a/b", "..", "", "L_UP"}
	for _, id := range bad {
		if _, err := ls.Get("work", id); !errors.Is(err, ErrInvalid) {
			t.Errorf("get %q = %v, want ErrInvalid", id, err)
		}
		if _, err := ls.Edit("work", id, "x"); !errors.Is(err, ErrInvalid) {
			t.Errorf("edit %q = %v, want ErrInvalid", id, err)
		}
		if err := ls.Delete("work", id); !errors.Is(err, ErrInvalid) {
			t.Errorf("delete %q = %v, want ErrInvalid", id, err)
		}
	}
	if _, err := ls.Create("../home", "x", ""); !errors.Is(err, profile.ErrInvalid) {
		t.Errorf("create under traversal profile id = %v, want profile.ErrInvalid", err)
	}
}

func TestSymlinkedLessonFileRefused(t *testing.T) {
	ps, ls := newStores(t, "work")
	l, _ := ls.Create("work", "real lesson", "")
	path := lessonPath(t, ps, "work", l.ID)

	outside := filepath.Join(t.TempDir(), "outside.json")
	const original = `{"outside":true}`
	if err := os.WriteFile(outside, []byte(original), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, path); err != nil {
		t.Fatal(err)
	}

	if _, err := ls.Get("work", l.ID); !errors.Is(err, ErrUnsafe) {
		t.Errorf("get via symlink = %v, want ErrUnsafe", err)
	}
	if _, err := ls.Edit("work", l.ID, "pwned"); !errors.Is(err, ErrUnsafe) {
		t.Errorf("edit via symlink = %v, want ErrUnsafe", err)
	}
	if err := ls.Delete("work", l.ID); !errors.Is(err, ErrUnsafe) {
		t.Errorf("delete via symlink = %v, want ErrUnsafe", err)
	}
	if _, err := ls.List("work"); !errors.Is(err, ErrUnsafe) {
		t.Errorf("list with symlink = %v, want ErrUnsafe", err)
	}
	raw, err := os.ReadFile(outside)
	if err != nil || string(raw) != original {
		t.Fatalf("symlink target changed: %q, %v", raw, err)
	}
}

func TestSymlinkedLessonsFolderRefused(t *testing.T) {
	ps, ls := newStores(t, "work")
	elsewhere := t.TempDir()
	data, err := ps.DataDir("work")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(elsewhere, filepath.Join(data, lessonsDirName)); err != nil {
		t.Fatal(err)
	}
	if _, err := ls.Create("work", "x", ""); !errors.Is(err, ErrUnsafe) {
		t.Fatalf("create via symlinked folder = %v, want ErrUnsafe", err)
	}
	if _, err := ls.List("work"); !errors.Is(err, ErrUnsafe) {
		t.Fatalf("list via symlinked folder = %v, want ErrUnsafe", err)
	}
	entries, _ := os.ReadDir(elsewhere)
	if len(entries) != 0 {
		t.Fatalf("wrote %d files outside profile", len(entries))
	}
}

func TestCreateRejectsBadFields(t *testing.T) {
	_, ls := newStores(t, "work")
	if _, err := ls.Create("work", "   ", ""); !errors.Is(err, ErrInvalid) {
		t.Errorf("blank text = %v", err)
	}
	if _, err := ls.Create("work", strings.Repeat("a", maxTextLen+1), ""); !errors.Is(err, ErrInvalid) {
		t.Errorf("long text = %v", err)
	}
	if _, err := ls.Create("work", "ok", strings.Repeat("s", maxSourceLen+1)); !errors.Is(err, ErrInvalid) {
		t.Errorf("long source = %v", err)
	}
	if list, _ := ls.List("work"); len(list) != 0 {
		t.Errorf("rejected create left %d lessons", len(list))
	}
}

func TestAtomicWriteLeavesNoTempFiles(t *testing.T) {
	ps, ls := newStores(t, "work")
	l, _ := ls.Create("work", "one", "")
	ls.Edit("work", l.ID, "two")
	ls.SetExcluded("work", l.ID, true)
	data, _ := ps.DataDir("work")
	entries, err := os.ReadDir(filepath.Join(data, lessonsDirName))
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if !strings.HasPrefix(e.Name(), "l-") || !strings.HasSuffix(e.Name(), ".json") {
			t.Fatalf("stray file %q", e.Name())
		}
	}
}
