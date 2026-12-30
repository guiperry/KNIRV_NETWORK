package lessons

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const testHost = "127.0.0.1:47101"

// sessionOK accepts only the cookie the test sets, standing in for the front door check.
func sessionOK(r *http.Request) bool {
	c, err := r.Cookie("knirv_fd_command-center")
	return err == nil && c.Value == "good"
}

func newHandler(t *testing.T, ids ...string) (http.Handler, *Store, func(profileID, id string) string) {
	t.Helper()
	ps, ls := newStores(t, ids...)
	h := Handler(Config{Store: ls, SessionCheck: sessionOK})
	path := func(profileID, id string) string { return lessonPath(t, ps, profileID, id) }
	return h, ls, path
}

func req(t *testing.T, h http.Handler, method, target, body string, withSession bool) *httptest.ResponseRecorder {
	t.Helper()
	var rd *bytes.Reader
	if body != "" {
		rd = bytes.NewReader([]byte(body))
	} else {
		rd = bytes.NewReader(nil)
	}
	r := httptest.NewRequest(method, Prefix+target, rd)
	r.RemoteAddr = "127.0.0.1:50000"
	r.Host = testHost
	if withSession {
		r.AddCookie(&http.Cookie{Name: "knirv_fd_command-center", Value: "good"})
	}
	if body != "" {
		r.Header.Set("Content-Type", "application/json")
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func TestHTTPRefusesWithoutSession(t *testing.T) {
	h, _, _ := newHandler(t, "p1")
	w := req(t, h, http.MethodGet, "/profiles/p1/lessons", "", false)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("no session: status %d, want 401", w.Code)
	}
}

func TestHTTPRefusesNonLoopbackAndForeignHost(t *testing.T) {
	h, ls, _ := newHandler(t, "p1")
	if _, err := ls.Create("p1", "a lesson", ""); err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest(http.MethodGet, Prefix+"/profiles/p1/lessons", nil)
	r.RemoteAddr = "10.0.0.5:1234"
	r.Host = testHost
	r.AddCookie(&http.Cookie{Name: "knirv_fd_command-center", Value: "good"})
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != http.StatusForbidden {
		t.Fatalf("non-loopback: status %d, want 403", w.Code)
	}

	r2 := httptest.NewRequest(http.MethodGet, Prefix+"/profiles/p1/lessons", nil)
	r2.RemoteAddr = "127.0.0.1:1"
	r2.Host = "evil.example"
	r2.AddCookie(&http.Cookie{Name: "knirv_fd_command-center", Value: "good"})
	w2 := httptest.NewRecorder()
	h.ServeHTTP(w2, r2)
	if w2.Code != http.StatusForbidden {
		t.Fatalf("foreign host: status %d, want 403", w2.Code)
	}
}

func TestHTTPListReadEditExcludeExport(t *testing.T) {
	h, ls, _ := newHandler(t, "p1")
	l, err := ls.Create("p1", "  keep this  ", "chat")
	if err != nil {
		t.Fatal(err)
	}
	base := "/profiles/p1/lessons/" + l.ID

	if w := req(t, h, http.MethodGet, "/profiles/p1/lessons", "", true); w.Code != 200 || !strings.Contains(w.Body.String(), l.ID) {
		t.Fatalf("list: %d %s", w.Code, w.Body.String())
	}
	if w := req(t, h, http.MethodGet, base, "", true); w.Code != 200 || !strings.Contains(w.Body.String(), "keep this") {
		t.Fatalf("read: %d %s", w.Code, w.Body.String())
	}
	if w := req(t, h, http.MethodPatch, base, `{"text":"edited"}`, true); w.Code != 200 {
		t.Fatalf("edit: %d %s", w.Code, w.Body.String())
	}
	if w := req(t, h, http.MethodPost, base+"/exclude", "", true); w.Code != 200 {
		t.Fatalf("exclude: %d %s", w.Code, w.Body.String())
	}
	w := req(t, h, http.MethodGet, "/profiles/p1/lessons/export", "", true)
	if w.Code != 200 {
		t.Fatalf("export: %d", w.Code)
	}
	if strings.Contains(w.Body.String(), "edited") {
		t.Fatal("excluded lesson leaked into export")
	}
	if w := req(t, h, http.MethodPost, base+"/include", "", true); w.Code != 200 {
		t.Fatalf("include: %d", w.Code)
	}
	w = req(t, h, http.MethodGet, "/profiles/p1/lessons/export", "", true)
	var doc Export
	if err := json.Unmarshal(w.Body.Bytes(), &doc); err != nil {
		t.Fatal(err)
	}
	if len(doc.Lessons) != 1 || doc.Lessons[0].Text != "edited" {
		t.Fatalf("export after include: %+v", doc.Lessons)
	}
}

func TestHTTPDeleteRemovesFromDiskListAndExport(t *testing.T) {
	h, ls, path := newHandler(t, "p1")
	l, err := ls.Create("p1", "to delete", "")
	if err != nil {
		t.Fatal(err)
	}
	if w := req(t, h, http.MethodDelete, "/profiles/p1/lessons/"+l.ID, "", true); w.Code != http.StatusNoContent {
		t.Fatalf("delete: %d", w.Code)
	}
	if _, err := os.Stat(path("p1", l.ID)); !os.IsNotExist(err) {
		t.Fatalf("record still on disk: %v", err)
	}
	if w := req(t, h, http.MethodGet, "/profiles/p1/lessons/"+l.ID, "", true); w.Code != http.StatusNotFound {
		t.Fatalf("read after delete: %d", w.Code)
	}
	w := req(t, h, http.MethodGet, "/profiles/p1/lessons/export", "", true)
	if strings.Contains(w.Body.String(), "to delete") {
		t.Fatal("deleted lesson in export")
	}
}

func TestHTTPRejectsBadIDsAndBodies(t *testing.T) {
	h, ls, _ := newHandler(t, "p1")
	if _, err := ls.Create("p1", "x", ""); err != nil {
		t.Fatal(err)
	}
	// Traversal is cleaned or refused by the mux before it reaches the store: never a 200.
	if w := req(t, h, http.MethodGet, "/profiles/p1/lessons/..%2Fsecret", "", true); w.Code == http.StatusOK {
		t.Fatalf("traversal id served: %d", w.Code)
	}
	if w := req(t, h, http.MethodGet, "/profiles/p1/lessons/BAD.ID", "", true); w.Code != http.StatusBadRequest {
		t.Fatalf("malformed id: %d, want 400", w.Code)
	}
	if w := req(t, h, http.MethodPatch, "/profiles/p1/lessons/l-missing", `{"text":"x"}`, true); w.Code != http.StatusNotFound {
		t.Fatalf("missing edit: %d", w.Code)
	}
	l, _ := ls.List("p1")
	base := "/profiles/p1/lessons/" + l[0].ID
	if w := req(t, h, http.MethodPatch, base, `{"text":"   "}`, true); w.Code != http.StatusBadRequest {
		t.Fatalf("empty text: %d, want 400", w.Code)
	}
	big := `{"text":"` + strings.Repeat("a", 32<<10) + `"}`
	if w := req(t, h, http.MethodPatch, base, big, true); w.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversize body: %d, want 413", w.Code)
	}
	if w := req(t, h, http.MethodPost, "/profiles/p1/lessons", "", true); w.Code != http.StatusMethodNotAllowed {
		t.Fatalf("create not offered: %d, want 405", w.Code)
	}
}

func TestHTTPCrossProfileIsolation(t *testing.T) {
	h, ls, _ := newHandler(t, "p1", "p2")
	l, err := ls.Create("p1", "private to p1", "")
	if err != nil {
		t.Fatal(err)
	}
	if w := req(t, h, http.MethodGet, "/profiles/p2/lessons/"+l.ID, "", true); w.Code != http.StatusNotFound {
		t.Fatalf("p2 reads p1 lesson: %d", w.Code)
	}
	if w := req(t, h, http.MethodDelete, "/profiles/p2/lessons/"+l.ID, "", true); w.Code != http.StatusNotFound {
		t.Fatalf("p2 deletes p1 lesson: %d", w.Code)
	}
	if got, _ := ls.List("p1"); len(got) != 1 {
		t.Fatal("p1 lesson removed by p2 request")
	}
}

func TestHTTPUnknownProfileIs404(t *testing.T) {
	h, _, _ := newHandler(t, "p1")
	if w := req(t, h, http.MethodGet, "/profiles/nope/lessons", "", true); w.Code != http.StatusNotFound {
		t.Fatalf("unknown profile: %d, want 404", w.Code)
	}
}

func TestHTTPSymlinkLessonRefused(t *testing.T) {
	h, ls, path := newHandler(t, "p1")
	l, err := ls.Create("p1", "real", "")
	if err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(t.TempDir(), "outside.json")
	if err := os.WriteFile(target, []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	p := path("p1", l.ID)
	if err := os.Remove(p); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, p); err != nil {
		t.Skip("symlinks unsupported:", err)
	}
	if w := req(t, h, http.MethodDelete, "/profiles/p1/lessons/"+l.ID, "", true); w.Code != http.StatusForbidden {
		t.Fatalf("symlink delete: %d, want 403", w.Code)
	}
	if _, err := os.Stat(target); err != nil {
		t.Fatal("symlink target was touched")
	}
}
