package server

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

// Fake identifiers only. They are not real peer IDs or addresses.
const (
	devsTestPeerID = "12D3KooWDevsGateTestPeerID0000000000000000000000"
	devsTestAddr   = "/ip4/10.0.0.2/tcp/9001/p2p/" + devsTestPeerID
	// devsTestBody is the peer list KNIRVCHAIN would return for /devs.
	devsTestBody  = `[{"dev_id":"` + devsTestPeerID + `","multiaddrs":["` + devsTestAddr + `"]}]`
	devsTestToken = "devs-test-internal-token-0003"
)

// devsStub is the chain socket for /devs. It counts every upstream call so the
// tests can prove that an unprivileged caller never reaches the chain.
type devsStub struct {
	body  string
	calls atomic.Int64
}

func (c *devsStub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	c.calls.Add(1)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, _ = io.WriteString(w, c.body)
}

// doDevs sends the request, following redirects, and returns the final response.
func doDevs(t *testing.T, ts *httptest.Server, method, path string, headers map[string]string) (*http.Response, string) {
	t.Helper()
	req, err := http.NewRequest(method, ts.URL+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp, string(b)
}

// assertDevsNoPeerData fails if the body carries any peer ID or address.
func assertDevsNoPeerData(t *testing.T, label, body string) {
	t.Helper()
	for _, leak := range []string{"12D3KooW", "/p2p/", "/ip4/", "dev_id", "multiaddrs", "/devs"} {
		if strings.Contains(body, leak) {
			t.Fatalf("%s: body leaks %q: %s", label, leak, body)
		}
	}
}

// unprivilegedDevsPaths lists every spelling of /devs that reaches the chain route:
// the flat route, the /api/chain prefix route, and the normalised variants.
var unprivilegedDevsPaths = []string{
	"/devs",
	"/devs/",
	"/DEVS",
	"//devs",
	"/api/chain/devs",
	"/api/chain/devs/",
	"/api/chain/DEVS",
	"/api/chain/Devs/",
	"/api/chain//devs",
	"/api/chain/./devs",
	"/api/chain/x/../devs",
	"/api/chain/devs%2F",
	"/chain/devs",
	"/api/chain/devs;x",
	"/api/chain/devs.",
	"/api/chain/devs/%20",
	"/api/chain/DEVS;X",
	"/devs;x",
	"/devs.",
}

func TestChainDevsUnprivilegedGetsEmptyArrayWithoutChainCall(t *testing.T) {
	stub := &devsStub{body: devsTestBody}
	ts := infoTestServer(t, stub, devsTestToken)
	for _, p := range unprivilegedDevsPaths {
		before := stub.calls.Load()
		resp, body := doDevs(t, ts, http.MethodGet, p, nil)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET %s: status = %d, want 200: %s", p, resp.StatusCode, body)
		}
		if body != "[]\n" {
			t.Fatalf("GET %s: body = %q, want %q", p, body, "[]\n")
		}
		if ct := resp.Header.Get("Content-Type"); ct != "application/json" {
			t.Fatalf("GET %s: Content-Type = %q, want application/json", p, ct)
		}
		assertDevsNoPeerData(t, "GET "+p, body)
		if d := stub.calls.Load() - before; d != 0 {
			t.Fatalf("GET %s: chain was called %d time(s); unprivileged /devs must make no upstream call", p, d)
		}
	}
}

func TestChainDevsUnprivilegedHeadHasNoBodyAndNoChainCall(t *testing.T) {
	stub := &devsStub{body: devsTestBody}
	ts := infoTestServer(t, stub, devsTestToken)
	for _, p := range []string{"/api/chain/devs", "/api/chain/DEVS/", "/chain/devs", "/api/chain/devs;x", "/api/chain/devs."} {
		before := stub.calls.Load()
		resp, body := doDevs(t, ts, http.MethodHead, p, nil)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("HEAD %s: status = %d, want 200", p, resp.StatusCode)
		}
		if body != "" {
			t.Fatalf("HEAD %s: body = %q, want empty", p, body)
		}
		if d := stub.calls.Load() - before; d != 0 {
			t.Fatalf("HEAD %s: chain was called %d time(s)", p, d)
		}
	}
}

func TestChainDevsUnprivilegedOptionsHasNoPeerDataAndNoChainCall(t *testing.T) {
	stub := &devsStub{body: devsTestBody}
	ts := infoTestServer(t, stub, devsTestToken)
	for _, p := range []string{"/devs", "/api/chain/devs"} {
		before := stub.calls.Load()
		resp, body := doDevs(t, ts, http.MethodOptions, p, nil)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("OPTIONS %s: status = %d, want 200", p, resp.StatusCode)
		}
		assertDevsNoPeerData(t, "OPTIONS "+p, body)
		if d := stub.calls.Load() - before; d != 0 {
			t.Fatalf("OPTIONS %s: chain was called %d time(s)", p, d)
		}
	}
}

// The WebGUI's BlockchainContext fetches /devs on every page load and expects an array.
func TestChainDevsUnprivilegedParsesAsEmptyArray(t *testing.T) {
	ts := infoTestServer(t, &devsStub{body: devsTestBody}, devsTestToken)
	_, body := doDevs(t, ts, http.MethodGet, "/devs", nil)
	var got []interface{}
	if err := json.Unmarshal([]byte(body), &got); err != nil {
		t.Fatalf("unprivileged /devs is not a JSON array: %v (%q)", err, body)
	}
	if len(got) != 0 {
		t.Fatalf("unprivileged /devs has %d entries, want 0", len(got))
	}
}

func TestChainDevsPrivilegedProxiedUnchanged(t *testing.T) {
	stub := &devsStub{body: devsTestBody}
	ts := infoTestServer(t, stub, devsTestToken)
	want := devsTestBody

	// Internal token, on both spellings.
	for _, p := range []string{"/devs", "/api/chain/devs"} {
		before := stub.calls.Load()
		resp, body := doDevs(t, ts, http.MethodGet, p, map[string]string{"X-KNIRV-Internal-Token": devsTestToken})
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("internal token GET %s: status = %d, want 200", p, resp.StatusCode)
		}
		if body != want {
			t.Fatalf("internal token GET %s: body = %q, want unchanged %q", p, body, want)
		}
		if d := stub.calls.Load() - before; d != 1 {
			t.Fatalf("internal token GET %s: chain calls = %d, want 1", p, d)
		}
	}

	// Admin JWT.
	secret := randomHex(t)
	t.Setenv("KNIRV_JWT_SECRET", secret)
	claims := jwt.MapClaims{"role": "admin", "sub": "test-admin", "exp": time.Now().Add(time.Hour).Unix()}
	bearer := "Bearer " + signAdminToken(t, jwt.SigningMethodHS256, secret, claims)
	for _, p := range []string{"/devs", "/api/chain/devs"} {
		resp, body := doDevs(t, ts, http.MethodGet, p, map[string]string{"Authorization": bearer})
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("admin JWT GET %s: status = %d, want 200", p, resp.StatusCode)
		}
		if body != want {
			t.Fatalf("admin JWT GET %s: body = %q, want unchanged %q", p, body, want)
		}
	}
}

func TestChainDevsBadCredentialsGetEmptyArray(t *testing.T) {
	stub := &devsStub{body: devsTestBody}
	ts := infoTestServer(t, stub, devsTestToken)
	cases := map[string]struct {
		path    string
		headers map[string]string
	}{
		"wrong token":        {"/devs", map[string]string{"X-KNIRV-Internal-Token": "not-the-token"}},
		"truncated token":    {"/devs", map[string]string{"X-KNIRV-Internal-Token": devsTestToken[:len(devsTestToken)-1]}},
		"token plus suffix":  {"/devs", map[string]string{"X-KNIRV-Internal-Token": devsTestToken + "x"}},
		"empty token":        {"/devs", map[string]string{"X-KNIRV-Internal-Token": ""}},
		"token in query":     {"/devs?X-KNIRV-Internal-Token=" + devsTestToken, nil},
		"token in query alt": {"/api/chain/devs?token=" + devsTestToken, nil},
		"garbage bearer":     {"/api/chain/devs", map[string]string{"Authorization": "Bearer not.a.jwt"}},
		"no credentials":     {"/api/chain/devs", nil},
	}
	for name, tc := range cases {
		before := stub.calls.Load()
		resp, body := doDevs(t, ts, http.MethodGet, tc.path, tc.headers)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("%s: status = %d, want 200", name, resp.StatusCode)
		}
		if body != "[]\n" {
			t.Fatalf("%s: body = %q, want []", name, body)
		}
		assertDevsNoPeerData(t, name, body)
		if d := stub.calls.Load() - before; d != 0 {
			t.Fatalf("%s: chain was called %d time(s)", name, d)
		}
	}
}

// Methods other than GET/HEAD/OPTIONS on /api/chain/devs keep their existing
// passthrough: the gate does not change them.
func TestChainDevsOtherMethodsNotGated(t *testing.T) {
	stub := &devsStub{body: devsTestBody}
	ts := infoTestServer(t, stub, devsTestToken)
	before := stub.calls.Load()
	resp, _ := doDevs(t, ts, http.MethodPost, "/api/chain/devs", nil)
	if resp.StatusCode == http.StatusOK && stub.calls.Load() == before {
		t.Fatalf("POST /api/chain/devs was answered by the gate, want the existing passthrough")
	}
}
