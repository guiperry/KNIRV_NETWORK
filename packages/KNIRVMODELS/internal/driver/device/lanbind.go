package device

import (
	"fmt"
	"net"
	"os"
	"sort"
	"strings"
	"sync"
)

// LANBindEnv names the environment variable that sets the LAN IPv4 address the
// ASIC-facing listeners (hasher-server gRPC on port 8888 and the Stratum pool)
// bind to. The matching command-line flag is -bind on hasher-server and
// stratum-pool-test.
const LANBindEnv = "KNIRV_LAN_BIND_ADDR"

// lanBindOverride is the address chosen by the process at startup (see
// SetLANBindAddr). When empty, the Stratum pool falls back to the address the
// kernel would route toward the CGMiner host.
var (
	lanBindMu       sync.RWMutex
	lanBindOverride string
)

// ParseLANBindAddr checks that addr is a literal IP address a LAN listener may
// bind to. Accepted: loopback, and private addresses (RFC 1918 IPv4, IPv6
// ULA). Refused: empty values and wildcard addresses (0.0.0.0, ::), which bind
// every interface; hostnames; multicast and broadcast; and public or
// link-local addresses.
func ParseLANBindAddr(addr string) (net.IP, error) {
	s := strings.TrimSpace(addr)
	if s == "" {
		return nil, fmt.Errorf("empty bind address refused (it would listen on every interface); set -bind or %s", LANBindEnv)
	}
	ip := net.ParseIP(s)
	if ip == nil {
		return nil, fmt.Errorf("bind address %q is not a literal IP address (hostnames are refused)", s)
	}
	if ip.IsUnspecified() {
		return nil, fmt.Errorf("wildcard bind address %s refused (it would listen on every interface); set -bind or %s to a LAN IPv4 address", s, LANBindEnv)
	}
	if ip.IsMulticast() || ip.Equal(net.IPv4bcast) {
		return nil, fmt.Errorf("bind address %s refused (multicast/broadcast)", s)
	}
	if ip.IsLoopback() || ip.IsPrivate() {
		return ip, nil
	}
	return nil, fmt.Errorf("public bind address %s refused; the LAN listener must use a private (RFC 1918 or IPv6 ULA) address", s)
}

// ResolveLANBind returns the address a LAN listener should bind to. An
// explicit flag value wins; otherwise the LANBindEnv variable is used. If both
// are unset, the host's single private IPv4 address is chosen; zero or several
// candidates are refused with a message naming LANBindEnv.
func ResolveLANBind(flagValue string) (string, error) {
	return resolveLANBind(flagValue, os.Getenv, upInterfaceAddrs)
}

// SetLANBindAddr records the address the Stratum pool should bind to. It is
// validated with ParseLANBindAddr, so an unsafe value is rejected here too.
// Pass "" to clear the override.
func SetLANBindAddr(addr string) error {
	if strings.TrimSpace(addr) == "" {
		lanBindMu.Lock()
		lanBindOverride = ""
		lanBindMu.Unlock()
		return nil
	}
	ip, err := ParseLANBindAddr(addr)
	if err != nil {
		return err
	}
	lanBindMu.Lock()
	lanBindOverride = ip.String()
	lanBindMu.Unlock()
	return nil
}

// lanBindAddrOverride returns the address set by SetLANBindAddr, or "".
func lanBindAddrOverride() string {
	lanBindMu.RLock()
	defer lanBindMu.RUnlock()
	return lanBindOverride
}

// resolveLANBind is ResolveLANBind with its environment and interface lookups
// injected, so tests can supply a fixed environment and interface list.
func resolveLANBind(flagValue string, getenv func(string) string, addrs func() ([]net.Addr, error)) (string, error) {
	if s := strings.TrimSpace(flagValue); s != "" {
		ip, err := ParseLANBindAddr(s)
		if err != nil {
			return "", fmt.Errorf("-bind: %w", err)
		}
		return ip.String(), nil
	}
	if s := strings.TrimSpace(getenv(LANBindEnv)); s != "" {
		ip, err := ParseLANBindAddr(s)
		if err != nil {
			return "", fmt.Errorf("%s: %w", LANBindEnv, err)
		}
		return ip.String(), nil
	}

	list, err := addrs()
	if err != nil {
		return "", fmt.Errorf("list interface addresses to choose a LAN bind address (set -bind or %s): %w", LANBindEnv, err)
	}
	seen := map[string]bool{}
	var candidates []string
	for _, a := range list {
		ipn, ok := a.(*net.IPNet)
		if !ok {
			continue
		}
		ip4 := ipn.IP.To4()
		if ip4 == nil || ip4.IsLoopback() || !ip4.IsPrivate() {
			continue
		}
		if !seen[ip4.String()] {
			seen[ip4.String()] = true
			candidates = append(candidates, ip4.String())
		}
	}
	sort.Strings(candidates)
	switch len(candidates) {
	case 1:
		return candidates[0], nil
	case 0:
		return "", fmt.Errorf("no private IPv4 address found on this host to bind to; set -bind or %s to a LAN IPv4 address", LANBindEnv)
	default:
		return "", fmt.Errorf("%d private IPv4 addresses found (%s); choose one with -bind or %s", len(candidates), strings.Join(candidates, ", "), LANBindEnv)
	}
}

// upInterfaceAddrs lists the addresses of interfaces that are administratively up.
func upInterfaceAddrs() ([]net.Addr, error) {
	ifaces, err := net.Interfaces()
	if err != nil {
		return nil, err
	}
	var out []net.Addr
	for _, ifc := range ifaces {
		if ifc.Flags&net.FlagUp == 0 {
			continue
		}
		addrs, err := ifc.Addrs()
		if err != nil {
			return nil, err
		}
		out = append(out, addrs...)
	}
	return out, nil
}
