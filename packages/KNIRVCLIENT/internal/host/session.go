package host

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
)

// ControllerSession is the token that the Controller gateway issued after the
// mobile app approved this desktop's short-lived QR login. It is not a local
// role assertion: every privileged action is still checked with the gateway.
type ControllerSession struct {
	Gateway string `json:"gateway"`
	Token   string `json:"token"`
}

// TrustedGatewayURL normalises a gateway URL and refuses anything that is not
// HTTPS, except loopback HTTP for development.
func TrustedGatewayURL(raw string) (string, error) {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || parsed.Scheme == "" || parsed.Host == "" {
		return "", fmt.Errorf("Controller gateway URL is invalid")
	}
	if parsed.Scheme != "https" && !(parsed.Scheme == "http" && (parsed.Hostname() == "localhost" || parsed.Hostname() == "127.0.0.1" || parsed.Hostname() == "::1")) {
		return "", fmt.Errorf("Controller entitlement requires HTTPS (HTTP is allowed only for loopback development)")
	}
	return strings.TrimRight(parsed.String(), "/"), nil
}

// AuthenticatedControllerJSON performs a bearer-authenticated GET and decodes
// the JSON body into target.
func AuthenticatedControllerJSON(ctx context.Context, client *http.Client, endpoint, token string, target any) error {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return err
	}
	request.Header.Set("Accept", "application/json")
	request.Header.Set("Authorization", "Bearer "+token)

	response, err := client.Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("Controller returned %s", response.Status)
	}
	decoder := json.NewDecoder(io.LimitReader(response.Body, 1<<20))
	if err := decoder.Decode(target); err != nil {
		return fmt.Errorf("decode Controller response: %w", err)
	}
	return nil
}
