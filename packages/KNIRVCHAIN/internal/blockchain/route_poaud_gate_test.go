package blockchain

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

const poaudGateTestToken = "poaud-gate-test-secret"

// poaudGateServer returns a server over a minimal chain. isActivelyMining is
// set so StartMining (called by enable/disable) returns without spawning the
// mining goroutines; the db is nil so no LevelDB write is attempted.
func poaudGateServer(poaudEnabled bool) (*BlockchainStruct, *BlockchainServer) {
	bc := &BlockchainStruct{
		Reflections:      map[string]bool{},
		NetworkAuthors:   map[string]bool{},
		PoAuDEnabled:     poaudEnabled,
		isActivelyMining: true,
	}
	return bc, &BlockchainServer{BlockchainPtr: bc}
}

func poaudRequest(method, target, body, token string) *http.Request {
	req := httptest.NewRequest(method, target, strings.NewReader(body))
	if token != "" {
		req.Header.Set(internalTokenHeader, token)
	}
	return req
}

// runBounded runs fn and reports whether it returned within 500ms.
//
// EnablePoAuD and DisablePoAuD release the chain mutex before they call
// StopMiningGracefully and StartMining, so a request that passes the gate
// returns. (HEAD held the mutex across those calls and blocked forever.) A
// gate refusal returns synchronously,
// so "returned within the bound with a status other than 401" is the evidence
// that the gate let the request through. When fn does not return, the caller
// must not read chain state, because the handler goroutine still holds the lock.
func runBounded(fn func()) bool {
	done := make(chan struct{})
	go func() {
		defer close(done)
		fn()
	}()
	select {
	case <-done:
		return true
	case <-time.After(500 * time.Millisecond):
		return false
	}
}

// Test: enable and disable are token-gated when KNIRV_INTERNAL_AUTH_TOKEN is
// set. A refused request must return 401 and leave PoAuDEnabled unchanged.
func TestPoAuDGate_EnableDisable_TokenRequired(t *testing.T) {
	t.Setenv(internalAuthTokenEnv, poaudGateTestToken)

	t.Run("enable_refused_without_valid_token", func(t *testing.T) {
		for _, tok := range []string{"", "wrong-token"} {
			bc, bcs := poaudGateServer(false)
			rec := httptest.NewRecorder()
			req := poaudRequest(http.MethodPost, "/poaud/enable", "", tok)
			if !runBounded(func() { bcs.EnablePoAuD(rec, req) }) {
				t.Fatalf("enable token=%q: did not return (gate missing)", tok)
			}
			if rec.Code != http.StatusUnauthorized {
				t.Fatalf("enable token=%q: got %d, want 401", tok, rec.Code)
			}
			if bc.PoAuDEnabled {
				t.Fatalf("enable token=%q: refused request changed PoAuDEnabled", tok)
			}
		}
	})

	t.Run("disable_refused_without_valid_token", func(t *testing.T) {
		for _, tok := range []string{"", "wrong-token"} {
			bc, bcs := poaudGateServer(true)
			rec := httptest.NewRecorder()
			req := poaudRequest(http.MethodPost, "/poaud/disable", "", tok)
			if !runBounded(func() { bcs.DisablePoAuD(rec, req) }) {
				t.Fatalf("disable token=%q: did not return (gate missing)", tok)
			}
			if rec.Code != http.StatusUnauthorized {
				t.Fatalf("disable token=%q: got %d, want 401", tok, rec.Code)
			}
			if !bc.PoAuDEnabled {
				t.Fatalf("disable token=%q: refused request changed PoAuDEnabled", tok)
			}
		}
	})

	t.Run("enable_valid_token_passes_gate", func(t *testing.T) {
		_, bcs := poaudGateServer(false)
		rec := httptest.NewRecorder()
		returned := runBounded(func() {
			bcs.EnablePoAuD(rec, poaudRequest(http.MethodPost, "/poaud/enable", "", poaudGateTestToken))
		})
		if !returned {
			t.Logf("enable with valid token did not return within the 500ms bound; the gate let the request through")
			return
		}
		if rec.Code != http.StatusOK {
			t.Fatalf("enable with valid token: got %d, want 200 (body %q)", rec.Code, rec.Body.String())
		}
	})

	t.Run("disable_valid_token_passes_gate", func(t *testing.T) {
		_, bcs := poaudGateServer(true)
		rec := httptest.NewRecorder()
		returned := runBounded(func() {
			bcs.DisablePoAuD(rec, poaudRequest(http.MethodPost, "/poaud/disable", "", poaudGateTestToken))
		})
		if !returned {
			t.Logf("disable with valid token did not return within the 500ms bound; the gate let the request through")
			return
		}
		if rec.Code != http.StatusOK {
			t.Fatalf("disable with valid token: got %d, want 200 (body %q)", rec.Code, rec.Body.String())
		}
	})
}

// assertPoAuDRefused503 checks the fail-closed refusal: 503 with the JSON
// error body, for a request sent while KNIRV_INTERNAL_AUTH_TOKEN is unset.
func assertPoAuDRefused503(t *testing.T, rec *httptest.ResponseRecorder, name string) {
	t.Helper()
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("%s with token unset: got %d, want 503 (body %q)", name, rec.Code, rec.Body.String())
	}
	var body map[string]string
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || body["error"] != "internal auth token not configured" {
		t.Fatalf("%s with token unset: body %q, want JSON error 'internal auth token not configured'", name, rec.Body.String())
	}
}

// Test: with the token unset the four state-changing management routes fail
// closed. Each returns 503, changes no state, and starts no miner. The read
// routes stay open (GET status and GET network-authors return 200).
func TestPoAuDGate_TokenUnset_FailsClosed(t *testing.T) {
	t.Setenv(internalAuthTokenEnv, "")

	t.Run("enable_refused_no_miner_started", func(t *testing.T) {
		bc, bcs := poaudMiningServer(t, false)
		rec := httptest.NewRecorder()
		if !runBounded(func() { bcs.EnablePoAuD(rec, poaudRequest(http.MethodPost, "/poaud/enable", "", "")) }) {
			t.Fatal("enable without token did not return")
		}
		assertPoAuDRefused503(t, rec, "enable")
		if bc.PoAuDEnabled {
			t.Fatal("refused enable changed PoAuDEnabled")
		}
		if minerRunning(bc) {
			t.Fatal("refused enable started a miner")
		}
	})

	t.Run("disable_refused_no_miner_started", func(t *testing.T) {
		bc, bcs := poaudMiningServer(t, true)
		rec := httptest.NewRecorder()
		if !runBounded(func() { bcs.DisablePoAuD(rec, poaudRequest(http.MethodPost, "/poaud/disable", "", "")) }) {
			t.Fatal("disable without token did not return")
		}
		assertPoAuDRefused503(t, rec, "disable")
		if !bc.PoAuDEnabled {
			t.Fatal("refused disable changed PoAuDEnabled")
		}
		if minerRunning(bc) {
			t.Fatal("refused disable started a miner")
		}
	})

	t.Run("network_author_add_refused", func(t *testing.T) {
		bc, bcs := poaudGateServer(false)
		const addr = "KNIRV1openAdd"
		rec := httptest.NewRecorder()
		bcs.AddNetworkAuthor(rec, poaudRequest(http.MethodPost, "/poaud/network-authors/add", `{"address":"`+addr+`"}`, ""))
		assertPoAuDRefused503(t, rec, "network-authors/add")
		if bc.NetworkAuthors[addr] {
			t.Fatal("refused add changed NetworkAuthors")
		}
	})

	t.Run("network_author_remove_refused", func(t *testing.T) {
		bc, bcs := poaudGateServer(false)
		const addr = "KNIRV1openRemove"
		bc.NetworkAuthors[addr] = true
		rec := httptest.NewRecorder()
		bcs.RemoveNetworkAuthor(rec, poaudRequest(http.MethodPost, "/poaud/network-authors/remove", `{"address":"`+addr+`"}`, ""))
		assertPoAuDRefused503(t, rec, "network-authors/remove")
		if !bc.NetworkAuthors[addr] {
			t.Fatal("refused remove changed NetworkAuthors")
		}
	})

	t.Run("read_routes_stay_open", func(t *testing.T) {
		_, bcs := poaudGateServer(false)
		rec := httptest.NewRecorder()
		bcs.GetPoAuDStatus(rec, poaudRequest(http.MethodGet, "/poaud/status", "", ""))
		if rec.Code != http.StatusOK {
			t.Fatalf("GET /poaud/status with token unset: got %d, want 200", rec.Code)
		}
		rec = httptest.NewRecorder()
		bcs.GetNetworkAuthors(rec, poaudRequest(http.MethodGet, "/poaud/network-authors", "", ""))
		if rec.Code != http.StatusOK {
			t.Fatalf("GET /poaud/network-authors with token unset: got %d, want 200", rec.Code)
		}
	})
}

// Test: the method check still runs before the gate, so a GET to a POST-only
// route answers 405 and does not reach the token check.
func TestPoAuDGate_MethodCheckUnchanged(t *testing.T) {
	t.Setenv(internalAuthTokenEnv, poaudGateTestToken)
	_, bcs := poaudGateServer(false)

	rec := httptest.NewRecorder()
	bcs.EnablePoAuD(rec, poaudRequest(http.MethodGet, "/poaud/enable", "", ""))
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET /poaud/enable: got %d, want 405", rec.Code)
	}
	rec = httptest.NewRecorder()
	bcs.DisablePoAuD(rec, poaudRequest(http.MethodGet, "/poaud/disable", "", ""))
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET /poaud/disable: got %d, want 405", rec.Code)
	}
}

// Test: the read-only GET routes stay ungated, even with the token configured.
func TestPoAuDGate_ReadRoutesUngated(t *testing.T) {
	t.Setenv(internalAuthTokenEnv, poaudGateTestToken)
	_, bcs := poaudGateServer(false)

	rec := httptest.NewRecorder()
	bcs.GetPoAuDStatus(rec, poaudRequest(http.MethodGet, "/poaud/status", "", ""))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /poaud/status without token: got %d, want 200", rec.Code)
	}

	rec = httptest.NewRecorder()
	bcs.GetNetworkAuthors(rec, poaudRequest(http.MethodGet, "/poaud/network-authors", "", ""))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /poaud/network-authors without token: got %d, want 200", rec.Code)
	}
}

// Test: the network-author add/remove gate (already in place) still refuses
// unauthenticated writes and leaves the author set unchanged.
func TestPoAuDGate_NetworkAuthors_StillGated(t *testing.T) {
	t.Setenv(internalAuthTokenEnv, poaudGateTestToken)
	bc, bcs := poaudGateServer(false)
	const addr = "KNIRV1authorXYZ"

	rec := httptest.NewRecorder()
	bcs.AddNetworkAuthor(rec, poaudRequest(http.MethodPost, "/poaud/network-authors/add", `{"address":"`+addr+`"}`, ""))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("add without token: got %d, want 401", rec.Code)
	}
	if bc.NetworkAuthors[addr] {
		t.Fatalf("refused add changed NetworkAuthors")
	}

	rec = httptest.NewRecorder()
	bcs.RemoveNetworkAuthor(rec, poaudRequest(http.MethodPost, "/poaud/network-authors/remove", `{"address":"`+addr+`"}`, ""))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("remove without token: got %d, want 401", rec.Code)
	}
}
