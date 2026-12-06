package launcher

import "strings"

// oracleEnvOverrides returns the environment the launcher's failover Oracle
// manager adds on top of its own environment. The Oracle accepts the shared
// KNIRV_INTERNAL_AUTH_TOKEN as its operator token, so the failover manager
// forwards the launcher's in-memory token explicitly: the launcher generates
// it at startup and does not necessarily export it to its own environment.
// The value is never logged. Returns nil when no token is set.
func oracleEnvOverrides(internalAuthToken string) map[string]string {
	token := strings.TrimSpace(internalAuthToken)
	if token == "" {
		return nil
	}
	return map[string]string{"KNIRV_INTERNAL_AUTH_TOKEN": token}
}
