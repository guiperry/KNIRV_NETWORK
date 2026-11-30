package utils

import (
	"net"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestLoopbackAddrBindsLoopbackOnly(t *testing.T) {
	assert.Equal(t, "127.0.0.1:8080", LoopbackAddr(8080))
}

func TestIsPortAvailableDetectsLoopbackHold(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer ln.Close()
	port := uint64(ln.Addr().(*net.TCPAddr).Port)

	assert.False(t, IsPortAvailable(port))
}
