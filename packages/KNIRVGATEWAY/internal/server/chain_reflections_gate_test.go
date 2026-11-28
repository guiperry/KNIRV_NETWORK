package server

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

// Fake identifiers only. They are not real peer URLs or addresses.
const (
	reflTestPeerURL = "http://10.1.2.3:8888"
	reflTestPeerTLS = "https://peer.example.org:443"
	// reflTestBody is the map KNIRVCHAIN returns for /reflections.
	reflTestBody = `{"` + reflTestPeerURL + `":true,"` + reflTestPeerTLS + `":true}`
)

// reflectionsStub is the chain socket for /reflections. It counts every upstream call.
type reflectionsStub struct {
	body  string
	calls atomic.Int64
}

func (c *reflectionsStub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	c.calls.Add(1)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, _ = io.WriteString(w, c.body)
}

// assertReflNoPeerData fails if the body carries a peer URL, host or the map key.
func assertReflNoPeerData(t *testing.T, label, body string) {
	t.Helper()
	for _, leak := range []string{"10.1.2.3", "peer.example.org", "http://", "https://", ":8888", "reflections"} {
		if strings.Contains(strings.ToLower(body), leak) {
			t.Fatalf("%s: body leaks %q: %s", label, leak, body)
		}
	}
}

// unprivilegedReflectionsPaths lists every spelling that reaches the reflections route.
var unprivilegedReflectionsPaths = []string{
	"/api/chain/reflections",
	"/api/chain/reflections/",
	"/api/chain/REFLECTIONS",
	"/api/chain/Reflections/",
	"/api/chain//reflections",
	"/api/chain/./reflections",
	"/api/chain/x/../reflections",
	"/api/chain/reflections%2F",
	"/api/chain/reflections;x",
	"/api/chain/reflections.",
	"/api/chain/reflections/%20",
	"/chain/reflections",
}

func TestChainReflectionsUnprivilegedGetsEmptyObjectWithoutChainCall(t *testing.T) {
	stub := &reflectionsStub{body: reflTestBody}
	ts := infoTestServer(t, stub, devsTestToken)
	for _, p := range unprivilegedReflectionsPaths {
		before := stub.calls.Load()
		resp, body := doDevs(t, ts, http.MethodGet, p, nil)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET %s: status = %d, want 200: %s", p, resp.StatusCode, body)
		}
		if body != "{}\n" {
			t.Fatalf("GET %s: body = %q, want %q", p, body, "{}\n")
		}
		if ct := resp.Header.Get("Content-Type"); ct != "application/json" {
			t.Fatalf("GET %s: Content-Type = %q, want application/json", p, ct)
		}
		assertReflNoPeerData(t, "GET "+p, body)
		if d := stub.calls.Load() - before; d != 0 {
			t.Fatalf("GET %s: chain was called %d time(s); unprivileged /reflections must make no upstream call", p, d)
		}
	}
}

func TestChainReflectionsUnprivilegedParsesAsEmptyObject(t *testing.T) {
	ts := infoTestServer(t, &reflectionsStub{body: reflTestBody}, devsTestToken)
	_, body := doDevs(t, ts, http.MethodGet, "/api/chain/reflections", nil)
	var got map[string]interface{}
	if err := json.Unmarshal([]byte(body), &got); err != nil {
		t.Fatalf("unprivileged /reflections is not a JSON object: %v (%q)", err, body)
	}
	if len(got) != 0 {
		t.Fatalf("unprivileged /reflections has %d entries, want 0", len(got))
	}
}

func TestChainReflectionsUnprivilegedHeadAndOptionsNoPeerDataNoChainCall(t *testing.T) {
	stub := &reflectionsStub{body: reflTestBody}
	ts := infoTestServer(t, stub, devsTestToken)
	for _, p := range []string{"/api/chain/reflections", "/api/chain/REFLECTIONS/", "/api/chain/reflections;x"} {
		before := stub.calls.Load()
		resp, body := doDevs(t, ts, http.MethodHead, p, nil)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("HEAD %s: status = %d, want 200", p, resp.StatusCode)
		}
		if body != "" {
			t.Fatalf("HEAD %s: body = %q, want empty", p, body)
		}
		if cl := resp.Header.Get("Content-Length"); cl != "3" {
			t.Fatalf("HEAD %s: Content-Length = %q, want 3", p, cl)
		}
		if d := stub.calls.Load() - before; d != 0 {
			t.Fatalf("HEAD %s: chain was called %d time(s)", p, d)
		}
	}
	for _, p := range []string{"/api/chain/reflections", "/api/chain/reflections/x/../"} {
		before := stub.calls.Load()
		resp, body := doDevs(t, ts, http.MethodOptions, p, nil)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("OPTIONS %s: status = %d, want 200", p, resp.StatusCode)
		}
		assertReflNoPeerData(t, "OPTIONS "+p, body)
		if d := stub.calls.Load() - before; d != 0 {
			t.Fatalf("OPTIONS %s: chain was called %d time(s)", p, d)
		}
	}
}

// The flat /reflections path is not served by the gateway. It must not reach the chain.
func TestChainReflectionsFlatPathNeverReachesChain(t *testing.T) {
	stub := &reflectionsStub{body: reflTestBody}
	ts := infoTestServer(t, stub, devsTestToken)
	before := stub.calls.Load()
	_, body := doDevs(t, ts, http.MethodGet, "/reflections", nil)
	assertReflNoPeerData(t, "GET /reflections", body)
	if d := stub.calls.Load() - before; d != 0 {
		t.Fatalf("GET /reflections: chain was called %d time(s)", d)
	}
}

func TestChainReflectionsPrivilegedProxiedUnchanged(t *testing.T) {
	stub := &reflectionsStub{body: reflTestBody}
	ts := infoTestServer(t, stub, devsTestToken)

	before := stub.calls.Load()
	resp, body := doDevs(t, ts, http.MethodGet, "/api/chain/reflections", map[string]string{"X-KNIRV-Internal-Token": devsTestToken})
	if resp.StatusCode != http.StatusOK || body != reflTestBody {
		t.Fatalf("internal token: status %d body %q, want 200 unchanged %q", resp.StatusCode, body, reflTestBody)
	}
	if d := stub.calls.Load() - before; d != 1 {
		t.Fatalf("internal token: chain calls = %d, want 1", d)
	}

	secret := randomHex(t)
	t.Setenv("KNIRV_JWT_SECRET", secret)
	claims := jwt.MapClaims{"role": "admin", "sub": "test-admin", "exp": time.Now().Add(time.Hour).Unix()}
	bearer := "Bearer " + signAdminToken(t, jwt.SigningMethodHS256, secret, claims)
	resp, body = doDevs(t, ts, http.MethodGet, "/api/chain/reflections", map[string]string{"Authorization": bearer})
	if resp.StatusCode != http.StatusOK || body != reflTestBody {
		t.Fatalf("admin JWT: status %d body %q, want 200 unchanged %q", resp.StatusCode, body, reflTestBody)
	}
}

func TestChainReflectionsBadCredentialsGetEmptyObject(t *testing.T) {
	stub := &reflectionsStub{body: reflTestBody}
	ts := infoTestServer(t, stub, devsTestToken)
	cases := map[string]map[string]string{
		"wrong token":     {"X-KNIRV-Internal-Token": "not-the-token"},
		"truncated token": {"X-KNIRV-Internal-Token": devsTestToken[:len(devsTestToken)-1]},
		"token suffix":    {"X-KNIRV-Internal-Token": devsTestToken + "x"},
		"empty token":     {"X-KNIRV-Internal-Token": ""},
		"garbage bearer":  {"Authorization": "Bearer not.a.jwt"},
		"no credentials":  nil,
	}
	for name, headers := range cases {
		before := stub.calls.Load()
		resp, body := doDevs(t, ts, http.MethodGet, "/api/chain/reflections", headers)
		if resp.StatusCode != http.StatusOK || body != "{}\n" {
			t.Fatalf("%s: status %d body %q, want 200 {}", name, resp.StatusCode, body)
		}
		assertReflNoPeerData(t, name, body)
		if d := stub.calls.Load() - before; d != 0 {
			t.Fatalf("%s: chain was called %d time(s)", name, d)
		}
	}
}

func TestChainReflectionsOtherMethodsNotGated(t *testing.T) {
	stub := &reflectionsStub{body: reflTestBody}
	ts := infoTestServer(t, stub, devsTestToken)
	before := stub.calls.Load()
	resp, _ := doDevs(t, ts, http.MethodPost, "/api/chain/reflections", nil)
	if resp.StatusCode == http.StatusOK && stub.calls.Load() == before {
		t.Fatalf("POST /api/chain/reflections was answered by the gate, want the existing passthrough")
	}
}
