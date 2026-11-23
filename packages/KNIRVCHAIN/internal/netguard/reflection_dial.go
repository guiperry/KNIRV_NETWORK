// Package netguard holds the dial-time guard for outbound reflection and peer
// HTTP requests (SSRF defence). It is a leaf package: standard library only, so
// both internal/blockchain and internal/database can import it without a cycle.
//
// The guard checks the resolved address of every host at dial time, refuses the
// whole dial if any record is not allowed, and dials the checked IP literal, so
// a DNS rebinding between the check and the connect cannot change the target.
// Proxies are disabled, since a proxy would resolve the name outside the check.
package netguard

import (
	"context"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"
)

// reflectionDialTimeout bounds one TCP connect to a reflection peer. It matches
// the 5 s per-peer client timeout.
const reflectionDialTimeout = 5 * time.Second

// reflectionLookupIP resolves a reflection host name at dial time. It is
// unexported so no importer can swap the resolver; tests use SetTestHooks.
var reflectionLookupIP = func(ctx context.Context, host string) ([]net.IPAddr, error) {
	return net.DefaultResolver.LookupIPAddr(ctx, host)
}

// reflectionDialTCP opens the TCP connection for a reflection request. Every
// addr it receives from SafeReflectionDialContext is an IP literal. It is
// unexported so no importer can disable the dial check; tests use SetTestHooks.
var reflectionDialTCP = func(ctx context.Context, network, addr string) (net.Conn, error) {
	d := &net.Dialer{Timeout: reflectionDialTimeout}
	return d.DialContext(ctx, network, addr)
}

// SetTestHooks replaces the reflection resolver and TCP dialer for the duration
// of one test. A nil argument keeps the current function. The previous hooks
// are restored by tb.Cleanup. It panics outside a test binary, so production
// code cannot reassign the seams.
//
// The guard is a build-flag check, not a code guarantee: testing.Testing()
// reports true only when the linker sets -X=testing.testBinary=1, which go test
// does. Release builds must not set that flag (for example through -ldflags),
// or SetTestHooks would run in production and the seams could be reassigned.
func SetTestHooks(tb testing.TB, lookup func(ctx context.Context, host string) ([]net.IPAddr, error), dial func(ctx context.Context, network, addr string) (net.Conn, error)) {
	if !testing.Testing() {
		panic("netguard: SetTestHooks called outside a test binary")
	}
	tb.Helper()
	prevLookup, prevDial := reflectionLookupIP, reflectionDialTCP
	tb.Cleanup(func() {
		reflectionLookupIP, reflectionDialTCP = prevLookup, prevDial
	})
	if lookup != nil {
		reflectionLookupIP = lookup
	}
	if dial != nil {
		reflectionDialTCP = dial
	}
}

// reflectionMetadataDenylist lists cloud metadata endpoints that fall inside a
// range the guard otherwise allows: 100.100.100.200 (Alibaba Cloud) is inside
// the CGNAT range 100.64.0.0/10, and fd00:ec2::254 (AWS IMDS over IPv6) is
// inside the ULA range fd00::/8. 169.254.169.254 is already refused as link-local.
// 168.63.129.16 (Azure WireServer, the host agent endpoint) is public address
// space, so it is listed here too. Its IPv4-mapped and NAT64 or 6to4 forms are
// judged by the same check, because every embedded IPv4 goes through refuseDirect.
var reflectionMetadataDenylist = []net.IP{
	net.ParseIP("100.100.100.200"),
	net.ParseIP("168.63.129.16"),
	net.ParseIP("fd00:ec2::254"),
}

// Prefixes that carry an IPv4 address inside an IPv6 address. A dial to one of
// them reaches the embedded IPv4 host on a network that translates it (NAT64,
// 6to4) or on a host that accepts the deprecated forms, so the embedded address
// must pass the same IPv4 rules as a literal IPv4 host. Local-use NAT64 (RFC
// 8215) and Teredo (RFC 4380) are refused outright: they are never a legitimate
// public peer.
var (
	nat64WellKnown = mustParseCIDR("64:ff9b::/96")    // RFC 6052: IPv4 in the low 32 bits
	nat64LocalUse  = mustParseCIDR("64:ff9b:1::/48")  // RFC 8215: refused outright
	sixToFour      = mustParseCIDR("2002::/16")       // RFC 3056: IPv4 in bits 16-47
	teredo         = mustParseCIDR("2001::/32")       // RFC 4380: refused outright
	ipv4Compatible = mustParseCIDR("::/96")           // RFC 4291, deprecated: IPv4 in the low 32 bits
	ipv4Translated = mustParseCIDR("::ffff:0:0:0/96") // RFC 2765: IPv4 in the low 32 bits
)

func mustParseCIDR(s string) *net.IPNet {
	_, n, err := net.ParseCIDR(s)
	if err != nil {
		panic(err)
	}
	return n
}

// nat64Custom holds the operator-configured NAT64 prefixes. It is read ONCE, at
// package init, from the KNIRV_NAT64_PREFIXES environment variable (comma-
// separated IPv6 CIDRs). Each entry is judged with RFC 6052 section 2.2 layout;
// see parseNAT64Prefixes for the accepted lengths. Unset means none.
var nat64Custom = parseNAT64Prefixes(os.Getenv("KNIRV_NAT64_PREFIXES"))

// parseNAT64Prefixes parses a comma-separated list of IPv6 CIDRs. Only the
// RFC 6052 lengths /32, /40, /48, /56, /64 and /96 are accepted. Any other entry
// (not a CIDR, an IPv4 prefix, or another length) is logged, one line per entry,
// and ignored. An ignored entry never widens the guard and never stops startup.
func parseNAT64Prefixes(list string) []*net.IPNet {
	var out []*net.IPNet
	for _, raw := range strings.Split(list, ",") {
		s := strings.TrimSpace(raw)
		if s == "" {
			continue
		}
		_, n, err := net.ParseCIDR(s)
		if err != nil {
			log.Printf("KNIRV_NAT64_PREFIXES: ignoring %q: not a CIDR", s)
			continue
		}
		ones, bits := n.Mask.Size()
		if bits != 128 {
			log.Printf("KNIRV_NAT64_PREFIXES: ignoring %q: not an IPv6 prefix", s)
			continue
		}
		switch ones {
		case 32, 40, 48, 56, 64, 96:
			out = append(out, n)
		default:
			log.Printf("KNIRV_NAT64_PREFIXES: ignoring %q: length /%d is not an RFC 6052 length (32, 40, 48, 56, 64, 96)", s, ones)
		}
	}
	return out
}

// rfc6052Embedded returns the IPv4 address that an RFC 6052 prefix of length
// prefixLen embeds in ip (RFC 6052 section 2.2). The four IPv4 octets fill the
// address bits from prefixLen up to bit 64, skip the reserved u octet (bits
// 64-71), and continue from bit 72. A /96 prefix carries the IPv4 address in
// bits 96-127. The returned slice is 4 bytes and shares no memory with ip.
func rfc6052Embedded(ip net.IP, prefixLen int) net.IP {
	ip16 := ip.To16()
	out := make(net.IP, 4)
	if prefixLen == 96 {
		copy(out, ip16[12:16])
		return out
	}
	before := 64 - prefixLen // IPv4 bits that sit before the u octet
	for i := 0; i < 32; i++ {
		src := prefixLen + i
		if i >= before {
			src = 72 + (i - before)
		}
		bit := (ip16[src/8] >> (7 - uint(src%8))) & 1
		out[i/8] |= bit << (7 - uint(i%8))
	}
	return out
}

// isatapEmbedded returns the IPv4 address in an ISATAP interface identifier
// (RFC 5214): bytes 8-11 are 0000:5efe, or 0200:5efe with the u bit set, and the
// IPv4 address is in bytes 12-15. It works with any prefix, including a global
// one, which none of the embedding prefixes above match. ok is false otherwise.
func isatapEmbedded(ip net.IP) (emb net.IP, ok bool) {
	ip16 := ip.To16()
	if len(ip16) != net.IPv6len {
		return nil, false
	}
	if (ip16[8] == 0x00 || ip16[8] == 0x02) && ip16[9] == 0x00 && ip16[10] == 0x5e && ip16[11] == 0xfe {
		return append(net.IP(nil), ip16[12:16]...), true
	}
	return nil, false
}

// embeddedIPv4 returns the IPv4 address that an IPv6 address embeds, when it is
// in one of the embedding prefixes above. ok is false for every other address.
// The returned slice is 4 bytes and shares no memory with ip.
func embeddedIPv4(ip net.IP) (emb net.IP, ok bool) {
	switch {
	case sixToFour.Contains(ip):
		return append(net.IP(nil), ip[2:6]...), true
	case nat64WellKnown.Contains(ip), ipv4Compatible.Contains(ip), ipv4Translated.Contains(ip):
		return append(net.IP(nil), ip[12:16]...), true
	}
	return nil, false
}

// refuseDirect applies the rules to an address that is itself the destination,
// IPv4 or IPv6. It returns "" when the address is allowed. Loopback and private
// addresses are allowed, as they are for literal reflection hosts; unspecified,
// link-local (169.254.0.0/16 includes the 169.254.169.254 metadata address;
// fe80::/10) and multicast are refused.
func refuseDirect(ip net.IP) string {
	for _, meta := range reflectionMetadataDenylist {
		if ip.Equal(meta) {
			return "a cloud metadata address"
		}
	}
	switch {
	case ip.IsUnspecified():
		return "an unspecified address"
	case ip.IsLinkLocalUnicast():
		return "a link-local address"
	case ip.IsMulticast():
		return "a multicast address"
	}
	return ""
}

// ReflectionIPRefusal applies the reflection IP rules, shared by the literal
// host check and the dial-time check. It returns "" when ip is allowed, or the
// reason it is refused. IPv4-mapped IPv6 addresses (::ffff:a.b.c.d) are
// unmapped first.
//
// Judgment order: every applicable rule is evaluated and any refusal wins. No
// rule can allow an address that another rule refuses, so there is no early
// "allowed" return. The rules that can apply to one IPv6 address are:
//   - the local-use NAT64 and Teredo prefixes (refused outright);
//   - each operator-configured NAT64 prefix that contains ip (KNIRV_NAT64_PREFIXES),
//     whose embedded IPv4 is judged by the full IPv4 rules;
//   - the default embedding prefixes (64:ff9b::/96, 6to4, IPv4-compatible,
//     IPv4-translated), whose embedded IPv4 is judged the same way;
//   - the ISATAP interface identifier (bytes 8-11 are 0000:5efe or 0200:5efe),
//     whose embedded IPv4 is judged the same way;
//   - the IPv6 rules applied to ip itself (link-local, unspecified, multicast,
//     and the metadata denylist), which still run for an embedded address.
//
// Effect of operator prefixes: a configured prefix only ever adds refusals.
// An address is refused when its embedded IPv4 is refused, so a prefix that
// overlaps default-denied space keeps those refusals. The cost is narrower
// availability: an operator prefix can refuse an address whose derived IPv4 is
// 0.0.0.0 or in a denied range. It cannot make a refused address allowed.
func ReflectionIPRefusal(ip net.IP) string {
	if ip4 := ip.To4(); ip4 != nil {
		return refuseDirect(ip4)
	}
	if nat64LocalUse.Contains(ip) || teredo.Contains(ip) {
		return "a reserved IPv6 tunnel address"
	}
	for _, p := range nat64Custom {
		if p.Contains(ip) {
			ones, _ := p.Mask.Size()
			if r := refuseDirect(rfc6052Embedded(ip, ones)); r != "" {
				return r
			}
		}
	}
	if emb, ok := embeddedIPv4(ip); ok {
		if r := refuseDirect(emb); r != "" {
			return r
		}
	}
	if emb, ok := isatapEmbedded(ip); ok {
		if r := refuseDirect(emb); r != "" {
			return r
		}
	}
	return refuseDirect(ip)
}

// SafeReflectionDialContext is the DialContext of every outbound reflection
// client. It resolves the host once, refuses the dial unless every resolved
// address passes ReflectionIPRefusal (one bad record refuses the host), and then
// dials the checked IP literals. The name is never resolved again, so a DNS
// rebinding between the check and the connect cannot change the destination.
// Errors name the host but never the resolved addresses; the resolved
// addresses are logged.
func SafeReflectionDialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, fmt.Errorf("reflection dial to %q: bad address", addr)
	}
	var ips []net.IP
	if ip := net.ParseIP(host); ip != nil {
		ips = []net.IP{ip}
	} else {
		resolved, err := reflectionLookupIP(ctx, host)
		if err != nil {
			return nil, fmt.Errorf("reflection dial to %s: resolve failed: %w", host, err)
		}
		for _, a := range resolved {
			ips = append(ips, a.IP)
		}
	}
	if len(ips) == 0 {
		return nil, fmt.Errorf("reflection dial to %s: no addresses", host)
	}
	for _, ip := range ips {
		if r := ReflectionIPRefusal(ip); r != "" {
			log.Printf("refused reflection dial to %s: resolved address %s is %s", host, ip, r)
			return nil, fmt.Errorf("reflection dial to %s refused: address not allowed", host)
		}
	}
	var lastErr error
	for _, ip := range ips {
		conn, err := reflectionDialTCP(ctx, network, net.JoinHostPort(ip.String(), port))
		if err == nil {
			return conn, nil
		}
		lastErr = err
	}
	return nil, lastErr
}

// CheckReflectionRedirect stops reflection requests from leaving the host they
// started on, caps the chain at three hops, keeps http(s) only, and refuses a
// downgrade from https to http on the redirect. Each hop is still dial-checked
// by SafeReflectionDialContext.
func CheckReflectionRedirect(req *http.Request, via []*http.Request) error {
	if len(via) >= 3 {
		return fmt.Errorf("reflection request stopped after 3 redirects")
	}
	if req.URL.Scheme != "http" && req.URL.Scheme != "https" {
		return fmt.Errorf("reflection redirect to a non-http scheme refused")
	}
	if len(via) > 0 && req.URL.Host != via[0].URL.Host {
		return fmt.Errorf("reflection redirect to a different host refused")
	}
	if len(via) > 0 && via[len(via)-1].URL.Scheme == "https" && req.URL.Scheme == "http" {
		return fmt.Errorf("reflection redirect from https to http refused")
	}
	return nil
}

// NewReflectionHTTPClient returns the client for every outbound reflection or
// peer request. Its transport dials only through SafeReflectionDialContext. It
// has no proxy, since a proxy would move the dial past the check. Keep-alives
// are off because each call builds its own transport, so no idle connections
// outlive the request.
func NewReflectionHTTPClient(timeout time.Duration) *http.Client {
	return &http.Client{
		Timeout: timeout,
		Transport: &http.Transport{
			Proxy:             nil,
			DialContext:       SafeReflectionDialContext,
			DisableKeepAlives: true,
		},
		CheckRedirect: CheckReflectionRedirect,
	}
}
