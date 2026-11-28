package launcher

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"knirv-server/internal/pidstop"
)

// Gateway tunnel token handoff.
//
// The gateway child (KNIRVGATEWAY, run by backend_server) must not receive its Cloudflare
// tunnel token in the process environment: /proc/<pid>/environ shows it to every process of
// the same uid. The launcher therefore writes the selected token to a 0600 file in a 0700
// directory under its run dir and passes TUNNEL_TOKEN_FILE=<absolute path> instead. The
// gateway reads that file once. When TUNNEL_TOKEN_FILE is set the gateway ignores the
// CLOUDFLARE_*_TUNNEL_TOKEN names entirely.
//
// Tokens are never logged. Errors from this file name paths and error kinds only.
//
// Rollout order (see gatewayTunnelTokenRolloutOrder): the launcher and the gateway must be
// built and deployed together. A gateway that does not read TUNNEL_TOKEN_FILE sees no tunnel
// token once the launcher strips the CLOUDFLARE_*_TUNNEL_TOKEN names. backend_server must
// stop re-injecting those names only after the deployed gateway is verified to read the file.
//
// The value check in validateTunnelTokenValue is a STRICT SUPERSET of the gateway reader's
// refusal set (KNIRVGATEWAY internal/cloudflare/tunnel_token_file.go, readTunnelTokenFile): every
// value the gateway refuses, the launcher refuses too. The launcher also refuses some values the
// gateway accepts: control characters other than CR/LF/NUL (tab, ESC, ...), DEL, and leading or
// trailing Unicode whitespace (for example NBSP at an edge). That over-refusal is an accepted,
// fail-closed difference: the launcher never writes a token the gateway would reject, and the
// operator sees an ERROR instead of a silent tunnel loss. The modules cannot import each other,
// so the gateway predicate is duplicated in tunnel_token_relation_test.go, which pins the
// superset relation.
//
// Process environment: the launcher reads no CLOUDFLARE_*_TUNNEL_TOKEN name. The tokens come
// from root.key / boot.key only. An operator-exported name is therefore never a source of a
// token, and it is removed from the launcher's own environment at start-up (see
// scrubTunnelTokenEnvAtStartup) so no child inherits it.

// gatewayTunnelTokenRolloutOrder is the deploy order for the token-file handoff. It is the
// text an operator follows, and a test checks its order so it cannot silently change.
const gatewayTunnelTokenRolloutOrder = "1) build and deploy the launcher and the gateway together; " +
	"2) verify the deployed gateway reads TUNNEL_TOKEN_FILE (a gateway without that support starts with no tunnel token); " +
	"3) only then change backend_server so it stops re-injecting CLOUDFLARE_*_TUNNEL_TOKEN into the gateway child"

// maxTunnelTokenBytes caps a gateway tunnel token. It matches the gateway reader's
// maxTunnelTokenFileBytes: the token file holds the token and nothing else.
const maxTunnelTokenBytes = 4 << 10

// launcherEUID is the launcher's effective uid as the owner checks see it. It is a variable so
// tests can stand in for another uid without root.
var launcherEUID = os.Geteuid

// tokenFileWriteString writes the token to f. It is a variable so a test can simulate a short
// write; the size check after the rename is what must catch it.
var tokenFileWriteString = func(f *os.File, s string) (int, error) { return f.WriteString(s) }

// validateTunnelTokenValue refuses a token the gateway reader would refuse, and a few it would
// silently change. Refused: an empty value; a value longer than maxTunnelTokenBytes; any byte
// below 0x20 or equal to 0x7f (so \r, \n, NUL and every other control character); leading or
// trailing whitespace. The gateway strips one trailing newline, so a token with one would change
// value in transit; it is refused here instead. The error names the rule and the byte position,
// never the value.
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

// gatewayTunnelTokenNotice is the INFO line logged when the gateway token is delivered through a
// file. It names the path, quoted with %q so a path holding a newline or an escape sequence cannot
// forge or corrupt a log line, and never the value. token is never printed: it is passed only so a
// test can check that the value is absent from the line.
func gatewayTunnelTokenNotice(path, token string) string {
	return fmt.Sprintf("INFO: gateway tunnel token delivered via %s=%q (value not logged)", envTunnelTokenFile, path)
}

// tunnelTokenEnvNames are the operator-facing environment names that carry a gateway tunnel token.
// No child process receives any of them: the gateway gets its token only through TUNNEL_TOKEN_FILE.
var tunnelTokenEnvNames = []string{envTunnelTokenMainnet, envTunnelTokenTestnet, envTunnelTokenOracle}

// scrubTunnelTokenEnvAtStartup removes the three tunnel token names from the launcher's own process
// environment. Children that take os.Environ() (helper packages such as the validation chain,
// knirvmodels, ulorad, knirvagent, vlmserver) then cannot inherit them. It runs from init, before
// any goroutine or child, like scrubBaoAdminTokenAtStartup. It keeps no copy: the launcher derives
// tokens from root.key / boot.key only.
func scrubTunnelTokenEnvAtStartup() {
	for _, name := range tunnelTokenEnvNames {
		_ = os.Unsetenv(name)
	}
}

func init() {
	scrubTunnelTokenEnvAtStartup()
}

const (
	envTunnelTokenMainnet = "CLOUDFLARE_MAINNET_TUNNEL_TOKEN"
	envTunnelTokenTestnet = "CLOUDFLARE_TESTNET_TUNNEL_TOKEN"
	envTunnelTokenOracle  = "CLOUDFLARE_ORACLE_TUNNEL_TOKEN"
	envTunnelTokenFile    = "TUNNEL_TOKEN_FILE"

	// tunnelTokenDirName is the private directory under the launcher run dir.
	tunnelTokenDirName = "gateway-tunnel-token"
	// tunnelTokenFileName is the token file inside tunnelTokenDirName.
	tunnelTokenFileName = "tunnel_token"
)

// tunnelTokenCandidates holds the three tunnel tokens the launcher loaded from root.key or
// boot.key. The values are secrets: never log them.
type tunnelTokenCandidates struct {
	Mainnet string
	Testnet string
	Oracle  string
}

// selectGatewayTunnelToken returns the token KNIRVGATEWAY would select from its environment
// names for networkMode. It mirrors cloudflare.DecideTunnelStart in KNIRVGATEWAY:
// production, prod and mainnet (case-insensitive, trimmed) select the mainnet token, every
// other mode selects the testnet token, and an empty selection falls back to the oracle
// token. The node role is not an input: the gateway does not select by role.
func selectGatewayTunnelToken(networkMode string, c tunnelTokenCandidates) string {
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

// stripEnvNames returns env without any entry whose name is one of names. env is not modified
// in place beyond what append reuses; callers use the returned slice.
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

// tunnelTokenDir is the private directory that holds the gateway token file.
func tunnelTokenDir(runDir string) string {
	return filepath.Join(runDir, tunnelTokenDirName)
}

// checkTunnelTokenDir refuses a token directory that is a symbolic link, is not a directory,
// is not owned by the launcher's effective uid, or is not exactly mode 0700. It uses Lstat so
// a link is never followed. A missing directory returns an error matching fs.ErrNotExist.
func checkTunnelTokenDir(dir string) error {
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
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return fmt.Errorf("gateway token dir %s: owner unreadable; refusing", dir)
	}
	if int(st.Uid) != launcherEUID() {
		return fmt.Errorf("gateway token dir %s is owned by uid %d, not %d; refusing", dir, st.Uid, launcherEUID())
	}
	if perm := fi.Mode().Perm(); perm != 0o700 {
		return fmt.Errorf("gateway token dir %s has mode %04o; it must be 0700; refusing", dir, perm)
	}
	return nil
}

// checkTunnelTokenFile verifies a token file just written: a regular file, not a link, owned
// by the launcher's euid, mode exactly 0600, and the expected size.
func checkTunnelTokenFile(path string, size int64) error {
	fi, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !fi.Mode().IsRegular() {
		return fmt.Errorf("gateway token file %s is not a regular file; refusing", path)
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return fmt.Errorf("gateway token file %s: owner unreadable; refusing", path)
	}
	if int(st.Uid) != launcherEUID() {
		return fmt.Errorf("gateway token file %s is owned by uid %d, not %d; refusing", path, st.Uid, launcherEUID())
	}
	if perm := fi.Mode().Perm(); perm != 0o600 {
		return fmt.Errorf("gateway token file %s has mode %04o; it must be 0600; refusing", path, perm)
	}
	if fi.Size() != size {
		return fmt.Errorf("gateway token file %s has the wrong size; refusing", path)
	}
	return nil
}

// openTokenTempExcl creates path with O_CREATE|O_EXCL|O_WRONLY and mode 0600, then sets the
// mode explicitly so the umask cannot narrow it below 0600 or widen it. It fails when path
// already exists, so a planted or stale file is never reused.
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

// clearTunnelTokenFiles removes every entry directly inside dir (no recursion into links).
func clearTunnelTokenFiles(dir string) error {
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

// removeGatewayTunnelTokenFile deletes the token directory and the token file in it. A
// missing directory is not an error. A directory that is not private is refused and left
// untouched, so a planted link or a widely readable directory is never removed through.
func removeGatewayTunnelTokenFile(runDir string) error {
	if runDir == "" {
		return nil
	}
	dir := tunnelTokenDir(runDir)
	if _, err := os.Lstat(dir); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return err
	}
	if err := checkTunnelTokenDir(dir); err != nil {
		return err
	}
	return os.RemoveAll(dir)
}

// writeGatewayTunnelTokenFile writes token to a new 0600 file in the private 0700 token
// directory under runDir and returns its absolute path. Any earlier token file in that
// directory is removed first. The write fails closed, and returns no path, when the run dir is
// not trusted, the directory is not private, or the written file does not verify. The token
// is never logged and never appears in an error.
func writeGatewayTunnelTokenFile(runDir, token string) (string, error) {
	if token == "" {
		return "", errors.New("no gateway tunnel token to write")
	}
	if err := validateTunnelTokenValue(token); err != nil {
		return "", err
	}
	if runDir == "" {
		return "", errors.New("no launcher run dir for the gateway token file")
	}
	absRun, err := filepath.Abs(runDir)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(absRun, 0o700); err != nil {
		return "", fmt.Errorf("gateway token run dir: %w", err)
	}
	if err := pidstop.CheckRunDir(absRun); err != nil {
		return "", fmt.Errorf("gateway token run dir refused: %w", err)
	}

	dir := tunnelTokenDir(absRun)
	if err := os.Mkdir(dir, 0o700); err != nil {
		if !errors.Is(err, fs.ErrExist) {
			return "", fmt.Errorf("gateway token dir: %w", err)
		}
	} else if err := os.Chmod(dir, 0o700); err != nil {
		return "", fmt.Errorf("gateway token dir: %w", err)
	}
	if err := checkTunnelTokenDir(dir); err != nil {
		return "", err
	}
	if err := clearTunnelTokenFiles(dir); err != nil {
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
	if _, err := tokenFileWriteString(f, token); err != nil {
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

	if err := checkTunnelTokenFile(final, int64(len(token))); err != nil {
		_ = os.Remove(final)
		return "", err
	}
	return final, nil
}

// applyGatewayTunnelTokenEnv returns the gateway child environment with the three tunnel token
// names removed, so no CLOUDFLARE_*_TUNNEL_TOKEN entry reaches the gateway by any route. When
// a token is selected it writes the token file and adds TUNNEL_TOKEN_FILE=<path>. When the
// file cannot be written it adds nothing and returns the error: there is no environment
// fallback, and the gateway runs without a tunnel token. It returns the path written, or ""
// when none. It logs nothing, so no token can reach a log through it.
func applyGatewayTunnelTokenEnv(env []string, networkMode string, c tunnelTokenCandidates, runDir string) ([]string, string, error) {
	env = stripEnvNames(env, envTunnelTokenMainnet, envTunnelTokenTestnet, envTunnelTokenOracle)
	token := selectGatewayTunnelToken(networkMode, c)
	if token == "" {
		return env, "", nil
	}
	path, err := writeGatewayTunnelTokenFile(runDir, token)
	if err != nil {
		return env, "", err
	}
	return setChildEnv(env, envTunnelTokenFile, path), path, nil
}
