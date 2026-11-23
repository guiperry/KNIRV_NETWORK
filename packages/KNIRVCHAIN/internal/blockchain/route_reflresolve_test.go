package blockchain

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"KNIRVCHAIN/internal/netguard"
)

// reflDialRecorder records every lookup and every TCP dial made through the
// package seams while a test runs. Dials to loopback go to the real dialer so
// httptest peers work; every other dial is refused by the stub, so no test
// reaches a real public or link-local address.
type reflDialRecorder struct {
	mu      sync.Mutex
	dials   []string
	lookups int
}

func (r *reflDialRecorder) dialedAddrs() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.dials...)
}

func (r *reflDialRecorder) lookupCount() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.lookups
}

// installReflResolveStubs swaps the resolver and dialer seams for the duration
// of one test. resolve maps a host name to the IP strings it resolves to.
func installReflResolveStubs(t *testing.T, resolve map[string][]string) *reflDialRecorder {
	t.Helper()
	rec := &reflDialRecorder{}
	origDial := realReflectionDial
	lookup := func(ctx context.Context, host string) ([]net.IPAddr, error) {
		rec.mu.Lock()
		rec.lookups++
		rec.mu.Unlock()
		ips, ok := resolve[host]
		if !ok {
			return nil, fmt.Errorf("stub resolver: no record for %q", host)
		}
		out := make([]net.IPAddr, 0, len(ips))
		for _, s := range ips {
			out = append(out, net.IPAddr{IP: net.ParseIP(s)})
		}
		return out, nil
	}
	dial := func(ctx context.Context, network, addr string) (net.Conn, error) {
		rec.mu.Lock()
		rec.dials = append(rec.dials, addr)
		rec.mu.Unlock()
		host, _, _ := net.SplitHostPort(addr)
		if ip := net.ParseIP(host); ip != nil && ip.IsLoopback() {
			return origDial(ctx, network, addr)
		}
		return nil, errors.New("stub dialer: non-loopback dial refused by test")
	}
	netguard.SetTestHooks(t, lookup, dial)
	return rec
}

func TestReflResolve_NameToMetadataRefused(t *testing.T) {
	rec := installReflResolveStubs(t, map[string][]string{"meta.test": {"169.254.169.254"}})
	_, err := netguard.SafeReflectionDialContext(context.Background(), "tcp", "meta.test:80")
	if err == nil {
		t.Fatal("dial to a name resolving to 169.254.169.254 must be refused")
	}
	if len(rec.dialedAddrs()) != 0 {
		t.Fatalf("no TCP dial may happen for a refused name, got %v", rec.dialedAddrs())
	}
	if strings.Contains(err.Error(), "169.254") {
		t.Errorf("error text leaks the resolved address: %v", err)
	}
}

func TestReflResolve_IPv4MappedMetadataRefused(t *testing.T) {
	rec := installReflResolveStubs(t, map[string][]string{"mapped.test": {"::ffff:169.254.169.254"}})
	if _, err := netguard.SafeReflectionDialContext(context.Background(), "tcp", "mapped.test:80"); err == nil {
		t.Fatal("::ffff:169.254.169.254 must be refused")
	}
	if len(rec.dialedAddrs()) != 0 {
		t.Fatalf("no dial expected, got %v", rec.dialedAddrs())
	}
}

func TestReflResolve_IPv6LinkLocalRefused(t *testing.T) {
	rec := installReflResolveStubs(t, map[string][]string{"v6ll.test": {"fe80::1"}})
	if _, err := netguard.SafeReflectionDialContext(context.Background(), "tcp", "v6ll.test:80"); err == nil {
		t.Fatal("fe80::1 must be refused")
	}
	if len(rec.dialedAddrs()) != 0 {
		t.Fatalf("no dial expected, got %v", rec.dialedAddrs())
	}
}

func TestReflResolve_UnspecifiedAndMulticastRefused(t *testing.T) {
	rec := installReflResolveStubs(t, map[string][]string{
		"zero.test": {"0.0.0.0"},
		"mc.test":   {"224.0.0.1"},
		"mc6.test":  {"ff02::1"},
	})
	for _, h := range []string{"zero.test", "mc.test", "mc6.test"} {
		if _, err := netguard.SafeReflectionDialContext(context.Background(), "tcp", h+":80"); err == nil {
			t.Errorf("%s must be refused", h)
		}
	}
	if len(rec.dialedAddrs()) != 0 {
		t.Fatalf("no dial expected, got %v", rec.dialedAddrs())
	}
}

// Loopback stays allowed, matching checkReflectionHost, which allows loopback
// literals (the self-check and local testnet peers depend on it).
func TestReflResolve_LoopbackNameAllowed(t *testing.T) {
	rec := installReflResolveStubs(t, map[string][]string{"loop.test": {"::1"}})
	_, _ = netguard.SafeReflectionDialContext(context.Background(), "tcp", "loop.test:80")
	got := rec.dialedAddrs()
	if len(got) != 1 || got[0] != "[::1]:80" {
		t.Fatalf("loopback name must dial the checked literal [::1]:80, got %v", got)
	}
}

func TestReflResolve_PublicNameAllowedAndDialsIPLiteral(t *testing.T) {
	rec := installReflResolveStubs(t, map[string][]string{"pub.test": {"8.8.8.8"}})
	_, _ = netguard.SafeReflectionDialContext(context.Background(), "tcp", "pub.test:80")
	got := rec.dialedAddrs()
	if len(got) != 1 || got[0] != "8.8.8.8:80" {
		t.Fatalf("public name must dial the checked IP literal 8.8.8.8:80, got %v (dialing the name would be the SSRF-adjacent bug)", got)
	}
}

// One bad record among good ones refuses the whole host, and nothing is dialled.
func TestReflResolve_OneOfManyBadRefused(t *testing.T) {
	rec := installReflResolveStubs(t, map[string][]string{
		"mixed.test": {"8.8.8.8", "169.254.169.254"},
	})
	if _, err := netguard.SafeReflectionDialContext(context.Background(), "tcp", "mixed.test:80"); err == nil {
		t.Fatal("a host with one link-local record among public ones must be refused")
	}
	if len(rec.dialedAddrs()) != 0 {
		t.Fatalf("no dial expected when any record is bad, got %v", rec.dialedAddrs())
	}
}

// Rebinding: the first lookup answers with a public address, a later lookup
// with the metadata address. The dial must use the first checked address and
// must never resolve the name a second time.
func TestReflResolve_RebindingCannotChangeDestination(t *testing.T) {
	rec := installReflResolveStubs(t, nil)
	var calls int
	var mu sync.Mutex
	netguard.SetTestHooks(t, func(ctx context.Context, host string) ([]net.IPAddr, error) {
		rec.mu.Lock()
		rec.lookups++
		rec.mu.Unlock()
		mu.Lock()
		defer mu.Unlock()
		calls++
		if calls == 1 {
			return []net.IPAddr{{IP: net.ParseIP("8.8.8.8")}}, nil
		}
		return []net.IPAddr{{IP: net.ParseIP("169.254.169.254")}}, nil
	}, nil)

	if _, err := netguard.SafeReflectionDialContext(context.Background(), "tcp", "rebind.test:80"); err != nil {
		// The stub dialer refuses non-loopback dials, so err is expected here;
		// the address recorded is what matters.
		_ = err
	}
	got := rec.dialedAddrs()
	if len(got) != 1 || got[0] != "8.8.8.8:80" {
		t.Fatalf("dial must use the checked address 8.8.8.8:80, got %v", got)
	}
	if rec.lookupCount() != 1 {
		t.Fatalf("name must be resolved once per dial, got %d lookups", rec.lookupCount())
	}

	// A later dial whose only lookup answers with the metadata address is refused.
	if _, err := netguard.SafeReflectionDialContext(context.Background(), "tcp", "rebind.test:80"); err == nil {
		t.Fatal("second dial resolving to 169.254.169.254 must be refused")
	}
	if len(rec.dialedAddrs()) != 1 {
		t.Fatalf("refused dial must not reach the dialer, got %v", rec.dialedAddrs())
	}
}

func TestReflResolve_LiteralMetadataIPRefusedWithoutLookup(t *testing.T) {
	rec := installReflResolveStubs(t, nil)
	if _, err := netguard.SafeReflectionDialContext(context.Background(), "tcp", "169.254.169.254:80"); err == nil {
		t.Fatal("literal metadata address must be refused")
	}
	if rec.lookupCount() != 0 || len(rec.dialedAddrs()) != 0 {
		t.Fatalf("literal IP must skip lookup and dial; lookups=%d dials=%v", rec.lookupCount(), rec.dialedAddrs())
	}
}

// A redirect to another host is refused by the client, so the redirect target
// is never dialled.
func TestReflResolve_RedirectToOtherHostRefused(t *testing.T) {
	rec := installReflResolveStubs(t, map[string][]string{"other.test": {"8.8.8.8"}})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "http://other.test:80/blockchain", http.StatusFound)
	}))
	defer srv.Close()

	client := netguard.NewReflectionHTTPClient(5 * time.Second)
	resp, err := client.Get(srv.URL + "/blockchain")
	if resp != nil {
		resp.Body.Close()
	}
	if err == nil {
		t.Fatal("redirect to a different host must be refused")
	}
	for _, a := range rec.dialedAddrs() {
		if strings.HasPrefix(a, "8.8.8.8") {
			t.Fatalf("redirect target was dialled: %v", rec.dialedAddrs())
		}
	}
}

func TestReflResolve_RedirectSameHostFollowed(t *testing.T) {
	installReflResolveStubs(t, nil)
	mux := http.NewServeMux()
	mux.HandleFunc("/a", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/b", http.StatusFound)
	})
	mux.HandleFunc("/b", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	client := netguard.NewReflectionHTTPClient(5 * time.Second)
	resp, err := client.Get(srv.URL + "/a")
	if err != nil {
		t.Fatalf("same-host redirect must be followed: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
}

// BroadcastBlock uses the safe client: a peer name that resolves to the
// metadata address is never dialled.
func TestReflResolve_BroadcastBlockRefusesMetadataPeer(t *testing.T) {
	rec := installReflResolveStubs(t, map[string][]string{"meta.test": {"169.254.169.254"}})
	bc := &BlockchainStruct{Reflections: map[string]bool{"http://meta.test:80": true}}
	bc.BroadcastBlock(&Block{BlockNumber: 1})
	if len(rec.dialedAddrs()) != 0 {
		t.Fatalf("broadcast must not dial the metadata address, got %v", rec.dialedAddrs())
	}
}

func TestReflResolve_BroadcastTransactionRefusesMetadataPeer(t *testing.T) {
	rec := installReflResolveStubs(t, map[string][]string{"meta.test": {"169.254.169.254"}})
	bc := &BlockchainStruct{Reflections: map[string]bool{"http://meta.test:80": true}}
	bc.BroadcastTransaction(&Transaction{TransactionHash: "0xreflresolve"})
	if len(rec.dialedAddrs()) != 0 {
		t.Fatalf("broadcast must not dial the metadata address, got %v", rec.dialedAddrs())
	}
}

// DialAndUpdateReflections marks a metadata-resolving peer inactive and keeps a
// reachable loopback peer active.
func TestReflResolve_DialAndUpdateMarksRefusedPeerInactive(t *testing.T) {
	rec := installReflResolveStubs(t, map[string][]string{"meta.test": {"169.254.169.254"}})
	peer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{}`))
	}))
	defer peer.Close()

	bc := &BlockchainStruct{Reflections: map[string]bool{
		"http://meta.test:80": true,
		peer.URL:              true,
	}}
	bc.DialAndUpdateReflections()

	snap := bc.reflectionsSnapshot()
	if snap["http://meta.test:80"] {
		t.Error("metadata-resolving peer must be marked inactive")
	}
	if !snap[peer.URL] {
		t.Error("reachable loopback peer must stay active")
	}
	for _, a := range rec.dialedAddrs() {
		if strings.HasPrefix(a, "169.254.") {
			t.Fatalf("metadata address was dialled: %v", rec.dialedAddrs())
		}
	}
}

// TestSafeTransportNoProxyAndCustomDial checks the transport itself and then
// makes a real request through it. The name peer.test resolves to loopback, so
// the request reaches the httptest server, and the seam must record the dial to
// the checked IP literal. A transport that skipped the safe DialContext would
// not touch the seam, and a transport with a proxy would not pass the Proxy nil
// check.
func TestSafeTransportNoProxyAndCustomDial(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()
	_, port, err := net.SplitHostPort(srv.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}

	rec := installReflResolveStubs(t, map[string][]string{"peer.test": {"127.0.0.1"}})

	c := netguard.NewReflectionHTTPClient(5 * time.Second)
	tr, ok := c.Transport.(*http.Transport)
	if !ok {
		t.Fatalf("transport type %T, want *http.Transport", c.Transport)
	}
	if tr.Proxy != nil {
		t.Fatal("Proxy must be nil: a proxy would resolve the name outside the dial check")
	}
	if tr.DialContext == nil {
		t.Fatal("DialContext must be the safe dialer")
	}
	if c.CheckRedirect == nil {
		t.Fatal("CheckRedirect must be set")
	}

	resp, err := c.Get("http://peer.test:" + port + "/")
	if err != nil {
		t.Fatalf("request through safe transport failed: %v", err)
	}
	resp.Body.Close()

	want := "127.0.0.1:" + port
	dials := rec.dialedAddrs()
	if len(dials) != 1 || dials[0] != want {
		t.Fatalf("dials = %v, want exactly [%s] (checked IP, via the safe dialer seam)", dials, want)
	}
}

// TestRedirectRules covers netguard.CheckReflectionRedirect directly: non-http(s)
// schemes are refused even to the same host, a different port counts as a
// different host, the chain stops after three redirects, and the third hop to
// the same host is allowed.
func TestRedirectRules(t *testing.T) {
	u := func(s string) *http.Request {
		x, err := url.Parse(s)
		if err != nil {
			t.Fatal(err)
		}
		return &http.Request{URL: x}
	}
	if err := netguard.CheckReflectionRedirect(u("ftp://10.0.0.1/x"), []*http.Request{u("http://10.0.0.1/")}); err == nil {
		t.Error("redirect to a non-http scheme must be refused")
	}
	if err := netguard.CheckReflectionRedirect(u("http://10.0.0.1:81/x"), []*http.Request{u("http://10.0.0.1:80/")}); err == nil {
		t.Error("redirect to the same host on a different port must be refused")
	}
	three := []*http.Request{u("http://a/"), u("http://a/"), u("http://a/")}
	if err := netguard.CheckReflectionRedirect(u("http://a/x"), three); err == nil {
		t.Error("a fourth hop must be refused (cap is 3)")
	}
	if err := netguard.CheckReflectionRedirect(u("http://a/x"), three[:2]); err != nil {
		t.Errorf("a third hop to the same host must be allowed: %v", err)
	}
}

// closeCountingConn counts Close calls on a dialled connection. The count is
// what shows whether a reflection response body was closed before the next peer
// was dialled.
type closeCountingConn struct {
	net.Conn
	once    sync.Once
	onClose func()
}

func (c *closeCountingConn) Close() error {
	c.once.Do(c.onClose)
	return c.Conn.Close()
}

// TestDialAndUpdateReflections_ClosesBodyEachIteration dials several peers in
// one DialAndUpdateReflections call. Before each dial the test waits briefly
// for the earlier connections to close and records how many have closed. With a
// deferred body close, no earlier connection closes until the loop ends, so the
// count stays at zero and the test fails.
func TestDialAndUpdateReflections_ClosesBodyEachIteration(t *testing.T) {
	installReflResolveStubs(t, nil)

	var mu sync.Mutex
	closed := 0
	var closedAtDial []int
	inner := realReflectionDial
	netguard.SetTestHooks(t, nil, func(ctx context.Context, network, addr string) (net.Conn, error) {
		deadline := time.Now().Add(2 * time.Second)
		for {
			mu.Lock()
			n := closed
			mu.Unlock()
			if n >= len(closedAtDial) || time.Now().After(deadline) {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		mu.Lock()
		closedAtDial = append(closedAtDial, closed)
		mu.Unlock()
		conn, err := inner(ctx, network, addr)
		if err != nil {
			return nil, err
		}
		return &closeCountingConn{Conn: conn, onClose: func() {
			mu.Lock()
			closed++
			mu.Unlock()
		}}, nil
	})

	const peers = 6
	reflections := make(map[string]bool, peers)
	// The body is "{}" followed by 64 KiB of whitespace. The decoder reads only
	// the first value, so the transport does not see EOF and the connection
	// stays open until the body is closed. A small body would hit EOF on its own
	// and hide a missing close.
	padded := `{}` + strings.Repeat(" ", 64<<10)
	for i := 0; i < peers; i++ {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(padded))
		}))
		defer srv.Close()
		reflections[srv.URL] = true
	}

	bc := &BlockchainStruct{Reflections: reflections}
	bc.DialAndUpdateReflections()

	mu.Lock()
	defer mu.Unlock()
	if len(closedAtDial) != peers {
		t.Fatalf("dialled %d peers, want %d", len(closedAtDial), peers)
	}
	for i, c := range closedAtDial {
		if c < i {
			t.Errorf("peer %d dialled with only %d earlier connections closed; response bodies are not closed per iteration", i, c)
		}
	}
	snap := bc.reflectionsSnapshot()
	for u := range reflections {
		if !snap[u] {
			t.Errorf("reachable peer %s marked inactive", u)
		}
	}
}

// TestReflResolve_BodyClosedOnErrorPaths: non-200 and undecodable bodies must
// also be closed before the next peer is dialled.
func TestReflResolve_BodyClosedOnErrorPaths(t *testing.T) {
	installReflResolveStubs(t, nil)
	var mu sync.Mutex
	closed := 0
	var closedAtDial []int
	inner := realReflectionDial
	netguard.SetTestHooks(t, nil, func(ctx context.Context, network, addr string) (net.Conn, error) {
		deadline := time.Now().Add(2 * time.Second)
		for {
			mu.Lock()
			n := closed
			mu.Unlock()
			if n >= len(closedAtDial) || time.Now().After(deadline) {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		mu.Lock()
		closedAtDial = append(closedAtDial, closed)
		mu.Unlock()
		conn, err := inner(ctx, network, addr)
		if err != nil {
			return nil, err
		}
		return &closeCountingConn{Conn: conn, onClose: func() {
			mu.Lock()
			closed++
			mu.Unlock()
		}}, nil
	})
	padded := `{}` + strings.Repeat(" ", 64<<10)
	bad := `not json` + strings.Repeat(" ", 64<<10)
	type peer struct {
		code int
		body string
	}
	peers := []peer{{500, padded}, {500, padded}, {200, bad}, {200, bad}}
	reflections := make(map[string]bool, len(peers))
	for _, p := range peers {
		p := p
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(p.code)
			_, _ = w.Write([]byte(p.body))
		}))
		defer srv.Close()
		reflections[srv.URL] = true
	}
	bc := &BlockchainStruct{Reflections: reflections}
	bc.DialAndUpdateReflections()
	mu.Lock()
	defer mu.Unlock()
	if len(closedAtDial) != len(peers) {
		t.Fatalf("dialled %d peers, want %d", len(closedAtDial), len(peers))
	}
	for i, c := range closedAtDial {
		if c < i {
			t.Errorf("peer %d dialled with only %d earlier connections closed (error path leaks body)", i, c)
		}
	}
}

// realReflectionDial is the production TCP dial. Tests that wrap the dial
// call it for the real connection.
func realReflectionDial(ctx context.Context, network, addr string) (net.Conn, error) {
	d := &net.Dialer{Timeout: 5 * time.Second}
	return d.DialContext(ctx, network, addr)
}

// spaceBody is a lazy reader of n JSON whitespace bytes followed by the value
// "{}". It is a valid chain document only if the reader is not capped, so a
// capped decode fails and an uncapped decode succeeds. Nothing is allocated for
// the whole body.
type spaceBody struct {
	n    int64
	tail []byte
}

func (s *spaceBody) Read(p []byte) (int, error) {
	if s.n > 0 {
		k := int64(len(p))
		if k > s.n {
			k = s.n
		}
		for i := int64(0); i < k; i++ {
			p[i] = ' '
		}
		s.n -= k
		return int(k), nil
	}
	if len(s.tail) == 0 {
		return 0, io.EOF
	}
	k := copy(p, s.tail)
	s.tail = s.tail[k:]
	return k, nil
}

// TestDecodeReflectionChainCap: a reflection's /blockchain body is capped at
// maxReflectionChainBodyBytes. An oversized body is a decode error, and a body
// under the cap decodes. The cap equals the peer block cap.
func TestDecodeReflectionChainCap(t *testing.T) {
	if maxReflectionChainBodyBytes != maxPeerBlockBodyBytes {
		t.Fatalf("reflection cap %d != peer block cap %d", maxReflectionChainBodyBytes, maxPeerBlockBodyBytes)
	}
	var small BlockchainStruct
	if err := decodeReflectionChain(strings.NewReader("{}"), &small); err != nil {
		t.Fatalf("small chain body must decode: %v", err)
	}
	var big BlockchainStruct
	oversized := &spaceBody{n: maxReflectionChainBodyBytes + 1024, tail: []byte("{}")}
	if err := decodeReflectionChain(oversized, &big); err == nil {
		t.Fatal("oversized reflection chain body decoded: the read is not capped")
	}
	// Exact cap: a valid document of exactly maxReflectionChainBodyBytes decodes.
	// One byte more fails, so the cap is pinned to the byte, not just "some size".
	var atCap BlockchainStruct
	exact := &spaceBody{n: maxReflectionChainBodyBytes - 2, tail: []byte("{}")}
	if err := decodeReflectionChain(exact, &atCap); err != nil {
		t.Fatalf("body of exactly the cap must decode: %v", err)
	}
	var overCap BlockchainStruct
	plusOne := &spaceBody{n: maxReflectionChainBodyBytes - 1, tail: []byte("{}")}
	if err := decodeReflectionChain(plusOne, &overCap); err == nil {
		t.Fatal("body of cap+1 bytes decoded: the cap is one byte too large")
	}
}
