package arenahome

import (
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

// fakeDaemon serves the model and train routes on a Unix socket. Until present is set, every route
// answers 404, which is how the real daemon looks before the MOD card adds the routes.
func fakeDaemon(t *testing.T) (sock string, present *atomic.Bool) {
	t.Helper()
	dir, err := os.MkdirTemp("", "ahd")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	sock = filepath.Join(dir, "knirvmodels.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	present = &atomic.Bool{}
	mux := http.NewServeMux()
	gate := func(h http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if !present.Load() {
				http.NotFound(w, r)
				return
			}
			h(w, r)
		}
	}
	mux.HandleFunc("GET /models/manifest", gate(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"version":"v1"}`))
	}))
	mux.HandleFunc("GET /models/home/versions/{v}/weights", gate(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("W:" + r.PathValue("v")))
	}))
	mux.HandleFunc("POST /models/home/versions/{v}/activate", gate(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	mux.HandleFunc("POST /models/home/train", gate(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusAccepted)
		_, _ = w.Write([]byte(`{"job_id":"job-7"}`))
	}))
	mux.HandleFunc("POST /models/home/train/stop", gate(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	mux.HandleFunc("GET /models/home/train/events", gate(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("data: {\"step\":1}\n\n"))
	}))
	mux.HandleFunc("GET /models/home/trials/{id}", gate(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"` + r.PathValue("id") + `","champion":[],"challenger":[]}`))
	}))
	mux.HandleFunc("GET /models/home/regions/{id}/flag", gate(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"region":"` + r.PathValue("id") + `","trusted":true,"note":""}`))
	}))
	mux.HandleFunc("PUT /models/home/regions/{id}/flag", gate(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"region":"` + r.PathValue("id") + `","trusted":false,"note":""}`))
	}))
	srv := &http.Server{Handler: mux}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
	return sock, present
}

// daemonHome returns the Home API with a daemon Backend on sock and a session that always passes.
func daemonHome(t *testing.T, sock string, session bool) http.Handler {
	t.Helper()
	return Handler(Config{
		Backend:      NewDaemonBackend(sock),
		SessionCheck: func(*http.Request) bool { return session },
	})
}

func doReq(h http.Handler, method, target, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, Prefix+target, strings.NewReader(body))
	req.RemoteAddr = "127.0.0.1:5555"
	req.Host = "127.0.0.1:47101"
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

// The model and train routes answer 503 while the daemon lacks them, and 200-class once it has them.
func TestDaemonRoutes503ThenPresent(t *testing.T) {
	sock, present := fakeDaemon(t)
	h := daemonHome(t, sock, true)
	cases := []struct {
		name, method, target, body string
		want                       int
	}{
		{"manifest", http.MethodGet, "/model", "", http.StatusOK},
		{"weights", http.MethodGet, "/model/versions/v1/weights", "", http.StatusOK},
		{"activate", http.MethodPost, "/model/versions/v1/activate", "", http.StatusNoContent},
		{"train start", http.MethodPost, "/train", `{"model":"m"}`, http.StatusAccepted},
		{"train stop", http.MethodPost, "/train/stop", "", http.StatusNoContent},
		{"train events", http.MethodGet, "/train/events", "", http.StatusOK},
		{"trial", http.MethodGet, "/trials/t1", "", http.StatusOK},
		{"flag get", http.MethodGet, "/regions/r1/flag", "", http.StatusOK},
		{"flag put", http.MethodPut, "/regions/r1/flag", `{"trusted":false}`, http.StatusOK},
	}
	for _, c := range cases {
		if got := doReq(h, c.method, c.target, c.body).Code; got != http.StatusServiceUnavailable {
			t.Fatalf("%s before daemon route: status %d, want 503", c.name, got)
		}
	}
	present.Store(true)
	for _, c := range cases {
		if got := doReq(h, c.method, c.target, c.body).Code; got != c.want {
			t.Fatalf("%s after daemon route: status %d, want %d", c.name, got, c.want)
		}
	}
}

// Bodies and ids are relayed from the daemon.
func TestDaemonRouteBodies(t *testing.T) {
	sock, present := fakeDaemon(t)
	present.Store(true)
	h := daemonHome(t, sock, true)
	if rec := doReq(h, http.MethodGet, "/model/versions/v9/weights", ""); rec.Body.String() != "W:v9" {
		t.Fatalf("weights body %q", rec.Body.String())
	}
	if rec := doReq(h, http.MethodPost, "/train", `{"model":"m"}`); !strings.Contains(rec.Body.String(), `"job_id":"job-7"`) {
		t.Fatalf("train reply %q", rec.Body.String())
	}
	if rec := doReq(h, http.MethodGet, "/train/events", ""); !strings.Contains(rec.Body.String(), `data: {"step":1}`) {
		t.Fatalf("events body %q", rec.Body.String())
	}
	if rec := doReq(h, http.MethodGet, "/trials/t1", ""); !strings.Contains(rec.Body.String(), `"id":"t1"`) {
		t.Fatalf("trial body %q", rec.Body.String())
	}
}

// Encounters and judgments belong to the client's own store (OQ-1333 A), so they stay 503 even when the
// daemon is up. The sealed-case rules are unchanged.
func TestEncountersStayClientOwned(t *testing.T) {
	sock, present := fakeDaemon(t)
	present.Store(true)
	h := daemonHome(t, sock, true)
	for _, c := range []struct{ method, target, body string }{
		{http.MethodGet, "/encounters", ""},
		{http.MethodGet, "/encounters/e1", ""},
		{http.MethodPost, "/encounters/e1/judgment", `{"call":"x","agent":"a","phase":"p"}`},
		{http.MethodDelete, "/encounters/e1", ""},
	} {
		if got := doReq(h, c.method, c.target, c.body).Code; got != http.StatusServiceUnavailable {
			t.Fatalf("%s %s: status %d, want 503", c.method, c.target, got)
		}
	}
}

// Host/Origin guard and session requirement are unchanged from T-849.
func TestDaemonBackendKeepsGuards(t *testing.T) {
	sock, present := fakeDaemon(t)
	present.Store(true)
	req := httptest.NewRequest(http.MethodGet, Prefix+"/model", nil)
	req.RemoteAddr = "127.0.0.1:5555"
	req.Host = "evil.example:47101"
	rec := httptest.NewRecorder()
	daemonHome(t, sock, true).ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("foreign Host: status %d, want 403", rec.Code)
	}
	if rec := doReq(daemonHome(t, sock, false), http.MethodGet, "/model", ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("no session: status %d, want 401", rec.Code)
	}
}

// A daemon that is not running is ErrUnavailable, so the Home API answers 503.
func TestDaemonDownIs503(t *testing.T) {
	h := daemonHome(t, filepath.Join(t.TempDir(), "absent.sock"), true)
	if got := doReq(h, http.MethodGet, "/model", "").Code; got != http.StatusServiceUnavailable {
		t.Fatalf("daemon down: status %d, want 503", got)
	}
}
