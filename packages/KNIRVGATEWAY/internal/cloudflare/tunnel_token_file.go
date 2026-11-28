package cloudflare

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// maxTunnelTokenFileBytes caps the size of a TUNNEL_TOKEN_FILE. A tunnel token
// is a short string, so anything larger is refused without being read further.
const maxTunnelTokenFileBytes = 4 << 10

// readTunnelTokenFile returns the tunnel token stored at path. It is fail
// closed: any doubt about the file is an error, and the error never contains
// the file's contents. The checks are:
//   - path is absolute;
//   - path is a regular file, not a symlink, not a directory;
//   - the mode has no permission bits beyond 0600 (no setuid, setgid or sticky);
//   - the owner is root or the gateway's effective uid (checkTunnelTokenOwner);
//   - the file does not change between the stat and the open;
//   - it is at most maxTunnelTokenFileBytes long;
//   - after one trailing "\n" or "\r\n" is trimmed, it is a single non-empty
//     line with no NUL bytes.
//
// Only the final path component is checked. The parent directories are not
// checked for owner or mode, so a symlink or an untrusted owner in a parent
// directory is an accepted, documented limit. Operators keep the token file's
// directory under a root- or gateway-owned path.
func readTunnelTokenFile(path string) (string, error) {
	if !filepath.IsAbs(path) {
		return "", errors.New("TUNNEL_TOKEN_FILE must be an absolute path")
	}
	fi, err := os.Lstat(path)
	if err != nil {
		return "", fmt.Errorf("TUNNEL_TOKEN_FILE %s: cannot stat: %w", path, errKindOnly(err))
	}
	return readTunnelTokenFileChecked(path, fi)
}

// readTunnelTokenFileChecked opens path and reads the token. fi must be the
// Lstat result for path, taken just before the open; the open is refused if
// the file it reaches is not the same file.
func readTunnelTokenFileChecked(path string, fi os.FileInfo) (string, error) {
	if err := checkTunnelTokenFileMode(path, fi); err != nil {
		return "", err
	}
	f, err := os.Open(path)
	if err != nil {
		return "", fmt.Errorf("TUNNEL_TOKEN_FILE %s: cannot open: %w", path, errKindOnly(err))
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return "", fmt.Errorf("TUNNEL_TOKEN_FILE %s: cannot stat: %w", path, errKindOnly(err))
	}
	if !os.SameFile(fi, st) {
		return "", fmt.Errorf("TUNNEL_TOKEN_FILE %s changed while it was being opened; refusing", path)
	}
	if err := checkTunnelTokenFileMode(path, st); err != nil {
		return "", err
	}
	if err := checkTunnelTokenOwner(path, st); err != nil {
		return "", err
	}
	data, err := io.ReadAll(io.LimitReader(f, maxTunnelTokenFileBytes+1))
	if err != nil {
		return "", fmt.Errorf("TUNNEL_TOKEN_FILE %s: read failed: %w", path, errKindOnly(err))
	}
	if len(data) > maxTunnelTokenFileBytes {
		return "", fmt.Errorf("TUNNEL_TOKEN_FILE %s is larger than %d bytes; refusing", path, maxTunnelTokenFileBytes)
	}
	token := strings.TrimSuffix(string(data), "\n")
	token = strings.TrimSuffix(token, "\r")
	if strings.TrimSpace(token) == "" {
		return "", fmt.Errorf("TUNNEL_TOKEN_FILE %s is empty; refusing", path)
	}
	if strings.ContainsAny(token, "\r\n\x00") {
		return "", fmt.Errorf("TUNNEL_TOKEN_FILE %s must hold one line; refusing", path)
	}
	return token, nil
}

// checkTunnelTokenFileMode refuses anything but a regular file whose permission
// bits are within 0600.
func checkTunnelTokenFileMode(path string, fi os.FileInfo) error {
	mode := fi.Mode()
	if mode&os.ModeSymlink != 0 {
		return fmt.Errorf("TUNNEL_TOKEN_FILE %s is a symlink; refusing", path)
	}
	if !mode.IsRegular() {
		return fmt.Errorf("TUNNEL_TOKEN_FILE %s is not a regular file; refusing", path)
	}
	if mode.Perm()&^0o600 != 0 || mode&(os.ModeSetuid|os.ModeSetgid|os.ModeSticky) != 0 {
		return fmt.Errorf("TUNNEL_TOKEN_FILE %s has mode %s; it must be no wider than 0600", path, describeTokenFileMode(mode))
	}
	return nil
}

// describeTokenFileMode renders the permission bits and any setuid, setgid or
// sticky bit, so a refusal names every bit that made the file too wide.
func describeTokenFileMode(mode os.FileMode) string {
	s := fmt.Sprintf("%04o", uint32(mode.Perm()))
	if mode&os.ModeSetuid != 0 {
		s += " setuid"
	}
	if mode&os.ModeSetgid != 0 {
		s += " setgid"
	}
	if mode&os.ModeSticky != 0 {
		s += " sticky"
	}
	return s
}

// errKindOnly keeps the error kind and drops the wrapped text, which can
// quote the path. The path is already in the caller's message.
func errKindOnly(err error) error {
	var pe *os.PathError
	if errors.As(err, &pe) {
		return pe.Err
	}
	return err
}
