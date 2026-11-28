// Package cloudflare provides a Cloudflare API client for tunnel management
// and a cloudflared lifecycle manager.  It follows the same HTTP client and
// tunnel lifecycle conventions demonstrated in proxy-penguin.
package cloudflare

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

// API is a Cloudflare v4 API client scoped to tunnel and DNS operations.
type API struct {
	token      string
	accountID  string
	zoneID     string
	httpClient *http.Client
	baseURL    string
}

// Account holds a Cloudflare account summary.
type Account struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// Tunnel mirrors a Cloudflare Tunnel resource.
type Tunnel struct {
	ID          string       `json:"id"`
	Name        string       `json:"name"`
	Status      string       `json:"status"`
	AccountTag  string       `json:"account_tag"`
	TunType     string       `json:"tun_type"`
	Connections []TunnelConn `json:"connections"`
	Token       string       `json:"token,omitempty"`
}

// TunnelConn is one edge connection within a tunnel.
type TunnelConn struct {
	ColoName string `json:"colo_name"`
	ID       string `json:"id"`
	OriginIP string `json:"origin_ip"`
}

// TunnelConfig is the payload for creating / configuring a tunnel.
type TunnelConfig struct {
	Name      string `json:"name"`
	ConfigSrc string `json:"config_src"`
}

// IngressRule maps a hostname to an upstream service URL.
type IngressRule struct {
	Hostname string `json:"hostname"`
	Service  string `json:"service"`
}

// TunnelIngress is the full ingress configuration for a tunnel.
type TunnelIngress struct {
	Config struct {
		Ingress []interface{} `json:"ingress"`
	} `json:"config"`
}

// DNSRecord is a Cloudflare DNS record.
type DNSRecord struct {
	Type    string `json:"type"`
	Proxied bool   `json:"proxied"`
	Name    string `json:"name"`
	Content string `json:"content"`
}

// apiResponse is the standard v4 API envelope.
// Messages can be either strings or objects depending on the endpoint,
// so we use interface{} and decode if needed.
type apiResponse struct {
	Success  bool                     `json:"success"`
	Errors   []map[string]interface{} `json:"errors"`
	Messages []interface{}            `json:"messages"`
	Result   interface{}              `json:"result"`
}

var tokenValidationCache sync.Map

type tunnelListCacheEntry struct {
	tunnels   []Tunnel
	expiresAt time.Time
}

var tunnelListCache sync.Map

func (a *API) cacheKey() string {
	return strings.TrimSpace(a.accountID) + "|" + strings.TrimSpace(a.zoneID) + "|" + strings.TrimSpace(a.token)
}

// NewAPI creates a Cloudflare API client. accountID may be empty, in
// which case it will be fetched from the API on first use.
func NewAPI(token, zoneID, accountID string) *API {
	return &API{
		token:     strings.TrimSpace(token),
		zoneID:    zoneID,
		accountID: strings.TrimSpace(accountID),
		httpClient: &http.Client{
			Timeout: 30 * time.Second,
		},
		baseURL: "https://api.cloudflare.com/client/v4",
	}
}

// ValidateToken checks that the provided API token is active.
func (a *API) ValidateToken() error {
	cacheKey := strings.TrimSpace(a.token)
	if _, ok := tokenValidationCache.Load(cacheKey); ok {
		log.Println("[cloudflare] API token validation cache hit")
		return nil
	}
	_, err := a.do("GET", "/user/tokens/verify", nil)
	if err == nil {
		tokenValidationCache.Store(cacheKey, struct{}{})
	}
	return err
}

// AccountID returns the account ID. If it was provided explicitly via
// NewAPI, that value is used. Otherwise it falls back to fetching the
// first account from the API (requires Account:Read permission).
func (a *API) AccountID() (string, error) {
	if a.accountID != "" {
		return a.accountID, nil
	}
	accts, err := a.listAccounts()
	if err != nil {
		return "", err
	}
	if len(accts) == 0 {
		return "", fmt.Errorf("no accounts associated with this token -- provide account ID explicitly")
	}
	a.accountID = accts[0].ID
	return a.accountID, nil
}

func (a *API) listAccounts() ([]Account, error) {
	resp, err := a.do("GET", "/accounts", nil)
	if err != nil {
		return nil, err
	}
	data, _ := json.Marshal(resp.Result)
	var accounts []Account
	if err := json.Unmarshal(data, &accounts); err != nil {
		return nil, fmt.Errorf("failed to parse accounts: %w", err)
	}
	return accounts, nil
}

// CreateTunnel creates a named tunnel and returns it.
func (a *API) CreateTunnel(name string) (*Tunnel, error) {
	accountID, err := a.AccountID()
	if err != nil {
		return nil, fmt.Errorf("account ID required: %w", err)
	}

	endpoint := fmt.Sprintf("/accounts/%s/cfd_tunnel", accountID)
	resp, err := a.do("POST", endpoint, TunnelConfig{Name: name, ConfigSrc: "cloudflare"})
	if err != nil {
		return nil, err
	}
	tunnelListCache.Delete(a.cacheKey())

	return parseTunnel(resp.Result)
}

// GetTunnel retrieves a single tunnel by ID.
func (a *API) GetTunnel(tunnelID string) (*Tunnel, error) {
	accountID, err := a.AccountID()
	if err != nil {
		return nil, err
	}
	endpoint := fmt.Sprintf("/accounts/%s/cfd_tunnel/%s", accountID, tunnelID)
	resp, err := a.do("GET", endpoint, nil)
	if err != nil {
		return nil, err
	}
	return parseTunnel(resp.Result)
}

// ListTunnels returns all tunnels for the account.
func (a *API) ListTunnels() ([]Tunnel, error) {
	accountID, err := a.AccountID()
	if err != nil {
		return nil, err
	}
	cacheKey := a.cacheKey()
	if cached, ok := tunnelListCache.Load(cacheKey); ok {
		entry := cached.(tunnelListCacheEntry)
		if time.Now().Before(entry.expiresAt) {
			log.Println("[cloudflare] tunnel list cache hit")
			return entry.tunnels, nil
		}
		tunnelListCache.Delete(cacheKey)
	}

	endpoint := fmt.Sprintf("/accounts/%s/cfd_tunnel", accountID)
	resp, err := a.do("GET", endpoint, nil)
	if err != nil {
		return nil, err
	}
	data, _ := json.Marshal(resp.Result)
	var tunnels []Tunnel
	if err := json.Unmarshal(data, &tunnels); err != nil {
		return nil, fmt.Errorf("failed to parse tunnel list: %w", err)
	}
	tunnelListCache.Store(cacheKey, tunnelListCacheEntry{
		tunnels:   tunnels,
		expiresAt: time.Now().Add(30 * time.Second),
	})
	return tunnels, nil
}

// FindTunnelByName returns the first tunnel whose name matches.
func (a *API) FindTunnelByName(name string) (*Tunnel, error) {
	tunnels, err := a.ListTunnels()
	if err != nil {
		return nil, err
	}
	for i := range tunnels {
		if tunnels[i].Name == name {
			return &tunnels[i], nil
		}
	}
	return nil, nil
}

// ConfigureTunnel sets the ingress rules for a tunnel.
func (a *API) ConfigureTunnel(tunnelID string, rules []IngressRule) error {
	accountID, err := a.AccountID()
	if err != nil {
		return err
	}

	ingress := make([]interface{}, len(rules)+1)
	for i, r := range rules {
		ingress[i] = r
	}
	catchAll := map[string]interface{}{"service": "http_status:404"}
	ingress[len(rules)] = catchAll

	body := TunnelIngress{}
	body.Config.Ingress = ingress

	endpoint := fmt.Sprintf("/accounts/%s/cfd_tunnel/%s/configurations", accountID, tunnelID)
	_, err = a.do("PUT", endpoint, body)
	return err
}

// CreateDNSRecord creates (or updates) a proxied CNAME record for the tunnel.
func (a *API) CreateDNSRecord(hostname, tunnelID string) error {
	if a.zoneID == "" {
		return fmt.Errorf("zone ID not configured")
	}

	endpoint := fmt.Sprintf("/zones/%s/dns_records", a.zoneID)
	record := DNSRecord{
		Type:    "CNAME",
		Proxied: true,
		Name:    hostname,
		Content: fmt.Sprintf("%s.cfargotunnel.com", tunnelID),
	}
	_, err := a.do("POST", endpoint, record)
	return err
}

// GetTunnelToken retrieves the JWT used to authenticate a cloudflared instance.
func (a *API) GetTunnelToken(tunnelID string) (string, error) {
	accountID, err := a.AccountID()
	if err != nil {
		return "", err
	}
	endpoint := fmt.Sprintf("/accounts/%s/cfd_tunnel/%s/token", accountID, tunnelID)
	resp, err := a.do("GET", endpoint, nil)
	if err != nil {
		return "", err
	}
	token, ok := resp.Result.(string)
	if !ok {
		return "", fmt.Errorf("unexpected token response format")
	}
	return token, nil
}

// D1ResultSet is one result set returned by the D1 SQL query API.
type D1ResultSet struct {
	Results []map[string]interface{} `json:"results"`
	Success bool                     `json:"success"`
}

// QueryD1 executes a SQL statement against a Cloudflare D1 database and
// returns the rows from the first result set.
func (a *API) QueryD1(databaseID, sql string, params []interface{}) ([]map[string]interface{}, error) {
	accountID, err := a.AccountID()
	if err != nil {
		return nil, err
	}
	endpoint := fmt.Sprintf("/accounts/%s/d1/database/%s/query", accountID, databaseID)
	body := map[string]interface{}{"sql": sql, "params": params}
	resp, err := a.do("POST", endpoint, body)
	if err != nil {
		return nil, err
	}
	data, _ := json.Marshal(resp.Result)
	var sets []D1ResultSet
	if err := json.Unmarshal(data, &sets); err != nil {
		return nil, fmt.Errorf("parse D1 response: %w", err)
	}
	if len(sets) == 0 || len(sets[0].Results) == 0 {
		return nil, nil
	}
	return sets[0].Results, nil
}

// GetNodeRegistrationID queries the D1 onboarding database for this node's
// registration ID, using hostname as the lookup key.
func (a *API) GetNodeRegistrationID(databaseID, hostname string) (string, error) {
	rows, err := a.QueryD1(databaseID,
		"SELECT registration_id FROM node_registrations WHERE hostname = ? AND status = 'active' LIMIT 1",
		[]interface{}{hostname},
	)
	if err != nil {
		return "", err
	}
	if len(rows) == 0 {
		return "", fmt.Errorf("no active registration found for hostname %q", hostname)
	}
	id, ok := rows[0]["registration_id"]
	if !ok {
		return "", fmt.Errorf("registration_id column missing from D1 result")
	}
	return fmt.Sprintf("%v", id), nil
}

// --- internals ---

// apiResponseMaxBytes is the ceiling on the decompressed body do() will read
// from a Cloudflare API response. It is a ceiling, not a target: a legitimate
// list or token response is far smaller. A body over it is refused, never
// returned truncated, so a hostile or runaway endpoint cannot exhaust memory.
const apiResponseMaxBytes = 8 << 20

// ErrResponseTooLarge is returned (wrapped) by do() when a response body is
// over apiResponseMaxBytes. The error text never includes body bytes.
var ErrResponseTooLarge = errors.New("cloudflare API response too large")

func (a *API) do(method, endpoint string, body interface{}) (*apiResponse, error) {
	url := a.baseURL + endpoint

	var reqBody io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			return nil, fmt.Errorf("marshal body: %w", err)
		}
		reqBody = bytes.NewBuffer(data)
	}

	req, err := http.NewRequest(method, url, reqBody)
	if err != nil {
		return nil, fmt.Errorf("create request: %w", err)
	}

	tok := strings.TrimSpace(a.token)
	if strings.HasPrefix(strings.ToLower(tok), "bearer ") {
		tok = tok[7:]
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "knirvgateway/1.0")

	start := time.Now()
	resp, err := a.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("request: %w", err)
	}
	defer resp.Body.Close()

	// Read at most one byte past the ceiling so an over-size body is detected
	// without being buffered in full. The limit counts decompressed bytes.
	respBody, err := io.ReadAll(io.LimitReader(resp.Body, apiResponseMaxBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read response: %w", err)
	}
	if len(respBody) > apiResponseMaxBytes {
		// Not logged: the body is not complete, and it is never shown in an error.
		log.Printf("[cloudflare] %s %s: status %d, response over %d byte limit; body discarded",
			method, endpoint, resp.StatusCode, apiResponseMaxBytes)
		return nil, fmt.Errorf("%w: %s %s exceeds %d bytes", ErrResponseTooLarge, method, endpoint, apiResponseMaxBytes)
	}
	logAPIResponse(method, endpoint, resp.StatusCode, time.Since(start), respBody, a.secretValues())

	var r apiResponse
	if err := json.Unmarshal(respBody, &r); err != nil {
		return nil, parseResponseError(err)
	}
	if !r.Success {
		var msgs []string
		for _, e := range r.Errors {
			if code, ok := e["code"]; ok {
				// errors[].message is free text from the API: redact it like a body.
				msgs = append(msgs, redactFreeText(fmt.Sprintf("[%v] %v", code, e["message"]), a.secretValues()))
			}
		}
		return nil, fmt.Errorf("API error: %s", strings.Join(msgs, ", "))
	}
	return &r, nil
}

func parseTunnel(v interface{}) (*Tunnel, error) {
	// The API nests the tunnel under "result" inside the top-level "result".
	if m, ok := v.(map[string]interface{}); ok {
		if inner, ok := m["result"]; ok {
			v = inner
		}
	}
	data, err := json.Marshal(v)
	if err != nil {
		return nil, fmt.Errorf("marshal tunnel: %w", err)
	}
	var t Tunnel
	if err := json.Unmarshal(data, &t); err != nil {
		return nil, fmt.Errorf("unmarshal tunnel: %w", err)
	}
	return &t, nil
}

// --- API response logging ---
//
// Response bodies can hold secrets. GET .../cfd_tunnel/{id}/token returns the
// tunnel token in result, so a successful response is never logged: only its
// method, path, status, duration and size. An error response (non-2xx) is
// logged as an excerpt, redacted and cut to apiLogErrorBodyMax bytes.

const (
	// apiLogErrorBodyMax is the longest error-body excerpt that is logged.
	apiLogErrorBodyMax = 200
	// apiLogRedactInputMax is the largest error body that is scanned. A body
	// over it is not scanned at all: it is replaced by a placeholder (see
	// redactAPIBody). Every rule below is linear in the body length, so a body up
	// to this size costs a bounded amount of work per response. The alternative,
	// scanning a window and keeping the rest, can leave the visible part of a
	// credential cut off at the window edge, so it was not used.
	apiLogRedactInputMax = 64 << 10
	apiLogRedacted       = "[redacted]"
)

// apiSensitiveWords are the substrings that make a key sensitive. A key matches
// when it contains one of them (case-insensitive), so api-key, client_secret or
// tunnel_token are caught as well as the exact names. The form path and the
// JSON path use this one list.
const apiSensitiveWords = `token|secret|password|api[_-]?key|client[_-]?secret|authorization|credential|private[_-]?key`

var (
	// apiSensitiveWordRe matches a sensitive word inside a key.
	apiSensitiveWordRe = regexp.MustCompile(`(?i)(?:` + apiSensitiveWords + `)`)
	// apiBearerRe matches an Authorization bearer credential.
	apiBearerRe = regexp.MustCompile(`(?i)bearer\s+[A-Za-z0-9._~+/=-]+`)
	// apiSensitiveKeyRe matches a sensitive key in raw text, up to its value. The
	// key may be quoted with \" or " (a malformed or double-encoded body). The
	// key "result" must match exactly; the other words match as substrings.
	apiSensitiveKeyRe = regexp.MustCompile(`(?i)(?:\\?"|\\u0022)([\w-]*(?:` + apiSensitiveWords + `)[\w-]*|result)(?:\\?"|\\u0022)\s*:\s*`)
	// apiFormSecretRe matches a form or header style secret (api_key: x,
	// token=x, password: "x y") in raw text. The value is a quoted string, or
	// a bare run to the next whitespace, &, ;, comma or bracket. A bare run may
	// hold a quote only between two letters or digits (Q"x7), so a malformed
	// body's quote inside a secret does not end it, while a quote that opens a
	// "Bearer" value still ends the run. A Bearer prefix is consumed so the
	// credential after it is redacted too.
	apiFormSecretRe = regexp.MustCompile(`(?i)(api[_-]?key|client[_-]?secret|token|secret|password|authorization|credentials?|private[_-]?key|result)["']?\s*[:=]\s*(?:"(?:[^"\\\n]|\\.)*"?|'[^'\n]*'?|(?:bearer\s+)?(?:[A-Za-z0-9]"[A-Za-z0-9]|[^\s&;,"'<>\[\]{}()])+)`)
)

// secretValues returns the client's own credential in the forms it can appear
// in a body: as the bare token, and without a "Bearer " prefix.
func (a *API) secretValues() []string {
	tok := strings.TrimSpace(a.token)
	out := []string{}
	if tok != "" {
		out = append(out, tok)
	}
	if stripped := strings.TrimSpace(strings.TrimPrefix(strings.TrimPrefix(tok, "Bearer "), "bearer ")); stripped != "" && stripped != tok {
		out = append(out, stripped)
	}
	return out
}

// logAPIResponse writes one log line for an API response. The body is logged
// only for a non-2xx status, redacted and truncated. The query string is never
// logged.
func logAPIResponse(method, endpoint string, status int, elapsed time.Duration, body []byte, secrets []string) {
	path := endpoint
	if i := strings.IndexByte(path, '?'); i >= 0 {
		path = path[:i]
	}
	if status >= 200 && status < 300 {
		log.Printf("cloudflare %s %s → %d in %s (%d bytes)", method, path, status, elapsed.Round(time.Millisecond), len(body))
		return
	}
	excerpt := truncateAPILog(redactAPIBody(body, secrets))
	log.Printf("cloudflare %s %s → %d in %s (%d bytes): %s", method, path, status, elapsed.Round(time.Millisecond), len(body), excerpt)
}

// redactAPIBody returns a redacted copy of an error body for logging. A JSON
// body has its sensitive keys replaced at any depth; other text gets the same
// key match on raw text. Both then pass through the secret-shape redaction.
// A body over apiLogRedactInputMax is not scanned: it is replaced by a placeholder
// that states its length, so no part of it can reach the log.
func redactAPIBody(body []byte, secrets []string) string {
	if len(body) > apiLogRedactInputMax {
		return fmt.Sprintf("[redacted: body of %d bytes not scanned, over the %d byte limit]", len(body), apiLogRedactInputMax)
	}
	var v interface{}
	if err := json.Unmarshal(body, &v); err == nil {
		if out, err := json.Marshal(redactJSONValue(v, secrets)); err == nil {
			return string(out)
		}
	}
	// Decode \uXXXX and %XX escapes before the raw-text match, so an escaped key
	// such as token is seen as token, and a run split by an escape is seen whole.
	// Then redact each bearer credential, so the key and form rules below never
	// consume a Bearer word and leave its credential showing.
	text := redactBearerRuns(decodePercentEscapes(decodeUnicodeEscapes(string(body))))
	text = redactSensitiveKeysText(text)
	text = redactFormSecretsText(text)
	return redactFreeText(text, secrets)
}

// redactBearerRuns replaces each bearer credential with the redaction marker.
// The credential is an optional opening quote, then the text up to whitespace or
// a delimiter (see isBearerExcluded), then any number of quote-joined pieces
// ('piece), then an optional closing quote. The credential may contain the word
// bearer and is redacted whole unless it ends in a bearer word followed by
// whitespace (see below). One forward pass; each byte is examined a bounded
// number of times.
func redactBearerRuns(s string) string {
	var sb strings.Builder
	last := 0
	n := len(s)
	for i := 0; i < n; {
		if !isBearerWordAt(s, i) {
			i++
			continue
		}
		k := i + len("bearer")
		j := k
		for j < n && isRESpace(s[j]) {
			j++
		}
		if j == k {
			i = k
			continue
		}
		c := j
		if c < n && (s[c] == '\'' || s[c] == '"') {
			c++
		}
		start := c
		for c < n && !isBearerExcluded(s[c]) {
			c++
		}
		if c == start {
			i = k
			continue
		}
		for c < n && s[c] == '\'' {
			d := c + 1
			for d < n && !isBearerExcluded(s[d]) {
				d++
			}
			if d == c+1 {
				break
			}
			c = d
		}
		// A run that ends in a bearer word and whitespace is cut before that word:
		// the word is the prefix of a second credential, which then gets its own
		// match. A bearer word inside the credential (followed by a quote or text)
		// stays part of it.
		if c-len("bearer") > start && c < n && isRESpace(s[c]) && isBearerWordAt(s, c-len("bearer")) {
			c -= len("bearer")
		}
		if c < n && s[c] == '\'' {
			c++
		}
		sb.WriteString(s[last:i])
		sb.WriteString("Bearer " + apiLogRedacted)
		last = c
		i = c
	}
	sb.WriteString(s[last:])
	return sb.String()
}

// isBearerWordAt reports whether the word bearer starts at s[i], ignoring case.
func isBearerWordAt(s string, i int) bool {
	const word = "bearer"
	if len(s)-i < len(word) {
		return false
	}
	for x := 0; x < len(word); x++ {
		b := s[i+x]
		if b >= 'A' && b <= 'Z' {
			b += 'a' - 'A'
		}
		if b != word[x] {
			return false
		}
	}
	return true
}

// isRESpace reports whether b is whitespace in the RE2 \s class.
func isRESpace(b byte) bool {
	return b == ' ' || b == '\t' || b == '\n' || b == '\f' || b == '\r'
}

// isBearerExcluded reports whether b ends a bearer credential: whitespace, or
// one of & ; , ' < > [ ] { } ( ). A single quote ends a piece and may join the
// next piece (see redactBearerRuns).
func isBearerExcluded(b byte) bool {
	if isRESpace(b) {
		return true
	}
	switch b {
	case '&', ';', ',', '\'', '<', '>', '[', ']', '{', '}', '(', ')':
		return true
	}
	return false
}

// apiUnicodeEscapeRe matches one \uXXXX escape in raw text.
var apiUnicodeEscapeRe = regexp.MustCompile(`\\u([0-9a-fA-F]{4})`)

// decodeUnicodeEscapes replaces each \uXXXX escape with the character it names.
// It is used only for logging, never for the value returned to a caller.
//
// A quote or a backslash is left as escape text. Decoded, a quote would end a
// quoted value early in apiValueEnd, so the rest of a secret would be shown.
func decodeUnicodeEscapes(s string) string {
	return apiUnicodeEscapeRe.ReplaceAllStringFunc(s, func(m string) string {
		n, err := strconv.ParseUint(m[2:], 16, 32)
		if err != nil || n == '"' || n == '\\' {
			return m
		}
		return string(rune(n))
	})
}

// apiPercentEscapeRe matches one %XX escape in raw text.
var apiPercentEscapeRe = regexp.MustCompile(`%([0-9a-fA-F]{2})`)

// decodePercentEscapes replaces each %XX escape that names an unreserved
// character (letter, digit, - _ . ~) with that character. It is used only for
// logging, so a URL-encoded key such as %74oken or api%5fkey is seen as token or
// api_key.
//
// Any other escape stays as written. Decoded, a quote, a comma, a brace or a
// space would end a value early in the value scans, and the tail after it would
// be shown. None of the unreserved characters is a value delimiter.
func decodePercentEscapes(s string) string {
	return apiPercentEscapeRe.ReplaceAllStringFunc(s, func(m string) string {
		n, err := strconv.ParseUint(m[1:], 16, 8)
		if err != nil || !apiUnreserved(byte(n)) {
			return m
		}
		return string([]byte{byte(n)})
	})
}

// apiUnreserved reports whether b is an ASCII letter, digit, or one of - _ . ~.
func apiUnreserved(b byte) bool {
	switch {
	case b >= 'a' && b <= 'z', b >= 'A' && b <= 'Z', b >= '0' && b <= '9':
		return true
	}
	return b == '-' || b == '_' || b == '.' || b == '~'
}

// parseResponseError describes a body that is not valid JSON. A syntax error
// from encoding/json quotes the offending byte, which can be part of a secret,
// so only its offset is reported.
func parseResponseError(err error) error {
	var se *json.SyntaxError
	if errors.As(err, &se) {
		return fmt.Errorf("parse response: invalid JSON at byte offset %d", se.Offset)
	}
	return fmt.Errorf("parse response: %w", err)
}

// redactJSONValue redacts a decoded JSON value in place and returns it.
func redactJSONValue(v interface{}, secrets []string) interface{} {
	switch x := v.(type) {
	case map[string]interface{}:
		out := make(map[string]interface{}, len(x))
		for k, val := range x {
			key := redactFreeText(k, secrets)
			if isAPISensitiveKey(k) {
				out[key] = apiLogRedacted
				continue
			}
			out[key] = redactJSONValue(val, secrets)
		}
		return out
	case []interface{}:
		for i := range x {
			x[i] = redactJSONValue(x[i], secrets)
		}
		return x
	case string:
		// A string can hold a body of its own (a double-encoded JSON error).
		// The long-run rule runs last: a span it redacts early would cut the value
		// that the key and form rules match, and the rest of the value would show.
		return redactLongRuns(redactFormSecretsText(redactSensitiveKeysText(redactCredentialText(x, secrets))))
	default:
		return v
	}
}

// redactSensitiveKeysText replaces the value after each sensitive key in raw
// text. A quoted value is replaced through its closing quote (or to the end if
// it is cut off). An object or array value is replaced to the end of the text,
// because its extent cannot be found without parsing. Any other value runs to
// the next delimiter.
func redactSensitiveKeysText(s string) string {
	var sb strings.Builder
	pos := 0
	for pos < len(s) {
		loc := apiSensitiveKeyRe.FindStringIndex(s[pos:])
		if loc == nil {
			break
		}
		valStart := pos + loc[1]
		sb.WriteString(s[pos:valStart])
		sb.WriteString(`"` + apiLogRedacted + `"`)
		end := apiValueEnd(s, valStart)
		// A value ends before the next sensitive key, so a quote that closes it
		// in a malformed body cannot hide that key's value.
		if next := apiSensitiveKeyRe.FindStringIndex(s[valStart:]); next != nil && valStart+next[0] < end {
			end = valStart + next[0]
		}
		pos = end
	}
	sb.WriteString(s[pos:])
	return sb.String()
}

// redactFormSecretsText replaces the value of each form or header style secret
// in raw text. The key is kept, so the log still says which field was removed.
func redactFormSecretsText(s string) string {
	return apiFormSecretRe.ReplaceAllString(s, "${1}=["+apiLogRedacted+"]")
}

// apiValueEnd returns the index just past the value that starts at i.
func apiValueEnd(s string, i int) int {
	if i >= len(s) {
		return len(s)
	}
	// An escaped quote opens the value (a double-encoded body). Its extent
	// cannot be found reliably, so it runs to the end, as an object does.
	if strings.HasPrefix(s[i:], `\"`) || (len(s)-i >= 6 && strings.EqualFold(s[i:i+6], `\u0022`)) {
		return len(s)
	}
	switch s[i] {
	case '"':
		for j := i + 1; j < len(s); j++ {
			switch s[j] {
			case '\\':
				j++
			case '"':
				// A malformed body can carry text after the closing quote (a raw
				// quote inside the secret). Take that text too, up to a delimiter.
				k := j + 1
				for k < len(s) && !strings.ContainsRune(",}] \t\r\n\"{[:", rune(s[k])) {
					k++
				}
				return k
			}
		}
		return len(s)
	case '{', '[':
		return len(s)
	}
	for j := i; j < len(s); j++ {
		switch s[j] {
		case ',', '}', ']', ' ', '\t', '\r', '\n':
			return j
		}
	}
	return len(s)
}

// redactFreeText replaces the client's own credential, any bearer credential
// and any run of 20 or more token characters.
func redactFreeText(s string, secrets []string) string {
	return redactLongRuns(redactCredentialText(s, secrets))
}

// redactCredentialText replaces the client's own credential and any bearer
// credential. It runs before the key and form rules.
func redactCredentialText(s string, secrets []string) string {
	for _, sec := range secrets {
		if sec != "" {
			s = strings.ReplaceAll(s, sec, apiLogRedacted)
		}
	}
	return apiBearerRe.ReplaceAllString(s, "Bearer "+apiLogRedacted)
}

// redactLongRuns replaces each run of 20 or more token characters with the
// redaction marker. A run may be split by separators: a quote, an escaped quote,
// a single quote, %22, %27, " or '. Every token character in the joined
// span is counted, escape text included (the letters and digits of " and %22
// count, the backslash and the percent sign do not). A span that is not redacted
// resumes after its end, as ReplaceAll does. One forward pass: a separator run
// that no token character follows is remembered (see failedSep), so the starts
// inside it do not rescan it.
func redactLongRuns(s string) string {
	var sb strings.Builder
	last := 0
	dead := failedSep{from: -1, to: -1}
	for i := 0; i < len(s); {
		if _, _, ok := runCharAt(s, i); !ok {
			i++
			continue
		}
		end, cnt := joinedRunEnd(s, i, &dead)
		if cnt >= 20 {
			sb.WriteString(s[last:i])
			sb.WriteString(apiLogRedacted)
			last = end
		}
		i = end
	}
	sb.WriteString(s[last:])
	return sb.String()
}

// failedSep records a separator run from `from` to `to` that no token character
// follows. Token characters inside it (the digits of %22, the letters of ")
// start no new run that could join past `to`, so a start inside it finds the
// same end without scanning the run again.
type failedSep struct{ from, to int }

// joinedRunEnd returns the end of the joined run that starts at the token
// character s[p], and the number of counted token bytes in it. A separator is
// taken only when a token character follows it, so the span never ends on one.
func joinedRunEnd(s string, p int, dead *failedSep) (int, int) {
	pos, cnt := p, 0
	for {
		for pos < len(s) {
			w, counted, ok := runCharAt(s, pos)
			if !ok {
				break
			}
			if counted {
				cnt++
			}
			pos += w
		}
		q, add := pos, 0
		if !(pos >= dead.from && pos <= dead.to) {
			for {
				k, c := separatorAt(s, q)
				if k == 0 {
					break
				}
				add += c
				q += k
			}
		}
		if q == pos {
			break
		}
		if q >= len(s) {
			*dead = failedSep{from: pos, to: q}
			break
		}
		if _, _, ok := runCharAt(s, q); !ok {
			*dead = failedSep{from: pos, to: q}
			break
		}
		cnt += add
		pos = q
	}
	return pos, cnt
}

// runCharAt describes the token character at s[i]: its width in bytes, whether
// it counts toward the run length, and whether s[i] is a token character at all.
// Under case folding the token class also matches U+017F (long s) and U+212A
// (Kelvin sign); they are token characters that count as zero bytes.
func runCharAt(s string, i int) (int, bool, bool) {
	if isAPIRunByte(s[i]) {
		return 1, true, true
	}
	if s[i] < 0x80 {
		return 0, false, false
	}
	if strings.HasPrefix(s[i:], "\u017f") {
		return 2, false, true
	}
	if strings.HasPrefix(s[i:], "\u212a") {
		return 3, false, true
	}
	return 0, false, false
}

// separatorAt returns the width of the run separator at s[q] (0 if there is
// none) and the number of counted token bytes in it.
func separatorAt(s string, q int) (int, int) {
	n := len(s)
	if q >= n {
		return 0, 0
	}
	switch s[q] {
	case '"', '\'':
		return 1, 0
	case '%':
		if q+2 < n && s[q+1] == '2' && (s[q+2] == '2' || s[q+2] == '7') {
			return 3, 2
		}
	case '\\':
		j := q
		for j < n && s[j] == '\\' {
			j++
		}
		if j < n && s[j] == '"' {
			return j + 1 - q, 0
		}
		if q+6 <= n && (s[q+1] == 'u' || s[q+1] == 'U') && (s[q+2:q+6] == "0022" || s[q+2:q+6] == "0027") {
			return 6, 5
		}
	}
	return 0, 0
}

// isAPIRunByte reports whether b is an ASCII token character: a letter, digit,
// or one of + / = _ . -.
func isAPIRunByte(b byte) bool {
	switch {
	case b >= 'a' && b <= 'z', b >= 'A' && b <= 'Z', b >= '0' && b <= '9':
		return true
	}
	return b == '+' || b == '/' || b == '=' || b == '_' || b == '.' || b == '-'
}

// isAPISensitiveKey reports whether a JSON key holds a secret. "result" is the
// exact key Cloudflare uses for a bare token value, so it is matched exactly.
// Other keys match a sensitive word as a substring. Cloudflare's ordinary keys
// (id, name, status, success, errors, messages, result_info, page, per_page,
// total_count) match no word and stay readable.
func isAPISensitiveKey(k string) bool {
	return strings.EqualFold(k, "result") || apiSensitiveWordRe.MatchString(k)
}

// truncateAPILog cuts an excerpt to apiLogErrorBodyMax bytes, on a UTF-8 boundary.
func truncateAPILog(s string) string {
	if len(s) <= apiLogErrorBodyMax {
		return s
	}
	return strings.ToValidUTF8(s[:apiLogErrorBodyMax], "") + "...(truncated)"
}
