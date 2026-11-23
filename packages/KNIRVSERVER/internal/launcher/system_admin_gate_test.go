package launcher

import (
	"crypto/rand"
	"encoding/hex"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

// testSecret generates a fresh random secret at runtime. Tests never reuse a
// repository literal.
func testSecret(t *testing.T) string {
	t.Helper()
	b := make([]byte, 48)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	return hex.EncodeToString(b)
}

func signGateToken(t *testing.T, method jwt.SigningMethod, key interface{}, claims jwt.MapClaims) string {
	t.Helper()
	s, err := jwt.NewWithClaims(method, claims).SignedString(key)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func gateClaims(role string) jwt.MapClaims {
	now := time.Now()
	return jwt.MapClaims{
		"iss":  launcherAdminIssuer,
		"aud":  launcherAdminAudience,
		"exp":  now.Add(5 * time.Minute).Unix(),
		"iat":  now.Unix(),
		"role": role,
	}
}

func withoutClaim(c jwt.MapClaims, name string) jwt.MapClaims {
	out := jwt.MapClaims{}
	for k, v := range c {
		if k != name {
			out[k] = v
		}
	}
	return out
}

func TestVerifyLauncherAdminTokenAcceptsValid(t *testing.T) {
	secret := testSecret(t)
	tok := signGateToken(t, jwt.SigningMethodHS256, []byte(secret), gateClaims("admin"))
	if err := verifyLauncherAdminToken("Bearer "+tok, secret); err != nil {
		t.Errorf("valid admin token rejected: %v", err)
	}
	if err := verifyLauncherAdminToken("bearer "+tok, secret); err != nil {
		t.Errorf("lower-case bearer scheme rejected: %v", err)
	}
	if err := verifyLauncherAdminToken("BEARER   "+tok, secret); err != nil {
		t.Errorf("extra spaces before token rejected: %v", err)
	}
}

func TestVerifyLauncherAdminTokenRejects(t *testing.T) {
	secret := testSecret(t)
	other := testSecret(t)
	expired := gateClaims("admin")
	expired["exp"] = time.Now().Add(-time.Minute).Unix()

	cases := []struct {
		name   string
		header string
		secret string
	}{
		{"missing exp", "Bearer " + signGateToken(t, jwt.SigningMethodHS256, []byte(secret), withoutClaim(gateClaims("admin"), "exp")), secret},
		{"expired", "Bearer " + signGateToken(t, jwt.SigningMethodHS256, []byte(secret), expired), secret},
		{"wrong iss", "Bearer " + signGateToken(t, jwt.SigningMethodHS256, []byte(secret), func() jwt.MapClaims { c := gateClaims("admin"); c["iss"] = "knirv-backend"; return c }()), secret},
		{"missing iss", "Bearer " + signGateToken(t, jwt.SigningMethodHS256, []byte(secret), withoutClaim(gateClaims("admin"), "iss")), secret},
		{"wrong aud", "Bearer " + signGateToken(t, jwt.SigningMethodHS256, []byte(secret), func() jwt.MapClaims { c := gateClaims("admin"); c["aud"] = "knirv-other"; return c }()), secret},
		{"missing aud", "Bearer " + signGateToken(t, jwt.SigningMethodHS256, []byte(secret), withoutClaim(gateClaims("admin"), "aud")), secret},
		{"HS384 with correct secret", "Bearer " + signGateToken(t, jwt.SigningMethodHS384, []byte(secret), gateClaims("admin")), secret},
		{"HS512 with correct secret", "Bearer " + signGateToken(t, jwt.SigningMethodHS512, []byte(secret), gateClaims("admin")), secret},
		{"alg none", "Bearer " + signGateToken(t, jwt.SigningMethodNone, jwt.UnsafeAllowNoneSignatureType, gateClaims("admin")), secret},
		{"role Admin", "Bearer " + signGateToken(t, jwt.SigningMethodHS256, []byte(secret), gateClaims("Admin")), secret},
		{"role observer", "Bearer " + signGateToken(t, jwt.SigningMethodHS256, []byte(secret), gateClaims("observer")), secret},
		{"wrong signing secret", "Bearer " + signGateToken(t, jwt.SigningMethodHS256, []byte(other), gateClaims("admin")), secret},
		{"empty secret", "Bearer " + signGateToken(t, jwt.SigningMethodHS256, []byte(secret), gateClaims("admin")), ""},
		{"malformed: basic scheme", "Basic " + signGateToken(t, jwt.SigningMethodHS256, []byte(secret), gateClaims("admin")), secret},
		{"malformed: no scheme", signGateToken(t, jwt.SigningMethodHS256, []byte(secret), gateClaims("admin")), secret},
		{"malformed: bearer only", "Bearer", secret},
		{"malformed: empty token", "Bearer    ", secret},
		{"malformed: empty header", "", secret},
		{"malformed: garbage token", "Bearer abc.def.ghi", secret},
		// validator fix: token signed with an empty key must be rejected when no secret is configured
		{"empty key token", "Bearer " + signGateToken(t, jwt.SigningMethodHS256, []byte(""), gateClaims("admin")), ""},
	}
	for _, tc := range cases {
		if err := verifyLauncherAdminToken(tc.header, tc.secret); err == nil {
			t.Errorf("%s: expected rejection, got nil error", tc.name)
		}
	}
}

func TestResolveLauncherJWTSecret(t *testing.T) {
	long := strings.Repeat("a", 40)
	other := strings.Repeat("b", 40)
	short31 := strings.Repeat("c", 31)
	exact32 := strings.Repeat("d", 32)

	if _, err := resolveLauncherJWTSecret("", ""); err == nil {
		t.Error("empty env and config: expected error")
	}
	if _, err := resolveLauncherJWTSecret("   ", "  \t "); err == nil {
		t.Error("whitespace-only env and config: expected error")
	}
	if _, err := resolveLauncherJWTSecret(short31, ""); err == nil {
		t.Error("31-byte env secret: expected error")
	}
	if _, err := resolveLauncherJWTSecret("", short31); err == nil {
		t.Error("31-byte config secret: expected error")
	}
	if got, err := resolveLauncherJWTSecret(exact32, ""); err != nil || got != exact32 {
		t.Errorf("32-byte env secret: got err=%v", err)
	}
	if got, err := resolveLauncherJWTSecret("", long); err != nil || got != long {
		t.Errorf("config-only secret not returned: err=%v", err)
	}
	if got, err := resolveLauncherJWTSecret(long, other); err != nil || got != long {
		t.Errorf("env did not take precedence over config: err=%v", err)
	}
	if got, err := resolveLauncherJWTSecret("  "+long+"  ", ""); err != nil || got != long {
		t.Errorf("env value not trimmed: err=%v", err)
	}
	if _, err := resolveLauncherJWTSecret(short31, long); err == nil {
		t.Error("short env with long config: expected error (env wins, then fails closed)")
	}
	if _, err := resolveLauncherJWTSecret("", short31); err == nil || strings.Contains(err.Error(), short31) {
		t.Error("error must not contain the secret value")
	}
}

func TestLauncherCORSOriginAllowed(t *testing.T) {
	allow := parseLauncherCORSOrigins("https://app.knirv.example, https://ops.knirv.example ,,")
	allowed := []string{"https://app.knirv.example", "https://ops.knirv.example"}
	for _, o := range allowed {
		if !launcherCORSOriginAllowed(o, allow) {
			t.Errorf("exact origin %q not allowed", o)
		}
	}
	denied := []string{
		"", // empty origin
		"https://evil.example/https://app.knirv.example", // suffix match must not pass
		"evil-https://app.knirv.example",                 // suffix match must not pass
		"https://app.knirv.example.evil.com",             // prefix match must not pass
		"HTTPS://APP.KNIRV.EXAMPLE",                      // case must match
		"https://app.knirv.example/",                     // trailing slash is not exact
		"*",                                              // no wildcard
		"https://unlisted.knirv.example",
	}
	for _, o := range denied {
		if launcherCORSOriginAllowed(o, allow) {
			t.Errorf("origin %q must be denied", o)
		}
	}
	if launcherCORSOriginAllowed("https://app.knirv.example", nil) {
		t.Error("empty allowlist must deny every origin")
	}
	if launcherCORSOriginAllowed("https://x.example", parseLauncherCORSOrigins("*")) {
		t.Error("literal '*' entry must not act as a wildcard")
	}
}

func TestParseLauncherCORSOrigins(t *testing.T) {
	got := parseLauncherCORSOrigins(" a.example , b.example,, ,c.example ")
	want := []string{"a.example", "b.example", "c.example"}
	if len(got) != len(want) {
		t.Fatalf("parse length = %d (%v), want %d", len(got), got, len(want))
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("parse[%d] = %q, want %q", i, got[i], want[i])
		}
	}
	if n := len(parseLauncherCORSOrigins("")); n != 0 {
		t.Errorf("empty input parsed to %d entries", n)
	}
	if n := len(parseLauncherCORSOrigins(" , ,")); n != 0 {
		t.Errorf("separator-only input parsed to %d entries", n)
	}
}

func TestAdminGateRequiredForMethod(t *testing.T) {
	for _, m := range []string{http.MethodGet, http.MethodHead, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete, "PROPFIND", ""} {
		if !adminGateRequiredForMethod(m) {
			t.Errorf("method %q must be gated", m)
		}
	}
	if adminGateRequiredForMethod(http.MethodOptions) {
		t.Error("OPTIONS preflight must not be gated")
	}
}

func TestMonitorSecretConfigured(t *testing.T) {
	if monitorSecretConfigured("") {
		t.Error("empty secret must not count as configured")
	}
	for _, s := range []string{"   ", "\t", " \n\t ", "\r", "\v", "\f"} {
		if monitorSecretConfigured(s) {
			t.Errorf("whitespace-only secret %q must not count as configured", s)
		}
	}
	if !monitorSecretConfigured("x") {
		t.Error("one-byte non-empty secret must count as configured")
	}
	if !monitorSecretConfigured(strings.Repeat("e", 32)) {
		t.Error("non-empty secret must count as configured")
	}
}
