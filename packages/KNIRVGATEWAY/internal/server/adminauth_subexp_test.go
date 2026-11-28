package server

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

// Tests for the admin token sub and exp tightening (adminauth.go). The sub and exp
// checks run only after the signature verifies, so every case here signs with the
// real secret: these are hardening checks, not an auth bypass.

func subexpFreshExp() int64 { return time.Now().Add(time.Hour).Unix() }

// N3: a sub with a control (Cc) or format (Cf) character is refused, including
// characters that strings.TrimSpace does not strip.
func TestAdminSub_ControlAndFormatCharsRefused(t *testing.T) {
	secret := randomHex(t)
	t.Setenv("KNIRV_JWT_SECRET", secret)

	bad := map[string]string{
		"zero-width space only":     "\u200b",
		"zero-width space embedded": "adm\u200bin",
		"ZWNJ":                      "\u200c",
		"ZWJ":                       "\u200d",
		"word joiner":               "\u2060",
		"BOM":                       "\ufeff",
		"NUL":                       "\x00",
		"NUL embedded":              "a\x00b",
		"tab embedded":              "a\tb",
		"newline embedded":          "a\nb",
		"DEL":                       "\x7f",
		"C1 control (NEL)":          "\u0085",
	}
	for name, sub := range bad {
		t.Run(name, func(t *testing.T) {
			auth := "Bearer " + signAdminToken(t, jwt.SigningMethodHS256, secret,
				jwt.MapClaims{"role": "admin", "sub": sub, "exp": subexpFreshExp()})
			code, called := serveAdmin(t, http.MethodGet, auth)
			if code != http.StatusUnauthorized || called {
				t.Fatalf("status=%d called=%v, want 401 and not called", code, called)
			}
		})
	}
}

// N3: the sub length cap is 256 bytes. The cap counts bytes, not runes.
func TestAdminSub_LengthCap(t *testing.T) {
	secret := randomHex(t)
	t.Setenv("KNIRV_JWT_SECRET", secret)

	cases := map[string]struct {
		sub  string
		want int
	}{
		"256 ASCII bytes":          {strings.Repeat("a", 256), http.StatusOK},
		"257 ASCII bytes":          {strings.Repeat("a", 257), http.StatusUnauthorized},
		"85 CJK runes (255 bytes)": {strings.Repeat("界", 85), http.StatusOK},
		"86 CJK runes (258 bytes)": {strings.Repeat("界", 86), http.StatusUnauthorized},
		"1 MB sub":                 {strings.Repeat("a", 1<<20), http.StatusUnauthorized},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			auth := "Bearer " + signAdminToken(t, jwt.SigningMethodHS256, secret,
				jwt.MapClaims{"role": "admin", "sub": c.sub, "exp": subexpFreshExp()})
			code, called := serveAdmin(t, http.MethodGet, auth)
			if code != c.want || called != (c.want == http.StatusOK) {
				t.Fatalf("status=%d called=%v, want %d", code, called, c.want)
			}
		})
	}
}

// Ordinary subjects, including non-ASCII letters and a space, still pass.
func TestAdminSub_ValidSubjectsStillAccepted(t *testing.T) {
	secret := randomHex(t)
	t.Setenv("KNIRV_JWT_SECRET", secret)

	for _, sub := range []string{"test-admin", "admin@example.com", "用户-1", "a b", "op-1", "00000000-0000-4000-8000-000000000001"} {
		t.Run(sub, func(t *testing.T) {
			auth := "Bearer " + signAdminToken(t, jwt.SigningMethodHS256, secret,
				jwt.MapClaims{"role": "admin", "sub": sub, "exp": subexpFreshExp()})
			if code, called := serveAdmin(t, http.MethodGet, auth); code != http.StatusOK || !called {
				t.Fatalf("status=%d called=%v, want 200 and called", code, called)
			}
		})
	}
}

// N4: exp must be a JSON number. jwt/v5 also accepts a string, and those are refused.
// Null, boolean, array, object and NaN-like values are refused too, as is an exp far
// past the range jwt accepts.
func TestAdminExp_MustBeJSONNumber(t *testing.T) {
	secret := randomHex(t)
	t.Setenv("KNIRV_JWT_SECRET", secret)

	refused := map[string]any{
		"exp string":       "9999999999",
		"exp empty string": "",
		"exp NaN string":   "NaN",
		"exp bool":         true,
		"exp null":         nil,
		"exp array":        []int{1},
		"exp object":       map[string]int{"v": 1},
		"exp huge (1e20)":  float64(1e20),
	}
	for name, exp := range refused {
		t.Run(name, func(t *testing.T) {
			auth := "Bearer " + signAdminToken(t, jwt.SigningMethodHS256, secret,
				jwt.MapClaims{"role": "admin", "sub": "exp-test", "exp": exp})
			code, called := serveAdmin(t, http.MethodGet, auth)
			if code != http.StatusUnauthorized || called {
				t.Fatalf("status=%d called=%v, want 401 and not called", code, called)
			}
		})
	}
}

// N4: a numeric exp is accepted: an integer, an integral float, and a fractional
// number that jwt's NumericDate also reads. These were valid before and stay valid.
func TestAdminExp_NumberAccepted(t *testing.T) {
	secret := randomHex(t)
	t.Setenv("KNIRV_JWT_SECRET", secret)

	accepted := map[string]any{
		"exp int":              subexpFreshExp(),
		"exp integral float":   float64(subexpFreshExp()),
		"exp fractional float": float64(subexpFreshExp()) + 0.5,
	}
	for name, exp := range accepted {
		t.Run(name, func(t *testing.T) {
			auth := "Bearer " + signAdminToken(t, jwt.SigningMethodHS256, secret,
				jwt.MapClaims{"role": "admin", "sub": "exp-test", "exp": exp})
			if code, called := serveAdmin(t, http.MethodGet, auth); code != http.StatusOK || !called {
				t.Fatalf("status=%d called=%v, want 200 and called", code, called)
			}
		})
	}
}
