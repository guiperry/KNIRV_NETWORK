package models

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"knirvmodels/internal/policy"
	handspkg "knirvmodels/pkg/hands"
	"knirvmodels/pkg/hands/gpt"
	"knirvmodels/pkg/heartqwen"

	"github.com/guiperry/knirv-sdk-go/models/frame"
)

// scriptedGen returns a canned sequence of model outputs (action envelopes), one
// per loop turn, and records the prompts it was asked to complete so tests can
// assert tool results are fed back into the context.
type scriptedGen struct {
	outputs []string
	prompts []string
	i       int
	ready   bool
}

func (g *scriptedGen) GenerateText(prompt string, n int, temperature float32, topK int) (string, error) {
	g.prompts = append(g.prompts, prompt)
	if g.i >= len(g.outputs) {
		return `{"action":"final","output":"done"}`, nil
	}
	s := g.outputs[g.i]
	g.i++
	return s, nil
}
func (g *scriptedGen) IsReady() bool     { return g.ready }
func (g *scriptedGen) Path() string      { return "test" }
func (g *scriptedGen) Progress() float64 { return 1 }

// recordingExec records the tools it was asked to run and the tenant each ran for.
type recordingExec struct {
	calls   []string
	tenants []string
	results map[string][]byte
}

func (x *recordingExec) Exec(ctx context.Context, tool string, args json.RawMessage) ([]byte, error) {
	x.calls = append(x.calls, tool)
	x.tenants = append(x.tenants, heartqwen.TenantFrom(ctx))
	if r, ok := x.results[tool]; ok {
		return r, nil
	}
	return []byte(`{"result":"` + tool + `"}`), nil
}

func postHands(t *testing.T, url, body string, headers map[string]string) *http.Response {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, url, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	return resp
}

// Fix 2 regression: an oversized N is rejected (400), not run.
func TestHandsGenerateRejectsOversizedN(t *testing.T) {
	t.Setenv("KNIRV_HANDS_ENABLED", "1")
	gen := &scriptedGen{}
	h := NewHandsWith(func() (generator, error) { return gen, nil }, policy.NewGate(frame.Default(), nil), nil, &recordingExec{}, frame.Default())
	mux := http.NewServeMux()
	h.Mount(mux, "/models/hands")
	srv := httptest.NewServer(mux)
	defer srv.Close()

	resp := postHands(t, srv.URL+"/models/hands/generate", `{"prompt":"x","n":99999}`, nil)
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400 for oversized N", resp.StatusCode)
	}
	// A bounded N is accepted (reaching the untrained gate -> 503).
	resp2 := postHands(t, srv.URL+"/models/hands/generate", `{"prompt":"x","n":32}`, nil)
	defer resp2.Body.Close()
	if resp2.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503 for untrained generate", resp2.StatusCode)
	}
}

// Fix 2: with no checkpoint in HandsDir, generate stays 503 (untrained, no training).
func TestHandsGenerateNoCheckpointReturns503(t *testing.T) {
	t.Setenv("KNIRV_HANDS_ENABLED", "1")
	dir := t.TempDir()
	t.Setenv("KNIRV_HANDS_DIR", dir) // empty: no model-latest
	cfg := &gpt.Config{
		VocabSize: 16, EmbedDim: 8, NumHeads: 2, NumLayers: 1,
		ContextLen: 16, FFNHiddenDim: 16, DecayAlpha: 1.0,
	}
	h := NewHandsWith(
		func() (generator, error) { return handspkg.NewEngine(cfg, ""), nil },
		policy.NewGate(frame.Default(), nil), nil, &recordingExec{}, frame.Default(),
	)
	mux := http.NewServeMux()
	h.Mount(mux, "/models/hands")
	srv := httptest.NewServer(mux)
	defer srv.Close()

	resp := postHands(t, srv.URL+"/models/hands/generate", `{"prompt":"hi","n":8}`, nil)
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503 (no checkpoint)", resp.StatusCode)
	}
}

// Fix 2: with an existing checkpoint in HandsDir/model-latest, generate loads it
// and returns 200 (ready). Uses a tiny config so the save/load is instant.
func TestHandsGenerateLoadsCheckpoint(t *testing.T) {
	t.Setenv("KNIRV_HANDS_ENABLED", "1")
	dir := t.TempDir()
	t.Setenv("KNIRV_HANDS_DIR", dir)
	cp := filepath.Join(dir, "model-latest")
	cfg := &gpt.Config{
		VocabSize: 16, EmbedDim: 8, NumHeads: 2, NumLayers: 1,
		ContextLen: 16, FFNHiddenDim: 16, DecayAlpha: 1.0,
	}
	saved := handspkg.NewEngine(cfg, "")
	if err := saved.Save(cp); err != nil {
		t.Fatal(err)
	}
	h := NewHandsWith(
		func() (generator, error) {
			eng := handspkg.NewEngine(cfg, "")
			if err := eng.Load(cp); err != nil {
				return nil, err
			}
			return eng, nil
		},
		policy.NewGate(frame.Default(), nil), nil, &recordingExec{}, frame.Default(),
	)
	mux := http.NewServeMux()
	h.Mount(mux, "/models/hands")
	srv := httptest.NewServer(mux)
	defer srv.Close()

	resp := postHands(t, srv.URL+"/models/hands/generate", `{"prompt":"hi","n":8}`, nil)
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200 (checkpoint loaded)", resp.StatusCode)
	}
}
