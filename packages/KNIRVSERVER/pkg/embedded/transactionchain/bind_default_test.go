package transactionchain

import (
	"os"
	"regexp"
	"testing"
)

// The bundled transaction chain server must listen on loopback when no unix
// socket is configured. An empty SOCKET_PATH must never fall back to all interfaces.
func TestBundleListensOnLoopbackOnly(t *testing.T) {
	src, err := os.ReadFile("bundle/main.js")
	if err != nil {
		t.Fatalf("read bundle: %v", err)
	}
	if !regexp.MustCompile(`app\.listen\(PORT,\s*'127\.0\.0\.1',`).Match(src) {
		t.Fatal("bundle/main.js: TCP app.listen must bind 127.0.0.1")
	}
	if regexp.MustCompile(`app\.listen\(PORT,\s*\(`).Match(src) {
		t.Fatal("bundle/main.js: found app.listen(PORT, ...) without a host (binds all interfaces)")
	}
}
