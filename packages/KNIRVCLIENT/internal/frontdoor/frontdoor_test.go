package frontdoor

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

type seen struct {
	auth    string
	cookies string
	host    string
	path    string
}

func newUpstream(t *testing.T, rec *seen) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec.auth = r.Header.Get("Authorization")
		rec.cookies = r.Header.Get("Cookie")
		rec.host = r.Host
		rec.path = r.URL.Path
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func mustNew(t *testing.T, cfg Config) *FrontDoor {
	t.Helper()
	fd, err := New(cfg)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return fd
}

func upstreamURL(t *testing.T, s *httptest.Server) *url.URL {
	t.Helper()
	u, err := url.Parse(s.URL)
	if err != nil {
		t.Fatal(err)
	}
	return u
}

func TestHostAllowListDefaultRefusesRebinding(t *testing.T) {
	var rec seen
	up := newUpstream(t, &rec)
	fd := mustNew(t, Config{App: "svc", Upstream: upstreamURL(t, up)})

	for _, host := range []string{"evil.example", "evil.example:8082", "127.0.0.1.nip.io", "", "[::1]"} {
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.Host = host
		rr := httptest.NewRecorder()
		fd.ServeHTTP(rr, req)
		if rr.Code != http.StatusForbidden {
			t.Errorf("Host %q: got %d, want 403", host, rr.Code)
		}
	}
	if rec.path != "" {
		t.Errorf("refused request reached upstream: %+v", rec)
	}
}

func TestHostAllowListAcceptsLoopbackNamesWithAnyPort(t *testing.T) {
	var rec seen
	up := newUpstream(t, &rec)
	fd := mustNew(t, Config{App: "svc", Upstream: upstreamURL(t, up)})
	cookie := fd.CookieName() + "=" + fd.SessionToken()

	for _, host := range []string{"127.0.0.1", "127.0.0.1:47101", "localhost", "LOCALHOST:8082"} {
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.Host = host
		req.Header.Set("Cookie", cookie)
		rr := httptest.NewRecorder()
		fd.ServeHTTP(rr, req)
		if rr.Code != http.StatusOK {
			t.Errorf("Host %q: got %d, want 200", host, rr.Code)
		}
	}
}

func TestConfigurableAllowList(t *testing.T) {
	var rec seen
	up := newUpstream(t, &rec)
	fd := mustNew(t, Config{App: "svc", Upstream: upstreamURL(t, up), AllowedHosts: []string{"knirv.test"}})
	cookie := fd.CookieName() + "=" + fd.SessionToken()

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Host = "localhost"
	req.Header.Set("Cookie", cookie)
	rr := httptest.NewRecorder()
	fd.ServeHTTP(rr, req)
	if rr.Code != http.StatusForbidden {
		t.Errorf("localhost with custom list: got %d, want 403", rr.Code)
	}

	req = httptest.NewRequest(http.MethodGet, "/", nil)
	req.Host = "knirv.test:47101"
	req.Header.Set("Cookie", cookie)
	rr = httptest.NewRecorder()
	fd.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Errorf("knirv.test with custom list: got %d, want 200", rr.Code)
	}
}

func TestSessionCookieRequired(t *testing.T) {
	var rec seen
	up := newUpstream(t, &rec)
	fd := mustNew(t, Config{App: "svc", Upstream: upstreamURL(t, up)})

	req := httptest.NewRequest(http.MethodGet, "/api/status", nil)
	req.Host = "127.0.0.1"
	rr := httptest.NewRecorder()
	fd.ServeHTTP(rr, req)
	if rr.Code != http.StatusUnauthorized {
		t.Fatalf("no cookie: got %d, want 401", rr.Code)
	}

	req = httptest.NewRequest(http.MethodGet, "/api/status", nil)
	req.Host = "127.0.0.1"
	req.Header.Set("Cookie", fd.CookieName()+"=wrong")
	rr = httptest.NewRecorder()
	fd.ServeHTTP(rr, req)
	if rr.Code != http.StatusUnauthorized {
		t.Fatalf("wrong cookie: got %d, want 401", rr.Code)
	}
	if rec.path != "" {
		t.Errorf("unauthenticated request reached upstream")
	}
}

func TestExchangeSetsPerAppCookie(t *testing.T) {
	var rec seen
	up := newUpstream(t, &rec)
	fd := mustNew(t, Config{App: "svc-a", Upstream: upstreamURL(t, up)})

	bad := httptest.NewRequest(http.MethodGet, ExchangePath+"?token=nope", nil)
	bad.Host = "127.0.0.1"
	rr := httptest.NewRecorder()
	fd.ServeHTTP(rr, bad)
	if rr.Code != http.StatusUnauthorized {
		t.Fatalf("bad token: got %d, want 401", rr.Code)
	}

	good := httptest.NewRequest(http.MethodGet, ExchangePath+"?token="+fd.SessionToken(), nil)
	good.Host = "127.0.0.1"
	rr = httptest.NewRecorder()
	fd.ServeHTTP(rr, good)
	if rr.Code != http.StatusFound {
		t.Fatalf("good token: got %d, want 302", rr.Code)
	}
	sc := rr.Header().Get("Set-Cookie")
	if !strings.HasPrefix(sc, "knirv_fd_svc-a="+fd.SessionToken()) {
		t.Errorf("cookie name/value: %q", sc)
	}
	for _, want := range []string{"HttpOnly", "SameSite=Strict", "Path=/"} {
		if !strings.Contains(sc, want) {
			t.Errorf("Set-Cookie missing %s: %q", want, sc)
		}
	}
	if rec.path != "" {
		t.Errorf("exchange path reached upstream")
	}
}

func TestProxyStripsInboundAuthAndInjectsUpstreamToken(t *testing.T) {
	var rec seen
	up := newUpstream(t, &rec)
	fd := mustNew(t, Config{App: "svc", Upstream: upstreamURL(t, up), UpstreamToken: "svc-client-token"})

	req := httptest.NewRequest(http.MethodGet, "/api/x", nil)
	req.Host = "127.0.0.1:47101"
	req.Header.Set("Authorization", "Bearer attacker")
	req.Header.Add("Cookie", fd.CookieName()+"="+fd.SessionToken()+"; theme=dark")
	rr := httptest.NewRecorder()
	fd.ServeHTTP(rr, req)

	if rr.Code != http.StatusOK {
		t.Fatalf("proxy: got %d", rr.Code)
	}
	if rec.auth != "Bearer svc-client-token" {
		t.Errorf("upstream Authorization = %q, want injected token only", rec.auth)
	}
	if strings.Contains(rec.cookies, fd.CookieName()) || strings.Contains(rec.cookies, "attacker") {
		t.Errorf("front-door cookie leaked upstream: %q", rec.cookies)
	}
	if rec.cookies != "theme=dark" {
		t.Errorf("other cookies not preserved: %q", rec.cookies)
	}
	if rec.host != up.Listener.Addr().String() {
		t.Errorf("upstream Host = %q", rec.host)
	}
}

func TestProxyDropsAuthorizationWhenNoUpstreamToken(t *testing.T) {
	var rec seen
	up := newUpstream(t, &rec)
	fd := mustNew(t, Config{App: "svc", Upstream: upstreamURL(t, up)})

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Host = "localhost"
	req.Header.Set("Authorization", "Bearer attacker")
	req.Header.Set("Cookie", fd.CookieName()+"="+fd.SessionToken())
	rr := httptest.NewRecorder()
	fd.ServeHTTP(rr, req)
	if rec.auth != "" {
		t.Errorf("inbound Authorization forwarded: %q", rec.auth)
	}
}

func TestSessionTokenPerLaunchAndNotReused(t *testing.T) {
	var rec seen
	up := newUpstream(t, &rec)
	cfg := Config{App: "svc", Upstream: upstreamURL(t, up)}
	a := mustNew(t, cfg)
	b := mustNew(t, cfg)
	if a.SessionToken() == "" || len(a.SessionToken()) < 40 {
		t.Errorf("session token too short: %d", len(a.SessionToken()))
	}
	if a.SessionToken() == b.SessionToken() {
		t.Errorf("two launches share a session token")
	}
}

func TestConfigValidation(t *testing.T) {
	var rec seen
	up := newUpstream(t, &rec)
	good := upstreamURL(t, up)
	cases := map[string]Config{
		"empty app":       {App: "", Upstream: good},
		"uppercase app":   {App: "Svc", Upstream: good},
		"app with slash":  {App: "a/b", Upstream: good},
		"nil upstream":    {App: "svc"},
		"non-http scheme": {App: "svc", Upstream: &url.URL{Scheme: "ftp", Host: "x"}},
		"wildcard host":   {App: "svc", Upstream: good, AllowedHosts: []string{"*"}},
		"host with port":  {App: "svc", Upstream: good, AllowedHosts: []string{"localhost:8082"}},
		"upper host":      {App: "svc", Upstream: good, AllowedHosts: []string{"LOCALHOST"}},
	}
	for name, cfg := range cases {
		if _, err := New(cfg); err == nil {
			t.Errorf("%s: New accepted invalid config", name)
		}
	}
}
