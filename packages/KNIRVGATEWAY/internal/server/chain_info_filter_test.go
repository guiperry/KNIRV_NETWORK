package server

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/KNIRV/KNIRV_NETWORK/KNIRVGATEWAY/internal/config"
	"github.com/golang-jwt/jwt/v5"
)

// Fake identifiers only. They are not real peer IDs or addresses.
const (
	infoTestPeerID = "12D3KooWInfoGateTestPeerID0000000000000000000000"
	infoTestAddr   = "/ip4/10.0.0.1/tcp/9001/p2p/" + infoTestPeerID
	// infoTestFullBody is shaped like KNIRVCHAIN's ServerInfo plus one unknown
	// field, which an allowlist must drop and a denylist would leak.
	infoTestFullBody = `{"http_port":8080,"p2p_port":4001,"chain_id":"knirv-testnet-1",` +
		`"dev_id":"` + infoTestPeerID + `","multiaddrs":["` + infoTestAddr + `"],` +
		`"version":"1.0.0","connections":3,"future_field":"leak-me"}`
)

// infoStub is the chain socket. It answers every path with status and body.
type infoStub struct {
	status int
	body   string
}

func (c *infoStub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	st := c.status
	if st == 0 {
		st = http.StatusOK
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(st)
	_, _ = io.WriteString(w, c.body)
}

type infoResp struct {
	code int
	body string
}

func infoTestServer(t *testing.T, stub http.Handler, token string) *httptest.Server {
	t.Helper()
	sock := startUnixUpstream(t, stub)
	s := testServer(&config.Config{ChainSocketPath: sock, Port: 8888, InternalAuthToken: token})
	ts := httptest.NewServer(s.router)
	t.Cleanup(ts.Close)
	return ts
}

// doInfo sends the request and follows redirects (GET and HEAD), so /chain/info
// is checked at its final target.
func doInfo(t *testing.T, ts *httptest.Server, method, path string, headers map[string]string) infoResp {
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
	return infoResp{code: resp.StatusCode, body: string(b)}
}

// assertInfoNoPeerData fails if the body carries any topology field or value.
func assertInfoNoPeerData(t *testing.T, label string, r infoResp) {
	t.Helper()
	for _, leak := range []string{"dev_id", "multiaddrs", "connections", "future_field", "12D3KooW", "/ip4/", "leak-me"} {
		if strings.Contains(r.body, leak) {
			t.Fatalf("%s: body leaks %q: %s", label, leak, r.body)
		}
	}
}

func decodeInfo(t *testing.T, body string) map[string]interface{} {
	t.Helper()
	var m map[string]interface{}
	if err := json.Unmarshal([]byte(body), &m); err != nil {
		t.Fatalf("decode body %q: %v", body, err)
	}
	return m
}

const infoTestToken = "info-test-internal-token-0002"

func TestChainInfoUnprivilegedRedacted(t *testing.T) {
	ts := infoTestServer(t, &infoStub{body: infoTestFullBody}, infoTestToken)
	r := doInfo(t, ts, http.MethodGet, "/api/chain/info", nil)
	if r.code != http.StatusOK {
		t.Fatalf("status = %d, want 200: %s", r.code, r.body)
	}
	assertInfoNoPeerData(t, "unprivileged", r)
	got := decodeInfo(t, r.body)
	want := map[string]interface{}{
		"http_port": float64(8080),
		"p2p_port":  float64(4001),
		"chain_id":  "knirv-testnet-1",
		"version":   "1.0.0",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("unprivileged body = %v, want exactly %v", got, want)
	}
}

func TestChainInfoPrivilegedUnchanged(t *testing.T) {
	ts := infoTestServer(t, &infoStub{body: infoTestFullBody}, infoTestToken)
	want := decodeInfo(t, infoTestFullBody)

	// Internal token.
	r := doInfo(t, ts, http.MethodGet, "/api/chain/info", map[string]string{"X-KNIRV-Internal-Token": infoTestToken})
	if r.code != http.StatusOK {
		t.Fatalf("internal token status = %d, want 200", r.code)
	}
	if got := decodeInfo(t, r.body); !reflect.DeepEqual(got, want) {
		t.Fatalf("internal token body = %v, want unchanged %v", got, want)
	}

	// Admin JWT.
	secret := randomHex(t)
	t.Setenv("KNIRV_JWT_SECRET", secret)
	claims := jwt.MapClaims{"role": "admin", "sub": "test-admin", "exp": time.Now().Add(time.Hour).Unix()}
	bearer := "Bearer " + signAdminToken(t, jwt.SigningMethodHS256, secret, claims)
	r = doInfo(t, ts, http.MethodGet, "/api/chain/info", map[string]string{"Authorization": bearer})
	if r.code != http.StatusOK {
		t.Fatalf("admin JWT status = %d, want 200", r.code)
	}
	if got := decodeInfo(t, r.body); !reflect.DeepEqual(got, want) {
		t.Fatalf("admin JWT body = %v, want unchanged %v", got, want)
	}
}

func TestChainInfoBadCredentialsRedacted(t *testing.T) {
	ts := infoTestServer(t, &infoStub{body: infoTestFullBody}, infoTestToken)
	cases := map[string]struct {
		path    string
		headers map[string]string
	}{
		"wrong token":        {"/api/chain/info", map[string]string{"X-KNIRV-Internal-Token": "not-the-token"}},
		"truncated token":    {"/api/chain/info", map[string]string{"X-KNIRV-Internal-Token": infoTestToken[:len(infoTestToken)-1]}},
		"token plus suffix":  {"/api/chain/info", map[string]string{"X-KNIRV-Internal-Token": infoTestToken + "x"}},
		"empty token":        {"/api/chain/info", map[string]string{"X-KNIRV-Internal-Token": ""}},
		"token in query":     {"/api/chain/info?X-KNIRV-Internal-Token=" + infoTestToken, nil},
		"token in query alt": {"/api/chain/info?token=" + infoTestToken, nil},
		"garbage bearer":     {"/api/chain/info", map[string]string{"Authorization": "Bearer not.a.jwt"}},
	}
	for name, tc := range cases {
		r := doInfo(t, ts, http.MethodGet, tc.path, tc.headers)
		if r.code != http.StatusOK {
			t.Fatalf("%s: status = %d, want 200", name, r.code)
		}
		assertInfoNoPeerData(t, name, r)
	}
}

func TestChainInfoAliasesRedacted(t *testing.T) {
	ts := infoTestServer(t, &infoStub{body: infoTestFullBody}, infoTestToken)
	paths := []string{
		"/api/chain/info",
		"/api/chain/info/",
		"/api/chain/INFO",
		"/api/chain//info",
		"/api/chain/./info",
		"/api/chain/x/../info",
		"/api/chain/info%2F",
		"/chain/info",
	}
	for _, p := range paths {
		r := doInfo(t, ts, http.MethodGet, p, nil)
		if r.code != http.StatusOK {
			t.Fatalf("GET %s: status = %d, want 200", p, r.code)
		}
		assertInfoNoPeerData(t, "GET "+p, r)
	}
	// HEAD must not expose the body either.
	r := doInfo(t, ts, http.MethodHead, "/api/chain/info", nil)
	if strings.Contains(r.body, "12D3KooW") {
		t.Fatalf("HEAD leaked peer ID")
	}
}

func TestChainInfoUpstreamFailuresDoNotLeak(t *testing.T) {
	big := strings.Repeat("a", maxChainInfoBody+1)
	cases := []struct {
		name     string
		stub     infoStub
		wantCode int
		wantBody string // exact body when non-empty
	}{
		{"upstream 500 plain text passes", infoStub{status: 500, body: "boom"}, 500, "boom"},
		{"upstream 500 with peer data is replaced", infoStub{status: 500, body: `{"dev_id":"` + infoTestPeerID + `"}`}, 502, ""},
		{"upstream 200 non-JSON is replaced", infoStub{body: "not json " + infoTestPeerID}, 502, ""},
		{"upstream 200 JSON array is replaced", infoStub{body: `["` + infoTestAddr + `"]`}, 502, ""},
		{"upstream 200 null is replaced", infoStub{body: "null"}, 502, ""},
		{"upstream 200 oversize is replaced", infoStub{body: `{"dev_id":"` + big + `"}`}, 502, ""},
	}
	for _, tc := range cases {
		stub := tc.stub
		ts := infoTestServer(t, &stub, infoTestToken)
		r := doInfo(t, ts, http.MethodGet, "/api/chain/info", nil)
		if r.code != tc.wantCode {
			t.Fatalf("%s: status = %d, want %d (body %q)", tc.name, r.code, tc.wantCode, r.body)
		}
		if tc.wantBody != "" && r.body != tc.wantBody {
			t.Fatalf("%s: body = %q, want %q", tc.name, r.body, tc.wantBody)
		}
		if strings.Contains(r.body, "12D3KooW") || strings.Contains(r.body, "/ip4/") || strings.Contains(r.body, "dev_id") {
			t.Fatalf("%s: body leaks peer data: %q", tc.name, r.body)
		}
	}
}

// TestRedactChainInfoJSONAllowlist covers the pure filter: unknown and peer keys
// are dropped, allowlisted keys survive, and non-object JSON is rejected.
func TestRedactChainInfoJSONAllowlist(t *testing.T) {
	out, err := redactChainInfoJSON([]byte(infoTestFullBody))
	if err != nil {
		t.Fatalf("redact: %v", err)
	}
	got := decodeInfo(t, string(out))
	for _, k := range []string{"dev_id", "multiaddrs", "connections", "future_field"} {
		if _, ok := got[k]; ok {
			t.Fatalf("key %q survived the allowlist: %v", k, got)
		}
	}
	for _, k := range []string{"http_port", "p2p_port", "chain_id", "version"} {
		if _, ok := got[k]; !ok {
			t.Fatalf("allowlisted key %q missing: %v", k, got)
		}
	}
	for _, bad := range []string{"", "null", "[]", "42", `"s"`} {
		if _, err := redactChainInfoJSON([]byte(bad)); err == nil {
			t.Fatalf("redactChainInfoJSON(%q) accepted a non-object", bad)
		}
	}
}

// TestRedactChainInfoJSONNestedValuesDropped: an allowlisted key whose value is
// an object, array or null is dropped; a scalar value is kept.
func TestRedactChainInfoJSONNestedValuesDropped(t *testing.T) {
	cases := map[string]string{
		"object under chain_id":  `{"chain_id":{"dev_id":"` + infoTestPeerID + `"}}`,
		"array under version":    `{"version":["` + infoTestAddr + `"]}`,
		"null under http_port":   `{"http_port":null}`,
		"nested object p2p_port": `{"p2p_port":{"port":4001}}`,
	}
	for name, body := range cases {
		out, err := redactChainInfoJSON([]byte(body))
		if err != nil {
			t.Fatalf("%s: redact: %v", name, err)
		}
		if strings.Contains(string(out), "12D3KooW") || strings.Contains(string(out), "/ip4/") || strings.Contains(string(out), "dev_id") {
			t.Fatalf("%s: nested peer data survived: %s", name, out)
		}
		if got := decodeInfo(t, string(out)); len(got) != 0 {
			t.Fatalf("%s: expected the key dropped, got %v", name, got)
		}
	}
	out, err := redactChainInfoJSON([]byte(`{"chain_id":"knirv-testnet-1","http_port":8080,"p2p_port":true,"version":-1.5}`))
	if err != nil {
		t.Fatalf("scalars: %v", err)
	}
	if got := decodeInfo(t, string(out)); len(got) != 4 {
		t.Fatalf("scalar values should all survive, got %v", got)
	}
}

// TestChainInfoNestedValueEndToEnd: the nested value never reaches an
// unprivileged caller over the router.
func TestChainInfoNestedValueEndToEnd(t *testing.T) {
	body := `{"chain_id":{"dev_id":"` + infoTestPeerID + `"},"version":"1.0.0"}`
	ts := infoTestServer(t, &infoStub{body: body}, infoTestToken)
	r := doInfo(t, ts, http.MethodGet, "/api/chain/info", nil)
	if r.code != http.StatusOK {
		t.Fatalf("status = %d, want 200: %s", r.code, r.body)
	}
	assertInfoNoPeerData(t, "nested value", r)
	if got := decodeInfo(t, r.body); !reflect.DeepEqual(got, map[string]interface{}{"version": "1.0.0"}) {
		t.Fatalf("body = %v, want only version", got)
	}
}

// TestChainInfoEncodedErrorBodyReplaced: a non-2xx body with a Content-Encoding
// header is replaced even when the marker scan sees no peer data (compressed
// bytes hide it). A plain non-2xx body still passes through.
func TestChainInfoEncodedErrorBodyReplaced(t *testing.T) {
	gz := &encodedStub{status: http.StatusInternalServerError, enc: "gzip", body: "\x1f\x8b\x08\x00opaque" + infoTestPeerID}
	ts := infoTestServer(t, gz, infoTestToken)
	r := doInfo(t, ts, http.MethodGet, "/api/chain/info", nil)
	if r.code != http.StatusBadGateway {
		t.Fatalf("encoded non-2xx: status = %d, want 502", r.code)
	}
	if r.body != `{"error":"chain info unavailable"}`+"\n" {
		t.Fatalf("encoded non-2xx: body = %q, want generic", r.body)
	}
	assertInfoNoPeerData(t, "encoded non-2xx", r)

	plain := &infoStub{status: http.StatusInternalServerError, body: "boom"}
	ts2 := infoTestServer(t, plain, infoTestToken)
	r = doInfo(t, ts2, http.MethodGet, "/api/chain/info", nil)
	if r.code != http.StatusInternalServerError || r.body != "boom" {
		t.Fatalf("plain non-2xx: got %d %q, want 500 boom", r.code, r.body)
	}
}

// encodedStub answers with a Content-Encoding header and a fixed body.
type encodedStub struct {
	status int
	enc    string
	body   string
}

func (c *encodedStub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Encoding", c.enc)
	w.WriteHeader(c.status)
	_, _ = io.WriteString(w, c.body)
}
