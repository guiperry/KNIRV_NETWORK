package p2p

import (
	"crypto/rand"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/libp2p/go-libp2p/core/crypto"
	"github.com/libp2p/go-libp2p/core/peer"
)

// hardenOverLimitBytes is larger than gatewayMaxResponseBytes, so a response
// padded to this size must be rejected whatever its status or shape.
const hardenOverLimitBytes = 2 << 20

// hardenUnderLimitBytes is a padding size that keeps a body under the limit.
const hardenUnderLimitBytes = 512 << 10

type hardenRT func(*http.Request) (*http.Response, error)

func (f hardenRT) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// hardenFixedResponse returns a transport that answers every request with status and body.
func hardenFixedResponse(status int, body string) hardenRT {
	return func(r *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": {"application/json"}},
			Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
	}
}

// hardenValidPeerID returns a fresh peer ID string.
func hardenValidPeerID(t *testing.T) string {
	t.Helper()
	priv, _, err := crypto.GenerateEd25519Key(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	id, err := peer.IDFromPrivateKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	return id.String()
}

// TestGatewayPeerCountRejectsNon200Responses: a non-200 body must never be counted as peers.
func TestGatewayPeerCountRejectsNon200Responses(t *testing.T) {
	const forged = `{"peers":["forged-a","forged-b"]}`
	for _, status := range []int{http.StatusFound, http.StatusBadRequest, http.StatusInternalServerError} {
		pcm := &P2PConsensusManager{internalToken: gwTestToken}
		pcm.gatewayClient = &http.Client{Transport: hardenFixedResponse(status, forged)}
		if n := pcm.GetPeerCount(); n != 0 {
			t.Errorf("status %d: GetPeerCount = %d, want 0", status, n)
		}
	}
	// Positive control: the same body with 200 is counted.
	pcm := &P2PConsensusManager{internalToken: gwTestToken}
	pcm.gatewayClient = &http.Client{Transport: hardenFixedResponse(http.StatusOK, forged)}
	if n := pcm.GetPeerCount(); n != 2 {
		t.Errorf("status 200: GetPeerCount = %d, want 2", n)
	}
}

// TestGatewayFindResourceRejectsValidShapedRedirectBody: a 302 whose body is a valid
// []AddrInfo must not become peers.
func TestGatewayFindResourceRejectsValidShapedRedirectBody(t *testing.T) {
	body := `[{"ID":"` + hardenValidPeerID(t) + `","Addrs":[]}]`
	gc := newGatewayTestClient(t, "http://127.0.0.1:1")
	gc.httpClient = &http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		Transport:     hardenFixedResponse(http.StatusFound, body),
	}
	peers, err := gc.FindGenericResource("res-1", "agent")
	if err == nil || len(peers) != 0 {
		t.Errorf("FindGenericResource on 302 = %v, %v; want error and no peers", peers, err)
	}
}

// TestGatewayTokenPolicyDeniesUnspecified: unspecified addresses are not loopback and
// must not receive the internal token.
func TestGatewayTokenPolicyDeniesUnspecified(t *testing.T) {
	for _, u := range []string{"http://0.0.0.0:8080", "http://[::]:8080"} {
		if gatewayTokenAllowed(u) {
			t.Errorf("gatewayTokenAllowed(%q) = true, want false", u)
		}
	}
}

// TestGatewayResponseOverLimitIsRejected: a 2 MiB body is a decode error on every
// gateway reader, and no partial data comes back.
func TestGatewayResponseOverLimitIsRejected(t *testing.T) {
	pad := strings.Repeat("a", hardenOverLimitBytes)

	pcm := &P2PConsensusManager{internalToken: gwTestToken}
	pcm.gatewayClient = &http.Client{Transport: hardenFixedResponse(http.StatusOK,
		`{"peers":["x","y"],"pad":"`+pad+`"}`)}
	if n := pcm.GetPeerCount(); n != 0 {
		t.Errorf("GetPeerCount over limit = %d, want 0", n)
	}

	gc := newGatewayTestClient(t, "http://127.0.0.1:1")
	gc.httpClient = &http.Client{Transport: hardenFixedResponse(http.StatusOK,
		`{"peer_id":"forged-peer","pad":"`+pad+`"}`)}
	if got := gc.GetPeerID(); got != "" {
		t.Errorf("GetPeerID over limit = %q, want empty", got)
	}

	gc.httpClient = &http.Client{Transport: hardenFixedResponse(http.StatusOK,
		`{"addrs":["/ip4/6.6.6.6/tcp/1"],"pad":"`+pad+`"}`)}
	if got := gc.GetSelfMultiaddrs(); len(got) != 0 {
		t.Errorf("GetSelfMultiaddrs over limit = %v, want none", got)
	}

	body := `[{"ID":"` + hardenValidPeerID(t) + `","Addrs":[],"pad":"` + pad + `"}]`
	gc.httpClient = &http.Client{Transport: hardenFixedResponse(http.StatusOK, body)}
	peers, err := gc.FindGenericResource("res-1", "agent")
	if err == nil || len(peers) != 0 {
		t.Errorf("FindGenericResource over limit = %v, %v; want error and no peers", peers, err)
	}
}

// TestGatewayResponseUnderLimitIsAccepted: a body under the limit still decodes, so the
// bound is not a blanket rejection.
func TestGatewayResponseUnderLimitIsAccepted(t *testing.T) {
	pad := strings.Repeat("a", hardenUnderLimitBytes)

	pcm := &P2PConsensusManager{internalToken: gwTestToken}
	pcm.gatewayClient = &http.Client{Transport: hardenFixedResponse(http.StatusOK,
		`{"peers":["x","y"],"pad":"`+pad+`"}`)}
	if n := pcm.GetPeerCount(); n != 2 {
		t.Errorf("GetPeerCount under limit = %d, want 2", n)
	}

	gc := newGatewayTestClient(t, "http://127.0.0.1:1")
	gc.httpClient = &http.Client{Transport: hardenFixedResponse(http.StatusOK,
		`{"peer_id":"real-peer","pad":"`+pad+`"}`)}
	if got := gc.GetPeerID(); got != "real-peer" {
		t.Errorf("GetPeerID under limit = %q, want real-peer", got)
	}

	body := `[{"ID":"` + hardenValidPeerID(t) + `","Addrs":[],"pad":"` + pad + `"}]`
	gc.httpClient = &http.Client{Transport: hardenFixedResponse(http.StatusOK, body)}
	peers, err := gc.FindGenericResource("res-1", "agent")
	if err != nil || len(peers) != 1 {
		t.Errorf("FindGenericResource under limit = %v, %v; want 1 peer", peers, err)
	}
}

// hardenCountingReader yields an optional prefix, then remaining bytes of padding, and counts what was read.
type hardenCountingReader struct {
	prefix    string
	remaining int
	read      int
}

func (r *hardenCountingReader) Read(p []byte) (int, error) {
	if len(r.prefix) > 0 {
		n := copy(p, r.prefix)
		r.prefix = r.prefix[n:]
		r.read += n
		return n, nil
	}
	if r.remaining == 0 {
		return 0, io.EOF
	}
	n := len(p)
	if n > r.remaining {
		n = r.remaining
	}
	for i := 0; i < n; i++ {
		p[i] = 'a'
	}
	r.remaining -= n
	r.read += n
	return n, nil
}

// TestGatewayResponseReadIsBounded: the reader stops at the limit, so a hostile gateway
// cannot make the chain consume an unbounded stream (limit-after-decode fails this).
func TestGatewayResponseReadIsBounded(t *testing.T) {
	const total = 64 << 20
	body := &hardenCountingReader{prefix: `{"peers":["x","y"],"pad":"`, remaining: total}
	pcm := &P2PConsensusManager{internalToken: gwTestToken}
	pcm.gatewayClient = &http.Client{Transport: hardenRT(func(r *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(body), Request: r}, nil
	})}
	if n := pcm.GetPeerCount(); n != 0 {
		t.Errorf("GetPeerCount on padding = %d, want 0", n)
	}
	if body.read > gatewayMaxResponseBytes+1 {
		t.Errorf("read %d bytes from a %d byte stream, want at most %d", body.read, total, gatewayMaxResponseBytes+1)
	}
}

// TestGatewayResponseBoundaryIsExact: a body of exactly the limit is accepted and one
// byte more is rejected.
func TestGatewayResponseBoundaryIsExact(t *testing.T) {
	const prefix = `{"peers":["x","y"],"pad":"`
	const suffix = `"}`
	pad := strings.Repeat("a", gatewayMaxResponseBytes-len(prefix)-len(suffix))
	exact := prefix + pad + suffix
	if len(exact) != gatewayMaxResponseBytes {
		t.Fatalf("setup: body is %d bytes, want %d", len(exact), gatewayMaxResponseBytes)
	}
	pcm := &P2PConsensusManager{internalToken: gwTestToken}
	pcm.gatewayClient = &http.Client{Transport: hardenFixedResponse(http.StatusOK, exact)}
	if n := pcm.GetPeerCount(); n != 2 {
		t.Errorf("GetPeerCount at exactly the limit = %d, want 2", n)
	}
	pcm.gatewayClient = &http.Client{Transport: hardenFixedResponse(http.StatusOK, exact+" ")}
	if n := pcm.GetPeerCount(); n != 0 {
		t.Errorf("GetPeerCount one byte over the limit = %d, want 0", n)
	}
}

// TestGatewayResponseTrailingPaddingOverLimitRejected: complete JSON followed by more
// than the limit of whitespace is still an over-limit body and must be rejected.
func TestGatewayResponseTrailingPaddingOverLimitRejected(t *testing.T) {
	body := `{"peers":["x","y"]}` + strings.Repeat(" ", hardenOverLimitBytes)
	pcm := &P2PConsensusManager{internalToken: gwTestToken}
	pcm.gatewayClient = &http.Client{Transport: hardenFixedResponse(http.StatusOK, body)}
	if n := pcm.GetPeerCount(); n != 0 {
		t.Errorf("GetPeerCount with over-limit trailing padding = %d, want 0", n)
	}
}
