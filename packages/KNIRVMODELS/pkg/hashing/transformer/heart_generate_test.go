package transformer

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"knirvmodels/pkg/hands"
	gpt "knirvmodels/pkg/hands/gpt"
)

// newTestGenerateService builds a HEARTService backed by a HANDS engine. When
// modelReady is true the engine reports as trained so the generation path is
// reachable; generation itself is stubbed via generateTextFn so the test exercises
// the handler without loading the full model.
func newTestGenerateService(t *testing.T, modelReady bool) *HEARTService {
	t.Helper()
	cfg := &gpt.Config{
		VocabSize:  100,
		EmbedDim:   16,
		NumHeads:   2,
		NumLayers:  1,
		ContextLen: 8,
	}
	engine := hands.NewEngine(cfg, "")
	if modelReady {
		engine.Model().SetTrained(true)
		engine.Model().SetProgress(1.0)
	}
	hs := &HEARTService{engine: engine}
	hs.generateTextFn = func(prompt string, n int, temperature float32, topK int) (string, error) {
		return "generated:" + prompt, nil
	}
	return hs
}

// postGenerate sends a raw /heart/generate body to the handler and returns the recorder.
func postGenerate(hs *HEARTService, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/heart/generate", bytes.NewReader([]byte(body)))
	w := httptest.NewRecorder()
	hs.handleGenerate(w, req)
	return w
}

// TestHeartGeneratePlainReturnsText: a plain {"prompt"} request generates text and
// carries no error.
func TestHeartGeneratePlainReturnsText(t *testing.T) {
	hs := newTestGenerateService(t, true)
	w := postGenerate(hs, `{"prompt":"hi"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body=%s", w.Code, w.Body.String())
	}
	var resp HeartGenerateResponse
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if resp.Text != "generated:hi" {
		t.Fatalf("text = %q, want generated:hi", resp.Text)
	}
	if resp.Error != "" || !resp.Ready {
		t.Fatalf("unexpected response: %+v", resp)
	}
}

// TestHeartGenerateIgnoresDecisionFields pins that no decision side-channel reaches
// generation: with_decision and a caller-supplied (even abstaining) decision are
// ignored, so the bare prompt is generated and the response carries no decision data.
func TestHeartGenerateIgnoresDecisionFields(t *testing.T) {
	hs := newTestGenerateService(t, true)
	w := postGenerate(hs, `{"prompt":"fix the crash","with_decision":true,"decision":{"decisions":[{"name":"action","abstain":true}],"abstained":true}}`)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body=%s", w.Code, w.Body.String())
	}
	var resp HeartGenerateResponse
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if resp.Text != "generated:fix the crash" {
		t.Fatalf("text = %q, want the bare prompt generated (no decision frame, no abstention)", resp.Text)
	}
	if strings.Contains(w.Body.String(), "decision") || strings.Contains(w.Body.String(), "abstained") {
		t.Fatalf("response must carry no decision metadata: %s", w.Body.String())
	}
}

// TestHeartGenerateNotReadyIs503 pins the readiness gate: an untrained model reports
// 503 with the model-not-trained error and generates nothing.
func TestHeartGenerateNotReadyIs503(t *testing.T) {
	hs := newTestGenerateService(t, false)
	w := postGenerate(hs, `{"prompt":"hi"}`)
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503; body=%s", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), "model not trained") {
		t.Fatalf("expected model-not-trained error: %s", w.Body.String())
	}
}

// TestHeartGenerateFailureIs503 pins that a generation failure is reported as 503,
// not as a 200 with empty text.
func TestHeartGenerateFailureIs503(t *testing.T) {
	hs := newTestGenerateService(t, true)
	hs.generateTextFn = func(prompt string, n int, temperature float32, topK int) (string, error) {
		return "", errors.New("boom")
	}
	w := postGenerate(hs, `{"prompt":"hi"}`)
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503; body=%s", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), "generation failed") {
		t.Fatalf("expected generation failure: %s", w.Body.String())
	}
}
