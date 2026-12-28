package profile

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// Spike (t2j): can a symlinked profile folder make one profile act on another's files?
func TestSymlinkedProfileFolderRefused(t *testing.T) {
	s := newStore(t)
	if _, err := s.Create(Profile{ID: "p-aaa", Name: "A", Owner: "o"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Create(Profile{ID: "p-bbb", Name: "B", Owner: "o"}); err != nil {
		t.Fatal(err)
	}
	dirA := filepath.Join(s.root, profilesDirName, "p-aaa")
	dirB := filepath.Join(s.root, profilesDirName, "p-bbb")
	if err := os.RemoveAll(dirA); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(dirB, dirA); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Get("p-aaa"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("Get through symlink to other profile: want ErrInvalid, got %v", err)
	}
	if _, err := s.Dirs("p-aaa"); err == nil {
		t.Fatal("Dirs through symlink: want error")
	}
	if _, err := s.Create(Profile{ID: "p-aaa", Name: "A2", Owner: "o"}); !errors.Is(err, ErrExists) {
		t.Fatalf("Create over symlink: want ErrExists, got %v", err)
	}
	if err := s.Delete("p-aaa"); err == nil {
		t.Fatal("Delete through symlink: want error")
	}
	if _, err := s.Get("p-bbb"); err != nil {
		t.Fatalf("profile B damaged: %v", err)
	}
	if _, err := os.Stat(dirB); err != nil {
		t.Fatalf("profile B folder gone: %v", err)
	}
}

// Spike (t2j): dangling symlink must not let Create write outside the store.
func TestDanglingSymlinkCreateWritesNothingOutside(t *testing.T) {
	s := newStore(t)
	outside := filepath.Join(t.TempDir(), "outside")
	dirC := filepath.Join(s.root, profilesDirName, "p-ccc")
	if err := os.Symlink(outside, dirC); err != nil {
		t.Fatal(err)
	}
	_, err := s.Create(Profile{ID: "p-ccc", Name: "C", Owner: "o"})
	if err == nil {
		t.Fatal("Create over dangling symlink: want error")
	}
	if _, serr := os.Stat(outside); serr == nil {
		t.Fatal("Create followed dangling symlink and created the outside folder")
	}
}
