package cloudflare

import (
	"fmt"
	"os"
)

// tunnelTokenEffectiveUID returns the gateway's effective uid. It is a variable
// so tests can stand in for another gateway uid without root. Tests that swap it
// must not call t.Parallel; use stubEffectiveUID, which restores it with t.Cleanup.
var tunnelTokenEffectiveUID = os.Geteuid

// checkTunnelTokenOwner refuses a token file whose owner is neither root nor the
// gateway's effective uid. fi is the stat of the file that was opened.
//
// On platforms without an owner uid (see tunnel_token_owner_other.go) the check
// is not made and nil is returned; that platform is documented, not silently
// trusted. On unix an owner that cannot be read is refused.
func checkTunnelTokenOwner(path string, fi os.FileInfo) error {
	if !tunnelTokenOwnerCheckSupported {
		return nil
	}
	uid, ok := tunnelTokenFileUID(fi)
	if !ok {
		return fmt.Errorf("TUNNEL_TOKEN_FILE %s: owner cannot be determined; refusing", path)
	}
	return checkOwner(path, uid, tunnelTokenEffectiveUID())
}

// checkOwner is the ownership rule: the file's owner uid must be 0 (root) or the
// gateway's effective uid. The error names the path and the two uids, never the
// file's contents.
func checkOwner(path string, uid, euid int) error {
	if uid == 0 || uid == euid {
		return nil
	}
	return fmt.Errorf("TUNNEL_TOKEN_FILE %s is owned by uid %d; it must be owned by uid %d (the gateway) or root; refusing", path, uid, euid)
}
