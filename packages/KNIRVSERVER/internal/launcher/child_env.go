package launcher

import (
	"context"
	"log"
	"os"
	"os/exec"
	"strings"
)

// childEnv returns the environment for a launcher-owned child process: base (or the
// launcher's own os.Environ() when base is nil) with every KNIRV_BAO_TOKEN entry removed
// (Q87). The launcher's ambient admin token is never inherited by any child it spawns.
// Every CLOUDFLARE_*_TUNNEL_TOKEN name is removed as well (F2): the gateway receives its tunnel
// token only through TUNNEL_TOKEN_FILE, so no other child (xion, text-embedder, IPFS, ...) may see
// one. There is no documented exception. Neither input is modified.
func childEnv(base []string, extra ...string) []string {
	if base == nil {
		base = os.Environ()
	}
	env := make([]string, 0, len(base)+len(extra))
	env = append(env, base...)
	env = append(env, extra...)
	return stripEnvNames(StripBaoAdminToken(env), tunnelTokenEnvNames...)
}

// newChildCmd is the single constructor for launcher-owned child commands. It builds the
// command with ctx (context.Background() when no deadline is wanted) and always sets Env
// through childEnv, so a site cannot forget the strip. A nil env means the launcher's own
// environment minus KNIRV_BAO_TOKEN.
func newChildCmd(ctx context.Context, env []string, name string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Env = childEnv(env)
	return cmd
}

// ipfsChildEnv is the environment for the IPFS CLI and daemon (IPFS_PATH set).
func ipfsChildEnv(ipfsPath string) []string {
	return childEnv(setChildEnv(os.Environ(), "IPFS_PATH", ipfsPath))
}

// xionChildEnv is the environment for xiond init and start.
func xionChildEnv() []string {
	return childEnv(nil)
}

// textEmbedderChildEnv is the environment for the deterministic text-embedder (PORT set).
func textEmbedderChildEnv() []string {
	return childEnv(setChildEnv(os.Environ(), "PORT", "8089"))
}

// internalAuthTokenEnv is the variable every KNIRV service reads for the shared internal
// auth token: the chain route gates, the gateway's X-KNIRV-Internal-Token injection, and
// the KNIRVGRAPH/KNIRVORACLE clients. The launcher supplies it to each child it starts.
const internalAuthTokenEnv = "KNIRV_INTERNAL_AUTH_TOKEN"

// minInternalAuthTokenLen is the length an operator-supplied internal token should reach.
// A shorter value is still used exactly as set (the operator chose it); only a warning
// is logged. The value itself is never logged.
const minInternalAuthTokenLen = 32

// normalizeInternalAuthTokenEnv rewrites the process's KNIRV_INTERNAL_AUTH_TOKEN to its
// trimmed form when the two differ. Children that inherit os.Environ() (KNIRVGRAPH, the
// chain) then see the same value the launcher adopts, not a padded raw one. A value that is
// empty or whitespace-only is no token at all: the entry is removed, so no child inherits an
// empty variable and the launcher generates its own token. Only that one variable is touched;
// an unset or already-trimmed value is left alone.
func normalizeInternalAuthTokenEnv() {
	raw, ok := os.LookupEnv(internalAuthTokenEnv)
	if !ok {
		return
	}
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		_ = os.Unsetenv(internalAuthTokenEnv)
		return
	}
	if trimmed != raw {
		_ = os.Setenv(internalAuthTokenEnv, trimmed)
	}
}

// internalAuthTokenForLaunch returns the internal auth token for one launcher run.
// An operator-supplied KNIRV_INTERNAL_AUTH_TOKEN (trimmed, non-empty) is adopted unchanged.
// Otherwise a fresh 32-byte crypto/rand value is generated, hex-encoded, and kept in
// memory only: it is never written to disk, never logged, and never placed in argv. A new
// launcher start therefore gets a new token. Children receive the same value through their
// environment.
func internalAuthTokenForLaunch() (string, error) {
	if operator := strings.TrimSpace(os.Getenv(internalAuthTokenEnv)); operator != "" {
		if len(operator) < minInternalAuthTokenLen {
			log.Printf("WARN: %s is shorter than %d characters; using the operator-supplied value as set", internalAuthTokenEnv, minInternalAuthTokenLen)
		} else {
			log.Printf("Internal auth token: using the operator-supplied %s (value not logged)", internalAuthTokenEnv)
		}
		return operator, nil
	}
	token, err := randomInternalToken()
	if err != nil {
		return "", err
	}
	log.Printf("Internal auth token: generated for this launcher run (value not logged; passed to child services through their environment)")
	return token, nil
}
