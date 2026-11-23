package launcher

import (
	"errors"
	"log"
	"net/http"
	"strings"
	"sync"

	"github.com/golang-jwt/jwt/v5"
)

// Launcher-local admin gate for /api/v1/system/update, /update/apply and
// /info. It deliberately does NOT consult the backend (no /api/auth/me path):
// only a JWT signed by the launcher's own secret, with iss/aud/exp present and
// role exactly "admin", is accepted.
//
// Operators mint a token with HS256, the secret from KNIRV_JWT_SECRET (or the
// security.jwt_secret / auth.jwt_secret config key), and claims:
//
//	iss = "knirv-launcher", aud = "knirv-launcher-admin",
//	exp = a short expiry (Unix seconds), role = "admin".
const (
	launcherAdminIssuer       = "knirv-launcher"
	launcherAdminAudience     = "knirv-launcher-admin"
	launcherAdminRole         = "admin"
	launcherJWTMinSecretBytes = 32
)

type launcherAdminClaims struct {
	Role string `json:"role"`
	jwt.RegisteredClaims
}

var launcherAdminGateWarnOnce sync.Once

// resolveLauncherJWTSecret picks the launcher JWT secret: the trimmed env value
// first, then the trimmed config value. Empty or too-short secrets fail closed.
// Errors never include the secret value or its length.
func resolveLauncherJWTSecret(envVal, cfgVal string) (string, error) {
	secret := strings.TrimSpace(envVal)
	if secret == "" {
		secret = strings.TrimSpace(cfgVal)
	}
	if secret == "" {
		return "", errors.New("launcher JWT secret is not configured")
	}
	if len(secret) < launcherJWTMinSecretBytes {
		return "", errors.New("launcher JWT secret is shorter than the required minimum")
	}
	return secret, nil
}

// logLauncherAdminGateDisabled logs once that the admin gate is disabled.
// It logs the reason only, never the secret or its length.
func logLauncherAdminGateDisabled(err error) {
	launcherAdminGateWarnOnce.Do(func() {
		log.Printf("launcher admin gate disabled: system update/apply/info will reject all requests: %v", err)
	})
}

// verifyLauncherAdminToken checks a "Authorization: Bearer <jwt>" header.
// The scheme is matched case-insensitively. The token must be HS256, carry an
// exp claim that has not passed, the launcher issuer and audience, and role
// exactly "admin" (case-sensitive).
func verifyLauncherAdminToken(authHeader string, secret string) error {
	if secret == "" {
		return errors.New("launcher admin gate is disabled")
	}
	parts := strings.SplitN(strings.TrimSpace(authHeader), " ", 2)
	if len(parts) != 2 || !strings.EqualFold(parts[0], "Bearer") {
		return errors.New("missing bearer token")
	}
	tokenString := strings.TrimSpace(parts[1])
	if tokenString == "" {
		return errors.New("missing bearer token")
	}
	claims := &launcherAdminClaims{}
	_, err := jwt.ParseWithClaims(tokenString, claims,
		func(*jwt.Token) (interface{}, error) { return []byte(secret), nil },
		jwt.WithValidMethods([]string{"HS256"}),
		jwt.WithExpirationRequired(),
		jwt.WithIssuer(launcherAdminIssuer),
		jwt.WithAudience(launcherAdminAudience),
	)
	if err != nil {
		return errors.New("invalid launcher admin token")
	}
	if claims.Role != launcherAdminRole {
		return errors.New("launcher admin role required")
	}
	return nil
}

// launcherCORSOriginAllowed reports whether origin exactly equals one allowlist
// entry. There is no wildcard, suffix, prefix or case-folding match, and an
// empty origin is never allowed.
func launcherCORSOriginAllowed(origin string, allow []string) bool {
	if origin == "" {
		return false
	}
	for _, a := range allow {
		if origin == a {
			return true
		}
	}
	return false
}

// parseLauncherCORSOrigins splits a comma-separated origin list, trims each
// entry and drops empty entries.
func parseLauncherCORSOrigins(v string) []string {
	out := []string{}
	for _, part := range strings.Split(v, ",") {
		if p := strings.TrimSpace(part); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// adminGateRequiredForMethod reports whether a request with this method to a
// launcher admin route must pass verifyLauncherAdminToken. Every method is
// gated except OPTIONS, the CORS preflight, which carries no credentials.
func adminGateRequiredForMethod(method string) bool {
	return method != http.MethodOptions
}

// monitorSecretConfigured reports whether the launcher JWT secret is usable
// for the monitor/gateway admin path. Empty or whitespace-only is not.
func monitorSecretConfigured(secret string) bool {
	return strings.TrimSpace(secret) != ""
}
