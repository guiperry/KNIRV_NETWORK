package cloudflare

// Tests for api.go's response logging. Each test swaps the stdlib logger, so
// none may call t.Parallel.

import (
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// Canaries. They are synthetic. apiCanaryKV is short enough that no generic
// secret-shape rule matches it, so only the sensitive-key rule can remove it.
const (
	apiCanaryTunnel = "CANARY-tunnel-token-5e1f0a9c3b7d"
	apiCanaryAPI    = "CANARY-api-token-0c9d8e7f6a5b"
	apiCanaryKV     = "CANARY-kv-9d2e4"
	apiCanaryB64    = "Q0FOQVJZLWI2NC1zZWNyZXQ0OEFCQ0Q"
	apiCanaryHex    = "9f3a7c2e8b1d4f6a0c5e7b9d"
)

var apiCanaries = []string{apiCanaryTunnel, apiCanaryAPI, apiCanaryKV, apiCanaryB64, apiCanaryHex}

// apiTestClient returns an API whose baseURL is a loopback server that replies
// with the given status and body.
func apiTestClient(t *testing.T, status int, body string) *API {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(srv.Close)
	return &API{token: apiCanaryAPI, httpClient: srv.Client(), baseURL: srv.URL}
}

// TestAPIDo2xxBodyNeverLogged: a successful body (here, a token response) is
// never logged. The log holds only the method, path, status, duration and size.
// do() still returns the body unchanged, and the query string is not logged.
func TestAPIDo2xxBodyNeverLogged(t *testing.T) {
	body := `{"success":true,"errors":[],"messages":[],"result":"` + apiCanaryTunnel + `"}`
	a := apiTestClient(t, http.StatusOK, body)
	buf := captureLog(t)
	log.SetFlags(0)

	endpoint := "/accounts/acct-1/cfd_tunnel/tid-1/token?access_token=" + apiCanaryB64
	resp, err := a.do("GET", endpoint, nil)
	if err != nil {
		t.Fatalf("do: %v", err)
	}
	if got, ok := resp.Result.(string); !ok || got != apiCanaryTunnel {
		t.Fatalf("do returned Result %#v, want the unchanged token", resp.Result)
	}
	out := buf.String()
	if leak, ok := ttw6Leak(out, apiCanaries...); ok {
		t.Fatalf("2xx log carries canary run %q:\n%s", leak, out)
	}
	if strings.Contains(out, "?") {
		t.Fatalf("query string logged:\n%s", out)
	}
	want := "cloudflare GET /accounts/acct-1/cfd_tunnel/tid-1/token → 200 in "
	if !strings.Contains(out, want) || !strings.Contains(out, "bytes)") {
		t.Fatalf("expected metadata line %q, got:\n%s", want, out)
	}
	if !strings.Contains(out, "(") || strings.Contains(out, ": {") {
		t.Fatalf("2xx line should carry no body:\n%s", out)
	}
}

// TestAPIDoErrorBodyRedactsJSONSecrets: a non-2xx JSON body with sensitive
// keys at several depths. The token endpoint is included, as it is the one
// that carries the tunnel token.
func TestAPIDoErrorBodyRedactsJSONSecrets(t *testing.T) {
	body := `{"success":false,"errors":[{"code":9109,"message":"bad"}],"messages":[],` +
		`"result":{"token":"` + apiCanaryKV + `","nested":[{"secret":"` + apiCanaryB64 + `"}]}}`
	for _, endpoint := range []string{
		"/accounts/acct-1/cfd_tunnel/tid-1/token",
		"/zones/zone-1/dns_records",
	} {
		a := apiTestClient(t, http.StatusBadRequest, body)
		buf := captureLog(t)
		log.SetFlags(0)
		if _, err := a.do("GET", endpoint, nil); err == nil {
			t.Fatalf("%s: do succeeded on a 400 response", endpoint)
		}
		out := buf.String()
		if leak, ok := ttw6Leak(out, apiCanaries...); ok {
			t.Fatalf("%s: error log carries canary run %q:\n%s", endpoint, leak, out)
		}
		if !strings.Contains(out, apiLogRedacted) {
			t.Fatalf("%s: expected a redaction marker:\n%s", endpoint, out)
		}
		if !strings.Contains(out, `"code":9109`) {
			t.Fatalf("%s: non-secret error code was dropped:\n%s", endpoint, out)
		}
	}
}

// TestAPIDoErrorBodyNonJSONRedactsSecrets: a non-2xx body that is not JSON. It
// carries a bearer credential, the client's own API token, a bare token-shaped
// run, and a sensitive key with a cut-off value.
func TestAPIDoErrorBodyNonJSONRedactsSecrets(t *testing.T) {
	body := "upstream: Bearer " + apiCanaryTunnel + " key=" + apiCanaryHex +
		" echo " + apiCanaryAPI + " stray \"token\": \"" + apiCanaryKV
	a := apiTestClient(t, http.StatusInternalServerError, body)
	buf := captureLog(t)
	log.SetFlags(0)
	if _, err := a.do("GET", "/accounts/acct-1/cfd_tunnel/tid-1/token", nil); err == nil {
		t.Fatal("do succeeded on a 500 response")
	}
	out := buf.String()
	if leak, ok := ttw6Leak(out, apiCanaries...); ok {
		t.Fatalf("non-JSON error log carries canary run %q:\n%s", leak, out)
	}
	if !strings.Contains(out, "Bearer "+apiLogRedacted) {
		t.Fatalf("bearer credential not redacted:\n%s", out)
	}
}

// TestAPIDoErrorBodyTruncated: an error excerpt is cut to apiLogErrorBodyMax.
func TestAPIDoErrorBodyTruncated(t *testing.T) {
	body := strings.Repeat("a ", 2500) + "tail"
	a := apiTestClient(t, http.StatusServiceUnavailable, body)
	buf := captureLog(t)
	log.SetFlags(0)
	if _, err := a.do("GET", "/user/tokens/verify", nil); err == nil {
		t.Fatal("do succeeded on a 503 response")
	}
	out := strings.TrimSuffix(buf.String(), "\n")
	i := strings.Index(out, "bytes): ")
	if i < 0 {
		t.Fatalf("no excerpt in log:\n%s", out)
	}
	excerpt := out[i+len("bytes): "):]
	if !strings.HasSuffix(excerpt, "...(truncated)") {
		t.Fatalf("excerpt not marked truncated: %q", excerpt)
	}
	if n := len(strings.TrimSuffix(excerpt, "...(truncated)")); n > apiLogErrorBodyMax {
		t.Fatalf("excerpt is %d bytes, want at most %d", n, apiLogErrorBodyMax)
	}
}

// TestRedactAPIBodyHostile runs the redactor on bodies that try to slip a
// secret past a simple pattern, and checks that no canary survives.
func TestRedactAPIBodyHostile(t *testing.T) {
	cases := map[string]string{
		"nested-object":   `{"a":{"b":[{"token":"` + apiCanaryKV + `"}]}}`,
		"top-array":       `[{"TOKEN":"` + apiCanaryKV + `"},"x"]`,
		"escaped-quote":   `{"token":"\"` + apiCanaryKV + `\""}`,
		"authorization":   `{"Authorization":"Bearer ` + apiCanaryTunnel + `"}`,
		"unterminated":    `oops "token": "` + apiCanaryKV,
		"object-cut-off":  `{"result": {"token": "` + apiCanaryKV,
		"bare-run":        `token=` + apiCanaryTunnel,
		"escaped-in-text": `"result":"abc\"` + apiCanaryKV,
		"api-key-field":   `{"api_key":"` + apiCanaryB64 + `","x":1}`,
		"hex-and-api":     `{"note":"` + apiCanaryHex + ` ` + apiCanaryAPI + `"}`,
		"deep-array":      `{"result":[[[{"secret":"` + apiCanaryKV + `"}]]]}`,
		"huge-straddle":   strings.Repeat("y", apiLogRedactInputMax-6) + `"token":"` + apiCanaryKV + `"`,
		"huge-past-cap":   strings.Repeat("y", apiLogRedactInputMax+10) + `{"token":"` + apiCanaryKV + `"}`,
	}
	for name, body := range cases {
		out := redactAPIBody([]byte(body), []string{apiCanaryAPI})
		if leak, ok := ttw6Leak(out, apiCanaries...); ok {
			t.Fatalf("%s: canary run %q survives:\n%.400s", name, leak, out)
		}
	}
}

// TestRedactAPIBodyKeepsNonSecretText checks the redactor does not blank out
// ordinary error text.
func TestRedactAPIBodyKeepsNonSecretText(t *testing.T) {
	out := redactAPIBody([]byte(`{"success":false,"errors":[{"code":10000,"message":"Authentication error"}]}`), nil)
	for _, want := range []string{"Authentication error", `"code":10000`, `"success":false`} {
		if !strings.Contains(out, want) {
			t.Fatalf("redactor dropped %q from %s", want, out)
		}
	}
}

// TestRedactAPIBodyControlDetectsLeak: the detector flags a raw canary, so the
// checks above are not passing for lack of a detector.
func TestRedactAPIBodyControlDetectsLeak(t *testing.T) {
	if _, ok := ttw6Leak("x "+apiCanaryKV+" y", apiCanaries...); !ok {
		t.Fatal("detector missed a raw canary")
	}
}

// TestRedactAPIBodyEscapedKeys: a sensitive key written with \u escapes is
// redacted on the raw-text path, for malformed JSON and for a body over the scan
// cap. The value is short, so only the key rule can remove it.
func TestRedactAPIBodyEscapedKeys(t *testing.T) {
	const short = "SECRET12CHARS"
	cases := map[string]string{
		"raw-malformed": `{"meta":{"\u0074oken":"` + short + `"}}}garbage`,
		"raw-over-cap": `{"meta":{"\u0074oken":"` + short + `"},"pad":[` +
			strings.Repeat(`"x",`, apiLogRedactInputMax/4) + `1]}`,
	}
	for name, body := range cases {
		out := redactAPIBody([]byte(body), nil)
		if strings.Contains(out, short) {
			t.Fatalf("%s: escaped sensitive key leaks its value:\n%.300s", name, out)
		}
	}
}

// TestRedactAPIBodySplitByEscape: a 32-character run with one \u escape in the
// middle is one run. Each half is under 20 characters, so the run rule can only
// see it after the escape is decoded.
func TestRedactAPIBodySplitByEscape(t *testing.T) {
	body := `{"message":"ABCDEFGHIJKLMNOPQRS\u0054UVWXYZabcdef"}}}garbage`
	out := redactAPIBody([]byte(body), nil)
	if strings.Contains(out, "ABCDEFGHIJKLMNOPQRS") {
		t.Fatalf("run split by an escape leaks its first half:\n%s", out)
	}
}

// TestAPIDoErrorMessageRedacted: a secret echoed in errors[].message reaches
// neither the returned error nor the log. Here the message is a success:false
// response on a 400 status.
func TestAPIDoErrorMessageRedacted(t *testing.T) {
	body := `{"success":false,"errors":[{"code":9109,"message":"bad credential ` +
		apiCanaryAPI + ` and ` + apiCanaryTunnel + `"}],"messages":[]}`
	a := apiTestClient(t, http.StatusBadRequest, body)
	buf := captureLog(t)
	log.SetFlags(0)
	_, err := a.do("GET", "/zones/zone-1/dns_records", nil)
	if err == nil {
		t.Fatal("do succeeded on a success:false response")
	}
	if !strings.Contains(err.Error(), "[9109]") {
		t.Fatalf("error code dropped: %v", err)
	}
	if leak, ok := ttw6Leak(err.Error(), apiCanaries...); ok {
		t.Fatalf("returned error carries canary run %q: %v", leak, err)
	}
	if leak, ok := ttw6Leak(buf.String(), apiCanaries...); ok {
		t.Fatalf("log carries canary run %q:\n%s", leak, buf.String())
	}
}

// TestAPIDoParseErrorOmitsByte: a body that is not JSON reports the offset of
// the failure, not the byte that encoding/json quotes in its message.
func TestAPIDoParseErrorOmitsByte(t *testing.T) {
	a := apiTestClient(t, http.StatusOK, apiCanaryKV)
	_, err := a.do("GET", "/user/tokens/verify", nil)
	if err == nil {
		t.Fatal("do accepted a body that is not JSON")
	}
	if !strings.HasPrefix(err.Error(), "parse response: invalid JSON at byte offset ") {
		t.Fatalf("unexpected parse error: %v", err)
	}
	if strings.Contains(err.Error(), "'C'") || strings.Contains(err.Error(), "character") {
		t.Fatalf("parse error quotes the body byte: %v", err)
	}
	if leak, ok := ttw6Leak(err.Error(), apiCanaries...); ok {
		t.Fatalf("parse error carries canary run %q: %v", leak, err)
	}
}

// TestRedactFreeTextRunThreshold pins the generic run rule at 20 characters: a
// run of 19 is kept, and runs of 20 and 21 are replaced.
func TestRedactFreeTextRunThreshold(t *testing.T) {
	for _, n := range []int{19, 20, 21} {
		run := strings.Repeat("a", n)
		out := redactFreeText("x "+run+" y", nil)
		redacted := strings.Contains(out, apiLogRedacted)
		if want := n >= 20; redacted != want {
			t.Errorf("run of %d characters: redacted=%v, want %v (%q)", n, redacted, want, out)
		}
	}
}

// TestAPIDoBearerCredentialWithTilde: a bearer credential with "~" is outside
// the generic run class, so only the explicit bearer rule removes it.
func TestAPIDoBearerCredentialWithTilde(t *testing.T) {
	a := apiTestClient(t, http.StatusUnauthorized, `{"message":"invalid authorization: Bearer s3cr~t-val"}`)
	buf := captureLog(t)
	log.SetFlags(0)
	_, _ = a.do("GET", "/x", nil)
	if strings.Contains(buf.String(), "s3cr~t-val") {
		t.Fatalf("bearer credential with ~ leaks:\n%s", buf.String())
	}
}

// TestAPIDoShortClientTokenRedacted: the client's own 16-character token is
// shorter than the run threshold, so only the client-secret rule removes it.
// The keyed form is also checked, though the key rule alone covers that one.
func TestAPIDoShortClientTokenRedacted(t *testing.T) {
	const short = "PLAINTEXT16CHRS"
	for name, body := range map[string]string{
		"unkeyed": `{"message":"you sent tok:` + short + ` ok"}`,
		"keyed":   `{"token":"` + short + `"}`,
	} {
		a := apiTestClient(t, http.StatusBadRequest, body)
		a.token = short
		buf := captureLog(t)
		log.SetFlags(0)
		_, _ = a.do("GET", "/x", nil)
		if strings.Contains(buf.String(), short) {
			t.Fatalf("%s: client token leaks:\n%s", name, buf.String())
		}
	}
}

// TestRedactAPIBodyEscapedQuoteInSecret: a secret that holds an escaped quote
// must not end its redaction at the quote. The tail after the quote is short,
// so only the sensitive-key rule can remove it. E1 is the regression: a \u0022
// escape used to decode to a raw quote, which ended the value early.
func TestRedactAPIBodyEscapedQuoteInSecret(t *testing.T) {
	const tail = "short-tail-7"
	bs := `\`
	cases := map[string]string{
		"E1-u0022-malformed":           `{"token":"ZZZ` + bs + `u0022` + tail + `"}x`,
		"E1b-escaped-quote":            `{"token":"ZZZ` + bs + `"` + tail + `"}x`,
		"E1c-escaped-key":              `{` + bs + `"token` + bs + `":` + bs + `"ZZZ` + bs + `"` + tail + `"}x`,
		"E1d-u0022-key-form":           `{` + bs + `u0022token` + bs + `u0022:` + bs + `u0022ZZZ` + bs + `u0022` + tail + `"}`,
		"E3-escaped-quote-opens-value": `{\"token\":\"ab cd tail-99\"}x`,
		"E3b-u0022-opens-value":        `{"token":\u0022ab cd tail-99\u0022}x`,
		"E1f-raw-quote-in-secret":      `{"token":"ZZZ"short-tail-7"}x`,
		"E1e-u0022-in-value":           `{"token":"ZZZ` + bs + `u0022` + tail + `" ,"x":1}garbage`,
	}
	for name, body := range cases {
		out := redactAPIBody([]byte(body), nil)
		if strings.Contains(out, "tail-") {
			t.Fatalf("%s: tail after an escaped quote leaks:\n%s", name, out)
		}
	}
}

// TestRedactAPIBodyFormSecrets: a form or header style secret in a non-JSON
// body is redacted by its key, whatever its length, up to the delimiter.
func TestRedactAPIBodyFormSecrets(t *testing.T) {
	cases := map[string]struct{ body, leak, keep string }{
		"api_key-colon":      {"oops api_key: abcdef\nnext", "abcdef", "next"},
		"token-equals-amp":   {"token=abc&x=1", "abc", "x=1"},
		"password-quoted":    {`password: "a b c" tail`, "a b c", "tail"},
		"secret-semicolon":   {"secret=zz;ok", "zz", "ok"},
		"auth-bearer-short":  {"Authorization: Bearer shorttok end", "shorttok", "end"},
		"client_secret-eq":   {"client_secret=xy, done", "xy", "done"},
		"api-key-dash-colon": {"api-key: qq}", "qq", "}"},
	}
	for name, c := range cases {
		out := redactAPIBody([]byte(c.body), nil)
		if strings.Contains(out, c.leak) {
			t.Fatalf("%s: form secret %q leaks:\n%s", name, c.leak, out)
		}
		if !strings.Contains(out, c.keep) {
			t.Fatalf("%s: text %q after the secret was dropped:\n%s", name, c.keep, out)
		}
	}
}

// TestRedactAPIBodyPercentEncodedKey: a URL-encoded key (%74oken) and value are
// redacted like their decoded forms. The value is short and followed by &, so
// the run rule alone cannot remove it.
func TestRedactAPIBodyPercentEncodedKey(t *testing.T) {
	cases := map[string]string{
		"pct-key-amp":   "%74oken=abc&x=1",
		"pct-key-colon": "%74oken: abc\n",
		"pct-value":     "token=%61%62%63&y=2",
	}
	for name, body := range cases {
		out := redactAPIBody([]byte(body), nil)
		for _, leak := range []string{"abc", "%61%62%63"} {
			if strings.Contains(out, leak) {
				t.Fatalf("%s: percent-encoded secret %q leaks:\n%s", name, leak, out)
			}
		}
	}
}

// FuzzRedactAPIBodyCanary: a 40-character canary is planted in an error body
// with arbitrary text on each side. No 10-character piece of the canary may
// survive in the logged excerpt, and the redactor must not panic.
func FuzzRedactAPIBodyCanary(f *testing.F) {
	prefixes := []string{``, `{"token":"`, `{\"token\":\"`, `token=`, `%74oken=`, `api_key: `, `\u0074oken\u0022:\u0022`, `\u004`, `Bearer `, `{"a":["`, `\u0022`, `%22`}
	suffixes := []string{``, `"}`, `\"}`, `&x=1`, `"}garbage`, `\u0022`, `%22}`}
	for _, p := range prefixes {
		for _, s := range suffixes {
			f.Add(p, s)
		}
	}
	f.Fuzz(func(t *testing.T, prefix, suffix string) {
		out := redactAPIBody([]byte(prefix+apiFuzzCanary+suffix), nil)
		for i := 0; i+10 <= len(apiFuzzCanary); i++ {
			if strings.Contains(out, apiFuzzCanary[i:i+10]) {
				t.Fatalf("canary piece survives for prefix %q suffix %q:\n%s", prefix, suffix, out)
			}
		}
	})
}

const apiFuzzCanary = "K7n2Qz9Lp4Wx8Rv3Tb6Yc1Ms5Jd0Hf2Gg7Ab9Ce"

// TestRedactAPIBodyDoubleEncoded: a JSON body held in a string value (a
// double-encoded error) has its sensitive keys removed too. The value is short.
func TestRedactAPIBodyDoubleEncoded(t *testing.T) {
	const short = "SHORT16CHARSxyz"
	body := `{"message":"{\"token\":\"` + short + `\"}"}`
	out := redactAPIBody([]byte(body), nil)
	if strings.Contains(out, short) {
		t.Fatalf("double-encoded token leaks:\n%s", out)
	}
}

// redactPieceLeaks reports the first 10-character piece of canary that survives
// in out. It is self-contained, so these tests do not depend on other helpers.
func redactPieceLeaks(out, canary string) (string, bool) {
	for i := 0; i+10 <= len(canary); i++ {
		if strings.Contains(out, canary[i:i+10]) {
			return canary[i : i+10], true
		}
	}
	return "", false
}

// TestRedactAPIBodyPercentDoesNotEndValue (F2): a percent escape of a delimiter
// (%22 quote, %2c comma, %7d brace) inside a secret must not end its redaction.
// Only unreserved characters are decoded, so the escape stays text in the value.
func TestRedactAPIBodyPercentDoesNotEndValue(t *testing.T) {
	const canary = "Qx7Vb3Nm9Lk2Pw8Rt5Zc4Hj"
	cases := map[string]string{
		"pct-quote-in-value": `TOKEN:\"Qx7V%22b3Nm9Lk2Pw8Rt5Zc4Hj`,
		"pct-comma-in-value": "token: Qx7Vb3Nm9%2cLk2Pw8Rt5Zc4Hj",
		"pct-brace-in-value": "token: Qx7Vb3Nm9%7dLk2Pw8Rt5Zc4Hj tail-end",
		"pct-quote-json":     `{"token":"Qx7Vb3Nm9%22Lk2Pw8Rt5Zc4Hj"}x`,
	}
	for name, body := range cases {
		out := redactAPIBody([]byte(body), nil)
		if leak, ok := redactPieceLeaks(out, canary); ok {
			t.Fatalf("%s: secret piece %q survives:\n%s", name, leak, out)
		}
	}
}

// TestRedactAPIBodyPercentKeyStillDecoded (F2): unreserved escapes still decode
// for key matching, so an escaped key is redacted.
func TestRedactAPIBodyPercentKeyStillDecoded(t *testing.T) {
	const short = "SHORTKEY17CHARSxy"
	for name, body := range map[string]string{
		"pct-underscore": "api%5fkey: " + short + " end",
		"pct-dash":       "api%2dkey: " + short + " end",
	} {
		out := redactAPIBody([]byte(body), nil)
		if strings.Contains(out, short) {
			t.Fatalf("%s: escaped key leaks its value:\n%s", name, out)
		}
	}
}

// TestRedactAPIBodyFormBareRunThroughQuote (F3): a bare form value in a
// malformed body continues through a quote, so the tail after it is redacted.
func TestRedactAPIBodyFormBareRunThroughQuote(t *testing.T) {
	const canary = "Qx7Vb3Nm9Lk2Pw8Rt5Zc4Hj"
	cases := map[string]string{
		"password-quote-mid": `{"password"=Q"x7Vb3Nm9"Lk2Pw8Rt5Zc4Hj"}`,
		"token-quote-tail":   `{"x":1,"TOKEN:Qx7Vb3Nm9Lk2P"w8Rt5Zc4Hjgarbage`,
	}
	for name, body := range cases {
		out := redactAPIBody([]byte(body), nil)
		if leak, ok := redactPieceLeaks(out, canary); ok {
			t.Fatalf("%s: secret piece %q survives:\n%s", name, leak, out)
		}
	}
}

// TestRedactAPIBodyJSONSensitiveKeySubstring (F1): a JSON key that contains a
// sensitive word is redacted, whatever its separator or case. The secret is 17
// characters, under the run threshold, so only the key rule can remove it.
func TestRedactAPIBodyJSONSensitiveKeySubstring(t *testing.T) {
	const short = "SHORTKEY17CHARSxy"
	keys := []string{"api-key", "api_key", "apikey", "client_secret", "access_token",
		"refresh_token", "private_key", "tunnel_token", "Authorization", "password",
		"credentials", "result", "secret"}
	for _, k := range keys {
		body := `{"` + k + `":"` + short + `","x":1}`
		out := redactAPIBody([]byte(body), nil)
		if strings.Contains(out, short) {
			t.Fatalf("key %q: value leaks:\n%s", k, out)
		}
	}
	nested := `{"error":{"api-key":"` + short + `"}}`
	if out := redactAPIBody([]byte(nested), nil); strings.Contains(out, short) {
		t.Fatalf("nested api-key leaks:\n%s", out)
	}
}

// TestRedactAPIBodyOrdinaryKeysReadable (F1): keys in Cloudflare's normal
// responses that hold ids, names and counts stay readable for debugging.
func TestRedactAPIBodyOrdinaryKeysReadable(t *testing.T) {
	body := `{"success":false,"errors":[{"code":7003,"message":"no route","id":"e-1"}],"messages":["ok"],` +
		`"result_info":{"page":1,"per_page":20,"total_count":3},"id":"tun-1","name":"knirv-tunnel","status":"healthy"}`
	out := redactAPIBody([]byte(body), nil)
	for _, want := range []string{`"id":"tun-1"`, `"id":"e-1"`, `"name":"knirv-tunnel"`, `"status":"healthy"`, `"success":false`, `"total_count":3`, `"per_page":20`, `"code":7003`} {
		if !strings.Contains(out, want) {
			t.Fatalf("ordinary key text %q was redacted:\n%s", want, out)
		}
	}
}

// TestRedactAPIBodyFormResultAndCredentials (F4): the form rule covers result
// and credentials, as the JSON rule does.
func TestRedactAPIBodyFormResultAndCredentials(t *testing.T) {
	const short = "SHORTKEY17CHARSxy"
	for name, body := range map[string]string{
		"result-form":      "oops result=" + short + " end",
		"credentials-form": "oops credentials: " + short + " end",
	} {
		out := redactAPIBody([]byte(body), nil)
		if strings.Contains(out, short) || !strings.Contains(out, " end") {
			t.Fatalf("%s: form secret leaks or tail dropped:\n%s", name, out)
		}
	}
}

// TestRedactAPIBodyQuotedValueBackToQuoteEscape (X7 killer): an escaped "
// must stay escape text, so the value runs past it.
func TestRedactAPIBodyQuotedValueBackToQuoteEscape(t *testing.T) {
	bs := `\`
	body := `{"token":"AB` + bs + `u0022,CDEFGHIJKLMNOPQRS"}x`
	out := redactAPIBody([]byte(body), nil)
	if strings.Contains(out, "CDEFGHIJKLMNOPQRS") {
		t.Fatalf("value after an escaped quote leaks:\n%s", out)
	}
}

// TestRedactAPIBodyStringValueFormSecret (X8 killer): a form secret inside a
// JSON string value (a double-encoded message) is redacted.
func TestRedactAPIBodyStringValueFormSecret(t *testing.T) {
	const short = "SHORT16CHARSxyz"
	body := `{"message":"api_key: ` + short + `"}`
	out := redactAPIBody([]byte(body), nil)
	if strings.Contains(out, short) {
		t.Fatalf("form secret in a string value leaks:\n%s", out)
	}
}

// TestRedactAPIBodySingleQuotedFormValue (X10 killer): a single-quoted form
// value is redacted to its closing quote.
func TestRedactAPIBodySingleQuotedFormValue(t *testing.T) {
	const short = "SHORT16CHARSxyz"
	body := `password: 'abc ` + short + `'`
	out := redactAPIBody([]byte(body), nil)
	if strings.Contains(out, short) {
		t.Fatalf("single-quoted form value leaks:\n%s", out)
	}
}

// TestRedactAPIBodyRawKeySubstring (X14 killer): in a malformed body, a key that
// holds a sensitive word inside it is redacted on the raw-text path too. Its
// value here is an object, which only the raw key rule replaces (to the end of
// the text); the form rule does not match a key with a suffix like -meta.
func TestRedactAPIBodyRawKeySubstring(t *testing.T) {
	const short = "SHORTKEY17CHARSxy"
	body := `{"x-token-meta":{"v":"` + short + `"}}garbage`
	out := redactAPIBody([]byte(body), nil)
	if strings.Contains(out, short) {
		t.Fatalf("raw-text key with a sensitive word leaks its value:\n%s", out)
	}
}

// TestRedactAPIBodyBearerBeforeKeyRules (X17 killer): a bearer credential that
// follows a key with a quote is redacted whole, so no key rule ends on the word
// Bearer and leaves the credential showing.
func TestRedactAPIBodyBearerBeforeKeyRules(t *testing.T) {
	const canary = "Qx7Vb3Nm9Lk2Pw8Rt5Zc4Hj"
	body := `"token": "Bearer ` + canary + `]tail"x"`
	out := redactAPIBody([]byte(body), nil)
	if leak, ok := redactPieceLeaks(out, canary); ok {
		t.Fatalf("bearer credential after a quoted key survives (%q):\n%s", leak, out)
	}
}

// TestRedactAPIBodyKeyValueClippedAtNextKey (X18 killer): a quoted value that
// runs to the next sensitive key's quote is cut there, so that key's value is
// still redacted.
func TestRedactAPIBodyKeyValueClippedAtNextKey(t *testing.T) {
	const canary = "Qx7Vb3Nm9Lk2Pw8Rt5Zc4Hj"
	body := `{"xtoken":" ` + canary + `}, "secret": " ` + canary + `&y=2`
	out := redactAPIBody([]byte(body), nil)
	if leak, ok := redactPieceLeaks(out, canary); ok {
		t.Fatalf("value after the next sensitive key survives (%q):\n%s", leak, out)
	}
}

// killerCanary is the synthetic secret for the killer inputs below.
const killerCanary = "Qx7Vb3Nm9Lk2Pw8Rt5Zc4Hj"

// TestRedactAPIBodyKillerBearerPreStep (X17 killers): each input leaks its
// credential if the Bearer pre-step is removed. The pre-step must redact the
// whole credential, so no piece of the canary may survive.
func TestRedactAPIBodyKillerBearerPreStep(t *testing.T) {
	inputs := []string{
		`"%74oken:bearer "Qx7Vb3Nm9L`,
		`tok en = Bearer \Qx7Vb3Nm9Lk`,
		`""token":Bearer Qx7Vb3Nm9Lk`,
	}
	for i, in := range inputs {
		out := redactAPIBody([]byte(in), nil)
		if leak, ok := redactPieceLeaks(out, killerCanary); ok {
			t.Errorf("killer %d leaks %q: out=%q", i, leak, out)
		}
	}
}

// TestRedactAPIBodyKillerNextKeyClip (X18 killers): each input leaks a value if
// the next-key clip is removed. The value must stop at the next sensitive key,
// so no piece of the canary may survive.
func TestRedactAPIBodyKillerNextKeyClip(t *testing.T) {
	inputs := []string{
		`"result" : " Qx7Vb3Nm9Lk2Pw8Rt5Zc4Hj}, "TOKEN" : " Qx7Vb3Nm9Lk2`,
		`x=, "api-key":"Bearer Qx7}Vb3Nm9Lk{2Pw8Rt5Zc4Hj"token":" Qx7Vb3Nm9L`,
		`["api_key" : " Qx7Vb3Nm9Lk2Pw8Rt5Zc4Hj"TOKEN": ""\Qx7Vb3Nm9Lk2Pw8R`,
	}
	for i, in := range inputs {
		out := redactAPIBody([]byte(in), nil)
		if leak, ok := redactPieceLeaks(out, killerCanary); ok {
			t.Errorf("killer %d leaks %q: out=%q", i, leak, out)
		}
	}
}

// TestRedactAPIBodyRealFormatTokenSplitByQuotes: a 120-character real-format
// token (base64-shaped, as a tunnel token is) split by a quote, an escaped
// quote or a single quote inside a malformed body, with or without a Bearer
// prefix, must not survive in part.
func TestRedactAPIBodyRealFormatTokenSplitByQuotes(t *testing.T) {
	tok := realFormatCanary
	if len(tok) != 120 {
		t.Fatalf("fixture token is %d chars, want 120", len(tok))
	}
	bodies := []string{
		`{"message":"Bearer ` + tok[:50] + `\"` + tok[50:90] + `'` + tok[90:] + `"}`,
		`token=\"` + tok[:40] + `\"` + tok[40:80] + `'` + tok[80:],
		`x=Bearer ` + tok[:30] + `'` + tok[30:] + `" , "y":"1`,
		`err: "` + tok[:60] + `\"` + tok[60:] + `"`,
	}
	for i, body := range bodies {
		out := redactAPIBody([]byte(body), nil)
		if leak, ok := redactPieceLeaks(out, tok); ok {
			t.Errorf("body %d leaks %q: out=%q", i, leak, out)
		}
	}
}

// realFormatCanary is a synthetic 120-character real-format token (base64 shape,
// as a tunnel token is). No 10-character piece of it may survive a redaction.
const realFormatCanary = "Zq3Lm8Rt2Vb9Nx4Kp7Wc1Hd5Jf6Gs0Ya8Ue2Ti4Oo9Ra3Ss6Dk1Lh7Fg5Ca0Mn4Bx8Vz2Qw6Ey9Up3Ir7Ol1Ka5Js2Hd8Gf4Da0Xz6Cv9Bn3Mq7We1Rt5YuP"

// TestRedactAPIBodyJoinedRunAcrossQuotes: the pieces of a credential split by
// quotes are each 15 characters, under the 20-character run rule. Only the
// joined rule (a run continues across a quote separator) redacts them. The body
// is raw text, not JSON, so the raw-text path is the one under test.
func TestRedactAPIBodyJoinedRunAcrossQuotes(t *testing.T) {
	tok := realFormatCanary
	body := `note ` + tok[:15] + `"` + tok[15:30] + `'` + tok[30:45] + `"` + tok[45:] + ` end`
	out := redactAPIBody([]byte(body), nil)
	if leak, ok := redactPieceLeaks(out, tok); ok {
		t.Fatalf("quote-split credential survives (%q): out=%q", leak, out)
	}
}

// TestRedactAPIBodyJoinedRunAcrossPercentEscape: a credential split by a %22
// escape. Each piece is under 20 characters; the escape's digits count as
// token characters, so the joined credential is 23 and is redacted.
func TestRedactAPIBodyJoinedRunAcrossPercentEscape(t *testing.T) {
	out := redactAPIBody([]byte("note Qx7Vb3Nm9Lk2%22Pw8Rt5Zc4Hj end"), nil)
	if leak, ok := redactPieceLeaks(out, killerCanary); ok {
		t.Fatalf("%%22-split credential survives (%q): out=%q", leak, out)
	}
}

// TestRedactAPIBodyHyphenCountsAsRunCharacter: a 20-character run whose last
// character is a hyphen. The hyphen is a token character, so the run is
// redacted. Without it the run is 19 characters and survives.
func TestRedactAPIBodyHyphenCountsAsRunCharacter(t *testing.T) {
	out := redactAPIBody([]byte("note Qx7Vb3Nm9Lk2Pw8Rt5Z- end"), nil)
	if strings.Contains(out, "Qx7Vb3Nm9L") {
		t.Fatalf("20-character run ending in a hyphen survives: out=%q", out)
	}
}

// TestRedactAPIBodyBearerJoinsAcrossQuote: a Bearer credential split by a
// single quote, with a remainder under 20 characters. The Bearer rule must take
// the remainder too, not stop at the quote.
func TestRedactAPIBodyBearerJoinsAcrossQuote(t *testing.T) {
	tok := realFormatCanary
	body := "x=Bearer " + tok[:40] + "'" + tok[40:52] + "&z=1"
	out := redactAPIBody([]byte(body), nil)
	if leak, ok := redactPieceLeaks(out, tok); ok {
		t.Fatalf("Bearer credential after a quote survives (%q): out=%q", leak, out)
	}
}

// TestRedactAPIBodyJSONStringKeyBeforeLongRun (J4 killer): a malformed JSON
// string whose token value is split by quote and escape. If the long-run rule
// ran before the key and form rules, its span would cut the value short and
// the rest of the credential would show. The long-run rule runs last.
func TestRedactAPIBodyJSONStringKeyBeforeLongRun(t *testing.T) {
	body := "{\"errors\":\"token: Zq3Lm8Rt2Vb9Nx%224Kp7Wc1\\\\Hd5Jf6Gs0\\\\Ya8Ue2Ti4Oo9RBearer a3;S%2cs6Dk1L'h7Fg5Ca0Mn4Bx8Vz2Qw6Ey9Up3Ir;7OBearer l1K'a5Js2Hd8Gf4Da0Xz6Cv9Bn3Mq7We1Rt5\\nYuP\",\"success\":false}"
	out := redactAPIBody([]byte(body), nil)
	if leak, ok := redactPieceLeaks(out, realFormatCanary); ok {
		t.Fatalf("token after a key in a JSON string survives (%q): out=%q", leak, out)
	}
}

// TestRedactAPIBodyBearerCredentialWithBearerWord (M1 killer): a bearer
// credential split by a quote and a literal "bearer" word is redacted whole. The
// earlier cut at the second word left the tail of the credential showing.
func TestRedactAPIBodyBearerCredentialWithBearerWord(t *testing.T) {
	out := redactAPIBody([]byte("Bearer Qx7Vb3Nm9L'bearer'k2Pw8Rt5Zc4Hj"), nil)
	if leak, ok := redactPieceLeaks(out, killerCanary); ok {
		t.Fatalf("credential split by a quote and a bearer word leaks %q: out=%q", leak, out)
	}
	if out != "Bearer [redacted]" {
		t.Fatalf("want the whole credential replaced, got %q", out)
	}
}

// TestRedactAPIBodyBearerTwoQuotedTokens: accepted residual (owner ruling). A
// quoted value after Bearer is one credential and is redacted. The second quoted
// token follows a space, so it is a separate value of 13 characters: below the
// 20-character run rule, and kept. The output is pinned so a change shows up.
func TestRedactAPIBodyBearerTwoQuotedTokens(t *testing.T) {
	out := redactAPIBody([]byte("Bearer 'Qx7Vb3Nm9L' 'k2Pw8Rt5Zc4Hj'"), nil)
	if want := "Bearer [redacted] 'k2Pw8Rt5Zc4Hj'"; out != want {
		t.Fatalf("got %q, want the pinned residual %q", out, want)
	}
}

// TestRedactAPIBodyJoinedRunDirectKillers (M2, M3, M7 killers): each input
// redacts only if the separator or the underscore is counted as the joined rule
// requires. The repo suite did not cover these three.
func TestRedactAPIBodyJoinedRunDirectKillers(t *testing.T) {
	cases := map[string]string{
		"escaped-quote-separator": `note Qx7Vb3Nm9L\"k2Pw8Rt5Zc4Hj end`,
		"single-quote-separator":  "note Qx7Vb3Nm9L'k2Pw8Rt5Zc4Hj end",
		"underscore-is-counted":   "note Qx7Vb3Nm9Lk2Pw8Rt5Z_ end",
	}
	for name, in := range cases {
		out := redactAPIBody([]byte(in), nil)
		if strings.Contains(out, "Qx7Vb3Nm9L") {
			t.Fatalf("%s: 20-character joined run survives: out=%q", name, out)
		}
	}
}

// TestRedactAPIBodyLongRunScanKeepsShortRuns: the scanner must not redact a
// span whose counted length is under 20, even when separators join it.
func TestRedactAPIBodyLongRunScanKeepsShortRuns(t *testing.T) {
	const in = `note Qx7Vb3Nm9\"k2Pw8Rt5Z end`
	if out := redactAPIBody([]byte(in), nil); !strings.Contains(out, "Qx7Vb3Nm9") {
		t.Fatalf("19-character joined run was redacted: out=%q", out)
	}
}

// genAPIBody repeats unit to exactly size bytes.
func genAPIBody(unit string, size int) []byte {
	return []byte(strings.Repeat(unit, size/len(unit)+1)[:size])
}

// apiTimingUnits are the hostile repeating shapes used by the timing tests.
var apiTimingUnits = map[string]string{
	"quotes":        `"`,
	"escaped-quote": `\"`,
	"pct22":         `%22`,
	"bearer":        `Bearer `,
	"a-escaped":     `a\"`,
	"quote-char":    `"a`,
	"apos-char":     `'a`,
	"u0022":         `"`,
	"invalid-utf8":  "\xff\xfe",
	"nul":           "\x00a",
	"nest":          "[",
}

// TestRedactAPIBodyLinearTiming: the redactor is linear. Each adversarial input
// finishes well under a generous bound, and bodies over the scan limit return
// at once. The earlier regex-based join took 25 s on 48 KB of quotes. The
// bound scales with raceFactor (see api_race_*_test.go): -race instrumentation
// slows the scan several-fold, so the wall-clock bound is not the same there.
func TestRedactAPIBodyLinearTiming(t *testing.T) {
	bound := time.Duration(raceFactor) * 2 * time.Second
	units := apiTimingUnits
	sizes := []int{48 << 10, 1 << 20, 4 << 20}
	for name, unit := range units {
		for _, size := range sizes {
			body := genAPIBody(unit, size)
			start := time.Now()
			_ = redactAPIBody(body, nil)
			if d := time.Since(start); d > bound {
				t.Errorf("%s at %d bytes took %s, bound %s", name, size, d, bound)
			}
		}
	}
	nest := []byte(strings.Repeat("[", 100000) + strings.Repeat("]", 100000))
	start := time.Now()
	_ = redactAPIBody(nest, nil)
	if d := time.Since(start); d > bound {
		t.Errorf("100k nesting took %s, bound %s", d, bound)
	}
}

// bestOf3 times redactAPIBody on body three times and returns the fastest run,
// which keeps scheduler noise out of the bounds below.
func bestOf3(body []byte) time.Duration {
	best := time.Duration(1 << 62)
	for i := 0; i < 3; i++ {
		start := time.Now()
		_ = redactAPIBody(body, nil)
		if d := time.Since(start); d < best {
			best = d
		}
	}
	return best
}

// TestRedactAPIBodyScalingIsLinear: time for a 4x larger body within the scan
// limit must be far below the 16x of a quadratic rule. The sizes run 16 KB to
// 64 KB, the scan limit.
func TestRedactAPIBodyScalingIsLinear(t *testing.T) {
	for _, unit := range []string{`"`, `\"`, `Bearer `, `a\"`} {
		small := bestOf3(genAPIBody(unit, 16<<10))
		large := bestOf3(genAPIBody(unit, 64<<10))
		floor := 2 * time.Millisecond
		if large > floor && small > 0 && large > 12*small {
			t.Errorf("unit %q: 64 KB took %s, 16 KB took %s (ratio %.1f, want < 12)",
				unit, large, small, float64(large)/float64(small))
		}
	}
}

// TestRedactAPIBodyWorstShapeAtCapBound: every hostile shape at the scan limit
// (apiLogRedactInputMax) finishes under a generous bound, best of three. The
// bound is the owner's 1 s ceiling for one error response on a loaded machine,
// scaled by raceFactor under -race. The cap is what keeps this bound true, so
// raising it back to 256 KB makes this test fail.
func TestRedactAPIBodyWorstShapeAtCapBound(t *testing.T) {
	bound := time.Duration(raceFactor) * time.Second
	// The cap is pinned by literal (64 KB), not read from apiLogRedactInputMax:
	// a test that reads the constant moves with it and cannot catch a raised cap.
	const capBytes = 64 << 10
	for name, unit := range apiTimingUnits {
		body := genAPIBody(unit, capBytes)
		if d := bestOf3(body); d > bound {
			t.Errorf("%s at the %d byte cap took %s, bound %s", name, capBytes, d, bound)
		}
	}
}

// TestRedactAPIBodyCapBoundary: the scan cap is 64 KB, pinned here by literal. A
// body of exactly that size is scanned, so its token is removed. One byte more
// is over the limit: it becomes the placeholder and carries no body bytes.
func TestRedactAPIBodyCapBoundary(t *testing.T) {
	const capBytes = 64 << 10
	if apiLogRedactInputMax != capBytes {
		t.Fatalf("apiLogRedactInputMax = %d, want %d (64 KB; see the timing evidence)", apiLogRedactInputMax, capBytes)
	}
	build := func(total int) []byte {
		head := `{"token":"` + apiCanaryKV + `","pad":"`
		tail := `"}`
		pad := total - len(head) - len(tail)
		return []byte(head + strings.Repeat("x", pad) + tail)
	}
	atCap := build(capBytes)
	if len(atCap) != capBytes {
		t.Fatalf("built %d bytes, want %d", len(atCap), capBytes)
	}
	out := redactAPIBody(atCap, nil)
	if leak, ok := ttw6Leak(out, apiCanaries...); ok {
		t.Fatalf("body at the cap leaks canary run %q", leak)
	}
	if strings.Contains(out, "not scanned") {
		t.Fatalf("body at the cap was not scanned: %.120s", out)
	}

	over := build(capBytes + 1)
	out = redactAPIBody(over, nil)
	want := fmt.Sprintf("[redacted: body of %d bytes not scanned, over the %d byte limit]", len(over), capBytes)
	if out != want {
		t.Fatalf("body one byte over the cap: got %q, want %q", out, want)
	}
	if strings.Contains(out, "xxxx") || strings.Contains(out, apiCanaryKV) {
		t.Fatalf("placeholder carries body bytes: %q", out)
	}
}

// TestAPIDoOverCapBodyLoggedAsPlaceholderAndReturnedUnchanged: an error response
// over the cap logs only the placeholder, and do() still returns the original
// result to the caller, byte for byte.
func TestAPIDoOverCapBodyLoggedAsPlaceholderAndReturnedUnchanged(t *testing.T) {
	// 64 KB literal, not apiLogRedactInputMax: see TestRedactAPIBodyCapBoundary.
	pad := strings.Repeat("y", 64<<10)
	body := `{"success":true,"errors":[],"messages":["` + pad + `"],"result":"` + apiCanaryTunnel + `"}`
	a := apiTestClient(t, http.StatusBadRequest, body)
	buf := captureLog(t)
	log.SetFlags(0)

	resp, err := a.do("GET", "/accounts/acct-1/cfd_tunnel/tid-1/token", nil)
	if err != nil {
		t.Fatalf("do returned error %v; the body must reach the caller unchanged", err)
	}
	if got, ok := resp.Result.(string); !ok || got != apiCanaryTunnel {
		t.Fatalf("do returned Result %#v, want the unchanged token", resp.Result)
	}
	out := buf.String()
	if leak, ok := ttw6Leak(out, apiCanaries...); ok {
		t.Fatalf("over-cap log carries canary run %q:\n%s", leak, out)
	}
	if strings.Contains(out, strings.Repeat("y", 64)) {
		t.Fatalf("over-cap log carries body bytes:\n%.300s", out)
	}
	if !strings.Contains(out, "not scanned") {
		t.Fatalf("over-cap log has no placeholder:\n%.300s", out)
	}
}

// TestRedactAPIBodyConcurrentHostileWallTime: 50 goroutines each redact a 60 KB
// hostile body at once. The wall time is logged for the record; it is not
// asserted, since it depends on the machine load.
func TestRedactAPIBodyConcurrentHostileWallTime(t *testing.T) {
	body := genAPIBody(`"`, 60<<10)
	start := time.Now()
	done := make(chan struct{}, 50)
	for i := 0; i < 50; i++ {
		go func() {
			_ = redactAPIBody(body, nil)
			done <- struct{}{}
		}()
	}
	for i := 0; i < 50; i++ {
		<-done
	}
	t.Logf("50 goroutines x 60 KB hostile quotes: wall %s (raceFactor %d)", time.Since(start), raceFactor)
}

// TestRedactAPIBodyOverScanLimitIsPlaceholder: a body over apiLogRedactInputMax
// is not scanned. Its output is a placeholder, so a secret placed near its start
// or its end cannot reach the log.
func TestRedactAPIBodyOverScanLimitIsPlaceholder(t *testing.T) {
	body := `{"token":"` + apiCanaryKV + `"}` + strings.Repeat("x", apiLogRedactInputMax)
	out := redactAPIBody([]byte(body), nil)
	if leak, ok := ttw6Leak(out, apiCanaries...); ok {
		t.Fatalf("over-limit body leaks canary run %q: %.200s", leak, out)
	}
	if !strings.Contains(out, "not scanned") {
		t.Fatalf("over-limit body has no placeholder: %.200s", out)
	}
}
