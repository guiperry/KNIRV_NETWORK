package frontdoor

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"testing"

	"knirv-installer/pkg/lessons"
	"knirv-installer/pkg/profile"
)

func lessonsFD(t *testing.T) (*FrontDoor, *lessons.Store, string) {
	t.Helper()
	root := t.TempDir()
	ps, err := profile.Open(root)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ps.Create(profile.Profile{ID: "p1", Owner: "owner-1", Name: "p1"}); err != nil {
		t.Fatal(err)
	}
	ls, err := lessons.Open(ps)
	if err != nil {
		t.Fatal(err)
	}
	up, _ := url.Parse("http://127.0.0.1:1")
	fd, err := New(Config{App: "command-center", Upstream: up})
	if err != nil {
		t.Fatal(err)
	}
	if err := fd.MountLessons(ls); err != nil {
		t.Fatal(err)
	}
	return fd, ls, root
}

// The lesson API is reached through the front door and needs the session cookie there.
func TestMountLessonsNeedsSession(t *testing.T) {
	fd, _, _ := lessonsFD(t)
	rec := httptest.NewRecorder()
	fd.ServeHTTP(rec, localReq(http.MethodGet, lessons.Prefix+"/profiles/p1/lessons"))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("no cookie: status %d, want 401", rec.Code)
	}
}

// Delete through the front door removes the record from disk.
func TestMountLessonsDeleteThroughFrontDoor(t *testing.T) {
	fd, ls, root := lessonsFD(t)
	l, err := ls.Create("p1", "front door lesson", "")
	if err != nil {
		t.Fatal(err)
	}
	c := sessionCookie(t, fd)
	req := localReq(http.MethodDelete, lessons.Prefix+"/profiles/p1/lessons/"+l.ID)
	req.AddCookie(c)
	rec := httptest.NewRecorder()
	fd.ServeHTTP(rec, req)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("delete via front door: status %d", rec.Code)
	}
	record := filepath.Join(root, "profiles", "p1", "data", "lessons", l.ID+".json")
	if _, err := os.Stat(record); !os.IsNotExist(err) {
		t.Fatalf("record still on disk after delete: %v", err)
	}
}
