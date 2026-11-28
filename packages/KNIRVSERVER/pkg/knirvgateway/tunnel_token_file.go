package knirvgateway

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// Gateway tunnel token handoff, backend_server side.
//
// KNIRVGATEWAY reads its Cloudflare tunnel token from the file named by TUNNEL_TOKEN_FILE when
// that variable is set, and ignores the CLOUDFLARE_*_TUNNEL_TOKEN names entirely. This manager
// therefore never puts a token in the gateway child's environment:
//   - a TUNNEL_TOKEN_FILE already present in the backend's environment (handed over by the
//     KNIRVSERVER launcher, which selected the token from the same root.key) passes through;
//   - otherwise the token selected from this manager's candidates is written to a 0600 file in
//     a private 0700 directory under the run dir, and only TUNNEL_TOKEN_FILE=<path> is added.
//
// There is no environment fallback. If the file cannot be written the gateway starts without a
// tunnel token. The write and check rules duplicate the launcher's helper in
// KNIRVSERVER/internal/launcher/tunnel_token_file.go (a different module, so it cannot be
// imported). Keep the two in step.
//
// Tokens are never logged, and no error in this file contains a token value.

const (
	envTunnelTokenMainnet = "CLOUDFLARE_MAINNET_TUNNEL_TOKEN"
	envTunnelTokenTestnet = "CLOUDFLARE_TESTNET_TUNNEL_TOKEN"
	envTunnelTokenOracle  = "CLOUDFLARE_ORACLE_TUNNEL_TOKEN"
	envTunnelTokenFile    = "TUNNEL_TOKEN_FILE"

	// backendTunnelTokenDirName is the private directory under the run dir. It is distinct from
	// the launcher's "gateway-tunnel-token" directory so that neither side removes the other's file.
	backendTunnelTokenDirName = "backend-gateway-tunnel-token"
	// tunnelTokenFileName is the token file inside backendTunnelTokenDirName.
	tunnelTokenFileName = "tunnel_token"
)

// TunnelTokenCandidates holds the Cloudflare tunnel tokens backend_server can see, from root.key
// (preferred) or from its environment. The values are secrets: never log them.
type TunnelTokenCandidates struct {
	Mainnet string
	Testnet string
	Oracle  string
}

// maxTunnelTokenBytes is the longest token accepted. It mirrors maxTunnelTokenFileBytes in
// KNIRVGATEWAY internal/cloudflare/tunnel_token_file.go and maxTunnelTokenBytes in KNIRVSERVER
// internal/launcher/tunnel_token_file.go. Keep the three in step.
const maxTunnelTokenBytes = 4 << 10

// gatewayNetworkMode returns the network mode KNIRVGATEWAY resolves from the environment it
// inherits. It mirrors resolveNetworkMode in KNIRVGATEWAY internal/config/config.go, value for
// value: a non-empty KNIRV_NETWORK_MODE is returned as it is (not trimmed); otherwise
// KNIRV_TESTNET equal to exactly "true", "1" or "yes" gives "testnet"; otherwise "production".
// Keep the two in step. Known gap: the gateway also loads .env, .env.testnet and .env.production
// from its working directory (godotenv, no override), which this function does not read.
func gatewayNetworkMode(lookup func(string) string) string {
	if mode := lookup("KNIRV_NETWORK_MODE"); mode != "" {
		return mode
	}
	switch lookup("KNIRV_TESTNET") {
	case "true", "1", "yes":
		return "testnet"
	}
	return "production"
}

// selectTunnelToken returns the token KNIRVGATEWAY selects for networkMode from its environment
// names. It mirrors cloudflare.DecideTunnelStart in KNIRVGATEWAY internal/cloudflare/tunnel_decision.go:
// production, prod and mainnet (case-insensitive, trimmed) select the mainnet token, every other
// mode, including an unknown one, selects the testnet token, and an empty selection falls back to
// the oracle token. The node role is not an input. networkMode is the value from gatewayNetworkMode,
// so an empty string here can only come from a whitespace-only KNIRV_NETWORK_MODE.
func selectTunnelToken(networkMode string, c TunnelTokenCandidates) string {
	mode := strings.ToLower(strings.TrimSpace(networkMode))
	token := c.Testnet
	if mode == "production" || mode == "prod" || mode == "mainnet" {
		token = c.Mainnet
	}
	if token == "" {
		token = c.Oracle
	}
	return token
}

// validateTunnelTokenValue refuses a token the gateway reader would refuse, or would silently
// change. Refused: an empty value; a value longer than maxTunnelTokenBytes; any byte below 0x20 or
// equal to 0x7f (so \r, \n, NUL and every other control character); leading or trailing
// whitespace. The gateway strips one trailing newline, so a token with one would change value in
// transit; it is refused here instead. This is the same rule as validateTunnelTokenValue in the
// launcher. The error names the rule and the byte position, never the value.
func validateTunnelTokenValue(token string) error {
	if token == "" {
		return errors.New("gateway tunnel token is empty; refusing")
	}
	if len(token) > maxTunnelTokenBytes {
		return fmt.Errorf("gateway tunnel token is longer than %d bytes; refusing", maxTunnelTokenBytes)
	}
	for i := 0; i < len(token); i++ {
		if b := token[i]; b < 0x20 || b == 0x7f {
			return fmt.Errorf("gateway tunnel token has a control character at byte %d; refusing", i)
		}
	}
	if strings.TrimSpace(token) != token {
		return errors.New("gateway tunnel token has leading or trailing whitespace; refusing")
	}
	return nil
}

// stripEnvNames returns env without any entry whose name is one of names.
func stripEnvNames(env []string, names ...string) []string {
	drop := make(map[string]struct{}, len(names))
	for _, n := range names {
		drop[n] = struct{}{}
	}
	out := make([]string, 0, len(env))
	for _, entry := range env {
		name := entry
		if i := strings.IndexByte(entry, '='); i >= 0 {
			name = entry[:i]
		}
		if _, ok := drop[name]; ok {
			continue
		}
		out = append(out, entry)
	}
	return out
}

// envHasValue reports whether env holds a non-empty value for name.
func envHasValue(env []string, name string) bool {
	prefix := name + "="
	for _, entry := range env {
		if strings.HasPrefix(entry, prefix) && len(entry) > len(prefix) {
			return true
		}
	}
	return false
}

// setEnvValue replaces every entry named name with name=value.
func setEnvValue(env []string, name, value string) []string {
	env = stripEnvNames(env, name)
	return append(env, name+"="+value)
}

// backendTunnelTokenDir is the private directory that holds this manager's token file.
func backendTunnelTokenDir(runDir string) string {
	return filepath.Join(runDir, backendTunnelTokenDirName)
}

// checkRunDirPrivate refuses a run dir that is a link, is not a directory, is not owned by the
// effective uid, or has a group or other write bit set.
func checkRunDirPrivate(dir string) error {
	fi, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if fi.Mode()&fs.ModeSymlink != 0 {
		return fmt.Errorf("gateway run dir %s is a symbolic link; refusing", dir)
	}
	if !fi.IsDir() {
		return fmt.Errorf("gateway run dir %s is not a directory; refusing", dir)
	}
	uid, ok := fileOwnerUID(fi)
	if !ok {
		return fmt.Errorf("gateway run dir %s: owner unreadable; refusing", dir)
	}
	if uid != os.Geteuid() {
		return fmt.Errorf("gateway run dir %s is owned by uid %d, not %d; refusing", dir, uid, os.Geteuid())
	}
	if perm := fi.Mode().Perm(); perm&0o022 != 0 {
		return fmt.Errorf("gateway run dir %s has mode %04o (group or other write bit set); refusing", dir, perm)
	}
	return nil
}

// checkBackendTokenDir refuses a token directory that is a link, is not a directory, is not owned
// by the effective uid, or is not exactly mode 0700. It uses Lstat so a link is never followed.
func checkBackendTokenDir(dir string) error {
	fi, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if fi.Mode()&fs.ModeSymlink != 0 {
		return fmt.Errorf("gateway token dir %s is a symbolic link; refusing", dir)
	}
	if !fi.IsDir() {
		return fmt.Errorf("gateway token dir %s is not a directory; refusing", dir)
	}
	uid, ok := fileOwnerUID(fi)
	if !ok {
		return fmt.Errorf("gateway token dir %s: owner unreadable; refusing", dir)
	}
	if uid != os.Geteuid() {
		return fmt.Errorf("gateway token dir %s is owned by uid %d, not %d; refusing", dir, uid, os.Geteuid())
	}
	if perm := fi.Mode().Perm(); perm != 0o700 {
		return fmt.Errorf("gateway token dir %s has mode %04o; it must be 0700; refusing", dir, perm)
	}
	return nil
}

// checkBackendTokenFile verifies a token file just written: a regular file, not a link, owned by
// the effective uid, mode exactly 0600, and the expected size.
func checkBackendTokenFile(path string, size int64) error {
	fi, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !fi.Mode().IsRegular() {
		return fmt.Errorf("gateway token file %s is not a regular file; refusing", path)
	}
	uid, ok := fileOwnerUID(fi)
	if !ok {
		return fmt.Errorf("gateway token file %s: owner unreadable; refusing", path)
	}
	if uid != os.Geteuid() {
		return fmt.Errorf("gateway token file %s is owned by uid %d, not %d; refusing", path, uid, os.Geteuid())
	}
	if perm := fi.Mode().Perm(); perm != 0o600 {
		return fmt.Errorf("gateway token file %s has mode %04o; it must be 0600; refusing", path, perm)
	}
	if fi.Size() != size {
		return fmt.Errorf("gateway token file %s has the wrong size; refusing", path)
	}
	return nil
}

// openTokenTempExcl creates path with O_CREATE|O_EXCL|O_WRONLY and mode 0600, then sets the mode
// explicitly so the umask cannot change it. It fails when path already exists.
func openTokenTempExcl(path string) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, err
	}
	if err := f.Chmod(0o600); err != nil {
		_ = f.Close()
		_ = os.Remove(path)
		return nil, err
	}
	return f, nil
}

// clearBackendTokenEntries removes every entry directly inside dir.
func clearBackendTokenEntries(dir string) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if err := os.RemoveAll(filepath.Join(dir, e.Name())); err != nil {
			return err
		}
	}
	return nil
}

// removeTunnelTokenFiles deletes this manager's token directory. A missing directory is not an
// error. A directory that is not private is refused and left untouched.
func removeTunnelTokenFiles(runDir string) error {
	if runDir == "" {
		return nil
	}
	dir := backendTunnelTokenDir(runDir)
	if _, err := os.Lstat(dir); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return err
	}
	if err := checkBackendTokenDir(dir); err != nil {
		return err
	}
	return os.RemoveAll(dir)
}

// writeTokenBytes writes token into the temp file. It is a variable so a test can make the write
// fail (for example with ENOSPC) and check that no temp file is left behind.
var writeTokenBytes = func(f *os.File, token string) error {
	_, err := f.WriteString(token)
	return err
}

// writeTunnelTokenFile writes token to a new 0600 file in the private 0700 token directory under
// runDir and returns its absolute path. Earlier entries in that directory are removed first. It
// fails closed: no path is returned unless the written file verifies. Errors name paths and error
// kinds only.
func writeTunnelTokenFile(runDir, token string) (string, error) {
	if token == "" {
		return "", errors.New("no gateway tunnel token to write")
	}
	if err := validateTunnelTokenValue(token); err != nil {
		return "", err
	}
	if runDir == "" {
		return "", errors.New("no run dir for the gateway token file")
	}
	absRun, err := filepath.Abs(runDir)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(absRun, 0o700); err != nil {
		return "", fmt.Errorf("gateway token run dir: %w", err)
	}
	if err := checkRunDirPrivate(absRun); err != nil {
		return "", err
	}

	dir := backendTunnelTokenDir(absRun)
	if err := os.Mkdir(dir, 0o700); err != nil {
		if !errors.Is(err, fs.ErrExist) {
			return "", fmt.Errorf("gateway token dir: %w", err)
		}
	} else if err := os.Chmod(dir, 0o700); err != nil {
		return "", fmt.Errorf("gateway token dir: %w", err)
	}
	if err := checkBackendTokenDir(dir); err != nil {
		return "", err
	}
	if err := clearBackendTokenEntries(dir); err != nil {
		return "", fmt.Errorf("gateway token dir: clearing stale entries: %w", err)
	}

	suffix := make([]byte, 8)
	if _, err := rand.Read(suffix); err != nil {
		return "", fmt.Errorf("gateway token temp name: %w", err)
	}
	tmp := filepath.Join(dir, ".tmp-"+hex.EncodeToString(suffix))
	final := filepath.Join(dir, tunnelTokenFileName)

	f, err := openTokenTempExcl(tmp)
	if err != nil {
		return "", fmt.Errorf("gateway token temp file: %w", err)
	}
	written := false
	defer func() {
		if !written {
			_ = f.Close()
			_ = os.Remove(tmp)
		}
	}()
	if err := writeTokenBytes(f, token); err != nil {
		return "", fmt.Errorf("gateway token write: %w", err)
	}
	if err := f.Sync(); err != nil {
		return "", fmt.Errorf("gateway token sync: %w", err)
	}
	if err := f.Close(); err != nil {
		return "", fmt.Errorf("gateway token close: %w", err)
	}
	if err := os.Rename(tmp, final); err != nil {
		return "", fmt.Errorf("gateway token rename: %w", err)
	}
	written = true

	if err := checkBackendTokenFile(final, int64(len(token))); err != nil {
		_ = os.Remove(final)
		return "", err
	}
	return final, nil
}

// envLastValue returns the value of the last entry named name, which is the value a child process
// sees when a name is repeated (os/exec keeps the last one). It returns "" when there is none.
func envLastValue(env []string, name string) string {
	prefix := name + "="
	value := ""
	for _, entry := range env {
		if strings.HasPrefix(entry, prefix) {
			value = entry[len(prefix):]
		}
	}
	return value
}

// checkInheritedTokenFile refuses an inherited TUNNEL_TOKEN_FILE that the gateway would not read.
// It must be an absolute path to a regular, non-empty file that is not a symlink, has no
// permission bit beyond 0600 (setuid, setgid and sticky are refused too), is owned by root or by
// this process's effective uid (the gateway's own rule, checkOwner), and can be opened for
// reading. The contents are never read. The Lstat is checked against the opened file, so a file
// swapped in between is refused. The errors name the path and the rule, never the contents.
func checkInheritedTokenFile(path string) error {
	if path == "" {
		return errors.New("TUNNEL_TOKEN_FILE is empty")
	}
	if !filepath.IsAbs(path) {
		return fmt.Errorf("TUNNEL_TOKEN_FILE %s is not an absolute path", path)
	}
	fi, err := os.Lstat(path)
	if err != nil {
		return fmt.Errorf("TUNNEL_TOKEN_FILE %s cannot be stat'ed", path)
	}
	if fi.Mode()&fs.ModeSymlink != 0 {
		return fmt.Errorf("TUNNEL_TOKEN_FILE %s is a symbolic link", path)
	}
	if !fi.Mode().IsRegular() {
		return fmt.Errorf("TUNNEL_TOKEN_FILE %s is not a regular file", path)
	}
	f, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("TUNNEL_TOKEN_FILE %s cannot be opened for reading", path)
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return fmt.Errorf("TUNNEL_TOKEN_FILE %s cannot be stat'ed", path)
	}
	if !os.SameFile(fi, st) {
		return fmt.Errorf("TUNNEL_TOKEN_FILE %s changed while it was being opened", path)
	}
	if !st.Mode().IsRegular() {
		return fmt.Errorf("TUNNEL_TOKEN_FILE %s is not a regular file", path)
	}
	if st.Mode().Perm()&^0o600 != 0 || st.Mode()&(fs.ModeSetuid|fs.ModeSetgid|fs.ModeSticky) != 0 {
		return fmt.Errorf("TUNNEL_TOKEN_FILE %s is wider than 0600", path)
	}
	if st.Size() == 0 {
		return fmt.Errorf("TUNNEL_TOKEN_FILE %s is empty", path)
	}
	uid, ok := fileOwnerUID(st)
	if !ok {
		return fmt.Errorf("TUNNEL_TOKEN_FILE %s: owner cannot be determined", path)
	}
	return checkOwnerUID(path, uid, os.Geteuid())
}

// checkOwnerUID is the ownership rule for an inherited token file: the owner must be root (0) or
// the effective uid. It mirrors checkOwner in KNIRVGATEWAY internal/cloudflare/tunnel_token_owner.go.
func checkOwnerUID(path string, uid, euid int) error {
	if uid == 0 || uid == euid {
		return nil
	}
	return fmt.Errorf("TUNNEL_TOKEN_FILE %s is owned by uid %d, not root or uid %d", path, uid, euid)
}

// applyTunnelTokenEnv returns the gateway child environment with the three tunnel token names
// removed, so no CLOUDFLARE_*_TUNNEL_TOKEN entry reaches the gateway by any route.
//
// An inherited TUNNEL_TOKEN_FILE (handed over by the KNIRVSERVER launcher) is kept, with no second
// file written, only when checkInheritedTokenFile accepts it. Otherwise it is removed from the
// environment, a notice names the reason (no secret), and this manager's own selection is written
// as below. When no file is in use and a token is selected, the token is written to a 0600 file
// and TUNNEL_TOKEN_FILE=<path> is added. On a write failure env gets no token entry and the error
// is returned: there is no environment fallback. The notice is returned, not logged, so the caller
// logs it; no token value appears in it.
func applyTunnelTokenEnv(env []string, networkMode string, c TunnelTokenCandidates, runDir string) ([]string, string, error) {
	env = stripEnvNames(env, envTunnelTokenMainnet, envTunnelTokenTestnet, envTunnelTokenOracle)
	notice := ""
	if envHasValue(env, envTunnelTokenFile) {
		inherited := envLastValue(env, envTunnelTokenFile)
		err := checkInheritedTokenFile(inherited)
		if err == nil {
			return env, "", nil
		}
		notice = fmt.Sprintf("WARN: inherited %s refused (%v); writing this backend's own gateway tunnel token instead", envTunnelTokenFile, err)
		env = stripEnvNames(env, envTunnelTokenFile)
	}
	token := selectTunnelToken(networkMode, c)
	if token == "" {
		return env, notice, nil
	}
	path, err := writeTunnelTokenFile(runDir, token)
	if err != nil {
		return env, notice, err
	}
	return setEnvValue(env, envTunnelTokenFile, path), notice, nil
}

// gatewayDotEnvFiles are the files KNIRVGATEWAY loads with godotenv from its working directory
// (internal/config/config.go Load), in the order it tries them. godotenv does not override a
// variable that is already set, so a KNIRV_NETWORK_MODE that appears only in one of these files
// is invisible to the backend, which could then pick the wrong token.
var gatewayDotEnvFiles = []string{".env.production", ".env.testnet", ".env"}

// dotEnvModeGateFiles returns the gateway .env files that may set the network mode, when the
// backend's environment does not fix it: KNIRV_NETWORK_MODE is unset or empty. KNIRV_TESTNET does
// not decide the gate: a KNIRV_NETWORK_MODE in a .env file wins over KNIRV_TESTNET in the gateway,
// so with KNIRV_TESTNET=true or =false and a .env present the two sides can resolve different
// modes. Existence is checked with os.Lstat only, so a symlink counts as present even when it
// dangles. The files are never opened or read, because they are secret files. Any Lstat error
// other than "not exist" counts as present, so the gate fails closed. It returns nil when the mode
// is fixed by the environment or when no such file exists (the gateway then resolves production).
func dotEnvModeGateFiles(lookup func(string) string, workDir string) []string {
	if lookup("KNIRV_NETWORK_MODE") != "" {
		return nil
	}
	var found []string
	for _, name := range gatewayDotEnvFiles {
		if _, err := os.Lstat(filepath.Join(workDir, name)); err == nil || !errors.Is(err, fs.ErrNotExist) {
			found = append(found, name)
		}
	}
	return found
}

// dotEnvModeGate applies dotEnvModeGateFiles to the child environment. When it finds files, it
// removes the three tunnel token names and TUNNEL_TOKEN_FILE from env (no token file is written
// by the caller in that case) and returns the names found. Otherwise env is returned unchanged
// and found is nil.
func dotEnvModeGate(env []string, lookup func(string) string, workDir string) ([]string, []string) {
	found := dotEnvModeGateFiles(lookup, workDir)
	if len(found) == 0 {
		return env, nil
	}
	return stripEnvNames(env, envTunnelTokenMainnet, envTunnelTokenTestnet, envTunnelTokenOracle, envTunnelTokenFile), found
}

// gatewayTokenEnv is the tunnel token decision that Manager.Start makes for the gateway child
// environment, extracted so that a test can drive it without a gateway binary. The .env gate
// runs first. When it fires, no token file is written and the .env names found are returned for
// the caller to log. Otherwise the token is selected for the mode and written as applyTunnelTokenEnv
// does. It returns the child environment, the notice from applyTunnelTokenEnv, the names that fired
// the gate (nil when it did not), and the token write error.
func gatewayTokenEnv(env []string, lookup func(string) string, workDir string, c TunnelTokenCandidates, runDir string) ([]string, string, []string, error) {
	env, found := dotEnvModeGate(env, lookup, workDir)
	if len(found) > 0 {
		return env, "", found, nil
	}
	env, notice, err := applyTunnelTokenEnv(env, gatewayNetworkMode(lookup), c, runDir)
	return env, notice, nil, err
}
