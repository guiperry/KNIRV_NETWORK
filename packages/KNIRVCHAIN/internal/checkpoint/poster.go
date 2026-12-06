package checkpoint

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"KNIRVCHAIN/internal/database"
)

// DefaultOracleBaseURL is the canonical mainnet gateway. Public clients always
// try mainnet, then testnet, then the co-located development gateway.
// Non-root KNIRVCHAIN deployments post here; co-located root nodes may instead set
// SocketPath to talk to the Oracle over its unix socket (no bearer token needed).
const DefaultOracleBaseURL = "https://gateway.knirv.com"
const DefaultOracleFailoverURL = "https://testnet-gateway.knirv.com"
const DefaultOracleLocalURL = "http://localhost:8080"

// SubmitStatus is the persisted posting state of a checkpoint.
type SubmitStatus string

const (
	SubmitPending   SubmitStatus = "pending"
	SubmitSubmitted SubmitStatus = "submitted"
	SubmitFailed    SubmitStatus = "failed"
)

// Poster delivers signed checkpoints (and chain registration) to the Oracle,
// following the §1.4 transport tier rule: unix socket when co-located, otherwise
// HTTPS to the gateway with failover. It records per-checkpoint submit status in
// LevelDB so a restart can resume.
type Poster struct {
	baseURL          string
	failoverURL      string
	socketPath       string
	verifierSocket   string
	token            string
	httpClient       *http.Client
	oracleUnixClient *http.Client
	verifierClient   *http.Client
	db               *database.LevelDB
	retries          int

	// verifierDeadline bounds how long PostToLocalVerifier keeps retrying a 503
	// from the verifier (its startup gate). The backoff fields shape the wait
	// when a 503 carries no Retry-After header.
	verifierDeadline    time.Duration
	verifierBackoffBase time.Duration
	verifierBackoffMax  time.Duration
}

const (
	// defaultVerifierRetryDeadline is long enough for a slow node boot. Override
	// with KNIRV_VERIFIER_RETRY_DEADLINE (a Go duration such as "15m").
	defaultVerifierRetryDeadline = 10 * time.Minute
	defaultVerifierBackoffBase   = 250 * time.Millisecond
	defaultVerifierBackoffMax    = 5 * time.Second

	// minRetryAfterWait is the floor for a Retry-After wait. Retry-After: 0 would
	// otherwise retry in a hot loop for the whole deadline.
	minRetryAfterWait = 100 * time.Millisecond
	// maxRetryAfterSeconds caps the parsed Retry-After seconds before they are
	// multiplied into a time.Duration (1<<31 s is about 68 years, so the product
	// cannot overflow int64). Any value this large is past every retry deadline.
	maxRetryAfterSeconds = 1 << 31
)

// PosterConfig tunes the poster. SocketPath, if set, is used as the dialer for
// all Oracle calls (root co-location). BaseURL is the HTTPS entry otherwise.
func NewPoster(db *database.LevelDB, baseURL, socketPath string) *Poster {
	if baseURL == "" {
		baseURL = DefaultOracleBaseURL
	}
	p := &Poster{
		baseURL: baseURL, failoverURL: strings.TrimRight(os.Getenv("KNIRV_ORACLE_FAILOVER_URL"), "/"),
		socketPath: socketPath, verifierSocket: os.Getenv("KNIRV_VERIFIER_SOCKET_PATH"),
		token: os.Getenv("KNIRV_GATEWAY_TOKEN"), db: db, retries: 3,
	}
	if strings.TrimSpace(p.verifierSocket) == "" {
		p.verifierSocket = fmt.Sprintf("%s/knirv-checkpoint-verifier-%d.sock", os.TempDir(), os.Getuid())
	}
	if p.failoverURL == "" {
		p.failoverURL = DefaultOracleFailoverURL
	}
	p.baseURL = strings.TrimRight(p.baseURL, "/")
	p.httpClient = &http.Client{Timeout: 30 * time.Second}
	p.verifierDeadline = verifierRetryDeadlineFromEnv()
	p.verifierBackoffBase = defaultVerifierBackoffBase
	p.verifierBackoffMax = defaultVerifierBackoffMax
	if socketPath != "" {
		p.oracleUnixClient = unixHTTPClient(socketPath)
	}
	if p.verifierSocket != "" {
		p.verifierClient = unixHTTPClient(p.verifierSocket)
	}
	return p
}

func unixHTTPClient(socketPath string) *http.Client {
	return &http.Client{Timeout: 2 * time.Minute, Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", socketPath)
		},
	}}
}

// submitStatusKey is the LevelDB key for a checkpoint's posting state.
func submitStatusKey(chainID string, endHeight uint64) string {
	return fmt.Sprintf("checkpoint:submit:%s:%d", chainID, endHeight)
}

// SetSubmitStatus records the posting state of a checkpoint.
func (p *Poster) SetSubmitStatus(cp *Checkpoint, status SubmitStatus) error {
	if p.db == nil {
		return nil
	}
	return p.db.PutBytes(submitStatusKey(cp.ChainID, cp.EndHeight), []byte(status))
}

// SubmitStatusOf returns the recorded posting state, or empty if unknown.
func (p *Poster) SubmitStatusOf(cp *Checkpoint) (SubmitStatus, error) {
	if p.db == nil {
		return "", nil
	}
	b, err := p.db.GetBytes(submitStatusKey(cp.ChainID, cp.EndHeight))
	if err != nil || len(b) == 0 {
		return "", err
	}
	return SubmitStatus(b), nil
}

// oracleTarget is one Oracle transport (unix socket, gateway, failover, local).
type oracleTarget struct {
	base   string
	client *http.Client
}

// oracleTargets lists the Oracle transports in the §1.4 tier order.
func (p *Poster) oracleTargets() []oracleTarget {
	targets := make([]oracleTarget, 0, 4)
	if p.oracleUnixClient != nil {
		targets = append(targets, oracleTarget{base: "http://oracle", client: p.oracleUnixClient})
	}
	targets = append(targets, oracleTarget{base: p.baseURL, client: p.httpClient})
	if p.failoverURL != "" && p.failoverURL != p.baseURL {
		targets = append(targets, oracleTarget{base: p.failoverURL, client: p.httpClient})
	}
	if DefaultOracleLocalURL != p.baseURL && DefaultOracleLocalURL != p.failoverURL {
		targets = append(targets, oracleTarget{base: DefaultOracleLocalURL, client: p.httpClient})
	}
	return targets
}

// getJSON sends a GET to path on the first Oracle transport that answers 2xx
// and decodes the JSON body into out.
func (p *Poster) getJSON(ctx context.Context, path string, out interface{}) error {
	var lastErr error
	for _, target := range p.oracleTargets() {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, target.base+path, nil)
		if err != nil {
			return err
		}
		if p.token != "" {
			req.Header.Set("Authorization", "Bearer "+p.token)
		}
		resp, err := target.client.Do(req)
		if err != nil {
			lastErr = err
			continue
		}
		body, readErr := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
		resp.Body.Close()
		if readErr != nil {
			lastErr = readErr
			continue
		}
		if resp.StatusCode/100 != 2 {
			lastErr = fmt.Errorf("GET %s: status %d", target.base+path, resp.StatusCode)
			continue
		}
		return json.Unmarshal(body, out)
	}
	return fmt.Errorf("all Oracle transports failed: %w", lastErr)
}

// OracleCheckpointRecord is the subset of the Oracle's checkpoint record that
// the runtime needs to reconcile (GET /oracle/v3/checkpoints/<chain>).
type OracleCheckpointRecord struct {
	Checkpoint struct {
		StartHeight uint64   `json:"start_height"`
		EndHeight   uint64   `json:"end_height"`
		Root        [32]byte `json:"root"`
	} `json:"checkpoint"`
	MMRPosition uint64   `json:"mmr_position"`
	LeafHash    [32]byte `json:"leaf_hash"`
	Status      string   `json:"status"`
	Source      string   `json:"source,omitempty"`
}

// OracleChainCursor is the Oracle's continuity cursor for a chain
// (GET /oracle/v3/registry/<chain>).
type OracleChainCursor struct {
	LastHeight    uint64   `json:"last_height"`
	LastCheckHash [32]byte `json:"last_check_hash"`
}

// OracleCheckpoints lists the Oracle's records for a chain.
func (p *Poster) OracleCheckpoints(ctx context.Context, chainID string) ([]OracleCheckpointRecord, error) {
	var out struct {
		Checkpoints []OracleCheckpointRecord `json:"checkpoints"`
	}
	if err := p.getJSON(ctx, "/oracle/v3/checkpoints/"+url.PathEscape(chainID), &out); err != nil {
		return nil, err
	}
	return out.Checkpoints, nil
}

// OracleCursor reads the Oracle's continuity cursor for a chain.
func (p *Poster) OracleCursor(ctx context.Context, chainID string) (OracleChainCursor, error) {
	var out OracleChainCursor
	err := p.getJSON(ctx, "/oracle/v3/registry/"+url.PathEscape(chainID), &out)
	return out, err
}

// postJSON sends a JSON POST to path and decodes a JSON response.
func (p *Poster) postJSON(ctx context.Context, path string, body interface{}) (map[string]interface{}, error) {
	payload, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	var lastErr error
	for attempt := 0; attempt < p.retries; attempt++ {
		for _, target := range p.oracleTargets() {
			out, retry, err := p.doPost(ctx, target.client, target.base+path, payload)
			if err == nil {
				return out, nil
			}
			lastErr = err
			if !retry {
				return nil, err
			}
		}
		timer := time.NewTimer(time.Duration(attempt+1) * 250 * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil, ctx.Err()
		case <-timer.C:
		}
	}
	return nil, fmt.Errorf("all Oracle transports failed: %w", lastErr)
}

func (p *Poster) doPost(ctx context.Context, client *http.Client, url string, payload []byte) (map[string]interface{}, bool, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(payload))
	if err != nil {
		return nil, false, err
	}
	req.Header.Set("Content-Type", "application/json")
	if p.token != "" {
		req.Header.Set("Authorization", "Bearer "+p.token)
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, true, err
	}
	defer resp.Body.Close()
	retryAfter, hasRetryAfter := parseRetryAfter(resp.Header.Get("Retry-After"), time.Now())
	var out map[string]interface{}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return nil, resp.StatusCode >= 500, newStatusError(fmt.Sprintf("POST %s: status %d", url, resp.StatusCode), resp.StatusCode, retryAfter, hasRetryAfter)
	}
	if resp.StatusCode/100 != 2 {
		message, _ := out["error"].(string)
		return nil, resp.StatusCode == 429 || resp.StatusCode >= 500, newStatusError(fmt.Sprintf("POST %s rejected (%d): %s", url, resp.StatusCode, message), resp.StatusCode, retryAfter, hasRetryAfter)
	}
	return out, false, nil
}

// PostToLocalVerifier is the only transition-proof handoff used by
// KNIRVCHAIN. The verifier endpoint is deliberately reachable only over its
// dedicated Unix socket; it owns Oracle lookup, proof verification, and the
// tiered Oracle submission path.
//
// A 503 is the verifier's startup gate: it is refused before the handler runs,
// so no verification or attestation has happened and resending the same body is
// safe. Only 503 is retried, waiting for Retry-After when the server sends one
// (otherwise exponential backoff). Retries stop at the verifier deadline, on
// ctx cancellation, or immediately when Retry-After runs past the deadline. Any
// other error is returned on the first attempt, as before.
func (p *Poster) PostToLocalVerifier(ctx context.Context, request interface{}) (map[string]interface{}, error) {
	if p.verifierClient == nil || strings.TrimSpace(p.verifierSocket) == "" {
		return nil, fmt.Errorf("local verifier socket is not configured")
	}
	payload, err := json.Marshal(request)
	if err != nil {
		return nil, err
	}
	const url = "http://verifier/internal/verify-checkpoint"
	deadline := p.verifierDeadline
	if deadline <= 0 {
		deadline = defaultVerifierRetryDeadline
	}
	ctx, cancel := context.WithTimeout(ctx, deadline)
	defer cancel()
	for attempt := 0; ; attempt++ {
		out, _, err := p.doPost(ctx, p.verifierClient, url, payload)
		if err == nil {
			return out, nil
		}
		var se *statusError
		if !errors.As(err, &se) || se.code != http.StatusServiceUnavailable {
			return nil, err
		}
		wait := p.verifierWait(attempt, se)
		if dl, ok := ctx.Deadline(); ok && time.Until(dl) <= wait {
			return nil, fmt.Errorf("local verifier still unavailable at the %s retry deadline: %w", deadline, err)
		}
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			if errors.Is(ctx.Err(), context.DeadlineExceeded) {
				return nil, fmt.Errorf("local verifier still unavailable at the %s retry deadline: %w", deadline, err)
			}
			return nil, fmt.Errorf("local verifier retry cancelled: %w", ctx.Err())
		case <-timer.C:
		}
	}
}

// verifierBackoff is the wait before retry number attempt+1 when the verifier
// sent no Retry-After: base doubling per attempt, capped at the backoff maximum.
func (p *Poster) verifierBackoff(attempt int) time.Duration {
	base, maxWait := p.verifierBackoffBase, p.verifierBackoffMax
	if base <= 0 {
		base = defaultVerifierBackoffBase
	}
	if maxWait <= 0 {
		maxWait = defaultVerifierBackoffMax
	}
	if attempt > 16 {
		attempt = 16
	}
	wait := base << attempt
	if wait <= 0 || wait > maxWait {
		return maxWait
	}
	return wait
}

// verifierWait is the wait before the next retry: the Retry-After the verifier
// sent (floored at minRetryAfterWait), otherwise the exponential backoff.
func (p *Poster) verifierWait(attempt int, se *statusError) time.Duration {
	if !se.hasRetryAfter {
		return p.verifierBackoff(attempt)
	}
	if se.retryAfter < minRetryAfterWait {
		return minRetryAfterWait
	}
	return se.retryAfter
}

// statusError is a non-2xx (or unreadable) response from a Poster transport. Its
// text is the error message callers have always seen.
type statusError struct {
	text          string
	code          int
	retryAfter    time.Duration
	hasRetryAfter bool
}

func (e *statusError) Error() string { return e.text }

func newStatusError(text string, code int, retryAfter time.Duration, hasRetryAfter bool) error {
	return &statusError{text: text, code: code, retryAfter: retryAfter, hasRetryAfter: hasRetryAfter}
}

// parseRetryAfter reads a Retry-After header: delta-seconds or an HTTP date. It
// reports false when the header is absent or unusable.
func parseRetryAfter(value string, now time.Time) (time.Duration, bool) {
	value = strings.TrimSpace(value)
	if value == "" {
		return 0, false
	}
	secs, err := strconv.ParseInt(value, 10, 64)
	if err != nil && errors.Is(err, strconv.ErrRange) && allDigits(value) {
		secs, err = maxRetryAfterSeconds, nil
	}
	if err == nil {
		if secs < 0 {
			return 0, false
		}
		if secs > maxRetryAfterSeconds {
			secs = maxRetryAfterSeconds
		}
		return time.Duration(secs) * time.Second, true
	}
	if when, err := http.ParseTime(value); err == nil {
		if d := when.Sub(now); d > 0 {
			return d, true
		}
		return 0, true
	}
	return 0, false
}

// allDigits reports whether s is a non-empty run of ASCII digits.
func allDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

// verifierRetryDeadlineFromEnv returns KNIRV_VERIFIER_RETRY_DEADLINE when it is a
// positive Go duration, otherwise the default. An invalid value is ignored.
func verifierRetryDeadlineFromEnv() time.Duration {
	raw := strings.TrimSpace(os.Getenv("KNIRV_VERIFIER_RETRY_DEADLINE"))
	if raw == "" {
		return defaultVerifierRetryDeadline
	}
	d, err := time.ParseDuration(raw)
	if err != nil || d <= 0 {
		return defaultVerifierRetryDeadline
	}
	return d
}

// RegisterChain submits a chain registration to the Oracle. The body is the
// canonical JSON of types.ChainRegistration-shaped data; post as raw map to
// avoid cross-package imports.
func (p *Poster) RegisterChain(ctx context.Context, reg interface{}) (map[string]interface{}, error) {
	return p.postJSON(ctx, "/oracle/v3/registry/register", reg)
}

// PostCheckpoint posts a signed checkpoint to the Oracle and records its status.
func (p *Poster) PostCheckpoint(ctx context.Context, cp *Checkpoint) (map[string]interface{}, error) {
	if err := p.SetSubmitStatus(cp, SubmitPending); err != nil {
		return nil, err
	}
	out, err := p.postJSON(ctx, "/oracle/v3/checkpoints", cp)
	if err != nil {
		_ = p.SetSubmitStatus(cp, SubmitFailed)
		return nil, err
	}
	if err := p.SetSubmitStatus(cp, SubmitSubmitted); err != nil {
		return nil, err
	}
	return out, nil
}
