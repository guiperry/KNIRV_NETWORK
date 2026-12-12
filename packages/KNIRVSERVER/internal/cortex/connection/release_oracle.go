package connection

// M2-2c: OracleReleaser closes a Connection's spend hold on Disconnect through
// the Oracle route POST /oracle/v3/spend/close (KNIRVORACLE routes/spend_hold.go).
// The Oracle settles the hold and refunds the uncaptured remainder to the
// operator; the route is gated by the internal service token
// (X-KNIRV-Internal-Token).
//
// Idempotence. The Oracle route is NOT idempotent: it answers a second close of a
// settled hold with 409 "spend hold already settled" (ErrSpendHoldClosed). The
// adapter treats exactly that answer as success, so a retry after a lost reply,
// or a second Disconnect, never reports a false failure. Every other non-200
// answer is an error and Service keeps AllowanceReleased false, so the next
// Disconnect retries. A 404 (unknown hold) is an error too: the adapter cannot
// prove the hold was settled, so it never reports success for it.
//
// The adapter never logs or returns the token, and never follows a redirect (a
// redirect could carry the token header to another host).
//
// HARD LINE FOR THE WIRING UNIT (V M2-2c N1). The adapter closes WHATEVER hold
// id the Connection carries, and the Oracle close route is gated only by the
// shared internal service token: it does not check that the hold belongs to this
// Connection or to the caller. Connection.HoldID comes from BindRequest.HoldID, and
// this package validates only its length and characters (it never asks the ledger
// whether the hold exists or whose it is). So the code that mounts this adapter
// MUST derive the hold id on the server, from the verified grant and Connection
// (the Oracle's rule: the hold id is the Connection's derived nonce), and MUST NOT
// take it from a request or accept an unknown hold. A client-supplied hold id would
// let any caller make KNIRVSERVER close someone else's hold on Disconnect and refund
// its uncaptured remainder early.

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
	"strings"
	"time"
)

const (
	spendClosePath        = "/oracle/v3/spend/close"
	internalTokenHeader   = "X-KNIRV-Internal-Token"
	oracleCloseTimeout    = 10 * time.Second
	maxOracleReplyBytes   = 4096
	alreadySettledMessage = "already settled"
)

var (
	ErrOracleConfig = errors.New("connection: oracle releaser needs an https base url (http only for loopback) and a service token")
	ErrOracleClose  = errors.New("connection: oracle did not close the spend hold")
)

// OracleConfig configures an OracleReleaser.
type OracleConfig struct {
	// BaseURL is the Oracle root, for example https://oracle.internal:8443. https is
	// required, except that http is allowed when the host is a loopback address.
	BaseURL string
	// Token is the internal service token. It is sent as X-KNIRV-Internal-Token and
	// is never included in an error.
	Token string
	// Timeout bounds one close request. Zero means 10 s.
	Timeout time.Duration
	// Client is optional (tests, proxies, a pinned TLS config). Its CheckRedirect is
	// replaced so that no redirect is ever followed; it is copied, not modified.
	Client *http.Client
}

// OracleReleaser implements AllowanceReleaser and HoldReleaser.
type OracleReleaser struct {
	closeURL string
	token    string
	timeout  time.Duration
	client   *http.Client
}

var (
	_ AllowanceReleaser = (*OracleReleaser)(nil)
	_ HoldReleaser      = (*OracleReleaser)(nil)
)

func isLoopbackHost(host string) bool {
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// NewOracleReleaser validates cfg and builds the adapter. It fails closed on a
// missing token, a non-https remote URL, a URL with credentials, query or fragment.
func NewOracleReleaser(cfg OracleConfig) (*OracleReleaser, error) {
	if strings.TrimSpace(cfg.Token) == "" {
		return nil, ErrOracleConfig
	}
	u, err := url.Parse(strings.TrimSpace(cfg.BaseURL))
	if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return nil, ErrOracleConfig
	}
	switch u.Scheme {
	case "https":
	case "http":
		if !isLoopbackHost(u.Hostname()) {
			return nil, ErrOracleConfig
		}
	default:
		return nil, ErrOracleConfig
	}
	timeout := cfg.Timeout
	if timeout <= 0 {
		timeout = oracleCloseTimeout
	}
	var client http.Client
	if cfg.Client != nil {
		client = *cfg.Client
	}
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &OracleReleaser{
		closeURL: strings.TrimRight(u.String(), "/") + spendClosePath,
		token:    strings.TrimSpace(cfg.Token),
		timeout:  timeout,
		client:   &client,
	}, nil
}

// ReleaseAllowance is the fallback Service uses for a Connection that has no
// HoldID: there is no hold to close, so it does nothing.
func (o *OracleReleaser) ReleaseAllowance(connectionID string) error { return nil }

// ReleaseHold closes the spend hold named by holdID. An empty holdID is a no-op.
func (o *OracleReleaser) ReleaseHold(connectionID, holdID string) error {
	if holdID == "" {
		return nil
	}
	payload, err := json.Marshal(struct {
		HoldID string `json:"hold_id"`
	}{holdID})
	if err != nil {
		return fmt.Errorf("%w: encode: %v", ErrOracleClose, err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), o.timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, o.closeURL, bytes.NewReader(payload))
	if err != nil {
		return fmt.Errorf("%w: build request", ErrOracleClose)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(internalTokenHeader, o.token)
	resp, err := o.client.Do(req)
	if err != nil {
		// url.Error carries the URL, which holds no secret; the token is only in a header.
		return fmt.Errorf("%w: connection %s hold %s: %s", ErrOracleClose, connectionID, holdID, o.scrub(err.Error()))
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, maxOracleReplyBytes))
	text := o.scrub(strings.TrimSpace(string(body)))
	switch {
	case resp.StatusCode == http.StatusOK:
		return nil
	case resp.StatusCode == http.StatusConflict && strings.Contains(text, alreadySettledMessage):
		return nil
	default:
		return fmt.Errorf("%w: connection %s hold %s: status %d: %s", ErrOracleClose, connectionID, holdID, resp.StatusCode, text)
	}
}

// scrub removes the token from text that may reach an error or a log.
func (o *OracleReleaser) scrub(s string) string {
	if o.token != "" {
		s = strings.ReplaceAll(s, o.token, "[redacted]")
	}
	return s
}
