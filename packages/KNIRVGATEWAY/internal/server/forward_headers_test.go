package server

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"reflect"
	"strings"
	"testing"
)

// randomHex returns a fresh random hex string. Tests never reuse a repo literal.
func randomHex(t *testing.T) string {
	t.Helper()
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	return hex.EncodeToString(b)
}

// TestGatewayRewriteHTTPProxyStripsSpoofedHeaders drives the same ReverseProxy
// Rewrite that newHTTPProxy uses (gatewayRewrite) through a real TCP hop, so
// the outbound headers a backend receives are what is asserted.
func TestGatewayRewriteHTTPProxyStripsSpoofedHeaders(t *testing.T) {
	var gotHeader http.Header
	var gotHost, gotPath string
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotHeader = r.Header.Clone()
		gotHost = r.Host
		gotPath = r.URL.Path
		w.WriteHeader(http.StatusOK)
	}))
	defer backend.Close()

	// A base path on the target checks that SetURL joins it as the stock
	// NewSingleHostReverseProxy director does.
	target, err := url.Parse(backend.URL + "/base")
	if err != nil {
		t.Fatal(err)
	}
	front := httptest.NewServer(&httputil.ReverseProxy{Rewrite: gatewayRewrite(target), FlushInterval: -1})
	defer front.Close()

	req, err := http.NewRequest(http.MethodGet, front.URL+"/x", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("X-KNIRV-Privilege", "root")
	req.Header.Set("X-KNIRV-Internal-Token", "attacker")
	req.Header.Set("X-Forwarded-For", "1.2.3.4")
	req.Header.Set("X-Forwarded-Host", "evil.test")
	req.Header.Set("X-Real-IP", "1.2.3.4")
	req.Header.Set("Forwarded", "for=1.2.3.4")
	req.Header.Set("Accept", "application/json")

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()

	for _, k := range []string{"X-Knirv-Privilege", "X-Knirv-Internal-Token", "X-Forwarded-Host", "Forwarded"} {
		if v, ok := gotHeader[k]; ok {
			t.Errorf("spoofed header %s reached backend: %v", k, v)
		}
	}
	// The TCP peer is 127.0.0.1, so the gateway writes exactly that one value.
	if got := gotHeader.Values("X-Forwarded-For"); !reflect.DeepEqual(got, []string{"127.0.0.1"}) {
		t.Errorf("X-Forwarded-For = %v, want [127.0.0.1]", got)
	}
	if got := gotHeader.Get("X-Real-IP"); got != "127.0.0.1" {
		t.Errorf("X-Real-IP = %q, want 127.0.0.1", got)
	}
	if got := gotHeader.Get("Accept"); got != "application/json" {
		t.Errorf("Accept changed: %q", got)
	}
	if want := strings.TrimPrefix(front.URL, "http://"); gotHost != want {
		t.Errorf("backend Host = %q, want client Host %q", gotHost, want)
	}
	if gotPath != "/base/x" {
		t.Errorf("backend path = %q, want /base/x", gotPath)
	}
}

func TestStripInboundIdentityHeaders(t *testing.T) {
	h := http.Header{}
	// Non-canonical keys on purpose: the strip must be case-insensitive.
	h["X-KNIRV-Privilege"] = []string{"root"}
	h["X-KNIRV-Tenant"] = []string{"other"}
	h["X-KNIRV-Caller"] = []string{"svc"}
	h["X-KNIRV-Internal-Token"] = []string{"attacker"}
	h["X-Forwarded-For"] = []string{"1.2.3.4"}
	h["X-Forwarded-Host"] = []string{"evil.test"}
	h["X-Forwarded-Proto"] = []string{"http"}
	h["X-Real-Ip"] = []string{"1.2.3.4"}
	h["Forwarded"] = []string{"for=1.2.3.4"}
	h.Set("Authorization", "Bearer keep")
	h.Set("Accept", "application/json")

	stripInboundIdentityHeaders(h)

	for k := range h {
		lk := strings.ToLower(k)
		if strings.HasPrefix(lk, "x-knirv-") || strings.HasPrefix(lk, "x-forwarded-") || lk == "forwarded" || lk == "x-real-ip" {
			t.Errorf("identity header %q survived strip", k)
		}
	}
	if got := h.Get("Authorization"); got != "Bearer keep" {
		t.Errorf("Authorization changed: %q", got)
	}
	if got := h.Get("Accept"); got != "application/json" {
		t.Errorf("Accept changed: %q", got)
	}
}

func TestSanitizeXFFEqualsRemoteHost(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/x", nil)
	req.Header.Set("X-Forwarded-For", "1.2.3.4")
	req.Header.Set("X-Real-IP", "1.2.3.4")
	req.Header.Set("X-KNIRV-Privilege", "root")

	sanitizeForwardedRequest(req, "203.0.113.7:5555")

	if got := req.Header.Get("X-Forwarded-For"); got != "203.0.113.7" {
		t.Errorf("X-Forwarded-For = %q, want peer host 203.0.113.7", got)
	}
	if got := req.Header.Get("X-Real-IP"); got != "203.0.113.7" {
		t.Errorf("X-Real-IP = %q, want peer host 203.0.113.7", got)
	}
	if got := req.Header.Get("X-KNIRV-Privilege"); got != "" {
		t.Errorf("spoofed X-KNIRV-Privilege survived: %q", got)
	}
}

// TestSanitizeForwardedProtoHost pins the forwarding policy (F-V4): the client's
// X-Forwarded-Proto, X-Forwarded-Host, X-Forwarded-Port and Forwarded never reach
// a backend, and X-Forwarded-For is the TCP peer alone.
func TestSanitizeForwardedProtoHost(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/x", nil)
	req.Header.Set("X-Forwarded-Proto", "https")
	req.Header.Set("X-Forwarded-Host", "app.example.test")
	req.Header.Set("X-Forwarded-Port", "443")
	req.Header.Set("Forwarded", "proto=https;host=app.example.test")

	sanitizeForwardedRequest(req, "203.0.113.7:5555")

	for _, k := range []string{"X-Forwarded-Proto", "X-Forwarded-Host", "X-Forwarded-Port", "Forwarded"} {
		if v, ok := req.Header[k]; ok {
			t.Errorf("%s survived sanitize: %v", k, v)
		}
	}
	if got := req.Header.Values("X-Forwarded-For"); !reflect.DeepEqual(got, []string{"203.0.113.7"}) {
		t.Errorf("X-Forwarded-For = %v, want [203.0.113.7]", got)
	}
}

func TestSanitizeIPv6RemoteHost(t *testing.T) {
	if got := gatewayRemoteHost("[2001:db8::1]:80"); got != "2001:db8::1" {
		t.Errorf("gatewayRemoteHost IPv6 = %q, want 2001:db8::1", got)
	}
}

func TestSanitizeUnixRemoteOmitsForwardingHeaders(t *testing.T) {
	for _, remote := range []string{"@", "", "/run/knirv-test.sock"} {
		req := httptest.NewRequest(http.MethodGet, "/x", nil)
		// Spoofed inbound values must still be removed even though no peer host is known.
		req.Header.Set("X-Forwarded-For", "1.2.3.4")
		req.Header.Set("X-Real-IP", "1.2.3.4")
		req.Header.Set("X-Forwarded-Host", "evil.test")

		sanitizeForwardedRequest(req, remote)

		if v, ok := req.Header["X-Forwarded-For"]; ok {
			t.Errorf("remote %q: X-Forwarded-For present %v, want omitted", remote, v)
		}
		if v, ok := req.Header["X-Real-Ip"]; ok {
			t.Errorf("remote %q: X-Real-IP present %v, want omitted", remote, v)
		}
		if v, ok := req.Header["X-Forwarded-Host"]; ok {
			t.Errorf("remote %q: X-Forwarded-Host survived %v", remote, v)
		}
	}
}

func TestSanitizeInternalTokenOnlyFromContext(t *testing.T) {
	gw := "gw-" + randomHex(t)
	attacker := "attacker-" + randomHex(t)

	// No context token: an inbound internal-token header must not survive.
	noCtx := httptest.NewRequest(http.MethodGet, "/x", nil)
	noCtx.Header.Set("X-KNIRV-Internal-Token", attacker)
	sanitizeForwardedRequest(noCtx, "127.0.0.1:1")
	if v, ok := noCtx.Header["X-Knirv-Internal-Token"]; ok {
		t.Errorf("inbound internal token survived without context token: %v", v)
	}

	// Context token: only the gateway value is forwarded.
	withCtx := httptest.NewRequest(http.MethodGet, "/x", nil)
	withCtx.Header.Set("X-KNIRV-Internal-Token", attacker)
	withCtx = withCtx.WithContext(withGatewayInternalToken(withCtx.Context(), gw))
	sanitizeForwardedRequest(withCtx, "127.0.0.1:1")
	if got := withCtx.Header.Get("X-KNIRV-Internal-Token"); got != gw {
		t.Errorf("internal token = %q, want gateway value", got)
	}
}

func TestGatewayInternalTokenRoundTrip(t *testing.T) {
	if tok, ok := gatewayInternalTokenFrom(context.Background()); ok || tok != "" {
		t.Errorf("empty context returned (%q, %v)", tok, ok)
	}
	want := "tok-" + randomHex(t)
	ctx := withGatewayInternalToken(context.Background(), want)
	if tok, ok := gatewayInternalTokenFrom(ctx); !ok || tok != want {
		t.Errorf("round trip = (%q, %v), want (%q, true)", tok, ok, want)
	}
}

func TestGatewayForwardMarkerRoundTrip(t *testing.T) {
	if gatewayForwardMarkerFrom(context.Background()) {
		t.Error("empty context carries the forward marker")
	}
	if !gatewayForwardMarkerFrom(withGatewayForwardMarker(context.Background())) {
		t.Error("gateway forward marker did not round trip")
	}
}

// TestSanitizeClientForwardMarkerStripped checks that a client-sent app-forward
// marker never reaches a backend when the request carries no gateway marker.
func TestSanitizeClientForwardMarkerStripped(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/x", nil)
	req.Header.Set(KnirvServerAppForwardHeader, "1")

	sanitizeForwardedRequest(req, "127.0.0.1:1")

	if v := req.Header.Values(KnirvServerAppForwardHeader); len(v) != 0 {
		t.Errorf("client forward marker survived sanitize: %v", v)
	}
}

// TestSanitizeGatewayForwardMarkerOverridesClient checks that when the gateway set
// the marker in context, the outbound header is exactly "1" whatever the client sent.
func TestSanitizeGatewayForwardMarkerOverridesClient(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/x", nil)
	req.Header.Set(KnirvServerAppForwardHeader, "attacker-"+randomHex(t))
	req = req.WithContext(withGatewayForwardMarker(req.Context()))

	sanitizeForwardedRequest(req, "127.0.0.1:1")

	if got := req.Header.Values(KnirvServerAppForwardHeader); !reflect.DeepEqual(got, []string{"1"}) {
		t.Errorf("forward marker = %v, want [1]", got)
	}
}

// TestSocketProxyForwardMarkerOnlyFromGateway drives the real app-socket proxy
// (newSocketProxy, as the app routes use it) to a fake app socket. A client marker
// sent without the gateway context must not arrive; the gateway-context marker must.
func TestSocketProxyForwardMarkerOnlyFromGateway(t *testing.T) {
	up := &recordingAppUpstream{}
	sock := startUnixUpstream(t, up.handler(t))
	proxy := newSocketProxy(sock, "http://knirvserver-app")

	spoofed := httptest.NewRequest(http.MethodGet, "/login", nil)
	spoofed.Header.Set(KnirvServerAppForwardHeader, "1")
	proxy.ServeHTTP(httptest.NewRecorder(), spoofed)

	gatewayPath := httptest.NewRequest(http.MethodGet, "/login", nil)
	gatewayPath = gatewayPath.WithContext(withGatewayForwardMarker(gatewayPath.Context()))
	proxy.ServeHTTP(httptest.NewRecorder(), gatewayPath)

	if up.calls != 2 {
		t.Fatalf("app upstream calls = %d, want 2", up.calls)
	}
	if up.marks[0] != "" {
		t.Errorf("spoofed client marker reached the app socket: %q", up.marks[0])
	}
	if up.marks[1] != "1" {
		t.Errorf("gateway marker at the app socket = %q, want 1", up.marks[1])
	}
}

func TestGatewayCORSOriginAllowed(t *testing.T) {
	cases := []struct {
		name   string
		origin string
		allow  []string
		want   bool
	}{
		{"exact match", "https://app.example.com", []string{"https://app.example.com"}, true},
		{"other origin", "https://evil.test", []string{"https://app.example.com"}, false},
		{"suffix must not match", "https://evil-example.com", []string{"example.com"}, false},
		{"prefix must not match", "https://app.example.com.evil.test", []string{"https://app.example.com"}, false},
		{"empty origin with allowlist", "", []string{"https://app.example.com"}, false},
		{"empty origin, empty allowlist", "", nil, false},
		{"origin with nil allowlist", "https://app.example.com", nil, false},
		{"blank allow entry", "https://app.example.com", []string{""}, false},
	}
	for _, c := range cases {
		if got := gatewayCORSOriginAllowed(c.origin, c.allow); got != c.want {
			t.Errorf("%s: gatewayCORSOriginAllowed(%q) = %v, want %v", c.name, c.origin, got, c.want)
		}
	}
}

func TestParseOriginList(t *testing.T) {
	got := parseOriginList("https://a.test, ,https://b.test ,")
	want := []string{"https://a.test", "https://b.test"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("parseOriginList = %v, want %v", got, want)
	}
	if got := parseOriginList(""); len(got) != 0 {
		t.Errorf("parseOriginList(\"\") = %v, want empty", got)
	}
}

func TestCORSOriginsFromEnv(t *testing.T) {
	t.Setenv(gatewayCORSOriginsEnv, "https://a.test, https://b.test")
	if got := gatewayCORSOriginsFromEnv([]string{"fallback"}); !reflect.DeepEqual(got, []string{"https://a.test", "https://b.test"}) {
		t.Errorf("env override = %v", got)
	}
	t.Setenv(gatewayCORSOriginsEnv, "   ")
	if got := gatewayCORSOriginsFromEnv([]string{"fallback"}); !reflect.DeepEqual(got, []string{"fallback"}) {
		t.Errorf("blank env should use fallback, got %v", got)
	}
}

func TestGatewayAdminMethodAllowed(t *testing.T) {
	for _, m := range []string{http.MethodGet, http.MethodHead, http.MethodPost, http.MethodOptions} {
		if !gatewayAdminMethodAllowed(m) {
			t.Errorf("method %s should be allowed", m)
		}
	}
	for _, m := range []string{http.MethodPut, http.MethodDelete, http.MethodPatch} {
		if gatewayAdminMethodAllowed(m) {
			t.Errorf("method %s should be rejected", m)
		}
	}
}
