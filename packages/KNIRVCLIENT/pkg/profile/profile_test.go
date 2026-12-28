package profile

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func newStore(t *testing.T) *Store {
	t.Helper()
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestCreateDefaultsAndFolders(t *testing.T) {
	s := newStore(t)
	p, err := s.Create(Profile{Owner: "u1", Name: "Work"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(p.ID, "p-") || !ValidID(p.ID) {
		t.Fatalf("generated id %q invalid", p.ID)
	}
	if p.AutonomyLevel != AutonomyWatch || p.ExternalProviderPolicy != ExternalOff || p.OptInShared {
		t.Fatalf("defaults wrong: %+v", p)
	}
	d, err := s.Dirs(p.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{d.Root, d.Data, d.Checkpoints, d.Runs} {
		if fi, err := os.Stat(dir); err != nil || !fi.IsDir() {
			t.Fatalf("missing folder %s: %v", dir, err)
		}
	}
}

func TestCreateRejectsDuplicateAndBadFields(t *testing.T) {
	s := newStore(t)
	if _, err := s.Create(Profile{ID: "home", Owner: "u1", Name: "Home"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Create(Profile{ID: "home", Owner: "u1", Name: "Home"}); !errors.Is(err, ErrExists) {
		t.Fatalf("want ErrExists, got %v", err)
	}
	bad := []Profile{
		{ID: "../escape", Owner: "u", Name: "x"},
		{ID: "Upper", Owner: "u", Name: "x"},
		{ID: "ok", Owner: "", Name: "x"},
		{ID: "ok2", Owner: "u", Name: ""},
		{ID: "ok3", Owner: "u", Name: "x", AutonomyLevel: "god-mode"},
		{ID: "ok4", Owner: "u", Name: "x", ExternalProviderPolicy: "always"},
	}
	for _, p := range bad {
		if _, err := s.Create(p); !errors.Is(err, ErrInvalid) {
			t.Errorf("Create(%+v): want ErrInvalid, got %v", p, err)
		}
	}
}

func TestTwoProfilesShareNoFile(t *testing.T) {
	s := newStore(t)
	a, _ := s.Create(Profile{ID: "work", Owner: "u1", Name: "Work"})
	b, _ := s.Create(Profile{ID: "home", Owner: "u1", Name: "Home"})
	da, _ := s.Dirs(a.ID)
	db, _ := s.Dirs(b.ID)
	for _, pair := range [][2]string{{da.Root, db.Root}, {da.Data, db.Data}, {da.Checkpoints, db.Checkpoints}, {da.Runs, db.Runs}} {
		if pair[0] == pair[1] || strings.HasPrefix(pair[0], pair[1]) || strings.HasPrefix(pair[1], pair[0]) {
			t.Fatalf("profile folders overlap: %s vs %s", pair[0], pair[1])
		}
	}
	// A file written into one profile's data folder is invisible to the other.
	if err := os.WriteFile(filepath.Join(da.Data, "lesson-1.json"), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	entries, _ := os.ReadDir(db.Data)
	if len(entries) != 0 {
		t.Fatalf("profile B data folder sees profile A file: %v", entries)
	}
	// Every regular file under each profile root belongs to that profile.
	for _, d := range []Dirs{da, db} {
		_ = filepath.Walk(d.Root, func(path string, info os.FileInfo, err error) error {
			if err != nil {
				t.Fatal(err)
			}
			if !strings.HasPrefix(path, d.Root) {
				t.Fatalf("file %s outside its profile root %s", path, d.Root)
			}
			return nil
		})
	}
}

func TestGetListUpdateDelete(t *testing.T) {
	s := newStore(t)
	a, _ := s.Create(Profile{ID: "work", Owner: "u1", Name: "Work"})
	_, _ = s.Create(Profile{ID: "home", Owner: "u1", Name: "Home"})

	list, err := s.List()
	if err != nil || len(list) != 2 || list[0].ID != "home" || list[1].ID != "work" {
		t.Fatalf("List = %+v, %v", list, err)
	}

	upd := a
	upd.Owner = "attacker"
	upd.Name = "Work v2"
	upd.AutonomyLevel = AutonomySuggest
	got, err := s.Update(upd)
	if err != nil {
		t.Fatal(err)
	}
	if got.Owner != "u1" || got.Name != "Work v2" || got.AutonomyLevel != AutonomySuggest {
		t.Fatalf("Update result %+v", got)
	}
	if !got.CreatedAt.Equal(a.CreatedAt) {
		t.Fatal("CreatedAt changed on update")
	}

	if err := s.Delete("work"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Get("work"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("after delete want ErrNotFound, got %v", err)
	}
	if _, err := os.Stat(filepath.Join(s.root, profilesDirName, "work")); !os.IsNotExist(err) {
		t.Fatalf("profile folder survived delete: %v", err)
	}
	if _, err := s.Get("home"); err != nil {
		t.Fatalf("delete touched other profile: %v", err)
	}
}

func TestPathTraversalRefused(t *testing.T) {
	s := newStore(t)
	for _, id := range []string{"..", "../home", "a/b", "", ".hidden"} {
		if _, err := s.Get(id); !errors.Is(err, ErrInvalid) {
			t.Errorf("Get(%q): want ErrInvalid, got %v", id, err)
		}
		if _, err := s.Dirs(id); !errors.Is(err, ErrInvalid) {
			t.Errorf("Dirs(%q): want ErrInvalid, got %v", id, err)
		}
	}
}

func TestMetadataIDMismatchRefused(t *testing.T) {
	s := newStore(t)
	p, _ := s.Create(Profile{ID: "work", Owner: "u1", Name: "Work"})
	// Copy work's metadata into a folder named after another profile.
	raw, _ := os.ReadFile(filepath.Join(s.profileDir(p.ID), metadataName))
	dst := s.profileDir("spoof")
	_ = os.MkdirAll(dst, 0o700)
	_ = os.WriteFile(filepath.Join(dst, metadataName), raw, 0o600)
	if _, err := s.Get("spoof"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("want ErrInvalid for id mismatch, got %v", err)
	}
}

func TestAtomicWriteLeavesNoTempFiles(t *testing.T) {
	s := newStore(t)
	p, _ := s.Create(Profile{ID: "work", Owner: "u1", Name: "Work"})
	if _, err := s.Update(p); err != nil {
		t.Fatal(err)
	}
	entries, _ := os.ReadDir(s.profileDir(p.ID))
	for _, e := range entries {
		if bytes.HasPrefix([]byte(e.Name()), []byte(".profile-")) {
			t.Fatalf("temp file left behind: %s", e.Name())
		}
	}
}
