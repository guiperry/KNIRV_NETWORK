package server

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"strings"
	"unicode"

	"github.com/golang-jwt/jwt/v5"
)

// adminSubjectMaxBytes caps the sub claim of an admin token. Real subjects are short
// identifiers; a 1 MB sub is refused rather than logged or compared.
const adminSubjectMaxBytes = 256

// validAdminSubject reports whether a sub claim that is already known to be non-blank
// is safe to use: at most adminSubjectMaxBytes bytes, with no control (Cc), format
// (Cf) or line/paragraph separator (U+2028, U+2029) characters. Format characters
// include zero-width space, ZWNJ, ZWJ, word joiner and the BOM, which strings.TrimSpace
// does not strip, so a sub made only of them would otherwise look non-empty.
func validAdminSubject(sub string) bool {
	if len(sub) > adminSubjectMaxBytes {
		return false
	}
	for _, r := range sub {
		// Zl and Zp are U+2028 and U+2029, the line and paragraph separators.
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || unicode.Is(unicode.Zl, r) || unicode.Is(unicode.Zp, r) {
			return false
		}
	}
	return true
}

// adminTokenExpIsNumber reports whether the signed payload of tokenString carries exp
// as a JSON number. jwt/v5 also accepts exp as a JSON string, which is refused here.
// It must run only after the token's signature has verified, so the payload read is
// the one the signature covers. For a token that carries duplicate "exp" keys this
// reads the last one; the duplicate-key behaviour of jwt itself was not separately
// checked here.
func adminTokenExpIsNumber(tokenString string) bool {
	parts := strings.Split(tokenString, ".")
	if len(parts) != 3 {
		return false
	}
	raw, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return false
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var payload map[string]any
	if err := dec.Decode(&payload); err != nil {
		return false
	}
	_, ok := payload["exp"].(json.Number)
	return ok
}

// adminClaims mirrors backend_server's UserClaims shape
// (KNIRV_CORP/packages/server/full_source/backend_server/internal/web/middleware/auth.go)
// closely enough to decode the same tokens it issues — just the Role field,
// since that's all requireAdminJWT needs.
type adminClaims struct {
	Role string `json:"role"`
	jwt.RegisteredClaims
}

// adminJWTSecret resolves the shared JWT secret backend_server signs tokens
// with. KNIRVGATEWAY has no YAML config loader (see internal/config —
// env-vars-only via godotenv), so unlike KNIRVSERVER's equivalent
// jwtSigningSecret() (KNIRV_CORP/packages/server/full_source/main.go), this can only read the
// env var — there is no security.jwt_secret/auth.jwt_secret YAML fallback
// here. KNIRV_JWT_SECRET MUST be exported into KNIRVGATEWAY's environment
// (it inherits from whatever process spawns it, see
// pkg/knirvgateway/manager.go's env := os.Environ()) and MUST match
// whatever backend_server actually signs with, or every admin request will
// be rejected even for real admins.
func adminJWTSecret() string {
	return strings.TrimSpace(os.Getenv("KNIRV_JWT_SECRET"))
}

// requireAdminJWT validates the request's bearer token against the shared
// backend JWT secret and requires its role claim to be "admin". This is a
// minimal, KNIRVGATEWAY-local equivalent of backend_server's
// middleware.RequireRole("admin")
// (KNIRV_CORP/packages/server/full_source/backend_server/internal/web/middleware/rbac.go)
// — duplicated rather than imported because backend_server is a separate Go
// module in a separate repo and this codebase's convention is no
// cross-package Go imports between services (see CLAUDE.md). Unlike
// backend_server's RequireRole, which treats "admin" as an implicit member
// of every allowed-role list, this has no broader role list to bypass — it
// only ever accepts "admin".
func requireAdminJWT(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !gatewayAdminMethodAllowed(r.Method) {
			w.Header().Set("Allow", "GET, HEAD, POST, OPTIONS")
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		if status, body := verifyAdminBearer(r); status != 0 {
			http.Error(w, body, status)
			return
		}

		next.ServeHTTP(w, r)
	}
}

// verifyAdminBearer checks the request's bearer token against the shared JWT
// secret and requires its role claim to be "admin". It returns status 0 when the
// token is a valid admin token; otherwise it returns the HTTP status and JSON
// body to reject with. requireAdminJWT and the redacted /health body both use it.
func verifyAdminBearer(r *http.Request) (int, string) {
	secret := adminJWTSecret()
	if secret == "" {
		return http.StatusServiceUnavailable, `{"error":"admin auth not configured"}`
	}

	authHeader := strings.TrimSpace(r.Header.Get("Authorization"))
	parts := strings.SplitN(authHeader, " ", 2)
	if len(parts) != 2 || !strings.EqualFold(parts[0], "Bearer") || strings.TrimSpace(parts[1]) == "" {
		return http.StatusUnauthorized, `{"error":"missing bearer token"}`
	}
	tokenString := strings.TrimSpace(parts[1])

	claims := &adminClaims{}
	token, err := jwt.ParseWithClaims(tokenString, claims, func(t *jwt.Token) (interface{}, error) {
		if _, ok := t.Method.(*jwt.SigningMethodHMAC); !ok {
			return nil, fmt.Errorf("unexpected signing method: %v", t.Header["alg"])
		}
		return []byte(secret), nil
	}, jwt.WithValidMethods([]string{"HS256"}), jwt.WithExpirationRequired())
	if err != nil || !token.Valid {
		return http.StatusUnauthorized, `{"error":"invalid or expired token"}`
	}

	if claims.Role != "admin" {
		return http.StatusForbidden, `{"error":"admin role required"}`
	}
	if strings.TrimSpace(claims.Subject) == "" {
		return http.StatusUnauthorized, `{"error":"token subject required"}`
	}
	if !validAdminSubject(claims.Subject) {
		return http.StatusUnauthorized, `{"error":"invalid token subject"}`
	}
	if !adminTokenExpIsNumber(tokenString) {
		return http.StatusUnauthorized, `{"error":"invalid or expired token"}`
	}
	return 0, ""
}
