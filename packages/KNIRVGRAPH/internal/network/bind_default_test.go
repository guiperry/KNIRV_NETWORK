package network

import (
	"context"
	"net"
	"strings"
	"testing"

	"github.com/KNIRV/KNIRV_NETWORK/KNIRVGRAPH/internal/graphchain"
	"github.com/KNIRV/KNIRV_NETWORK/KNIRVGRAPH/internal/storage"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
)

func newBindTestGraphChain(t *testing.T) *graphchain.GraphChain {
	t.Helper()
	st, err := storage.NewMemoryStorage()
	require.NoError(t, err)
	return graphchain.NewGraphChain(st)
}

// The RPC HTTP server must never default to all interfaces.
func TestRPCServerDefaultAddrIsLoopback(t *testing.T) {
	logger := zap.NewNop()
	gc := newBindTestGraphChain(t)

	srv := NewRPCServer(gc, logger, 18080)
	require.NotNil(t, srv)
	assert.Equal(t, "127.0.0.1:18080", srv.server.Addr)
	assert.False(t, strings.HasPrefix(srv.server.Addr, ":"))

	srvNRV := NewRPCServerWithNRV(gc, nil, logger, 18081)
	require.NotNil(t, srvNRV)
	assert.Equal(t, "127.0.0.1:18081", srvNRV.server.Addr)

	srvEcon := NewRPCServerWithEconomics(gc, nil, nil, nil, nil, logger, 18082, "")
	require.NotNil(t, srvEcon)
	assert.Equal(t, "127.0.0.1:18082", srvEcon.server.Addr)
}

// findOpenPort must probe loopback only. A port held on a LAN address does not
// block the loopback bind, so the preferred port is returned unchanged.
func TestFindOpenPortIgnoresLANHold(t *testing.T) {
	ip := bindTestLANIPv4(t)
	ln, err := net.Listen("tcp", net.JoinHostPort(ip, "0"))
	if err != nil {
		t.Skipf("cannot hold a LAN port: %v", err)
	}
	defer ln.Close()
	port := ln.Addr().(*net.TCPAddr).Port

	assert.Equal(t, port, findOpenPort(port, 2))
}

// findOpenPort must skip a port held on loopback and return the next free one.
func TestFindOpenPortSkipsLoopbackHold(t *testing.T) {
	held, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	defer held.Close()
	busy := held.Addr().(*net.TCPAddr).Port

	got := findOpenPort(busy, 100)
	assert.NotEqual(t, busy, got)
	assert.Greater(t, got, busy)
}

// bindTestLANIPv4 returns a non-loopback IPv4 address of this host, or skips.
func bindTestLANIPv4(t *testing.T) string {
	t.Helper()
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		t.Skipf("no interface addresses: %v", err)
	}
	for _, a := range addrs {
		if ipn, ok := a.(*net.IPNet); ok && !ipn.IP.IsLoopback() && ipn.IP.To4() != nil {
			return ipn.IP.String()
		}
	}
	t.Skip("no non-loopback IPv4 interface on this host")
	return ""
}

// When the preferred port is taken on loopback, Start must fall back to another
// loopback port, not to a wildcard address.
func TestRPCServerStartFallbackStaysOnLoopback(t *testing.T) {
	held, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	defer held.Close()
	busy := held.Addr().(*net.TCPAddr).Port

	srv := NewRPCServer(newBindTestGraphChain(t), zap.NewNop(), busy)
	require.NoError(t, srv.Start(context.Background()))
	defer func() { _ = srv.Stop(context.Background()) }()

	assert.NotEqual(t, busy, srv.port)
	assert.True(t, strings.HasPrefix(srv.server.Addr, "127.0.0.1:"), "addr=%s", srv.server.Addr)
}
