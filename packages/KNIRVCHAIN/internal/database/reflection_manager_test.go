package database

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"KNIRVCHAIN/internal/netguard"
)

// guardRefusal is the text netguard puts in a refused dial's error.
const guardRefusal = "address not allowed"

// dialLog records every dial that reaches the guard's TCP seam. When
// realLoopback is set, loopback dials go to the real dialer so an httptest peer
// works; otherwise every dial is refused by a stub, so no test touches the network.
type dialLog struct {
	mu    sync.Mutex
	addrs []string
}

func (d *dialLog) list() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]string(nil), d.addrs...)
}

// installGuardSeams swaps the netguard resolver and dialer for one test. resolve
// maps a host name to the IP strings it returns on each lookup, in order; the
// last entry repeats once the list is exhausted.
func installGuardSeams(t *testing.T, resolve map[string][][]string, realLoopback bool) *dialLog {
	t.Helper()
	log := &dialLog{}
	origDial := realReflectionDial
	var mu sync.Mutex
	calls := map[string]int{}
	lookup := func(ctx context.Context, host string) ([]net.IPAddr, error) {
		mu.Lock()
		seq, ok := resolve[host]
		if !ok {
			mu.Unlock()
			return nil, fmt.Errorf("stub resolver: no record for %q", host)
		}
		i := calls[host]
		if i >= len(seq) {
			i = len(seq) - 1
		}
		calls[host]++
		mu.Unlock()
		var out []net.IPAddr
		for _, s := range seq[i] {
			out = append(out, net.IPAddr{IP: net.ParseIP(s)})
		}
		return out, nil
	}
	dial := func(ctx context.Context, network, addr string) (net.Conn, error) {
		log.mu.Lock()
		log.addrs = append(log.addrs, addr)
		log.mu.Unlock()
		host, _, _ := net.SplitHostPort(addr)
		if ip := net.ParseIP(host); realLoopback && ip != nil && ip.IsLoopback() {
			return origDial(ctx, network, addr)
		}
		return nil, errors.New("stub dialer: non-loopback dial refused by test")
	}
	netguard.SetTestHooks(t, lookup, dial)
	return log
}

// realReflectionDial is the production TCP dial, used when a test lets a
// loopback dial reach a real httptest peer.
func realReflectionDial(ctx context.Context, network, addr string) (net.Conn, error) {
	d := &net.Dialer{}
	return d.DialContext(ctx, network, addr)
}

// TestReflectionClient_NameToMetadataRefused: a name that resolves to the cloud
// metadata address is refused before any dial, for every client method.
func TestReflectionClient_NameToMetadataRefused(t *testing.T) {
	log := installGuardSeams(t, map[string][][]string{"meta.test": {{"169.254.169.254"}}}, false)
	c := NewReflectionClient("http://meta.test:80")

	if c.Ping() {
		t.Error("Ping to a metadata-resolving name must report unreachable")
	}
	if _, err := c.BroadcastBlock(map[string]int{"n": 1}); err == nil || !strings.Contains(err.Error(), guardRefusal) || strings.Contains(err.Error(), "169.254") {
		t.Errorf("BroadcastBlock must be refused without leaking the address, got %v", err)
	}
	if _, err := c.BroadcastTransaction(map[string]int{"n": 1}); err == nil {
		t.Error("BroadcastTransaction to a metadata-resolving name must be refused")
	}
	if got := log.list(); len(got) != 0 {
		t.Fatalf("dials reached the guard seam: %v; want none", got)
	}
}

// TestReflectionClient_LoopbackNameUsesCheckedIP: loopback is allowed for
// reflection hosts (the same rule as literal hosts), so a name that resolves to
// ::1 is dialled as the checked IP literal, never as the name. The stub refuses
// the dial, so the error must be a dial error, not a guard refusal.
func TestReflectionClient_LoopbackNameUsesCheckedIP(t *testing.T) {
	log := installGuardSeams(t, map[string][][]string{"loop.test": {{"::1"}}}, false)
	c := NewReflectionClient("http://loop.test:80")

	_, err := c.BroadcastBlock(map[string]int{"n": 1})
	if err == nil {
		t.Fatal("expected the stub dialer to refuse the dial")
	}
	if strings.Contains(err.Error(), guardRefusal) {
		t.Fatalf("loopback name was refused by the guard: %v", err)
	}
	got := log.list()
	if len(got) != 1 || got[0] != "[::1]:80" {
		t.Fatalf("dials = %v, want exactly [[::1]:80]", got)
	}
}

// TestReflectionClient_ErrorBodyIsCapped: a peer that answers with an oversized
// error body is read only up to the 4 MiB cap, so the error text stays bounded.
// The cap is written as a literal, not taken from maxReflectionErrorBodyBytes:
// a test that reads the constant passes for any value of the constant, so a
// raised cap would go unnoticed. Both non-200 paths are checked.
func TestReflectionClient_ErrorBodyIsCapped(t *testing.T) {
	const capBytes = 4 << 20 // the literal cap the error body must respect
	installGuardSeams(t, nil, true)
	big := strings.Repeat("x", capBytes+(1<<20)) // 5 MiB, over the cap
	peer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(big))
	}))
	defer peer.Close()

	calls := map[string]func(c *ReflectionClient) error{
		"BroadcastBlock": func(c *ReflectionClient) error {
			_, err := c.BroadcastBlock(map[string]int{"n": 1})
			return err
		},
		"BroadcastTransaction": func(c *ReflectionClient) error {
			_, err := c.BroadcastTransaction(map[string]int{"n": 1})
			return err
		},
	}
	for name, call := range calls {
		t.Run(name, func(t *testing.T) {
			c := NewReflectionClient(peer.URL)
			err := call(c)
			if err == nil {
				t.Fatal("a 500 response must be an error")
			}
			if len(err.Error()) > capBytes+512 {
				t.Fatalf("error text is %d bytes; the body must be capped at %d", len(err.Error()), capBytes)
			}
		})
	}
}

// TestReflectionClient_PublicNameAllowed: a public name resolves through the fake
// resolver and is dialled as its checked IP literal.
func TestReflectionClient_PublicNameAllowed(t *testing.T) {
	log := installGuardSeams(t, map[string][][]string{"pub.test": {{"8.8.8.8"}}}, false)
	c := NewReflectionClient("http://pub.test:80")

	_, err := c.BroadcastBlock(map[string]int{"n": 1})
	if err == nil || strings.Contains(err.Error(), guardRefusal) {
		t.Fatalf("public name must reach the dialer (stub error expected), got %v", err)
	}
	if got := log.list(); len(got) != 1 || got[0] != "8.8.8.8:80" {
		t.Fatalf("dials = %v, want exactly [8.8.8.8:80]", got)
	}
}

// TestReflectionClient_RedirectToPrivateHostRefused: a reflection that answers
// with a redirect to a different host is not followed, so the target is never
// dialled.
func TestReflectionClient_RedirectToPrivateHostRefused(t *testing.T) {
	log := installGuardSeams(t, nil, true)
	peer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "http://10.0.0.5:9/ping", http.StatusFound)
	}))
	defer peer.Close()

	c := NewReflectionClient(peer.URL)
	if c.Ping() {
		t.Fatal("a redirect to another host must not count as a healthy ping")
	}
	for _, a := range log.list() {
		if strings.HasPrefix(a, "10.0.0.5:") {
			t.Fatalf("redirect target was dialled: %v", log.list())
		}
	}
}

// TestReflectionClient_RebindingCannotChangeDestination: the first lookup is
// public and the second (at a later call) is the metadata address. The second
// call must be refused, and no dial may reach the metadata address.
func TestReflectionClient_RebindingCannotChangeDestination(t *testing.T) {
	log := installGuardSeams(t, map[string][][]string{
		"rebind.test": {{"8.8.8.8"}, {"169.254.169.254"}},
	}, false)
	c := NewReflectionClient("http://rebind.test:80")

	_, _ = c.BroadcastBlock(map[string]int{"n": 1}) // first lookup: public, dial 8.8.8.8:80
	_, err := c.BroadcastTransaction(map[string]int{"n": 2})
	if err == nil {
		t.Fatal("second call resolving to metadata must be refused")
	}
	for _, a := range log.list() {
		if strings.HasPrefix(a, "169.254.") {
			t.Fatalf("metadata address was dialled after rebinding: %v", log.list())
		}
	}
}
