package models

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"knirvmodels/internal/ops"
	"knirvmodels/internal/policy"
	"knirvmodels/pkg/hands"
	"knirvmodels/pkg/hands/gpt"

	"github.com/guiperry/knirv-sdk-go/models/frame"
)

// newTestHands returns a HANDS whose build always yields an unready (untrained)
// engine, matching the default daemon wiring when no checkpoint is present. A
// tiny config keeps the random init instant (DefaultConfig is GPT-2-small and
// would take tens of seconds to initialize).
func newTestHands() *Hands {
	return NewHands(
		func() (*hands.Engine, error) {
			return hands.NewEngine(&gpt.Config{
				VocabSize: 16, EmbedDim: 8, NumHeads: 2, NumLayers: 1,
				ContextLen: 16, FFNHiddenDim: 16, DecayAlpha: 1.0,
			}, ""), nil
		},
		policy.NewGate(frame.Default(), nil), nil, ops.New(), frame.Default(),
	)
}

func TestHandsDisabledReportsNotReady(t *testing.T) {
	t.Setenv("KNIRV_HANDS_ENABLED", "")
	st := newTestHands().Status()
	if st.Ready {
		t.Fatalf("disabled HANDS must report not ready")
	}
	if st.Backend != "disabled" {
		t.Fatalf("disabled HANDS backend = %q, want disabled", st.Backend)
	}
}

func TestHandsUntrainedGenerateReturns503(t *testing.T) {
	t.Setenv("KNIRV_HANDS_ENABLED", "1")
	mux := http.NewServeMux()
	newTestHands().Mount(mux, "/models/hands")
	srv := httptest.NewServer(mux)
	defer srv.Close()

	resp, err := http.Post(srv.URL+"/models/hands/generate", "application/json",
		strings.NewReader(`{"prompt":"hello"}`))
	if err != nil {
		t.Fatalf("generate: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("/generate status = %d, want 503 (untrained)", resp.StatusCode)
	}
}

func TestHandsGenerateRequiresPost(t *testing.T) {
	t.Setenv("KNIRV_HANDS_ENABLED", "1")
	mux := http.NewServeMux()
	newTestHands().Mount(mux, "/models/hands")
	srv := httptest.NewServer(mux)
	defer srv.Close()

	resp, err := http.Get(srv.URL + "/models/hands/generate")
	if err != nil {
		t.Fatalf("get generate: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("GET /generate status = %d, want 405", resp.StatusCode)
	}
}

// Q169: status, health, models, weights, plan and act are removed. Each must be
// a plain mux 404 (not mounted), for GET and POST alike.
func TestHandsRemovedRoutesAre404(t *testing.T) {
	t.Setenv("KNIRV_HANDS_ENABLED", "1")
	mux := http.NewServeMux()
	newTestHands().Mount(mux, "/models/hands")
	srv := httptest.NewServer(mux)
	defer srv.Close()

	for _, path := range []string{"/status", "/health", "/models", "/weights", "/plan", "/act"} {
		for _, method := range []string{http.MethodGet, http.MethodPost} {
			req, err := http.NewRequest(method, srv.URL+"/models/hands"+path, strings.NewReader(`{}`))
			if err != nil {
				t.Fatal(err)
			}
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatalf("%s %s: %v", method, path, err)
			}
			resp.Body.Close()
			if resp.StatusCode != http.StatusNotFound {
				t.Fatalf("%s /models/hands%s status = %d, want 404 (removed route)", method, path, resp.StatusCode)
			}
		}
	}
}

func TestHandsNothingMountedWhenDisabled(t *testing.T) {
	t.Setenv("KNIRV_HANDS_ENABLED", "")
	mux := http.NewServeMux()
	newTestHands().Mount(mux, "/models/hands")
	srv := httptest.NewServer(mux)
	defer srv.Close()

	for _, path := range []string{"/generate", "/train"} {
		resp, err := http.Post(srv.URL+"/models/hands"+path, "application/json", strings.NewReader(`{}`))
		if err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusNotFound {
			t.Fatalf("%s when disabled status = %d, want 404", path, resp.StatusCode)
		}
	}
}
