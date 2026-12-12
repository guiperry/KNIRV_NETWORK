package connection

// HTTPOracleClient is the OracleTicketIssuer over HTTP. It posts the two signed
// messages to <BaseURL>/oracle/v3/spend/ticket/signed (I1a). BaseURL is the Oracle
// the node reaches today (KNIRV_ORACLE_URL, else the gateway): the caller resolves
// it, this file reads no environment. It sends only Content-Type: the Oracle route
// is authorised by the two SDK signatures, so there is no internal service token
// and no Authorization header, on any node.

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	knirvsigning "github.com/guiperry/knirv-sdk-go/signing"
)

// DefaultOracleTimeout bounds one signed POST when no client is supplied.
const DefaultOracleTimeout = 10 * time.Second

// HTTPOracleClient posts to the Oracle's signed ticket route. With a nil HTTP it uses
// a client with DefaultOracleTimeout that does not follow redirects (a redirect is
// returned as a non-200 answer, which the handler maps to 503): the route is public,
// so a hung or redirecting Oracle must not hold a request open (I1b V R2). A caller
// that supplies HTTP owns its timeout and redirect policy; NewOracleHTTPClient builds
// the default with a chosen timeout.
type HTTPOracleClient struct {
	BaseURL string
	HTTP    *http.Client
}

// NewOracleHTTPClient returns the default client: the given timeout (0 = the default)
// and no redirects.
func NewOracleHTTPClient(timeout time.Duration) *http.Client {
	if timeout <= 0 {
		timeout = DefaultOracleTimeout
	}
	return &http.Client{
		Timeout:       timeout,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

var defaultOracleClient = NewOracleHTTPClient(0)

// IssueSigned implements OracleTicketIssuer.
func (c *HTTPOracleClient) IssueSigned(ctx context.Context, payer, attest knirvsigning.SignedMessage) (knirvsigning.ResourceTicketRecord, error) {
	var none knirvsigning.ResourceTicketRecord
	if c == nil || strings.TrimSpace(c.BaseURL) == "" {
		return none, fmt.Errorf("relay ticket: oracle url not set")
	}
	body, err := json.Marshal(struct {
		PayerMessage knirvsigning.SignedMessage `json:"payer_message"`
		Attestation  knirvsigning.SignedMessage `json:"attestation"`
	}{payer, attest})
	if err != nil {
		return none, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(c.BaseURL, "/")+"/oracle/v3/spend/ticket/signed", bytes.NewReader(body))
	if err != nil {
		return none, err
	}
	req.Header.Set("Content-Type", "application/json")
	hc := c.HTTP
	if hc == nil {
		hc = defaultOracleClient
	}
	resp, err := hc.Do(req)
	if err != nil {
		return none, fmt.Errorf("relay ticket: oracle: %w", err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, relayOracleMaxBody))
	if err != nil {
		return none, fmt.Errorf("relay ticket: oracle body: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return none, &OracleError{Status: resp.StatusCode, Msg: strings.TrimSpace(string(raw))}
	}
	var rec knirvsigning.ResourceTicketRecord
	if err := json.Unmarshal(raw, &rec); err != nil {
		return none, fmt.Errorf("relay ticket: oracle reply: %w", err)
	}
	return rec, nil
}
