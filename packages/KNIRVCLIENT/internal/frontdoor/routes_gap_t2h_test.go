package frontdoor

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
)

// T-659 test gap (t2h): acceptance items of S-1/10 the existing route tests do
// not cover: the /svc/chain/ route, the lookalike-prefix boundary, and
// WebSocket upgrade forwarding on /api/ (the front door must pass
// "Connection: Upgrade" / "Upgrade: websocket" through to the backend).

func TestRoutesSvcChainStripsPrefixAndRequiresSession(t *testing.T) {
	gui := &upstreamRecorder{name: "gui"}
	chain := &upstreamRecorder{name: "chain"}
	guiSrv := httptest.NewServer(gui.handler())
	defer guiSrv.Close()
	chainSrv := httptest.NewServer(chain.handler())
	defer chainSrv.Close()
	guiURL, _ := url.Parse(guiSrv.URL)
	chainURL, _ := url.Parse(chainSrv.URL)

	fd, err := New(Config{
		App:      "command-center",
		Upstream: guiURL,
		Routes: []Route{
			{Prefix: "/svc/chain/", Upstream: chainURL, StripPrefix: true},
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	// Without a session cookie the route must refuse and never reach the upstream.
	unauth := httptest.NewRequest(http.MethodGet, "/svc/chain/blocks", nil)
	unauth.Host = "127.0.0.1:47101"
	rec := httptest.NewRecorder()
	fd.ServeHTTP(rec, unauth)
	if rec.Code != http.StatusUnauthorized || chain.gotCount != 0 {
		t.Fatalf("unauthenticated /svc/chain/: status %d, upstream hits %d", rec.Code, chain.gotCount)
	}

	// With a session the prefix is stripped and no client token is injected.
	c := sessionCookie(t, fd)
	req := httptest.NewRequest(http.MethodGet, "/svc/chain/blocks", nil)
	req.Host = "127.0.0.1:47101"
	req.AddCookie(c)
	req.Header.Set("Authorization", "Bearer attacker")
	rec = httptest.NewRecorder()
	fd.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("/svc/chain/ status %d", rec.Code)
	}
	if chain.gotPath != "/blocks" || chain.gotAuth != "" {
		t.Fatalf("/svc/chain/ upstream got path=%q auth=%q, want /blocks and no auth", chain.gotPath, chain.gotAuth)
	}
	if gui.gotCount != 0 {
		t.Fatalf("/svc/chain/ leaked to GUI upstream (%d hits)", gui.gotCount)
	}
}

func TestRoutesApiPrefixIsBoundaryExact(t *testing.T) {
	gui := &upstreamRecorder{name: "gui"}
	api := &upstreamRecorder{name: "api"}
	guiSrv := httptest.NewServer(gui.handler())
	defer guiSrv.Close()
	apiSrv := httptest.NewServer(api.handler())
	defer apiSrv.Close()
	guiURL, _ := url.Parse(guiSrv.URL)
	apiURL, _ := url.Parse(apiSrv.URL)

	fd, err := New(Config{
		App:      "command-center",
		Upstream: guiURL,
		Routes:   []Route{{Prefix: "/api/", Upstream: apiURL, UpstreamToken: "client-tok"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	c := sessionCookie(t, fd)

	// A lookalike path must not be captured by the /api/ route.
	for _, p := range []string{"/apix/v1", "/api.json"} {
		req := httptest.NewRequest(http.MethodGet, p, nil)
		req.Host = "127.0.0.1:47101"
		req.AddCookie(c)
		rec := httptest.NewRecorder()
		fd.ServeHTTP(rec, req)
		if api.gotCount != 0 {
			t.Fatalf("%s reached /api/ upstream (%d hits)", p, api.gotCount)
		}
		if rec.Header().Get("X-Upstream") != "gui" {
			t.Fatalf("%s routed to %q, want gui", p, rec.Header().Get("X-Upstream"))
		}
	}
}

func TestRoutesApiForwardsWebSocketUpgrade(t *testing.T) {
	var gotUpgrade, gotConnection string
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotUpgrade = r.Header.Get("Upgrade")
		gotConnection = r.Header.Get("Connection")
		w.WriteHeader(http.StatusOK)
	}))
	defer up.Close()
	upURL, _ := url.Parse(up.URL)
	gui := &upstreamRecorder{name: "gui"}
	guiSrv := httptest.NewServer(gui.handler())
	defer guiSrv.Close()
	guiURL, _ := url.Parse(guiSrv.URL)

	fd, err := New(Config{
		App:      "command-center",
		Upstream: guiURL,
		Routes:   []Route{{Prefix: "/api/", Upstream: upURL, UpstreamToken: "client-tok"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	c := sessionCookie(t, fd)

	req := httptest.NewRequest(http.MethodGet, "/api/v1/ws", nil)
	req.Host = "127.0.0.1:47101"
	req.AddCookie(c)
	req.Header.Set("Connection", "Upgrade")
	req.Header.Set("Upgrade", "websocket")
	rec := httptest.NewRecorder()
	fd.ServeHTTP(rec, req)

	if gotUpgrade != "websocket" {
		t.Fatalf("upstream saw Upgrade=%q, want websocket (Connection=%q)", gotUpgrade, gotConnection)
	}
	if gotConnection == "" {
		t.Fatalf("upstream saw no Connection header on upgrade request")
	}
}
