package blockchain

// Tests for the reflection merge path (reports/DIRECT_ChainMerge.md, finding F1
// of DIRECT_V_ChainHard.md): validation of addresses, locked writes at both
// Reflections writers, and races against the /reflections handler.

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
)

func TestChainMerge_ValidateRefusesNonASCIIAndWhitespace(t *testing.T) {
	refused := map[string]string{
		"NBSP in host":                 "http://10.0.0.5 :3000",
		"U+3002 ideographic full stop": "http://10.0.0.5。example:3000",
		"zero-width space in host":     "http://10.0.0.5​:3000",
		"non-ASCII hostname":           "http://peér.example:8080",
		"tab in address":               "http://10.0.0.5\t:3000",
		"newline in address":           "10.0.0.5:3000\n",
		"space in host":                "10.0.0.5 :3000",
		"path non-ASCII":               "http://10.0.0.5:3000/é",
		"query non-ASCII":              "http://10.0.0.5:3000/?q=é",
		"space in path":                "http://10.0.0.5:3000/a b",
		"tab in path":                  "http://10.0.0.5:3000/a\tb",
	}
	for name, addr := range refused {
		if err := validateReflectionAddress(addr); err == nil {
			t.Errorf("%s: %q was accepted, want refused", name, addr)
		}
	}
}

func TestChainMerge_ValidateKeepsValidAndRefusesLinkLocal(t *testing.T) {
	accepted := []string{"http://10.0.0.5:3000", "http://peer.example:8080", "10.0.0.5:3000", "https://192.168.1.20:8443"}
	for _, addr := range accepted {
		if err := validateReflectionAddress(addr); err != nil {
			t.Errorf("valid address %q refused: %v", addr, err)
		}
	}
	for _, addr := range []string{"http://169.254.169.254:80", "169.254.169.254:80", "http://[fe80::1]:80"} {
		if err := validateReflectionAddress(addr); err == nil {
			t.Errorf("link-local address %q accepted", addr)
		}
	}
}

func TestChainMerge_SetActiveLocked(t *testing.T) {
	bc := &BlockchainStruct{} // nil map on purpose: the helper must allocate it
	bc.setReflectionLocked("http://a:1")
	bc.setReflectionActiveLocked("http://a:1", false)
	bc.setReflectionActiveLocked("http://b:2", true)

	snap := bc.reflectionsSnapshot()
	if snap["http://a:1"] {
		t.Errorf("a:1 should be inactive after setReflectionActiveLocked(false)")
	}
	if !snap["http://b:2"] {
		t.Errorf("b:2 should be active")
	}
}

// The local set after DialAndUpdateReflections keeps reachable peers active and
// marks unreachable ones inactive, through the locked helper.
func TestChainMerge_DialAndUpdateRaceVsGetReflections(t *testing.T) {
	peer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{}`))
	}))
	defer peer.Close()

	bc := &BlockchainStruct{Reflections: map[string]bool{peer.URL: true}}
	bcs := peerTestServer(bc)

	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := 0; i < 50; i++ {
			rec := httptest.NewRecorder()
			bcs.handleGetReflections(rec, httptest.NewRequest(http.MethodGet, "/reflections", nil))
		}
	}()
	bc.DialAndUpdateReflections()
	<-done

	if !bc.reflectionsSnapshot()[peer.URL] {
		t.Fatalf("reachable peer %s should be active after DialAndUpdateReflections", peer.URL)
	}
}

// Concurrent locked writers (both helpers) against the /reflections handler and
// the snapshot reader. Meaningful under -race: removing the lock from either
// writer is reported as a data race.
func TestChainMerge_RaceWritersVsHandleGetReflections(t *testing.T) {
	bc := &BlockchainStruct{Reflections: map[string]bool{}}
	bcs := peerTestServer(bc)

	var wg sync.WaitGroup
	for w := 0; w < 4; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			for i := 0; i < 200; i++ {
				addr := fmt.Sprintf("http://10.0.%d.%d:3000", w, i%250)
				bc.setReflectionLocked(addr)
				bc.setReflectionActiveLocked(addr, i%2 == 0)
			}
		}(w)
	}
	for r := 0; r < 4; r++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 200; i++ {
				rec := httptest.NewRecorder()
				bcs.handleGetReflections(rec, httptest.NewRequest(http.MethodGet, "/reflections", nil))
				_ = bc.reflectionsSnapshot()
			}
		}()
	}
	wg.Wait()
}
