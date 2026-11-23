package netguard

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

func TestReflectionIPRefusal(t *testing.T) {
	cases := []struct {
		ip      string
		refused bool
	}{
		{"169.254.169.254", true},
		{"::ffff:169.254.169.254", true},
		{"fe80::1", true},
		{"0.0.0.0", true},
		{"::", true},
		{"224.0.0.1", true},
		{"ff02::1", true},
		{"100.100.100.200", true},
		{"::ffff:100.100.100.200", true},
		{"fd00:ec2::254", true},
		{"100.100.100.201", false},
		{"fd00:ec2::253", false},
		{"127.0.0.1", false},
		{"::1", false},
		{"10.1.2.3", false},
		{"192.168.1.5", false},
		{"8.8.8.8", false},
		// NAT64 well-known prefix 64:ff9b::/96: the embedded IPv4 is judged.
		{"64:ff9b::6464:64c8", true},
		{"64:ff9b:0:0:0:0:6464:64c8", true},
		{"64:ff9b::a9fe:a9fe", true},
		{"64:ff9b::0.0.0.0", true},
		{"64:ff9b::e000:1", true},
		{"64:ff9b::808:808", false},
		{"64:ff9b::7f00:1", false},
		// 6to4 2002::/16: IPv4 in bits 16-47.
		{"2002:a9fe:a9fe::1", true},
		{"2002:6464:64c8::1", true},
		{"2002:808:808::1", false},
		// IPv4-compatible ::/96 (deprecated): IPv4 in the low 32 bits.
		{"::a9fe:a9fe", true},
		{"::6464:64c8", true},
		{"::808:808", false},
		// IPv4-translated ::ffff:0:0/96 (RFC 2765): IPv4 in the low 32 bits.
		{"::ffff:0:a9fe:a9fe", true},
		{"::ffff:0:6464:64c8", true},
		{"::ffff:0:808:808", false},
		// Local-use NAT64 (RFC 8215) and Teredo 2001::/32 are refused outright.
		{"64:ff9b:1::1", true},
		{"64:ff9b:1:0:0:0:0:1", true},
		{"2001:0:4136:e378:8000:63bf:3fff:fdd2", true},
		{"2001::1", true},
		// ISATAP (RFC 5214) with a global prefix: 0000:5efe or 0200:5efe in bytes
		// 8-11 and the IPv4 address in bytes 12-15, judged by the IPv4 rules.
		{"2001:db8::5efe:a9fe:a9fe", true},
		{"2001:db8:0:0:0:5efe:a9fe:a9fe", true},
		{"2001:DB8::5EFE:A9FE:A9FE", true},
		{"2001:db8::200:5efe:a9fe:a9fe", true},
		{"2001:db8::5efe:6464:64c8", true},
		{"2001:db8::5efe:100.100.100.200", true},
		{"2001:db8::5efe:0.0.0.0", true},
		{"2001:db8::5efe:808:808", false},
		{"2001:db8::200:5efe:808:808", false},
		// ISATAP link-local and ::/96 spellings: the embedded address is refused.
		{"fe80::5efe:a9fe:a9fe", true},
		{"fe80::5efe:808:808", true}, // the IPv6 link-local rule still applies
		{"::0:5efe:a9fe:a9fe", true},
		{"::0:5efe:808:808", false},
		// Default 6to4 embedding with an ISATAP interface identifier: the 6to4
		// IPv4 (8.8.8.8) is public, but the ISATAP IPv4 (169.254.169.254) is
		// refused, so the address is refused.
		{"2002:0808:0808:0:0:5efe:a9fe:a9fe", true},
		{"2002:0808:0808:0:200:5efe:808:808", false},
		// Azure WireServer 168.63.129.16 (host agent endpoint): refused in every form.
		{"168.63.129.16", true},
		{"::ffff:168.63.129.16", true},
		{"64:ff9b::a83f:8110", true},
		{"2002:a83f:8110::1", true},
		{"::ffff:0:a83f:8110", true},
		{"::a83f:8110", true},
		{"2001:db8::5efe:a83f:8110", true},
		{"168.63.129.17", false},
		{"64:ff9b::a83f:8111", false},
	}
	for _, c := range cases {
		ip := net.ParseIP(c.ip)
		if ip == nil {
			t.Fatalf("bad test ip %q", c.ip)
		}
		got := ReflectionIPRefusal(ip) != ""
		if got != c.refused {
			t.Errorf("ReflectionIPRefusal(%s) refused=%v, want %v", c.ip, got, c.refused)
		}
	}
}

// TestReflectionOverlapCannotWiden: an operator prefix that overlaps
// default-denied space must not remove a refusal. Each row is refused by a rule
// that the early return used to skip (the default embedding or ISATAP rules,
// or the IPv6 link-local rule), so the row fails if any rule can allow an
// address that another refuses.
func TestReflectionOverlapCannotWiden(t *testing.T) {
	cases := []struct {
		custom  string
		ip      string
		refused bool
	}{
		{"64:ff9b::/64", "64:ff9b::a9fe:a9fe", true},
		{"fe80::/32", "fe80:0:808:808::", true},
		{"2001:db8:1::/48", "2001:db8:1:808:0:5efe:a9fe:a9fe", true},
		{"64:ff9b::/64", "64:ff9b::6464:64c8", true},
		{"2001:db8::/32", "2001:db8::5efe:a9fe:a9fe", true},
		// Controls: a public embedded address stays allowed under an overlapping prefix.
		{"2001:db8:1::/48", "2001:db8:1:808:0:5efe:808:808", false},
		{"64:ff9b::/64", "64:ff9b::808:808", false},
	}
	for _, c := range cases {
		withNAT64Custom(t, c.custom)
		ip := net.ParseIP(c.ip)
		if ip == nil {
			t.Fatalf("bad test ip %q", c.ip)
		}
		got := ReflectionIPRefusal(ip) != ""
		if got != c.refused {
			t.Errorf("custom %s: ReflectionIPRefusal(%s) refused=%v, want %v", c.custom, c.ip, got, c.refused)
		}
	}
}

// TestNAT64RFC6052Vectors: the RFC 6052 section 2.4 examples, each with the
// base prefix the RFC uses for its length (2001:db8::/32, 2001:db8:100::/40,
// 2001:db8:122::/48, 2001:db8:122:300::/56, 2001:db8:122:344::/64 and
// 2001:db8:122:344::/96). Placing 192.0.2.33 under each base must give the
// RFC address, and the embedded IPv4 must be recovered from it.
func TestNAT64RFC6052Vectors(t *testing.T) {
	vectors := []struct {
		base   string
		length int
		want   string
	}{
		{"2001:db8::", 32, "2001:db8:c000:221::"},
		{"2001:db8:100::", 40, "2001:db8:1c0:2:21::"},
		{"2001:db8:122::", 48, "2001:db8:122:c000:2:2100::"},
		{"2001:db8:122:300::", 56, "2001:db8:122:3c0:0:221::"},
		{"2001:db8:122:344::", 64, "2001:db8:122:344:c0:2:2100:0"},
		{"2001:db8:122:344::", 96, "2001:db8:122:344::c000:221"},
	}
	v4 := [4]byte{192, 0, 2, 33}
	for _, v := range vectors {
		got := place6052(t, v.base, v.length, v4)
		want := net.ParseIP(v.want)
		if !got.Equal(want) {
			t.Errorf("/%d base %s: layout = %s, want %s", v.length, v.base, got, want)
			continue
		}
		if emb := rfc6052Embedded(got, v.length); !emb.Equal(net.IP(v4[:])) {
			t.Errorf("/%d: rfc6052Embedded(%s) = %s, want 192.0.2.33", v.length, got, emb)
		}
	}
}

func TestCheckReflectionRedirect(t *testing.T) {
	req := func(s string) *http.Request {
		u, err := url.Parse(s)
		if err != nil {
			t.Fatal(err)
		}
		return &http.Request{URL: u}
	}
	if err := CheckReflectionRedirect(req("ftp://a/x"), []*http.Request{req("http://a/")}); err == nil {
		t.Error("non-http scheme must be refused")
	}
	if err := CheckReflectionRedirect(req("http://b/x"), []*http.Request{req("http://a/")}); err == nil {
		t.Error("different host must be refused")
	}
	if err := CheckReflectionRedirect(req("http://a/x"), []*http.Request{req("http://a/")}); err != nil {
		t.Errorf("same host must be followed: %v", err)
	}
	if err := CheckReflectionRedirect(req("http://a/x"), []*http.Request{req("https://a/")}); err == nil {
		t.Error("https to http downgrade on the same host must be refused")
	}
	if err := CheckReflectionRedirect(req("https://a/x"), []*http.Request{req("https://a/")}); err != nil {
		t.Errorf("https to https on the same host must be followed: %v", err)
	}
	if err := CheckReflectionRedirect(req("https://a/x"), []*http.Request{req("http://a/")}); err != nil {
		t.Errorf("http to https upgrade on the same host must be followed: %v", err)
	}
	downgraded := []*http.Request{req("https://a/"), req("https://a/"), req("https://a/")}
	if err := CheckReflectionRedirect(req("http://a/x"), downgraded[:2]); err == nil {
		t.Error("downgrade after an https hop chain must be refused")
	}
	four := []*http.Request{req("http://a/"), req("http://a/"), req("http://a/")}
	if err := CheckReflectionRedirect(req("http://a/x"), four); err == nil {
		t.Error("fourth hop must be refused")
	}
	// http -> https -> http: the first hop is http, but the last hop is https,
	// so the downgrade must be judged on the last hop, not the first.
	httpHttpsHttp := []*http.Request{req("http://a/"), req("https://a/")}
	if err := CheckReflectionRedirect(req("http://a/x"), httpHttpsHttp); err == nil {
		t.Error("http->https->http downgrade must be refused")
	}
}

// TestSafeDialRefusesMetadataLiteralWithoutLookup: a literal metadata address is
// refused with no lookup and no dial.
func TestSafeDialRefusesMetadataLiteralWithoutLookup(t *testing.T) {
	lookups, dials := 0, 0
	SetTestHooks(t,
		func(ctx context.Context, host string) ([]net.IPAddr, error) {
			lookups++
			return nil, errors.New("unexpected lookup")
		},
		func(ctx context.Context, network, addr string) (net.Conn, error) {
			dials++
			return nil, errors.New("unexpected dial")
		})
	if _, err := SafeReflectionDialContext(context.Background(), "tcp", "169.254.169.254:80"); err == nil {
		t.Fatal("metadata literal must be refused")
	}
	if lookups != 0 || dials != 0 {
		t.Fatalf("lookups=%d dials=%d, want 0 and 0", lookups, dials)
	}
}

// TestNewReflectionHTTPClientNoProxy: the client never uses a proxy, since a
// proxy would resolve the name outside the dial check.
func TestNewReflectionHTTPClientNoProxy(t *testing.T) {
	c := NewReflectionHTTPClient(0)
	tr, ok := c.Transport.(*http.Transport)
	if !ok {
		t.Fatalf("transport type %T", c.Transport)
	}
	if tr.Proxy != nil {
		t.Fatal("Proxy must be nil")
	}
	if c.CheckRedirect == nil {
		t.Fatal("CheckRedirect must be set")
	}
}

// TestSafeDialRefusesDenylistedLiteralsWithoutLookup: the two metadata
// addresses inside the CGNAT and ULA ranges are refused with no lookup and no dial.
func TestSafeDialRefusesDenylistedLiteralsWithoutLookup(t *testing.T) {
	lookups, dials := 0, 0
	SetTestHooks(t,
		func(ctx context.Context, host string) ([]net.IPAddr, error) {
			lookups++
			return nil, errors.New("unexpected lookup")
		},
		func(ctx context.Context, network, addr string) (net.Conn, error) {
			dials++
			return nil, errors.New("unexpected dial")
		})
	for _, addr := range []string{"100.100.100.200:80", "[fd00:ec2::254]:80"} {
		if _, err := SafeReflectionDialContext(context.Background(), "tcp", addr); err == nil {
			t.Fatalf("%s must be refused", addr)
		}
	}
	if lookups != 0 || dials != 0 {
		t.Fatalf("lookups=%d dials=%d, want 0 and 0", lookups, dials)
	}
}

// TestSetTestHooksRestoresOnCleanup: hooks installed by SetTestHooks are
// restored when the test that installed them ends. The inner subtest installs
// the hooks; the outer test then checks that the real dialer is back in place.
func TestSetTestHooksRestoresOnCleanup(t *testing.T) {
	beforeDial := reflectionDialTCP
	beforeLookup := reflectionLookupIP
	t.Run("install", func(t *testing.T) {
		SetTestHooks(t,
			func(ctx context.Context, host string) ([]net.IPAddr, error) {
				return nil, errors.New("stub lookup")
			},
			func(ctx context.Context, network, addr string) (net.Conn, error) {
				return nil, errors.New("stub")
			})
		if fmt.Sprintf("%p", reflectionLookupIP) == fmt.Sprintf("%p", beforeLookup) {
			t.Fatal("SetTestHooks did not install the lookup hook")
		}
	})
	if fmt.Sprintf("%p", reflectionDialTCP) != fmt.Sprintf("%p", beforeDial) {
		t.Fatal("reflectionDialTCP was not restored after the subtest ended")
	}
	if fmt.Sprintf("%p", reflectionLookupIP) != fmt.Sprintf("%p", beforeLookup) {
		t.Fatal("reflectionLookupIP was not restored after the subtest ended")
	}
}

// withNAT64Custom installs operator prefixes for one test and restores the
// previous list on cleanup.
func withNAT64Custom(t *testing.T, list string) {
	t.Helper()
	prev := nat64Custom
	nat64Custom = parseNAT64Prefixes(list)
	t.Cleanup(func() { nat64Custom = prev })
}

// place6052 builds an address for an RFC 6052 prefix of the given length by
// writing the IPv4 octets at the byte positions of RFC 6052 section 2.4. The
// positions are written out here, separately from rfc6052Embedded, so the test
// checks the implementation against the layout table and not against itself.
func place6052(t *testing.T, prefix string, length int, v4 [4]byte) net.IP {
	t.Helper()
	ip := net.ParseIP(prefix).To16()
	if ip == nil {
		t.Fatalf("bad prefix %q", prefix)
	}
	pos := map[int][]int{
		32: {4, 5, 6, 7},
		40: {5, 6, 7, 9},
		48: {6, 7, 9, 10},
		56: {7, 9, 10, 11},
		64: {9, 10, 11, 12},
		96: {12, 13, 14, 15},
	}[length]
	for i, p := range pos {
		ip[p] = v4[i]
	}
	return ip
}

// TestNAT64CustomPrefixParsing: only RFC 6052 IPv6 lengths are kept, each other
// entry is logged once and ignored, and the empty list is no prefixes.
func TestNAT64CustomPrefixParsing(t *testing.T) {
	var buf bytes.Buffer
	prevOut := log.Writer()
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(prevOut) })

	got := parseNAT64Prefixes("2001:db8::/32, bogus, 2001:db8::/33, 10.0.0.0/8, 2001:db8::/0, 2001:db8::/128, , 2001:db8:40::/40 ")
	if len(got) != 2 {
		t.Fatalf("kept %d prefixes, want 2 (/32 and /40)", len(got))
	}
	if n := strings.Count(buf.String(), "KNIRV_NAT64_PREFIXES"); n != 5 {
		t.Fatalf("logged %d warnings, want one per ignored entry (5): %q", n, buf.String())
	}
	if len(parseNAT64Prefixes("")) != 0 {
		t.Fatal("empty list must yield no prefixes")
	}
}

// TestNAT64CustomPrefixRefusal: for every RFC 6052 length, an IPv4 address that
// the prefix embeds is judged by the IPv4 rules, and a public one is allowed.
// With no configured prefix the same address is allowed, so the guard widens
// only on operator input.
func TestNAT64CustomPrefixRefusal(t *testing.T) {
	metadata := [4]byte{169, 254, 169, 254}
	alibaba := [4]byte{100, 100, 100, 200}
	public := [4]byte{8, 8, 8, 8}
	for _, length := range []int{32, 40, 48, 56, 64, 96} {
		prefix := fmt.Sprintf("2001:db8::/%d", length)
		withNAT64Custom(t, prefix)
		cases := []struct {
			name    string
			v4      [4]byte
			refused bool
		}{
			{"link-local metadata", metadata, true},
			{"alibaba metadata", alibaba, true},
			{"public", public, false},
		}
		for _, c := range cases {
			ip := place6052(t, "2001:db8::", length, c.v4)
			got := ReflectionIPRefusal(ip) != ""
			if got != c.refused {
				t.Errorf("/%d %s: ReflectionIPRefusal(%s) refused=%v, want %v", length, c.name, ip, got, c.refused)
			}
		}
		withNAT64Custom(t, "")
		ip := place6052(t, "2001:db8::", length, metadata)
		if r := ReflectionIPRefusal(ip); r != "" {
			t.Errorf("/%d with no configured prefix: %s refused (%s); the guard must not guess a prefix", length, ip, r)
		}
		withNAT64Custom(t, prefix)
	}
}

// TestNAT64RFC6052Layout: the /32 example of RFC 6052 section 2.4 (2001:db8::/32
// with 192.0.2.33) places the IPv4 octets where the RFC layout table says.
func TestNAT64RFC6052Layout(t *testing.T) {
	got := place6052(t, "2001:db8::", 32, [4]byte{192, 0, 2, 33})
	want := net.ParseIP("2001:db8:c000:221::")
	if !got.Equal(want) {
		t.Fatalf("/32 layout = %s, want %s", got, want)
	}
	for _, length := range []int{32, 40, 48, 56, 64, 96} {
		v4 := [4]byte{192, 0, 2, 33}
		ip := place6052(t, "2001:db8::", length, v4)
		if emb := rfc6052Embedded(ip, length); !emb.Equal(net.IP(v4[:])) {
			t.Errorf("/%d: rfc6052Embedded(%s) = %s, want 192.0.2.33", length, ip, emb)
		}
	}
}

// TestNAT64CustomPrefixInvalidDoesNotWiden: an ignored entry leaves the guard as
// it was. 2001:db8::/33 is not an RFC 6052 length, so the embedded metadata
// address under it stays allowed.
func TestNAT64CustomPrefixInvalidDoesNotWiden(t *testing.T) {
	withNAT64Custom(t, "2001:db8::/33, bogus")
	ip := net.ParseIP("2001:db8::a9fe:a9fe")
	if r := ReflectionIPRefusal(ip); r != "" {
		t.Fatalf("an ignored entry changed the guard: %s refused (%s)", ip, r)
	}
}

// TestSafeDialRefusesNAT64EmbeddedMetadataName: a name that resolves (as DNS64
// does) to a NAT64 address embedding a metadata or link-local IPv4 address is
// refused before any dial. A name resolving to a NAT64 address embedding a
// public IPv4 address is dialled as the checked IP literal.
func TestSafeDialRefusesNAT64EmbeddedMetadataName(t *testing.T) {
	cases := []struct {
		name    string
		resolve string
		refused bool
	}{
		{"nat64-meta.test", "64:ff9b::6464:64c8", true},
		{"nat64-linklocal.test", "64:ff9b::a9fe:a9fe", true},
		{"6to4-linklocal.test", "2002:a9fe:a9fe::1", true},
		{"nat64-public.test", "64:ff9b::808:808", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			lookups, dials := 0, 0
			var dialed []string
			SetTestHooks(t,
				func(ctx context.Context, host string) ([]net.IPAddr, error) {
					lookups++
					return []net.IPAddr{{IP: net.ParseIP(c.resolve)}}, nil
				},
				func(ctx context.Context, network, addr string) (net.Conn, error) {
					dials++
					dialed = append(dialed, addr)
					return nil, errors.New("stub dialer")
				})
			_, err := SafeReflectionDialContext(context.Background(), "tcp", c.name+":80")
			if lookups != 1 {
				t.Fatalf("lookups=%d, want 1", lookups)
			}
			if c.refused {
				if err == nil || !strings.Contains(err.Error(), "address not allowed") {
					t.Fatalf("expected guard refusal, got %v", err)
				}
				if dials != 0 {
					t.Fatalf("refused host was dialled: %v", dialed)
				}
				return
			}
			if err == nil || strings.Contains(err.Error(), "address not allowed") {
				t.Fatalf("public embedded address must reach the dialer, got %v", err)
			}
			want := "[" + c.resolve + "]:80"
			if dials != 1 || dialed[0] != want {
				t.Fatalf("dialed %v, want exactly [%s]", dialed, want)
			}
		})
	}
}
