package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httputil"
	"os"
	"strings"
	"time"
)

// newEventBundleMintProxy wraps chainProxy so CLI clients can mint a
// KNIRVCHAIN event-bundle NFT (chain_refactor.md §3.2/§4 Phase 2) through the
// gateway's single public entry point, without ever holding the internal
// service-to-service token KNIRVCHAIN's mint endpoint requires.
//
// The gateway's other proxies (chainProxy, backendProxy, oracleProxy) are
// deliberately dumb network-topology bridges — auth is the proxied
// service's job. KNIRVCHAIN's /api/v1/event-bundles/mint is intentionally
// internal-only (same gate as /api/v1/validation-proofs/mint), so a bare
// passthrough would force every CLI installation to carry
// KNIRV_INTERNAL_AUTH_TOKEN, defeating the point of that gate. This handler
// is the one exception: it requires the caller to already present their own
// KNIRV session Authorization header (proving they authenticated normally),
// then attaches the internal token on their behalf before forwarding.
//
// The caller's bearer token is validated against backend_server's protected
// /api/auth/me endpoint before the gateway adds the internal service token.
// This preserves the zero-trust boundary: possession of an arbitrary string
// in Authorization never grants access to the internal KNIRVCHAIN mint API.
// Bundle lookup remains public read access to already-minted, non-sensitive
// data.
type sessionAuthorizer interface {
	Authorize(context.Context, string) error
	// AuthorizeWithWallet validates the session and also returns the account's
	// bound wallet (wallet_address from /api/auth/me). It is empty when the
	// account has none bound.
	AuthorizeWithWallet(context.Context, string) (string, error)
}

// envRequireBoundWallet is the rollout flag for the MinterAddress binding
// (DIRECT_Q279b). Default unset = off = today's behaviour. When it is "1" the
// gateway denies a mint whose session has no bound wallet, and forwards the
// bound wallet to KNIRVCHAIN, which then requires minter_address to match it.
// The gateway reads it per request; a running process's environment cannot
// change from outside, so this is the same as reading it at startup.
const envRequireBoundWallet = "KNIRV_REQUIRE_BOUND_WALLET"

func gatewayRequireBoundWallet() bool {
	return strings.TrimSpace(os.Getenv(envRequireBoundWallet)) == "1"
}

type backendSessionAuthorizer struct {
	client *http.Client
}

func newBackendSessionAuthorizer(socketPath string) sessionAuthorizer {
	if strings.TrimSpace(socketPath) == "" {
		return nil
	}
	transport := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", socketPath)
	}}
	return &backendSessionAuthorizer{client: &http.Client{Transport: transport, Timeout: 5 * time.Second}}
}

func (a *backendSessionAuthorizer) Authorize(ctx context.Context, authorization string) error {
	_, err := a.fetchIdentity(ctx, authorization, false)
	return err
}

// AuthorizeWithWallet decodes wallet_address only while the binding flag is on.
// With the flag off the 200 body is drained exactly as Authorize drains it, so
// a malformed or oversized body still mints (202) and no wallet is forwarded.
func (a *backendSessionAuthorizer) AuthorizeWithWallet(ctx context.Context, authorization string) (string, error) {
	return a.fetchIdentity(ctx, authorization, gatewayRequireBoundWallet())
}

// fetchIdentity asks backend /api/auth/me whether the session is valid. When
// wantWallet is set it also decodes wallet_address from the 200 body.
func (a *backendSessionAuthorizer) fetchIdentity(ctx context.Context, authorization string, wantWallet bool) (string, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://backend/api/auth/me", nil)
	if err != nil {
		return "", err
	}
	request.Header.Set("Authorization", authorization)
	response, err := a.client.Do(request)
	if err != nil {
		return "", fmt.Errorf("authorization service unavailable: %w", err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, 64<<10))
		if response.StatusCode == http.StatusUnauthorized || response.StatusCode == http.StatusForbidden {
			return "", errInvalidSession
		}
		return "", fmt.Errorf("authorization service returned %d", response.StatusCode)
	}
	if !wantWallet {
		_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, 64<<10))
		return "", nil
	}
	// wallet_address is omitted by /api/auth/me when the account has no bound
	// wallet, or when its D1 lookup failed. Both decode to "" here.
	var me struct {
		WalletAddress string `json:"wallet_address"`
	}
	if err := json.NewDecoder(io.LimitReader(response.Body, 64<<10)).Decode(&me); err != nil {
		return "", fmt.Errorf("authorization service returned an unreadable identity: %w", err)
	}
	return strings.TrimSpace(me.WalletAddress), nil
}

var errInvalidSession = fmt.Errorf("invalid or expired session token")

func newEventBundleMintProxy(chainProxy *httputil.ReverseProxy, internalAuthToken string, authorizer sessionAuthorizer) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			authorization := strings.TrimSpace(r.Header.Get("Authorization"))
			parts := strings.Fields(authorization)
			if len(parts) != 2 || !strings.EqualFold(parts[0], "Bearer") || parts[1] == "" {
				http.Error(w, "authentication required", http.StatusUnauthorized)
				return
			}
			if authorizer == nil {
				http.Error(w, "authorization service is not configured", http.StatusServiceUnavailable)
				return
			}
			boundWallet, err := authorizer.AuthorizeWithWallet(r.Context(), authorization)
			if err != nil {
				if errors.Is(err, errInvalidSession) {
					http.Error(w, err.Error(), http.StatusUnauthorized)
				} else {
					http.Error(w, err.Error(), http.StatusServiceUnavailable)
				}
				return
			}
			boundWallet = strings.TrimSpace(boundWallet)
			if boundWallet == "" && gatewayRequireBoundWallet() {
				// Fail closed: with the binding enforced, a session with no
				// bound wallet cannot mint in any wallet's name.
				http.Error(w, "a bound wallet is required to mint event bundles", http.StatusForbidden)
				return
			}
			if internalAuthToken == "" {
				http.Error(w, "event bundle minting is not configured", http.StatusServiceUnavailable)
				return
			}
			// Header for a plain ReverseProxy (no gateway Rewrite); the context
			// value is what the gateway's Rewrite re-applies after stripping.
			r.Header.Set("X-KNIRV-Internal-Token", internalAuthToken)
			r = r.WithContext(withGatewayInternalToken(r.Context(), internalAuthToken))
			// Bound wallet for KNIRVCHAIN's minter check. Context only, like the
			// token: sanitizeForwardedRequest is the sole writer of the header.
			r = r.WithContext(withGatewayBoundWallet(r.Context(), boundWallet))
		}
		chainProxy.ServeHTTP(w, r)
	})
}
