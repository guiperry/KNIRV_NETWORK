package server

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

// chainBodyTestFull is shaped like KNIRVCHAIN's /chain response. The reflections map
// is the peer list. The other keys are the chain's own data and must survive.
const chainBodyTestFull = `{"blocks":[{"index":0,"hash":"abc"}],"transaction_pool":[],` +
	`"chain_address":"knirv-chain-address-test","chain_id":"knirv-testnet-1",` +
	`"reflections":{"` + reflTestPeerURL + `":true,"` + reflTestPeerTLS + `":true}}`

// chainBodyStub is the chain socket for /chain. It sends a fixed status, headers and
// body, and counts every upstream call.
type chainBodyStub struct {
	status int
	header http.Header
	body   string
	calls  atomic.Int64
}

func (c *chainBodyStub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	c.calls.Add(1)
	for k, vs := range c.header {
		w.Header()[k] = vs
	}
	if w.Header().Get("Content-Type") == "" {
		w.Header().Set("Content-Type", "application/json")
	}
	st := c.status
	if st == 0 {
		st = http.StatusOK
	}
	w.WriteHeader(st)
	_, _ = io.WriteString(w, c.body)
}

// parseChainObject decodes a /chain body and fails if it is not a JSON object.
func parseChainObject(t *testing.T, label, body string) map[string]json.RawMessage {
	t.Helper()
	var m map[string]json.RawMessage
	if err := json.Unmarshal([]byte(body), &m); err != nil || m == nil {
		t.Fatalf("%s: body is not a JSON object: %v (%q)", label, err, body)
	}
	return m
}

// unprivilegedChainPaths lists the spellings that reach the /chain route.
var unprivilegedChainPaths = []string{
	"/api/chain/chain",
	"/api/chain/chain/",
	"/api/chain/CHAIN",
	"/api/chain//chain",
	"/api/chain/./chain",
	"/api/chain/x/../chain",
	"/api/chain/chain%2F",
	"/api/chain/chain;x",
	"/api/chain/chain?p=/internal/",
	"/api/chain/chain.",
	"/chain/chain",
}

func TestChainChainUnprivilegedDropsReflectionsKeepsChainData(t *testing.T) {
	stub := &chainBodyStub{body: chainBodyTestFull}
	ts := infoTestServer(t, stub, devsTestToken)
	for _, p := range unprivilegedChainPaths {
		before := stub.calls.Load()
		resp, body := doDevs(t, ts, http.MethodGet, p, nil)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET %s: status = %d, want 200: %s", p, resp.StatusCode, body)
		}
		m := parseChainObject(t, "GET "+p, body)
		for _, k := range []string{"blocks", "transaction_pool", "chain_address", "chain_id"} {
			if _, ok := m[k]; !ok {
				t.Fatalf("GET %s: key %q missing from unprivileged /chain: %s", p, k, body)
			}
		}
		if _, ok := m["reflections"]; ok {
			t.Fatalf("GET %s: reflections still present for unprivileged caller: %s", p, body)
		}
		for _, leak := range []string{"10.1.2.3", "peer.example.org", ":8888", "http://", "https://"} {
			if strings.Contains(body, leak) {
				t.Fatalf("GET %s: body leaks %q: %s", p, leak, body)
			}
		}
		if ct := resp.Header.Get("Content-Type"); ct != "application/json" {
			t.Fatalf("GET %s: Content-Type = %q", p, ct)
		}
		if cl := resp.Header.Get("Content-Length"); cl != strconv.Itoa(len(body)) {
			t.Fatalf("GET %s: Content-Length = %q, body is %d bytes", p, cl, len(body))
		}
		if d := stub.calls.Load() - before; d != 1 {
			t.Fatalf("GET %s: chain calls = %d, want 1 (the filter reads the chain)", p, d)
		}
	}
}

// Key variants of the peer field are removed. A JSON-escaped key is decoded before
// the match, so it is covered by the same rule.
func TestChainChainUnprivilegedRemovesKeyVariants(t *testing.T) {
	variants := map[string]string{
		"Reflections":     `"Reflections"`,
		"REFLECTIONS":     `"REFLECTIONS"`,
		"unicode escaped": `"reflections"`,
		"escaped capital": `"REFLECTIONS"`,
		"mixed case":      `"ReFlEcTiOnS"`,
	}
	for name, key := range variants {
		body := `{"blocks":[],"chain_id":"knirv-testnet-1",` + key + `:{"` + reflTestPeerURL + `":true}}`
		ts := infoTestServer(t, &chainBodyStub{body: body}, devsTestToken)
		resp, out := doDevs(t, ts, http.MethodGet, "/api/chain/chain", nil)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("%s: status = %d, want 200: %s", name, resp.StatusCode, out)
		}
		m := parseChainObject(t, name, out)
		for k := range m {
			if strings.EqualFold(k, "reflections") {
				t.Fatalf("%s: key %q survived: %s", name, k, out)
			}
		}
		if strings.Contains(out, "10.1.2.3") {
			t.Fatalf("%s: peer URL leaked: %s", name, out)
		}
	}
}

func TestChainChainPrivilegedProxiedUnchanged(t *testing.T) {
	stub := &chainBodyStub{body: chainBodyTestFull}
	ts := infoTestServer(t, stub, devsTestToken)

	before := stub.calls.Load()
	for _, p := range []string{"/api/chain/chain", "/chain/chain"} {
		resp, body := doDevs(t, ts, http.MethodGet, p, map[string]string{"X-KNIRV-Internal-Token": devsTestToken})
		if resp.StatusCode != http.StatusOK || body != chainBodyTestFull {
			t.Fatalf("internal token GET %s: status %d, body changed: %q", p, resp.StatusCode, body)
		}
	}
	if d := stub.calls.Load() - before; d != 2 {
		t.Fatalf("internal token: chain calls = %d, want 2", d)
	}

	secret := randomHex(t)
	t.Setenv("KNIRV_JWT_SECRET", secret)
	claims := jwt.MapClaims{"role": "admin", "sub": "test-admin", "exp": time.Now().Add(time.Hour).Unix()}
	bearer := "Bearer " + signAdminToken(t, jwt.SigningMethodHS256, secret, claims)
	resp, body := doDevs(t, ts, http.MethodGet, "/api/chain/chain", map[string]string{"Authorization": bearer})
	if resp.StatusCode != http.StatusOK || body != chainBodyTestFull {
		t.Fatalf("admin JWT GET: status %d, body changed: %q", resp.StatusCode, body)
	}
}

func TestChainChainUnprivilegedHeadHasNoBody(t *testing.T) {
	stub := &chainBodyStub{body: chainBodyTestFull}
	ts := infoTestServer(t, stub, devsTestToken)
	before := stub.calls.Load()
	resp, body := doDevs(t, ts, http.MethodHead, "/api/chain/chain", nil)
	if resp.StatusCode != http.StatusOK || body != "" {
		t.Fatalf("HEAD: status %d body %q, want 200 empty", resp.StatusCode, body)
	}
	if d := stub.calls.Load() - before; d != 1 {
		t.Fatalf("HEAD: chain calls = %d, want 1", d)
	}
}

// Unprivileged responses carry the gated cache headers: no-store, varied on the credentials.
func TestChainChainUnprivilegedCacheHeaders(t *testing.T) {
	ts := infoTestServer(t, &chainBodyStub{body: chainBodyTestFull}, devsTestToken)
	resp, _ := doDevs(t, ts, http.MethodGet, "/api/chain/chain", nil)
	if cc := resp.Header.Get("Cache-Control"); cc != "no-store" {
		t.Fatalf("Cache-Control = %q, want no-store", cc)
	}
	vary := strings.Join(resp.Header.Values("Vary"), ",")
	for _, want := range []string{"Authorization", "X-KNIRV-Internal-Token"} {
		if !strings.Contains(vary, want) {
			t.Fatalf("Vary = %q, want it to name %s", vary, want)
		}
	}
}

// Upstream statuses and bodies that cannot be shown safely become a generic 502.
func TestChainChainUnprivilegedUnsafeUpstreamBecomes502(t *testing.T) {
	cases := map[string]*chainBodyStub{
		"array body":         {body: `[{"reflections":{"http://10.1.2.3:8888":true}}]`},
		"null body":          {body: `null`},
		"not JSON":           {body: `<html>10.1.2.3</html>`},
		"encoded 200":        {header: http.Header{"Content-Encoding": {"gzip"}}, body: chainBodyTestFull},
		"500 with peer data": {status: 500, body: `{"error":"boom","dev_id":"12D3KooWDevsGateTestPeerID0000000000000000000000"}`},
		"500 with multiaddr": {status: 500, body: `/ip4/10.1.2.3/tcp/9001`},
	}
	for name, stub := range cases {
		ts := infoTestServer(t, stub, devsTestToken)
		resp, body := doDevs(t, ts, http.MethodGet, "/api/chain/chain", nil)
		if resp.StatusCode != http.StatusBadGateway {
			t.Fatalf("%s: status = %d, want 502: %s", name, resp.StatusCode, body)
		}
		for _, leak := range []string{"10.1.2.3", "12D3KooW", "reflections", "/ip4/", "peer.example.org"} {
			if strings.Contains(body, leak) {
				t.Fatalf("%s: 502 body leaks %q: %s", name, leak, body)
			}
		}
	}
}

// A non-2xx answer without peer data passes its status through unchanged.
func TestChainChainUnprivilegedNon2xxWithoutPeerDataPassesThrough(t *testing.T) {
	ts := infoTestServer(t, &chainBodyStub{status: 405, body: "Method not allowed\n"}, devsTestToken)
	resp, body := doDevs(t, ts, http.MethodGet, "/api/chain/chain", nil)
	if resp.StatusCode != http.StatusMethodNotAllowed || body != "Method not allowed\n" {
		t.Fatalf("status %d body %q, want 405 unchanged", resp.StatusCode, body)
	}
}

// Empty object and objects with no reflections key come back as they are.
func TestChainChainUnprivilegedObjectWithoutReflectionsUnchanged(t *testing.T) {
	ts := infoTestServer(t, &chainBodyStub{body: `{"chain_id":"knirv-testnet-1","blocks":[]}`}, devsTestToken)
	_, body := doDevs(t, ts, http.MethodGet, "/api/chain/chain", nil)
	m := parseChainObject(t, "no reflections", body)
	if string(m["chain_id"]) != `"knirv-testnet-1"` || string(m["blocks"]) != `[]` || len(m) != 2 {
		t.Fatalf("object changed: %s", body)
	}
}

// Once the body is over the limit it stays refused. Each write is made on the buffer
// directly, so the oversize part and the valid JSON tail are two separate writes.
func TestChainChainBodyBufferStaysRefusedAfterOverflow(t *testing.T) {
	buf := &chainBodyBuffer{header: make(http.Header), status: http.StatusOK}
	_, _ = buf.Write([]byte(strings.Repeat(" ", maxChainBody+1)))
	_, _ = buf.Write([]byte("{}"))
	rec := httptest.NewRecorder()
	buf.writeFiltered(rec, redactChainPeerFields, true)
	if rec.Code != http.StatusBadGateway || strings.Contains(rec.Body.String(), "{}") {
		t.Fatalf("overflow then valid tail: status %d body %q, want generic 502", rec.Code, rec.Body.String())
	}
}

func TestChainChainBodyBufferOverflowIsRefused(t *testing.T) {
	stub := &chainBodyStub{body: strings.Repeat("a", maxChainBody+1)}
	ts := infoTestServer(t, stub, devsTestToken)
	resp, body := doDevs(t, ts, http.MethodGet, "/api/chain/chain", nil)
	if resp.StatusCode != http.StatusBadGateway || strings.Contains(body, "aaaa") {
		t.Fatalf("oversize body: status %d, want generic 502 without the upstream body", resp.StatusCode)
	}
}
