package server

import (
	"crypto/subtle"
	"net/http"
	"strings"
)

// turnMintInternalTokenHeader carries the gateway's internal token on the
// TURN/mint routes (/api/proof/submit, /api/mint/nrn, /api/mint/reward).
const turnMintInternalTokenHeader = "X-KNIRV-Internal-Token"

// turnMintGated wraps a state-changing TURN proof/mint handler so it runs only
// when the caller presents a valid admin JWT AND the gateway's internal token.
// The admin check runs first (requireAdminJWT), then the internal token check.
// An unset internal token fails closed (503), so the routes are unusable until
// KNIRV_INTERNAL_AUTH_TOKEN is configured.
func turnMintGated(internalToken string, next http.HandlerFunc) http.HandlerFunc {
	return requireAdminJWT(requireTurnMintInternalToken(internalToken, next))
}

func requireTurnMintInternalToken(internalToken string, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if internalToken == "" {
			http.Error(w, `{"error":"internal auth not configured"}`, http.StatusServiceUnavailable)
			return
		}
		supplied := strings.TrimSpace(r.Header.Get(turnMintInternalTokenHeader))
		if subtle.ConstantTimeCompare([]byte(supplied), []byte(internalToken)) != 1 {
			http.Error(w, `{"error":"unauthorized"}`, http.StatusUnauthorized)
			return
		}
		next(w, r)
	}
}
