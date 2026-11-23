package launcher

import (
	"os"
	"strings"
)

// baoAdminTokenEnv is the environment name of the launcher's ambient OpenBao admin token.
const baoAdminTokenEnv = "KNIRV_BAO_TOKEN"

// launcherBaoAdminToken is the launcher's own admin token. It is captured once, by
// scrubBaoAdminTokenAtStartup, before any child process can exist, and it is read only
// through baoAdminToken(). It is never written to disk, logs or the status API.
var launcherBaoAdminToken string

// init runs before main() and before any goroutine, so it is the earliest point at which
// the launcher controls its own environment (Q87 fix1). From here on every child process
// inherits an environment without the admin token: launcher-owned children (ipfs, xiond,
// text-embedder, backend_server, pkill/fuser/lsof/ss) and helper-package children
// (ulorad, knirvmodels, gateway, chain, graph, validation/transaction chains,
// llama-server, git, ...), which all take os.Environ() when they start.
func init() {
	scrubBaoAdminTokenAtStartup()
}

// scrubBaoAdminTokenAtStartup captures KNIRV_BAO_TOKEN into launcherBaoAdminToken and
// removes it from the process environment. An absent or blank variable leaves any value
// already captured in place, so a repeated call cannot erase the token.
//
// Scope: this protects the launcher's CHILDREN only. Unsetenv does not clear the launcher's
// own initial envp, so /proc/<launcher pid>/environ still shows the token (known gap, Q87 Note 2).
func scrubBaoAdminTokenAtStartup() {
	if v := strings.TrimSpace(os.Getenv(baoAdminTokenEnv)); v != "" {
		launcherBaoAdminToken = v
	}
	_ = os.Unsetenv(baoAdminTokenEnv)
}

// baoAdminToken returns the launcher's captured admin token, or "" when none was set.
func baoAdminToken() string {
	return launcherBaoAdminToken
}

// launcherReexecEnv is the environment for the updater's self re-exec of the launcher.
// The startup scrub removed the token from the process environment, so the re-exec'd
// launcher would otherwise lose it. The token is added to the exec environment ONLY: it
// travels through the kernel exec call, is never written to disk or logs, and the
// re-exec'd process removes it again in its own init().
func launcherReexecEnv() []string {
	env := os.Environ()
	if tok := baoAdminToken(); tok != "" {
		env = append(env, baoAdminTokenEnv+"="+tok)
	}
	return env
}
