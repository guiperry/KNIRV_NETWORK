package replica

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/guiperry/knirv-sdk-go/replication"
	"github.com/guiperry/knirv-sdk-go/signing"
	"github.com/knirvcorp/knirvoracle/internal/oracle/types"
)

// HTTPSource uses the existing Gateway /oracle proxy (or a direct Oracle URL
// in a local test). Public head/MMR calls are unsigned; the state-log pull is
// authenticated with the bootnode's RemoteSigner and never with raw key bytes.
type HTTPSource struct {
	baseURL string
	chainID string
	client  *http.Client
	signer  signing.RemoteSigner
	// sleep waits between rate-limited attempts; tests replace it.
	sleep func(context.Context, time.Duration) error
}

// A source answering 429 Too Many Requests is busy, not wrong. The HTTP source
// waits the advertised Retry-After (capped) and retries with a fresh signed
// pull a bounded number of times; after that it returns *RateLimitedError,
// which the follower schedules as a retry without pausing the mirror. Every
// other non-2xx status is returned at once, as before.
const (
	maxRateLimitRetries = 3
	maxRetryAfterWait   = 5 * time.Second
	defaultRetryAfter   = time.Second
)

// ErrRateLimited matches every *RateLimitedError.
var ErrRateLimited = errors.New("replica: source rate limited")

// RateLimitedError reports a source that still answered 429 after the bounded
// retries. RetryAfter is the last advertised wait (capped).
type RateLimitedError struct {
	Path       string
	RetryAfter time.Duration
}

func (e *RateLimitedError) Error() string {
	return fmt.Sprintf("replica: source %s rate limited, retry after %s", e.Path, e.RetryAfter)
}

func (e *RateLimitedError) Unwrap() error { return ErrRateLimited }

// retryAfter parses a Retry-After header given in seconds. A missing or
// unparsable value means defaultRetryAfter; the wait is capped.
func retryAfter(header string) time.Duration {
	seconds, err := strconv.ParseInt(strings.TrimSpace(header), 10, 64)
	if err != nil || seconds < 0 {
		return defaultRetryAfter
	}
	if seconds >= int64(maxRetryAfterWait/time.Second) {
		return maxRetryAfterWait
	}
	return time.Duration(seconds) * time.Second
}

func sleepContext(ctx context.Context, wait time.Duration) error {
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func NewHTTPSource(baseURL, chainID string, signer signing.RemoteSigner, client *http.Client) (*HTTPSource, error) {
	parsed, err := url.Parse(strings.TrimRight(baseURL, "/"))
	if err != nil || parsed.Scheme == "" || parsed.Host == "" {
		return nil, fmt.Errorf("replica: invalid source URL %q", baseURL)
	}
	if chainID == "" {
		return nil, fmt.Errorf("replica: source chain ID is required")
	}
	if client == nil {
		client = http.DefaultClient
	}
	return &HTTPSource{baseURL: strings.TrimRight(baseURL, "/"), chainID: chainID, signer: signer, client: client, sleep: sleepContext}, nil
}

func (s *HTTPSource) Head(ctx context.Context) (replication.SignedHead, error) {
	var head replication.SignedHead
	return head, s.get(ctx, "/oracle/v3/replication/head", nil, false, &head)
}

func (s *HTTPSource) HeadsAfter(ctx context.Context, after uint64) ([]replication.SignedHead, error) {
	var result struct {
		Heads []replication.SignedHead `json:"heads"`
	}
	return result.Heads, s.get(ctx, "/oracle/v3/replication/heads", url.Values{"after_seq": {strconv.FormatUint(after, 10)}}, false, &result)
}

func (s *HTTPSource) Leaves(ctx context.Context, from uint64, limit int) ([]string, error) {
	var result struct {
		Leaves []string `json:"leaves"`
	}
	return result.Leaves, s.get(ctx, "/oracle/v3/replication/leaves", url.Values{"from": {strconv.FormatUint(from, 10)}, "limit": {strconv.Itoa(limit)}}, false, &result)
}

func (s *HTTPSource) State(ctx context.Context, from uint64, limit int) ([]StateRecord, error) {
	var result struct {
		Records []StateRecord `json:"records"`
	}
	return result.Records, s.get(ctx, "/oracle/v3/replication/state", url.Values{"from": {strconv.FormatUint(from, 10)}, "limit": {strconv.Itoa(limit)}}, true, &result)
}

func (s *HTTPSource) Registry(ctx context.Context) (RegistrySnapshot, error) {
	var result RegistrySnapshot
	return result, s.get(ctx, "/oracle/v3/replication/registry", nil, true, &result)
}

func (s *HTTPSource) Aux(ctx context.Context) (AuxSnapshot, error) {
	var result AuxSnapshot
	return result, s.get(ctx, "/oracle/v3/replication/aux", nil, true, &result)
}

func (s *HTTPSource) Checkpoints(ctx context.Context, chain string, after uint64, limit int) ([]*types.CheckpointRecord, error) {
	var result struct {
		Records []*types.CheckpointRecord `json:"records"`
	}
	query := url.Values{"chain": {chain}, "after_height": {strconv.FormatUint(after, 10)}, "limit": {strconv.Itoa(limit)}}
	return result.Records, s.get(ctx, "/oracle/v3/replication/checkpoints", query, false, &result)
}

func (s *HTTPSource) get(ctx context.Context, path string, query url.Values, authenticated bool, out any) error {
	endpoint := s.baseURL + path
	if len(query) > 0 {
		endpoint += "?" + query.Encode()
	}
	sleep := s.sleep
	if sleep == nil {
		sleep = sleepContext
	}
	for attempt := 0; ; attempt++ {
		wait, err := s.getOnce(ctx, endpoint, path, authenticated, out)
		if !errors.Is(err, ErrRateLimited) {
			return err
		}
		if attempt >= maxRateLimitRetries {
			return &RateLimitedError{Path: path, RetryAfter: wait}
		}
		if err := sleep(ctx, wait); err != nil {
			return err
		}
	}
}

// getOnce makes one request, signing a fresh pull (new nonce) when the path is
// authenticated. On 429 it returns ErrRateLimited and the advertised wait.
func (s *HTTPSource) getOnce(ctx context.Context, endpoint, path string, authenticated bool, out any) (time.Duration, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return 0, err
	}
	if authenticated {
		if s.signer == nil {
			return 0, fmt.Errorf("%w: standby signer unavailable", replication.ErrPullAuth)
		}
		nonce, err := randomNonce()
		if err != nil {
			return 0, err
		}
		signed, err := replication.SignPull(s.signer, replication.PullRequest{ChainID: s.chainID, Nonce: nonce})
		if err != nil {
			return 0, err
		}
		body, err := json.Marshal(signed)
		if err != nil {
			return 0, err
		}
		req.Header.Set("X-Knirv-Replica-Auth", base64.StdEncoding.EncodeToString(body))
	}
	response, err := s.client.Do(req)
	if err != nil {
		return 0, err
	}
	defer response.Body.Close()
	if response.StatusCode == http.StatusTooManyRequests {
		return retryAfter(response.Header.Get("Retry-After")), fmt.Errorf("%w: %s returned %s", ErrRateLimited, path, response.Status)
	}
	if response.StatusCode < http.StatusOK || response.StatusCode >= http.StatusMultipleChoices {
		return 0, fmt.Errorf("replica: source %s returned %s", path, response.Status)
	}
	if err := json.NewDecoder(response.Body).Decode(out); err != nil {
		return 0, fmt.Errorf("replica: decode %s: %w", path, err)
	}
	return 0, nil
}

func randomNonce() (string, error) {
	bytes := make([]byte, 16)
	if _, err := rand.Read(bytes); err != nil {
		return "", fmt.Errorf("replica: nonce: %w", err)
	}
	return hex.EncodeToString(bytes), nil
}
