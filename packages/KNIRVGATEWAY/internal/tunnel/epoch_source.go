package tunnel

// T-222 E4: the gateway learns the root epoch from a verified signed replication
// head (owner OQ-40 = A). A head counts only after SDK replication.VerifyHead
// accepts it against one of the gate's trusted root keys and it names this
// gateway's Oracle chain and replication network. The floor is raised to the
// MAXIMUM verified epoch across all sources (§11.3 R6), so one stale source next
// to a fenced old active cannot hold it back, and it never moves down. Nothing
// unauthenticated can raise it: an unreachable, unverified, foreign or epoch-0
// head is ignored and reported.

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/guiperry/knirv-sdk-go/replication"
	"github.com/guiperry/knirv-sdk-go/signing"
)

// ReplicationHeadPath is the Oracle's public signed-head route.
const ReplicationHeadPath = "/oracle/v3/replication/head"

const (
	maxHeadBytes        = 64 << 10
	defaultHeadTimeout  = 5 * time.Second
	defaultHeadInterval = 30 * time.Second
)

var (
	// ErrEpochSourceConfig is returned for an epoch source that cannot verify
	// anything: no trusted root, no chain id, no network id, no head source or
	// no floor to raise.
	ErrEpochSourceConfig = errors.New("epoch source: incomplete configuration (fail closed)")
	// ErrHeadURL is returned for an OracleHeadURLs entry that is not an https URL
	// (http only on loopback) without credentials, query or fragment.
	ErrHeadURL = errors.New("epoch source: oracle head URL refused")
	// ErrHeadForeign is returned for a verified head that names another Oracle
	// chain or replication network.
	ErrHeadForeign = errors.New("epoch source: head names another chain or network")
	// ErrHeadUnverified is returned for a head no trusted root signed.
	ErrHeadUnverified = errors.New("epoch source: head not signed by a trusted root")
	// ErrHeadEpochZero is returned for a head at epoch 0 (asserts nothing).
	ErrHeadEpochZero = errors.New("epoch source: head epoch is 0")
)

// HeadSource fetches one candidate signed head.
type HeadSource interface {
	Name() string
	FetchHead(ctx context.Context) (replication.SignedHead, error)
}

// HTTPHeadSource fetches GET <base>/oracle/v3/replication/head with Client.
type HTTPHeadSource struct {
	Label  string
	Base   string
	Client *http.Client
}

// Name implements HeadSource.
func (s HTTPHeadSource) Name() string { return s.Label }

// FetchHead implements HeadSource. Any status other than 200, a body over 64 KiB
// or a body that is not one signed head is an error.
func (s HTTPHeadSource) FetchHead(ctx context.Context) (replication.SignedHead, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(s.Base, "/")+ReplicationHeadPath, nil)
	if err != nil {
		return replication.SignedHead{}, err
	}
	resp, err := s.Client.Do(req)
	if err != nil {
		return replication.SignedHead{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return replication.SignedHead{}, fmt.Errorf("head source %s: status %d", s.Label, resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxHeadBytes+1))
	if err != nil {
		return replication.SignedHead{}, err
	}
	if len(body) > maxHeadBytes {
		return replication.SignedHead{}, fmt.Errorf("head source %s: body over %d bytes", s.Label, maxHeadBytes)
	}
	var sh replication.SignedHead
	if err := json.Unmarshal(body, &sh); err != nil {
		return replication.SignedHead{}, fmt.Errorf("head source %s: %v", s.Label, err)
	}
	return sh, nil
}

// headClient never follows a redirect: a head source answers for itself.
func headClient(transport http.RoundTripper) *http.Client {
	return &http.Client{
		Timeout:       defaultHeadTimeout,
		Transport:     transport,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

// SocketHeadSource reads the head from the local Oracle over its unix socket
// (source 1, the same socket the gateway's /oracle proxy uses).
func SocketHeadSource(socketPath string) HeadSource {
	tr := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, "unix", socketPath)
	}}
	return HTTPHeadSource{Label: "local-socket", Base: "http://knirvoracle", Client: headClient(tr)}
}

// URLHeadSources builds sources (2) and (3): the upstream gateway candidates and
// the configured OracleHeadURLs. Every URL must be https, or http on a loopback
// host, with no credentials, query or fragment; otherwise nothing is built.
func URLHeadSources(label string, urls []string) ([]HeadSource, error) {
	out := make([]HeadSource, 0, len(urls))
	client := headClient(nil)
	for _, raw := range urls {
		u, err := url.Parse(strings.TrimSpace(raw))
		if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
			return nil, fmt.Errorf("%w: %q", ErrHeadURL, raw)
		}
		switch u.Scheme {
		case "https":
		case "http":
			if ip := net.ParseIP(u.Hostname()); u.Hostname() != "localhost" && (ip == nil || !ip.IsLoopback()) {
				return nil, fmt.Errorf("%w: %q (http only on loopback)", ErrHeadURL, raw)
			}
		default:
			return nil, fmt.Errorf("%w: %q", ErrHeadURL, raw)
		}
		out = append(out, HTTPHeadSource{Label: label + ":" + u.Host, Base: strings.TrimRight(u.String(), "/"), Client: client})
	}
	return out, nil
}

// EpochSource polls its head sources and raises the gateway's epoch floor.
type EpochSource struct {
	sources   []HeadSource
	anchors   []string // bech32 addresses of the trusted root keys
	chainID   string
	networkID string
	raise     []func(uint64)
	interval  time.Duration
	logf      func(format string, args ...any)

	mu    sync.Mutex
	floor uint64
}

// EpochSourceConfig configures NewEpochSource.
type EpochSourceConfig struct {
	Sources []HeadSource
	// TrustedRootKeys are hex compressed secp256k1 keys (the gate's roots).
	TrustedRootKeys []string
	ChainID         string
	NetworkID       string
	// Raise receives each new floor; ResourceTicketGate.SetMinRootEpoch and
	// dht.EpochGate.Promote are both raise-only.
	Raise    []func(uint64)
	Interval time.Duration
	Logf     func(format string, args ...any)
}

// NewEpochSource builds the source; it fails closed when it could verify nothing.
func NewEpochSource(c EpochSourceConfig) (*EpochSource, error) {
	if len(c.Sources) == 0 || len(c.TrustedRootKeys) == 0 || c.ChainID == "" || c.NetworkID == "" || len(c.Raise) == 0 {
		return nil, ErrEpochSourceConfig
	}
	anchors := make([]string, 0, len(c.TrustedRootKeys))
	for _, h := range c.TrustedRootKeys {
		raw, err := hex.DecodeString(h)
		if err != nil || len(raw) != 33 || (raw[0] != 0x02 && raw[0] != 0x03) {
			return nil, ErrGateConfigRootKey
		}
		addr, err := signing.Address(raw, signing.DefaultAddressPrefix)
		if err != nil {
			return nil, fmt.Errorf("%w: %v", ErrGateConfigRootKey, err)
		}
		anchors = append(anchors, addr)
	}
	for _, r := range c.Raise {
		if r == nil {
			return nil, ErrEpochSourceConfig
		}
	}
	interval := c.Interval
	if interval <= 0 {
		interval = defaultHeadInterval
	}
	logf := c.Logf
	if logf == nil {
		logf = func(string, ...any) {}
	}
	raise := make([]func(uint64), len(c.Raise))
	copy(raise, c.Raise)
	return &EpochSource{
		sources: append([]HeadSource(nil), c.Sources...), anchors: anchors,
		chainID: c.ChainID, networkID: c.NetworkID,
		raise: raise, interval: interval, logf: logf,
	}, nil
}

// verify returns the epoch of a head a trusted root signed for this chain and
// network, else an error.
func (e *EpochSource) verify(sh replication.SignedHead, now time.Time) (uint64, error) {
	var lastErr error
	for _, anchor := range e.anchors {
		h, err := replication.VerifyHead(sh, anchor, now)
		if err != nil {
			lastErr = err
			continue
		}
		if h.OracleChainID != e.chainID || h.NetworkID != e.networkID {
			return 0, fmt.Errorf("%w (chain %q network %q)", ErrHeadForeign, h.OracleChainID, h.NetworkID)
		}
		if h.Epoch == 0 {
			return 0, ErrHeadEpochZero
		}
		return h.Epoch, nil
	}
	return 0, fmt.Errorf("%w: %v", ErrHeadUnverified, lastErr)
}

// Poll fetches every source once, verifies each head, and raises the floor to
// the maximum verified epoch if that is above the current floor. It returns the
// floor after the poll. Sources that fail are logged and skipped.
func (e *EpochSource) Poll(ctx context.Context, now time.Time) uint64 {
	var best uint64
	for _, src := range e.sources {
		sh, err := src.FetchHead(ctx)
		if err != nil {
			e.logf("epoch source %s: fetch: %v", src.Name(), err)
			continue
		}
		epoch, err := e.verify(sh, now)
		if err != nil {
			e.logf("epoch source %s: ignored: %v", src.Name(), err)
			continue
		}
		if epoch > best {
			best = epoch
		}
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if best > e.floor {
		e.floor = best
		for _, r := range e.raise {
			r(best)
		}
		e.logf("epoch source: floor raised to %d", best)
	}
	return e.floor
}

// Floor is the highest epoch this source has raised the floor to (0 before any
// verified head). The promotion ordering rule (§3.5) reads it.
func (e *EpochSource) Floor() uint64 {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.floor
}

// Run polls at once, then every interval, until ctx ends.
func (e *EpochSource) Run(ctx context.Context) {
	e.Poll(ctx, time.Now())
	t := time.NewTicker(e.interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-t.C:
			e.Poll(ctx, now)
		}
	}
}

// BuildEpochSource is the glue a gate mount calls (the gate itself has no
// production mount yet, see the E4 report). With no HeadNetworkID it returns no
// source and no error: the floor then stays the configured MinRootEpoch, as
// before E4. Otherwise the sources are (1) the local Oracle socket when
// socketPath is set, (2) the upstream gateway candidates, and (3) the configured
// OracleHeadURLs; chainID is the gate's chain.
func (c *GateConfig) BuildEpochSource(chainID, socketPath string, upstreams []string, raise ...func(uint64)) (*EpochSource, error) {
	if c == nil || c.HeadNetworkID == "" {
		return nil, nil
	}
	var sources []HeadSource
	if socketPath != "" {
		sources = append(sources, SocketHeadSource(socketPath))
	}
	up, err := URLHeadSources("upstream", upstreams)
	if err != nil {
		return nil, err
	}
	extra, err := URLHeadSources("configured", c.OracleHeadURLs)
	if err != nil {
		return nil, err
	}
	sources = append(append(sources, up...), extra...)
	if c.ChainID != "" {
		chainID = c.ChainID
	}
	return NewEpochSource(EpochSourceConfig{
		Sources: sources, TrustedRootKeys: c.TrustedRootKeys,
		ChainID: chainID, NetworkID: c.HeadNetworkID, Raise: raise,
	})
}
