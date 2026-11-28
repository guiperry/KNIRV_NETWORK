//go:build !unix

package cloudflare

import "os"

// tunnelTokenOwnerCheckSupported is false on non-unix platforms (for example
// Windows): there is no unix file owner uid to compare. The gateway then does
// not check the owner of TUNNEL_TOKEN_FILE. The other checks (absolute path,
// regular file, not a symlink, mode 0600, one line) still apply.
const tunnelTokenOwnerCheckSupported = false

// tunnelTokenFileUID has no owner to report on this platform. It is a variable
// to match the unix build; checkTunnelTokenOwner never calls it here. As on unix,
// tests that swap it must not call t.Parallel (use stubFileUID).
var tunnelTokenFileUID = func(fi os.FileInfo) (int, bool) {
	return 0, false
}
