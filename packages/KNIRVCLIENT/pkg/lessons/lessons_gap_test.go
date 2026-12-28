package lessons

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Gap tests (t2j, T-867 test sub-piece). Added beside the author's lessons_test.go.
// They cover paths the author's named tests do not: exclusion surviving an edit,
// mutations after delete, exclude-then-delete, and rejected edits leaving the record intact.

func TestEditKeepsExclusionOutOfExport(t *testing.T) {
	ps, ls := newStores(t, "work")
	l, _ := ls.Create("work", "private detail ORIG-MARK", "")
	if _, err := ls.SetExcluded("work", l.ID, true); err != nil {
		t.Fatal(err)
	}
	if _, err := ls.Edit("work", l.ID, "private detail EDITED-MARK"); err != nil {
		t.Fatalf("edit excluded lesson: %v", err)
	}
	got, err := ls.Get("work", l.ID)
	if err != nil || !got.Excluded {
		t.Fatalf("exclusion lost after edit: %+v, %v", got, err)
	}
	raw, err := ls.Export("work")
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(raw, []byte(l.ID)) || bytes.Contains(raw, []byte("EDITED-MARK")) {
		t.Fatalf("excluded+edited lesson present in export")
	}
	if _, err := os.Stat(lessonPath(t, ps, "work", l.ID)); err != nil {
		t.Fatalf("excluded lesson not on disk: %v", err)
	}
}

func TestExcludeThenDeleteGoneFromDiskAndExport(t *testing.T) {
	ps, ls := newStores(t, "work")
	l, _ := ls.Create("work", "gone after exclude DELMARK-2", "")
	if _, err := ls.SetExcluded("work", l.ID, true); err != nil {
		t.Fatal(err)
	}
	if err := ls.Delete("work", l.ID); err != nil {
		t.Fatalf("delete excluded lesson: %v", err)
	}
	if _, err := os.Stat(lessonPath(t, ps, "work", l.ID)); !os.IsNotExist(err) {
		t.Fatalf("excluded+deleted record still on disk: %v", err)
	}
	raw, err := ls.Export("work")
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(raw, []byte("DELMARK-2")) {
		t.Fatalf("deleted record present in export")
	}
}

func TestMutationsAfterDeleteNotFound(t *testing.T) {
	ps, ls := newStores(t, "work")
	l, _ := ls.Create("work", "short lived", "")
	if err := ls.Delete("work", l.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := ls.Edit("work", l.ID, "resurrect"); !errors.Is(err, ErrNotFound) {
		t.Errorf("edit after delete = %v, want ErrNotFound", err)
	}
	if _, err := ls.SetExcluded("work", l.ID, false); !errors.Is(err, ErrNotFound) {
		t.Errorf("re-include after delete = %v, want ErrNotFound", err)
	}
	if _, err := os.Stat(lessonPath(t, ps, "work", l.ID)); !os.IsNotExist(err) {
		t.Errorf("mutation after delete recreated record on disk: %v", err)
	}
	raw, _ := ls.Export("work")
	if bytes.Contains(raw, []byte(l.ID)) {
		t.Errorf("deleted lesson reappeared in export")
	}
}

func TestRejectedEditLeavesRecordIntact(t *testing.T) {
	ps, ls := newStores(t, "work")
	l, _ := ls.Create("work", "stable text", "")
	if _, err := ls.Edit("work", l.ID, "   "); !errors.Is(err, ErrInvalid) {
		t.Errorf("blank edit = %v, want ErrInvalid", err)
	}
	if _, err := ls.Edit("work", l.ID, strings.Repeat("x", 4001)); !errors.Is(err, ErrInvalid) {
		t.Errorf("oversize edit = %v, want ErrInvalid", err)
	}
	got, err := ls.Get("work", l.ID)
	if err != nil || got.Text != "stable text" {
		t.Fatalf("rejected edit changed record: %+v, %v", got, err)
	}
	entries, _ := os.ReadDir(filepath.Dir(lessonPath(t, ps, "work", l.ID)))
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".") || strings.HasSuffix(e.Name(), ".tmp") {
			t.Errorf("rejected edit left temp file %s", e.Name())
		}
	}
}

func TestEditUnknownLessonDoesNotCreate(t *testing.T) {
	ps, ls := newStores(t, "work")
	if _, err := ls.Edit("work", "no-such-id", "text"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("edit unknown = %v, want ErrNotFound", err)
	}
	if _, err := os.Stat(lessonPath(t, ps, "work", "no-such-id")); !os.IsNotExist(err) {
		t.Fatalf("edit of unknown id created a record: %v", err)
	}
}
