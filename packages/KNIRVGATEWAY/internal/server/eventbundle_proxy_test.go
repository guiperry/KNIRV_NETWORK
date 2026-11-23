package server

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"strings"
	"testing"
)

type stubSessionAuthorizer struct {
	err    error
	wallet string
}

func (s stubSessionAuthorizer) Authorize(_ context.Context, authorization string) error {
	if authorization != "Bearer valid-session" {
		return errInvalidSession
	}
	return s.err
}

func (s stubSessionAuthorizer) AuthorizeWithWallet(_ context.Context, authorization string) (string, error) {
	if authorization != "Bearer valid-session" {
		return "", errInvalidSession
	}
	return s.wallet, s.err
}

// boundWalletProxy is the mint proxy in front of an upstream that records the
// headers it received. It uses gatewayRewrite, the same sanitizer the real
// chain proxy uses, so header handling is what production does.
// Each upstream call sends its inbound headers on the returned channel before
// it replies, so the channel carries the happens-before edge (no shared vars).
func boundWalletProxy(t *testing.T, authorizer sessionAuthorizer) (http.Handler, chan http.Header) {
	t.Helper()
	seen := make(chan http.Header, 16)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen <- r.Header.Clone()
		w.WriteHeader(http.StatusAccepted)
	}))
	t.Cleanup(upstream.Close)
	target, _ := url.Parse(upstream.URL)
	proxy := &httputil.ReverseProxy{Rewrite: gatewayRewrite(target)}
	return newEventBundleMintProxy(proxy, "internal-token", authorizer), seen
}

func postMint(t *testing.T, handler http.Handler, clientWallet string) *httptest.ResponseRecorder {
	t.Helper()
	request := httptest.NewRequest(http.MethodPost, "/api/v1/event-bundles/mint", strings.NewReader(`{}`))
	request.Header.Set("Authorization", "Bearer valid-session")
	if clientWallet != "" {
		request.Header.Set("X-KNIRV-Bound-Wallet", clientWallet)
	}
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	return response
}

func TestEventBundleMintProxyForwardsBoundWalletFromAuthorizerOnly(t *testing.T) {
	t.Setenv(envRequireBoundWallet, "1")
	handler, seen := boundWalletProxy(t, stubSessionAuthorizer{wallet: "knirv1real"})
	// The client sends a forged wallet header; only the authorizer's value may reach the chain.
	if response := postMint(t, handler, "knirv1attacker"); response.Code != http.StatusAccepted {
		t.Fatalf("mint = %d", response.Code)
	}
	if len(seen) != 1 {
		t.Fatalf("upstream calls = %d", len(seen))
	}
	if got := (<-seen).Get("X-KNIRV-Bound-Wallet"); got != "knirv1real" {
		t.Fatalf("chain saw bound wallet %q, want the authorizer's value", got)
	}
}

func TestEventBundleMintProxyClientWalletHeaderNeverReachesChain(t *testing.T) {
	// Flag off and no bound wallet: the client's forged header must still be stripped.
	handler, seen := boundWalletProxy(t, stubSessionAuthorizer{wallet: ""})
	if response := postMint(t, handler, "knirv1attacker"); response.Code != http.StatusAccepted {
		t.Fatalf("mint = %d", response.Code)
	}
	if got := (<-seen).Values("X-KNIRV-Bound-Wallet"); len(got) != 0 {
		t.Fatalf("client-sent X-KNIRV-Bound-Wallet reached the chain: %v", got)
	}
}

func TestEventBundleMintProxyFailsClosedWithoutBoundWalletWhenFlagOn(t *testing.T) {
	t.Setenv(envRequireBoundWallet, "1")
	for _, wallet := range []string{"", "   "} {
		handler, seen := boundWalletProxy(t, stubSessionAuthorizer{wallet: wallet})
		if response := postMint(t, handler, ""); response.Code != http.StatusForbidden {
			t.Fatalf("wallet %q: status = %d, want 403", wallet, response.Code)
		}
		if len(seen) != 0 {
			t.Fatalf("wallet %q: upstream reached despite fail-closed (calls=%d)", wallet, len(seen))
		}
	}
}

func TestEventBundleMintProxyFlagOffKeepsUnboundWalletMinting(t *testing.T) {
	// Default (unset) and any value other than exactly "1" are OFF.
	for _, value := range []string{"", "0", "true", " yes "} {
		t.Setenv(envRequireBoundWallet, value)
		handler, seen := boundWalletProxy(t, stubSessionAuthorizer{wallet: ""})
		if response := postMint(t, handler, ""); response.Code != http.StatusAccepted || len(seen) != 1 {
			t.Fatalf("flag %q: status = %d calls = %d, want today's behaviour (202, 1 call)", value, response.Code, len(seen))
		}
	}
}

// realAuthorizerFor returns the production backendSessionAuthorizer pointed at
// a test server that replies to /api/auth/me with the given status and body.
func realAuthorizerFor(t *testing.T, status int, body string) sessionAuthorizer {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	return &backendSessionAuthorizer{client: &http.Client{Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "tcp", srv.Listener.Addr().String())
		},
	}}}
}

// With the flag OFF the identity body is never decoded: today's behaviour
// (drain and mint, 202) must hold for a malformed or oversized 200 body, and
// no wallet is forwarded even when the body names one.
func TestEventBundleMintProxyFlagOffIgnoresIdentityBody(t *testing.T) {
	t.Setenv(envRequireBoundWallet, "")
	bodies := map[string]string{
		"malformed":    `not json`,
		"oversized":    `{"user_id":"u","pad":"` + strings.Repeat("a", 70<<10) + `","wallet_address":"knirv1real"}`,
		"names wallet": `{"user_id":"u","wallet_address":"knirv1real"}`,
	}
	for name, body := range bodies {
		handler, seen := boundWalletProxy(t, realAuthorizerFor(t, http.StatusOK, body))
		if response := postMint(t, handler, ""); response.Code != http.StatusAccepted {
			t.Fatalf("%s body with flag off: status = %d, want 202", name, response.Code)
		}
		if len(seen) != 1 {
			t.Fatalf("%s body with flag off: upstream calls = %d, want 1", name, len(seen))
		}
		if got := (<-seen).Values("X-KNIRV-Bound-Wallet"); len(got) != 0 {
			t.Fatalf("%s body with flag off: wallet forwarded %v, want none", name, got)
		}
	}
}

// With the flag ON the same malformed body is a non-session failure (503), and
// the oversized body is also unreadable within the 64 KiB cap.
func TestEventBundleMintProxyFlagOnRejectsUnreadableIdentityBody(t *testing.T) {
	t.Setenv(envRequireBoundWallet, "1")
	oversized := `{"user_id":"u","pad":"` + strings.Repeat("a", 70<<10) + `","wallet_address":"knirv1real"}`
	for name, body := range map[string]string{"malformed": `not json`, "oversized": oversized} {
		handler, seen := boundWalletProxy(t, realAuthorizerFor(t, http.StatusOK, body))
		if response := postMint(t, handler, ""); response.Code != http.StatusServiceUnavailable {
			t.Fatalf("%s body with flag on: status = %d, want 503", name, response.Code)
		}
		if len(seen) != 0 {
			t.Fatalf("%s body with flag on: upstream reached", name)
		}
	}
}

func TestBackendSessionAuthorizerParsesWalletAddress(t *testing.T) {
	// The body is decoded only while the binding flag is on.
	t.Setenv(envRequireBoundWallet, "1")
	cases := []struct {
		name       string
		status     int
		body       string
		wantWallet string
		wantErr    error
		wantAnyErr bool
	}{
		{name: "bound wallet returned", status: http.StatusOK, body: `{"user_id":"u","wallet_address":"knirv1abc"}`, wantWallet: "knirv1abc"},
		{name: "unbound omits field", status: http.StatusOK, body: `{"user_id":"u"}`, wantWallet: ""},
		{name: "rejected session", status: http.StatusUnauthorized, body: `{}`, wantErr: errInvalidSession},
		{name: "malformed 200 body is not a session error", status: http.StatusOK, body: `not json`, wantAnyErr: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer srv.Close()
			authorizer := &backendSessionAuthorizer{client: &http.Client{Transport: &http.Transport{
				DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
					return (&net.Dialer{}).DialContext(ctx, "tcp", srv.Listener.Addr().String())
				},
			}}}
			wallet, err := authorizer.AuthorizeWithWallet(context.Background(), "Bearer valid-session")
			if tc.wantErr != nil {
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("err = %v, want %v", err, tc.wantErr)
				}
				return
			}
			if tc.wantAnyErr {
				if err == nil || errors.Is(err, errInvalidSession) {
					t.Fatalf("err = %v, want a non-session error", err)
				}
				return
			}
			if err != nil || wallet != tc.wantWallet {
				t.Fatalf("wallet = %q err = %v, want %q", wallet, err, tc.wantWallet)
			}
		})
	}
}

func TestEventBundleMintProxyRequiresValidatedSession(t *testing.T) {
	upstreamCalls := 0
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamCalls++
		if r.Header.Get("X-KNIRV-Internal-Token") != "internal-token" {
			t.Fatalf("internal token was not injected")
		}
		w.WriteHeader(http.StatusAccepted)
	}))
	defer upstream.Close()
	target, _ := url.Parse(upstream.URL)
	proxy := httputil.NewSingleHostReverseProxy(target)
	handler := newEventBundleMintProxy(proxy, "internal-token", stubSessionAuthorizer{})

	request := httptest.NewRequest(http.MethodPost, "/api/v1/event-bundles/mint", strings.NewReader(`{}`))
	request.Header.Set("Authorization", "Bearer valid-session")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusAccepted || upstreamCalls != 1 {
		t.Fatalf("valid mint = %d, calls=%d", response.Code, upstreamCalls)
	}

	request = httptest.NewRequest(http.MethodPost, "/api/v1/event-bundles/mint", strings.NewReader(`{}`))
	request.Header.Set("Authorization", "Bearer forged")
	response = httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusUnauthorized || upstreamCalls != 1 {
		t.Fatalf("forged mint = %d, calls=%d", response.Code, upstreamCalls)
	}
}

func TestEventBundleMintProxyFailsClosedWhenAuthUnavailable(t *testing.T) {
	target, _ := url.Parse("http://unused.invalid")
	proxy := httputil.NewSingleHostReverseProxy(target)
	handler := newEventBundleMintProxy(proxy, "internal-token", stubSessionAuthorizer{err: errors.New("backend down")})
	request := httptest.NewRequest(http.MethodPost, "/api/v1/event-bundles/mint", nil)
	request.Header.Set("Authorization", "Bearer valid-session")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503", response.Code)
	}
}

// The gateway must forward the bound wallet byte-for-byte: the chain compares
// it case-sensitively against the minter, so a gateway that lowercases or
// otherwise rewrites a mixed-case wallet would cause spurious refusals. Uses
// the real authorizer parser (not the stub) so the parse path is covered too.
func TestEventBundleMintForwardsWalletExactCase(t *testing.T) {
	t.Setenv(envRequireBoundWallet, "1")
	handler, seen := boundWalletProxy(t, realAuthorizerFor(t, http.StatusOK, `{"user_id":"u","wallet_address":"knirv1RealMixedCase"}`))
	if response := postMint(t, handler, ""); response.Code != http.StatusAccepted {
		t.Fatalf("mint = %d, want 202", response.Code)
	}
	if got := (<-seen).Get("X-KNIRV-Bound-Wallet"); got != "knirv1RealMixedCase" {
		t.Fatalf("forwarded wallet = %q, want exact case knirv1RealMixedCase", got)
	}
}
