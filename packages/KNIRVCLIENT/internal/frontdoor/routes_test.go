package frontdoor

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
)

// upstreamRecorder is a fake upstream that echoes what it received.
type upstreamRecorder struct {
	name     string
	gotPath  string
	gotAuth  string
	gotCount int
}

func (u *upstreamRecorder) handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u.gotCount++
		u.gotPath = r.URL.Path
		u.gotAuth = r.Header.Get("Authorization")
		w.Header().Set("X-Upstream", u.name)
		w.WriteHeader(http.StatusOK)
	})
}

// sessionCookie performs the one-time exchange and returns the cookie.
func sessionCookie(t *testing.T, fd *FrontDoor) *http.Cookie {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, ExchangePath+"?token="+fd.SessionToken(), nil)
	req.Host = "127.0.0.1:47101"
	rec := httptest.NewRecorder()
	fd.ServeHTTP(rec, req)
	for _, c := range rec.Result().Cookies() {
		if c.Name == fd.CookieName() {
			return c
		}
	}
	t.Fatalf("no session cookie from exchange, status %d", rec.Code)
	return nil
}

func TestRoutesDispatchByPrefix(t *testing.T) {
	gui := &upstreamRecorder{name: "gui"}
	api := &upstreamRecorder{name: "api"}
	mcp := &upstreamRecorder{name: "mcp"}
	guiSrv := httptest.NewServer(gui.handler())
	defer guiSrv.Close()
	apiSrv := httptest.NewServer(api.handler())
	defer apiSrv.Close()
	mcpSrv := httptest.NewServer(mcp.handler())
	defer mcpSrv.Close()

	guiURL, _ := url.Parse(guiSrv.URL)
	apiURL, _ := url.Parse(apiSrv.URL)
	mcpURL, _ := url.Parse(mcpSrv.URL)

	fd, err := New(Config{
		App:      "command-center",
		Upstream: guiURL,
		Routes: []Route{
			{Prefix: "/api/", Upstream: apiURL, UpstreamToken: "client-tok"},
			{Prefix: "/svc/mcp/", Upstream: mcpURL, StripPrefix: true},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	c := sessionCookie(t, fd)

	do := func(path string, auth string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.Host = "127.0.0.1:47101"
		req.AddCookie(c)
		if auth != "" {
			req.Header.Set("Authorization", auth)
		}
		rec := httptest.NewRecorder()
		fd.ServeHTTP(rec, req)
		return rec
	}

	// /api/ keeps its path, gets the client token, and drops inbound auth.
	if rec := do("/api/v1/agents", "Bearer attacker"); rec.Code != http.StatusOK {
		t.Fatalf("/api/ status %d", rec.Code)
	}
	if api.gotPath != "/api/v1/agents" || api.gotAuth != "Bearer client-tok" {
		t.Fatalf("/api/ upstream got path=%q auth=%q", api.gotPath, api.gotAuth)
	}

	// /svc/mcp/ strips its prefix and carries no injected token.
	if rec := do("/svc/mcp/tools", ""); rec.Code != http.StatusOK {
		t.Fatalf("/svc/mcp/ status %d", rec.Code)
	}
	if mcp.gotPath != "/tools" || mcp.gotAuth != "" {
		t.Fatalf("/svc/mcp/ upstream got path=%q auth=%q", mcp.gotPath, mcp.gotAuth)
	}

	// Everything else goes to the GUI default upstream.
	if rec := do("/", ""); rec.Header().Get("X-Upstream") != "gui" {
		t.Fatalf("/ routed to %q, want gui", rec.Header().Get("X-Upstream"))
	}
	if gui.gotPath != "/" {
		t.Fatalf("gui path %q", gui.gotPath)
	}
}

func TestRoutesRequireSession(t *testing.T) {
	up := &upstreamRecorder{name: "api"}
	srv := httptest.NewServer(up.handler())
	defer srv.Close()
	u, _ := url.Parse(srv.URL)
	fd, err := New(Config{App: "command-center", Upstream: u, Routes: []Route{{Prefix: "/api/", Upstream: u, UpstreamToken: "t"}}})
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodGet, "/api/v1/agents", nil)
	req.Host = "127.0.0.1:47101"
	rec := httptest.NewRecorder()
	fd.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized || up.gotCount != 0 {
		t.Fatalf("unauthenticated route request: status %d, upstream hits %d", rec.Code, up.gotCount)
	}
}

func TestRouteValidation(t *testing.T) {
	u, _ := url.Parse("http://127.0.0.1:1")
	cases := map[string]Route{
		"no leading slash": {Prefix: "api/", Upstream: u},
		"no trailing":      {Prefix: "/api", Upstream: u},
		"nil upstream":     {Prefix: "/api/"},
		"bad scheme":       {Prefix: "/api/", Upstream: &url.URL{Scheme: "ftp", Host: "x"}},
	}
	for name, rt := range cases {
		if _, err := New(Config{App: "command-center", Upstream: u, Routes: []Route{rt}}); err == nil {
			t.Errorf("%s: want error", name)
		}
	}
	if _, err := New(Config{App: "command-center", Upstream: u}); err != nil {
		t.Fatalf("no routes must be valid: %v", err)
	}
}
