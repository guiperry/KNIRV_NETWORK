package network

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	knirvsigning "github.com/guiperry/knirv-sdk-go/signing"
	"go.uber.org/zap"
)

// T-241 U0b (design v2.1.3 + r2.2.5): KNIRVGRAPH trusts Cortex signers from the
// backend Cortex registry. The backend route GET /internal/cortex-signers/{id}
// (internal token) answers {cortex_id, public_key, public_key_alg, status} for an
// ACTIVE secp256k1 Cortex and one identical 404 for every other id. The graph
// derives the signing address itself from the public key.

// Defaults and hard limits. Config may only tighten them.
const (
	// CortexSignerRefresh is how long a positive answer is trusted before the
	// next commit re-fetches it (a revoke is refused at most this long after it).
	CortexSignerRefresh = 60 * time.Second
	// CortexSignerNegativeTTL is how long a 404 is cached per signer_id.
	CortexSignerNegativeTTL = 60 * time.Second
	// CortexSignerLookupRate and CortexSignerLookupBurst cap backend lookups
	// (one global token bucket).
	CortexSignerLookupRate  = 20.0
	CortexSignerLookupBurst = 40
	// cortexSignerFetchTimeout bounds one backend lookup.
	cortexSignerFetchTimeout = 3 * time.Second
	// cortexSignerMaxBody bounds the lookup answer.
	cortexSignerMaxBody = 4 << 10
	// cortexSignerMaxIDLen matches the backend route's id bound.
	cortexSignerMaxIDLen = 256
	// Env names the graph reads at startup (no app config change).
	cortexSignersURLEnv   = "KNIRV_CORTEX_SIGNERS_URL"
	internalAuthTokenEnv  = "KNIRV_INTERNAL_AUTH_TOKEN"
	internalAuthHeaderKey = "X-KNIRV-Internal-Token"
)

// Lookup errors. Each refuses the commit; nothing is written.
var (
	// ErrSignerNotRegistered: the backend answered 404 (now or cached).
	ErrSignerNotRegistered = errors.New("signer is not a registered active Cortex")
	// ErrSignerLookupThrottled: the uncached signer needs a fetch and the bucket is empty.
	ErrSignerLookupThrottled = errors.New("signer lookup throttled")
	// ErrSignerSourceUnavailable: the backend could not answer and nothing valid is cached.
	ErrSignerSourceUnavailable = errors.New("cortex signer source unavailable")
)

// CortexSignerFetchFunc fetches one id. found=false means the backend's 404.
// A non-nil error means the source could not answer.
type CortexSignerFetchFunc func(ctx context.Context, signerID string) (address string, found bool, err error)

// CortexSignerSourceConfig configures a source. Zero values take the defaults;
// a value looser than the default is clamped to it.
type CortexSignerSourceConfig struct {
	Refresh     time.Duration
	NegativeTTL time.Duration
	Rate        float64
	Burst       int
}

type cortexSignerEntry struct {
	address string // "" for a cached 404
	until   time.Time
}

// CortexSignerSource resolves signer_id -> address for active Cortexes, with a
// positive refresh, a 60 s negative cache and a global token bucket. Safe for
// concurrent use.
type CortexSignerSource struct {
	fetch       CortexSignerFetchFunc
	refresh     time.Duration
	negativeTTL time.Duration
	rate        float64
	burst       float64
	now         func() time.Time

	mu      sync.Mutex
	cache   map[string]cortexSignerEntry
	tokens  float64
	updated time.Time
	fetches int
}

// NewCortexSignerSource returns a source over fetch (nil fetch fails every lookup closed).
func NewCortexSignerSource(fetch CortexSignerFetchFunc, cfg CortexSignerSourceConfig) *CortexSignerSource {
	refresh := cfg.Refresh
	if refresh <= 0 || refresh > CortexSignerRefresh {
		refresh = CortexSignerRefresh
	}
	negative := cfg.NegativeTTL
	if negative < CortexSignerNegativeTTL {
		negative = CortexSignerNegativeTTL
	}
	rate := cfg.Rate
	if rate <= 0 || rate > CortexSignerLookupRate {
		rate = CortexSignerLookupRate
	}
	burst := cfg.Burst
	if burst <= 0 || burst > CortexSignerLookupBurst {
		burst = CortexSignerLookupBurst
	}
	return &CortexSignerSource{
		fetch: fetch, refresh: refresh, negativeTTL: negative, rate: rate, burst: float64(burst),
		now: time.Now, cache: make(map[string]cortexSignerEntry), tokens: float64(burst),
	}
}

// takeTokenLocked refills the bucket and takes one token if there is one.
func (s *CortexSignerSource) takeTokenLocked(now time.Time) bool {
	if !s.updated.IsZero() && now.After(s.updated) {
		s.tokens += now.Sub(s.updated).Seconds() * s.rate
		if s.tokens > s.burst {
			s.tokens = s.burst
		}
	}
	s.updated = now
	if s.tokens < 1 {
		return false
	}
	s.tokens--
	return true
}

// validCortexSignerID is the cheap shape check run before any cache use or fetch.
func validCortexSignerID(id string) bool {
	if id == "" || len(id) > cortexSignerMaxIDLen || strings.TrimSpace(id) != id {
		return false
	}
	for _, c := range id {
		if c < 0x21 || c > 0x7e || c == '/' || c == '?' || c == '#' || c == '%' {
			return false
		}
	}
	return true
}

// LookupErrorCommitSigner returns the address for signerID, or a refusal error.
// A fresh cache entry answers without a fetch; otherwise one token is spent and
// one fetch made. An expired positive entry is NOT used when the refresh fails
// (fail closed: a revoked Cortex must not outlive the refresh window).
func (s *CortexSignerSource) LookupErrorCommitSigner(signerID string) (string, error) {
	if s == nil || s.fetch == nil {
		return "", ErrSignerSourceUnavailable
	}
	if !validCortexSignerID(signerID) {
		return "", ErrSignerNotRegistered
	}
	now := s.now()
	s.mu.Lock()
	if e, ok := s.cache[signerID]; ok && now.Before(e.until) {
		s.mu.Unlock()
		if e.address == "" {
			return "", ErrSignerNotRegistered
		}
		return e.address, nil
	}
	if !s.takeTokenLocked(now) {
		s.mu.Unlock()
		return "", ErrSignerLookupThrottled
	}
	s.fetches++
	s.mu.Unlock()

	ctx, cancel := context.WithTimeout(context.Background(), cortexSignerFetchTimeout)
	defer cancel()
	address, found, err := s.fetch(ctx, signerID)
	s.mu.Lock()
	defer s.mu.Unlock()
	if err != nil {
		delete(s.cache, signerID)
		return "", fmt.Errorf("%w: %v", ErrSignerSourceUnavailable, err)
	}
	if !found {
		s.cache[signerID] = cortexSignerEntry{until: now.Add(s.negativeTTL)}
		return "", ErrSignerNotRegistered
	}
	if err := checkCanonicalAddress(address); err != nil {
		delete(s.cache, signerID)
		return "", fmt.Errorf("%w: %v", ErrSignerSourceUnavailable, err)
	}
	s.cache[signerID] = cortexSignerEntry{address: address, until: now.Add(s.refresh)}
	return address, nil
}

// Fetches returns how many backend lookups were made (tests and health).
func (s *CortexSignerSource) Fetches() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.fetches
}

// noCortexSignerRedirect stops at the first response, so the token is sent only
// to the configured base URL.
func noCortexSignerRedirect(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

// cortexSignerAnswer is the backend's 200 body.
type cortexSignerAnswer struct {
	CortexID     string `json:"cortex_id"`
	PublicKey    string `json:"public_key"`
	PublicKeyAlg string `json:"public_key_alg"`
	Status       string `json:"status"`
}

// NewHTTPCortexSignerFetch returns a fetch over the backend route at baseURL with
// the internal token, sent only to baseURL (redirects are never followed). 200 must name the same id, status active, alg secp256k1 and
// a 33-byte compressed key; the address is derived here with the SDK. 404 is
// "not found". Anything else (another status, a malformed or mismatched body,
// a transport error) is an error: the source is unavailable, never "found".
func NewHTTPCortexSignerFetch(baseURL, token string, client *http.Client) (CortexSignerFetchFunc, error) {
	u, err := url.Parse(strings.TrimRight(strings.TrimSpace(baseURL), "/"))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, fmt.Errorf("cortex signer source url %q is not an http(s) url", baseURL)
	}
	if strings.TrimSpace(token) == "" {
		return nil, errors.New("cortex signer source needs the internal token")
	}
	// The client never follows a redirect: Go re-sends custom headers (the
	// internal token) on a redirected request, even cross-host, so a 3xx is
	// answered as "unavailable" instead (V T303 R1). A caller's client is copied,
	// never changed.
	var c http.Client
	if client != nil {
		c = *client
	} else {
		c = http.Client{Timeout: cortexSignerFetchTimeout}
	}
	c.CheckRedirect = noCortexSignerRedirect
	client = &c
	base := u.String()
	return func(ctx context.Context, signerID string) (string, bool, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/internal/cortex-signers/"+url.PathEscape(signerID), nil)
		if err != nil {
			return "", false, err
		}
		req.Header.Set(internalAuthHeaderKey, token)
		resp, err := client.Do(req)
		if err != nil {
			return "", false, err
		}
		defer resp.Body.Close()
		body, err := io.ReadAll(io.LimitReader(resp.Body, cortexSignerMaxBody+1))
		if err != nil {
			return "", false, err
		}
		switch resp.StatusCode {
		case http.StatusNotFound:
			return "", false, nil
		case http.StatusOK:
		default:
			return "", false, fmt.Errorf("cortex signer lookup answered %d", resp.StatusCode)
		}
		if len(body) > cortexSignerMaxBody {
			return "", false, errors.New("cortex signer answer too large")
		}
		var a cortexSignerAnswer
		if err := json.Unmarshal(body, &a); err != nil {
			return "", false, fmt.Errorf("cortex signer answer: %w", err)
		}
		if a.CortexID != signerID || a.Status != "active" || a.PublicKeyAlg != "secp256k1" {
			return "", false, errors.New("cortex signer answer does not match the request")
		}
		pub, err := hex.DecodeString(a.PublicKey)
		if err != nil || len(pub) != 33 || (pub[0] != 0x02 && pub[0] != 0x03) {
			return "", false, errors.New("cortex signer answer key is not a 33-byte compressed secp256k1 key")
		}
		address, err := knirvsigning.Address(pub, knirvsigning.DefaultAddressPrefix)
		if err != nil {
			return "", false, fmt.Errorf("cortex signer address: %w", err)
		}
		return address, true, nil
	}, nil
}

// errorCommitSignerChain resolves the static file's signers FIRST and the Cortex
// source only for ids the file does not list. A Cortex can therefore never
// shadow a service signer; an id in both sources is refused at load
// (checkNoSignerShadowing).
type errorCommitSignerChain struct {
	static signerAddressMap
	cortex *CortexSignerSource
}

// ResolveErrorCommitSigner keeps the ErrorCommitSignerResolver shape.
func (c errorCommitSignerChain) ResolveErrorCommitSigner(signerID string) (string, bool) {
	a, err := c.LookupErrorCommitSigner(signerID)
	return a, err == nil
}

// LookupErrorCommitSigner is the error-returning lookup VerifyCommit prefers.
func (c errorCommitSignerChain) LookupErrorCommitSigner(signerID string) (string, error) {
	if a, ok := c.static[signerID]; ok {
		return a, nil
	}
	if c.cortex == nil {
		return "", ErrSignerNotRegistered
	}
	return c.cortex.LookupErrorCommitSigner(signerID)
}

// checkNoSignerShadowing refuses a static signer_id that the Cortex source also
// knows (design v2.1.3: an id in both sources is refused at load). Static-first
// resolution already rules out a Cortex shadowing a service signer, so a source
// that cannot answer at load does not block the static set; it is reported.
func checkNoSignerShadowing(static signerAddressMap, src *CortexSignerSource) (unchecked []string, err error) {
	for id := range static {
		_, lerr := src.LookupErrorCommitSigner(id)
		switch {
		case lerr == nil:
			return nil, fmt.Errorf("signer_id %q is both a static signer and a registered Cortex", id)
		case errors.Is(lerr, ErrSignerNotRegistered):
		default:
			unchecked = append(unchecked, id)
		}
	}
	return unchecked, nil
}

// installCortexSignerSource adds src behind the static trust store already parsed
// from the file (same chain id, same replay cache). It refuses a shadowed id.
func (rpc *RPCServer) installCortexSignerSource(v *ErrorCommitVerifier, static signerAddressMap, src *CortexSignerSource, logger *zap.Logger) error {
	unchecked, err := checkNoSignerShadowing(static, src)
	if err != nil {
		return err
	}
	if len(unchecked) > 0 {
		logger.Warn("cortex signer source did not answer for static signers at load; static signers resolve first",
			zap.Strings("signer_ids", unchecked))
	}
	v.resolver = errorCommitSignerChain{static: static, cortex: src}
	rpc.SetErrorCommitVerifier(v.VerifyCommit)
	return nil
}

// cortexSignerSourceFromEnv builds the HTTP source from KNIRV_CORTEX_SIGNERS_URL
// and KNIRV_INTERNAL_AUTH_TOKEN. An unset URL means no Cortex source (nil, nil).
func cortexSignerSourceFromEnv(getenv func(string) string) (*CortexSignerSource, error) {
	base := strings.TrimSpace(getenv(cortexSignersURLEnv))
	if base == "" {
		return nil, nil
	}
	fetch, err := NewHTTPCortexSignerFetch(base, strings.TrimSpace(getenv(internalAuthTokenEnv)), nil)
	if err != nil {
		return nil, err
	}
	return NewCortexSignerSource(fetch, CortexSignerSourceConfig{}), nil
}
