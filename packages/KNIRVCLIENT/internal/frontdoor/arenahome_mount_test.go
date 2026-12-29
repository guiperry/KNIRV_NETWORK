package frontdoor

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"knirv-installer/internal/arenahome"
)

// manifestBackend answers the one route the mount test needs; everything else is arenahome.Unavailable.
type manifestBackend struct{ arenahome.Unavailable }

func (manifestBackend) Manifest(context.Context) (json.RawMessage, error) {
	return json.RawMessage(`{"version":"v1"}`), nil
}

func arenaFD(t *testing.T) *FrontDoor {
	t.Helper()
	up, _ := url.Parse("http://127.0.0.1:1")
	fd, err := New(Config{App: "arena", Upstream: up})
	if err != nil {
		t.Fatal(err)
	}
	if err := fd.MountArenaHome(manifestBackend{}); err != nil {
		t.Fatal(err)
	}
	return fd
}

func localReq(method, path string) *http.Request {
	req := httptest.NewRequest(method, path, nil)
	req.Host = "127.0.0.1:47101"
	req.RemoteAddr = "127.0.0.1:5555"
	return req
}

// The Home API is reached through the front door and needs the session cookie there.
func TestMountArenaHomeNeedsSession(t *testing.T) {
	fd := arenaFD(t)
	rec := httptest.NewRecorder()
	fd.ServeHTTP(rec, localReq(http.MethodGet, arenahome.Prefix+"/model"))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("no cookie: status %d, want 401", rec.Code)
	}
}

func TestMountArenaHomeServesWithSession(t *testing.T) {
	fd := arenaFD(t)
	c := sessionCookie(t, fd)
	req := localReq(http.MethodGet, arenahome.Prefix+"/model")
	req.AddCookie(c)
	rec := httptest.NewRecorder()
	fd.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || rec.Body.String() != `{"version":"v1"}` {
		t.Fatalf("manifest via front door: status %d body %q", rec.Code, rec.Body.String())
	}
	// Encounters are client-owned and not wired here yet, so they answer 503.
	req = localReq(http.MethodGet, arenahome.Prefix+"/encounters")
	req.AddCookie(c)
	rec = httptest.NewRecorder()
	fd.ServeHTTP(rec, req)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("encounters: status %d, want 503", rec.Code)
	}
}

func TestMountLocalRejectsBadPrefix(t *testing.T) {
	fd := arenaFD(t)
	if err := fd.MountLocal("/no-slash", http.NotFoundHandler()); err == nil {
		t.Fatal("prefix without trailing slash accepted")
	}
	if err := fd.MountLocal("/ok/", nil); err == nil {
		t.Fatal("nil handler accepted")
	}
}
