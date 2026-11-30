package utils

import (
	"net"
	"testing"
)

// nonLoopbackHoldAddrs lists IPv4 addresses other than the loopback 127.0.0.1
// that a test may bind. On Linux the whole 127/8 block is loopback, so
// 127.0.0.2 is usually bindable; LAN IPv4 addresses are appended as fallbacks.
func nonLoopbackHoldAddrs() []string {
	cands := []string{"127.0.0.2"}
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return cands
	}
	for _, a := range addrs {
		ipn, ok := a.(*net.IPNet)
		if !ok {
			continue
		}
		ip4 := ipn.IP.To4()
		if ip4 == nil || ip4.IsLoopback() || ip4.IsUnspecified() {
			continue
		}
		cands = append(cands, ip4.String())
	}
	return cands
}

// TestIsPortAvailableIgnoresNonLoopbackHold holds a port on a non-loopback
// IPv4 address and expects IsPortAvailable to report it free, because the
// probe is loopback-only. A wildcard probe (0.0.0.0:port) conflicts with any
// address already holding that port and would wrongly report it busy.
func TestIsPortAvailableIgnoresNonLoopbackHold(t *testing.T) {
	var ln net.Listener
	for _, host := range nonLoopbackHoldAddrs() {
		l, err := net.Listen("tcp", net.JoinHostPort(host, "0"))
		if err == nil {
			ln = l
			break
		}
	}
	if ln == nil {
		t.Skip("no bindable non-loopback IPv4 address on this host")
	}
	defer ln.Close()

	port := uint64(ln.Addr().(*net.TCPAddr).Port)
	if !IsPortAvailable(port) {
		t.Fatalf("port %d held on %s should still be available on loopback", port, ln.Addr())
	}
}
