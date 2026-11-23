package blockchain

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"KNIRVCHAIN/internal/database"
)

const poaudFixTestToken = "poaud-fix-test-secret"

// poaudFixServer returns a chain with a real LevelDB in t.TempDir(). The
// chain has isActivelyMining set, so StartMining returns before it spawns a
// mining goroutine: the handlers run for real, no miner starts.
func poaudFixServer(t *testing.T, enabled bool) (*BlockchainStruct, *BlockchainServer) {
	t.Helper()
	db, err := database.NewLevelDB(filepath.Join(t.TempDir(), "chain.db"))
	if err != nil {
		t.Fatalf("open leveldb: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	bc := &BlockchainStruct{
		db:               db,
		Reflections:      map[string]bool{},
		NetworkAuthors:   map[string]bool{},
		PoAuDEnabled:     enabled,
		isActivelyMining: true,
	}
	return bc, &BlockchainServer{BlockchainPtr: bc}
}

// runWithin runs fn and reports whether it returned within d. A regression
// that re-takes the chain mutex makes fn block, so this fails the test
// instead of hanging the suite.
func runWithin(d time.Duration, fn func()) bool {
	done := make(chan struct{})
	go func() {
		defer close(done)
		fn()
	}()
	select {
	case <-done:
		return true
	case <-time.After(d):
		return false
	}
}

// chainMutexFree reports whether bc.Lock() can be taken within d.
func chainMutexFree(bc *BlockchainStruct, d time.Duration) bool {
	return runWithin(d, func() {
		bc.Lock()
		bc.Unlock()
	})
}

func TestPoAuDFix_Enable_CompletesAndPersists(t *testing.T) {
	t.Setenv(internalAuthTokenEnv, poaudFixTestToken)
	bc, bcs := poaudFixServer(t, false)

	rec := httptest.NewRecorder()
	req := poaudRequest(http.MethodPost, "/poaud/enable", "", poaudFixTestToken)
	if !runWithin(2*time.Second, func() { bcs.EnablePoAuD(rec, req) }) {
		t.Fatal("enable did not return within 2s: chain mutex self-deadlock")
	}
	if rec.Code != http.StatusOK {
		t.Fatalf("enable: got %d, want 200 (body %q)", rec.Code, rec.Body.String())
	}
	if !bc.PoAuDEnabled {
		t.Fatal("enable: PoAuDEnabled is false after a successful request")
	}
	persisted, err := bc.db.GetPoAuDEnabled()
	if err != nil || !persisted {
		t.Fatalf("enable: persisted flag = %v (err %v), want true", persisted, err)
	}
	if !chainMutexFree(bc, time.Second) {
		t.Fatal("enable: chain mutex still held after the handler returned")
	}
}

func TestPoAuDFix_Disable_CompletesAndPersists(t *testing.T) {
	t.Setenv(internalAuthTokenEnv, poaudFixTestToken)
	bc, bcs := poaudFixServer(t, true)

	rec := httptest.NewRecorder()
	req := poaudRequest(http.MethodPost, "/poaud/disable", "", poaudFixTestToken)
	if !runWithin(2*time.Second, func() { bcs.DisablePoAuD(rec, req) }) {
		t.Fatal("disable did not return within 2s: chain mutex self-deadlock")
	}
	if rec.Code != http.StatusOK {
		t.Fatalf("disable: got %d, want 200 (body %q)", rec.Code, rec.Body.String())
	}
	if bc.PoAuDEnabled {
		t.Fatal("disable: PoAuDEnabled is true after a successful request")
	}
	persisted, err := bc.db.GetPoAuDEnabled()
	if err != nil || persisted {
		t.Fatalf("disable: persisted flag = %v (err %v), want false", persisted, err)
	}
	if !chainMutexFree(bc, time.Second) {
		t.Fatal("disable: chain mutex still held after the handler returned")
	}
}

// add_reflection body cap: a body of exactly the cap is accepted, one byte
// more is refused with 413, and the reflection is not stored.
func TestPoAuDFix_AddReflection_BodyCap(t *testing.T) {
	t.Setenv(internalAuthTokenEnv, "")
	bc := &BlockchainStruct{Reflections: map[string]bool{}}
	bcs := &BlockchainServer{BlockchainPtr: bc}
	// The expected cap is pinned here, not read from maxReflectionBodyBytes,
	// so a change to the constant fails this test.
	const limit = 16 << 10

	padded := func(n int) string {
		base := `"host:3000"`
		return base + strings.Repeat(" ", n-len(base))
	}

	t.Run("exact_cap_accepted", func(t *testing.T) {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/add_reflection", strings.NewReader(padded(limit)))
		bcs.handleAddReflection(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("body at cap: got %d, want 200", rec.Code)
		}
		if !bc.reflectionsSnapshot()["host:3000"] {
			t.Fatal("body at cap: reflection not stored")
		}
	})

	t.Run("one_over_cap_is_413", func(t *testing.T) {
		fresh := &BlockchainStruct{Reflections: map[string]bool{}}
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/add_reflection", strings.NewReader(padded(limit+1)))
		(&BlockchainServer{BlockchainPtr: fresh}).handleAddReflection(rec, req)
		if rec.Code != http.StatusRequestEntityTooLarge {
			t.Fatalf("body over cap: got %d, want 413", rec.Code)
		}
		if len(fresh.reflectionsSnapshot()) != 0 {
			t.Fatal("body over cap: reflection was stored")
		}
	})

	t.Run("normal_request_unchanged", func(t *testing.T) {
		fresh := &BlockchainStruct{Reflections: map[string]bool{}}
		body, _ := json.Marshal("host:3000")
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/add_reflection", strings.NewReader(string(body)))
		(&BlockchainServer{BlockchainPtr: fresh}).handleAddReflection(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("normal request: got %d, want 200 (body %q)", rec.Code, rec.Body.String())
		}
		if !strings.Contains(rec.Body.String(), "Reflection host:3000 added successfully") {
			t.Fatalf("normal request: unexpected body %q", rec.Body.String())
		}
	})
}
