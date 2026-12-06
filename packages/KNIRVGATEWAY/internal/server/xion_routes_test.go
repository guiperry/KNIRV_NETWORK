package server

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/gorilla/mux"
)

// xionFakeAuthorizer accepts exactly one synthetic session token.
type xionFakeAuthorizer struct{ token string }

func (a xionFakeAuthorizer) Authorize(_ context.Context, authorization string) error {
	if authorization == a.token {
		return nil
	}
	return errInvalidSession
}

func (a xionFakeAuthorizer) AuthorizeWithWallet(ctx context.Context, authorization string) (string, error) {
	return "", a.Authorize(ctx, authorization)
}

const xionTestSession = "Bearer synthetic-session"

func TestXionRPCBodyClassification(t *testing.T) {
	cases := []struct {
		name string
		body string
		read bool
	}{
		{"single status", `{"jsonrpc":"2.0","id":1,"method":"status","params":{}}`, true},
		{"single tx_search", `{"jsonrpc":"2.0","id":1,"method":"tx_search","params":{}}`, true},
		{"single broadcast_tx_sync", `{"jsonrpc":"2.0","id":1,"method":"broadcast_tx_sync","params":{"tx":"AA=="}}`, false},
		{"single broadcast_tx_commit", `{"method":"broadcast_tx_commit"}`, false},
		{"unknown method is a send", `{"method":"some_new_mutator"}`, false},
		{"batch with a broadcast", `[{"method":"status"},{"method":"broadcast_tx_async"}]`, false},
		{"batch of reads", `[{"method":"status"},{"method":"health"}]`, true},
		{"empty batch", `[]`, false},
		{"duplicate method keys read then send", `{"method":"status","method":"broadcast_tx_sync"}`, false},
		{"duplicate method keys send then read", `{"method":"broadcast_tx_sync","method":"status"}`, false},
		{"duplicate method keys both read", `{"method":"status","method":"health"}`, false},
		{"read then trailing send object", `{"method":"status"} {"method":"broadcast_tx_sync"}`, false},
		{"read then trailing read object", `{"method":"status"}{"method":"status"}`, false},
		{"read then trailing garbage", `{"method":"status"}x`, false},
		{"read then trailing whitespace", "{\"method\":\"status\"}\n  ", true},
		{"method not a string", `{"method":["status"]}`, false},
		{"missing method", `{"id":1}`, false},
		{"not json", `status`, false},
		{"empty body", ``, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := xionRPCBodyIsRead([]byte(tc.body)); got != tc.read {
				t.Fatalf("xionRPCBodyIsRead(%q) = %v, want %v", tc.body, got, tc.read)
			}
		})
	}
}

func TestXionRequestSendsClassification(t *testing.T) {
	cases := []struct {
		name   string
		method string
		target string
		body   string
		prefix string
		sends  bool
	}{
		{"rpc GET status", http.MethodGet, "/api/xion/rpc/status", "", xionAPIRPCPrefix, false},
		{"rpc GET broadcast form", http.MethodGet, "/api/xion/rpc/broadcast_tx_sync?tx=0x00", "", xionAPIRPCPrefix, true},
		{"rpc GET unknown path", http.MethodGet, "/api/xion/rpc/", "", xionAPIRPCPrefix, true},
		{"rpc GET nested path", http.MethodGet, "/api/xion/rpc/status/extra", "", xionAPIRPCPrefix, true},
		{"rpc POST URI form", http.MethodPost, "/api/xion/rpc/status", `{"method":"status"}`, xionAPIRPCPrefix, true},
		{"rpc POST read", http.MethodPost, "/api/xion/rpc/", `{"method":"status"}`, xionAPIRPCPrefix, false},
		{"rpc PUT", http.MethodPut, "/api/xion/rpc/", "", xionAPIRPCPrefix, true},
		{"rest GET balances", http.MethodGet, "/api/xion/rest/cosmos/bank/v1beta1/balances/x", "", xionAPIRESTPrefix, false},
		{"rest POST broadcast", http.MethodPost, "/api/xion/rest/cosmos/tx/v1beta1/txs", `{}`, xionAPIRESTPrefix, true},
		{"rest POST simulate", http.MethodPost, "/api/xion/rest/cosmos/tx/v1beta1/simulate", `{}`, xionAPIRESTPrefix, false},
		{"rest DELETE", http.MethodDelete, "/api/xion/rest/cosmos/x", "", xionAPIRESTPrefix, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest(tc.method, tc.target, strings.NewReader(tc.body))
			if got := xionRequestSends(r, []byte(tc.body), tc.prefix); got != tc.sends {
				t.Fatalf("xionRequestSends = %v, want %v", got, tc.sends)
			}
		})
	}
}

// newXionTestRouter wires the gateway routes to a counting synthetic upstream.
func newXionTestRouter(t *testing.T, authorizer sessionAuthorizer) (*mux.Router, *int32) {
	t.Helper()
	var hits int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&hits, 1)
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "upstream:"+r.URL.Path)
	}))
	t.Cleanup(upstream.Close)
	router := mux.NewRouter()
	if err := registerXionGatewayRoutes(router, upstream.URL, upstream.URL, dhtAPIDeps{authorizer: authorizer}); err != nil {
		t.Fatalf("registerXionGatewayRoutes: %v", err)
	}
	return router, &hits
}

func doXion(t *testing.T, router http.Handler, method, target, body, auth string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, target, bytes.NewReader([]byte(body)))
	req.RemoteAddr = "192.0.2.10:5555"
	if auth != "" {
		req.Header.Set("Authorization", auth)
	}
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	return rec
}

func TestXionGatewayContracts(t *testing.T) {
	auth := xionFakeAuthorizer{token: xionTestSession}
	router, hits := newXionTestRouter(t, auth)
	const rpcStatus = `{"jsonrpc":"2.0","id":1,"method":"status"}`
	const rpcBroadcast = `{"jsonrpc":"2.0","id":1,"method":"broadcast_tx_sync","params":{"tx":"AA=="}}`

	cases := []struct {
		name     string
		method   string
		target   string
		body     string
		auth     string
		wantCode int
		wantHit  bool
	}{
		{"rpc read open", http.MethodPost, "/api/xion/rpc/", rpcStatus, "", http.StatusOK, true},
		{"rpc GET read open", http.MethodGet, "/api/xion/rpc/status", "", "", http.StatusOK, true},
		{"rpc broadcast without login", http.MethodPost, "/api/xion/rpc/", rpcBroadcast, "", http.StatusUnauthorized, false},
		{"rpc broadcast with bad token", http.MethodPost, "/api/xion/rpc/", rpcBroadcast, "Bearer wrong", http.StatusUnauthorized, false},
		{"rpc broadcast GET form without login", http.MethodGet, "/api/xion/rpc/broadcast_tx_sync?tx=0x00", "", "", http.StatusUnauthorized, false},
		{"rpc batch with broadcast without login", http.MethodPost, "/api/xion/rpc/", `[{"method":"status"},{"method":"broadcast_tx_async"}]`, "", http.StatusUnauthorized, false},
		{"rpc read with trailing broadcast without login", http.MethodPost, "/api/xion/rpc/", rpcStatus + ` ` + rpcBroadcast, "", http.StatusUnauthorized, false},
		{"rpc broadcast with login", http.MethodPost, "/api/xion/rpc/", rpcBroadcast, xionTestSession, http.StatusOK, true},
		{"rest broadcast without login", http.MethodPost, "/api/xion/rest/cosmos/tx/v1beta1/txs", `{"tx_bytes":"AA=="}`, "", http.StatusUnauthorized, false},
		{"rest broadcast with login", http.MethodPost, "/api/xion/rest/cosmos/tx/v1beta1/txs", `{"tx_bytes":"AA=="}`, xionTestSession, http.StatusOK, true},
		{"rest balances open", http.MethodGet, "/api/xion/rest/cosmos/bank/v1beta1/balances/x", "", "", http.StatusOK, true},
		{"rest simulate open", http.MethodPost, "/api/xion/rest/cosmos/tx/v1beta1/simulate", `{}`, "", http.StatusOK, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			before := atomic.LoadInt32(hits)
			rec := doXion(t, router, tc.method, tc.target, tc.body, tc.auth)
			if rec.Code != tc.wantCode {
				t.Fatalf("status = %d, want %d (body %q)", rec.Code, tc.wantCode, rec.Body.String())
			}
			forwarded := atomic.LoadInt32(hits) > before
			if forwarded != tc.wantHit {
				t.Fatalf("forwarded = %v, want %v", forwarded, tc.wantHit)
			}
			if rec.Code == http.StatusUnauthorized && rec.Header().Get("Cache-Control") != gatedCacheControl {
				t.Fatalf("401 must be no-store, got %q", rec.Header().Get("Cache-Control"))
			}
		})
	}
}

func TestXionGatewayStripsPrefix(t *testing.T) {
	router, _ := newXionTestRouter(t, xionFakeAuthorizer{token: xionTestSession})
	rec := doXion(t, router, http.MethodGet, "/api/xion/rpc/status", "", "")
	if got := rec.Body.String(); got != "upstream:/status" {
		t.Fatalf("upstream saw %q, want upstream:/status", got)
	}
	rec = doXion(t, router, http.MethodGet, "/api/xion/rest/cosmos/bank/v1beta1/balances/x", "", "")
	if got := rec.Body.String(); got != "upstream:/cosmos/bank/v1beta1/balances/x" {
		t.Fatalf("upstream saw %q", got)
	}
}

func TestXionGatewayFailsClosedWithoutAuthorizer(t *testing.T) {
	router, hits := newXionTestRouter(t, nil)
	rec := doXion(t, router, http.MethodPost, "/api/xion/rest/cosmos/tx/v1beta1/txs", `{}`, xionTestSession)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503", rec.Code)
	}
	if atomic.LoadInt32(hits) != 0 {
		t.Fatal("send reached upstream without an authorizer")
	}
	if rec := doXion(t, router, http.MethodGet, "/api/xion/rpc/status", "", ""); rec.Code != http.StatusOK {
		t.Fatalf("reads must stay open without an authorizer, got %d", rec.Code)
	}
}

func TestXionGatewayBodyCap(t *testing.T) {
	router, hits := newXionTestRouter(t, xionFakeAuthorizer{token: xionTestSession})
	big := strings.Repeat("a", xionMaxBodyBytes+1)
	rec := doXion(t, router, http.MethodPost, "/api/xion/rpc/", big, "")
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("status = %d, want 413", rec.Code)
	}
	rec = doXion(t, router, http.MethodPost, "/api/xion/rest/cosmos/tx/v1beta1/txs", big, xionTestSession)
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("REST status = %d, want 413", rec.Code)
	}
	if atomic.LoadInt32(hits) != 0 {
		t.Fatal("oversized body reached upstream")
	}
}

func TestXionGatewaySendRateLimitPerSubject(t *testing.T) {
	router, _ := newXionTestRouter(t, xionFakeAuthorizer{token: xionTestSession})
	const body = `{"tx_bytes":"AA=="}`
	for i := 0; i < xionSendLimitPerMinute; i++ {
		if rec := doXion(t, router, http.MethodPost, "/api/xion/rest/cosmos/tx/v1beta1/txs", body, xionTestSession); rec.Code != http.StatusOK {
			t.Fatalf("send %d status = %d, want 200", i, rec.Code)
		}
	}
	rec := doXion(t, router, http.MethodPost, "/api/xion/rest/cosmos/tx/v1beta1/txs", body, xionTestSession)
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("send over limit status = %d, want 429", rec.Code)
	}
}
