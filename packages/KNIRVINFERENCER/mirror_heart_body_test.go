package inferencer

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"sort"
	"testing"
	"time"

	models "github.com/guiperry/knirv-sdk-go/models"
)

// bodyKeys returns the sorted top-level JSON keys of a raw request body.
func bodyKeys(t *testing.T, raw []byte) []string {
	t.Helper()
	var m map[string]json.RawMessage
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatalf("body is not a JSON object: %s: %v", raw, err)
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// TestHeartGeneratePlainBodyHasOnlyPrompt (Q120): the mirror's /heart/generate body is
// exactly {"prompt": ...}. A fake HEART server records the raw body; no decision,
// with_decision or other field may appear.
func TestHeartGeneratePlainBodyHasOnlyPrompt(t *testing.T) {
	var body []byte
	mux := http.NewServeMux()
	mux.HandleFunc(models.HeartPrefix+"/generate", func(w http.ResponseWriter, r *http.Request) {
		body, _ = io.ReadAll(r.Body)
		_, _ = w.Write([]byte(`{"text":"plain heart","ready":true,"progress":1}`))
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	c := models.NewClient(srv.URL, nil)

	text, err := heartGeneratePlain(context.Background(), c, "restart the service")
	if err != nil {
		t.Fatal(err)
	}
	if text != "plain heart" {
		t.Fatalf("text = %q, want %q", text, "plain heart")
	}
	if keys := bodyKeys(t, body); len(keys) != 1 || keys[0] != "prompt" {
		t.Fatalf("/heart/generate body must be {prompt} only, got keys %v: %s", keys, body)
	}
	var req struct {
		Prompt string `json:"prompt"`
	}
	if err := json.Unmarshal(body, &req); err != nil || req.Prompt != "restart the service" {
		t.Fatalf("prompt not carried: %s (%v)", body, err)
	}
}

// TestMirrorHeartBodyHasOnlyPromptWithDecisionPresent (Q120): even when the decision core
// returns a decision for the run, the HEART generate body the mirror sends is {prompt}
// only. The decision still reaches the MirrorTrace.
func TestMirrorHeartBodyHasOnlyPromptWithDecisionPresent(t *testing.T) {
	f := &mirrorFake{headVerdict: "supported", heartVerdict: "supported", decideName: "mirror", decideSelected: "heart"}
	c := f.server(t)
	mr, err := GenerateMirrored(context.Background(), c, "p", "", nil, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	heartBody := []byte(f.heartBody)
	f.mu.Unlock()
	if keys := bodyKeys(t, heartBody); len(keys) != 1 || keys[0] != "prompt" {
		t.Fatalf("mirror HEART body must be {prompt} only, got keys %v: %s", keys, heartBody)
	}
	if mr.Trace == nil || mr.Trace.Decision == nil || len(mr.Trace.Decision.Decisions) == 0 {
		t.Fatalf("decision must still be recorded in the MirrorTrace: %+v", mr.Trace)
	}
}

// TestMirrorHeartAbstainedBlankIsNoCandidate (Q216c, restores the M3 test dropped from
// Q120; kills mutant m2): a HEART answer that is only whitespace is no candidate, so
// HEAD wins alone.
func TestMirrorHeartAbstainedBlankIsNoCandidate(t *testing.T) {
	f := &mirrorFake{headVerdict: "supported", heartVerdict: "supported",
		heartRaw: `{"text":"   ","ready":true,"progress":1}`}
	c := f.server(t)
	mr, err := GenerateMirrored(context.Background(), c, "p", "", nil, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := mr.Candidates["heart"]; ok {
		t.Fatalf("blank HEART text must not be a candidate: %+v", mr.Candidates)
	}
	if mr.Winner != "head" {
		t.Fatalf("winner = %q, want head", mr.Winner)
	}
}

// TestHeartGenerateErrorBodyIsAnError (Q216c, kills mutant m7): a HEART body that carries
// an "error" field fails the plain generate even when text is present, and the mirror
// makes no HEART candidate from it.
func TestHeartGenerateErrorBodyIsAnError(t *testing.T) {
	f := &mirrorFake{headVerdict: "supported", heartVerdict: "supported",
		heartRaw: `{"text":"x","error":"boom","ready":true}`}
	c := f.server(t)
	text, err := heartGeneratePlain(context.Background(), c, "p")
	if err == nil || text != "" {
		t.Fatalf("HEART error body must fail the generate: text=%q err=%v", text, err)
	}
	mr, err := GenerateMirrored(context.Background(), c, "p", "", nil, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := mr.Candidates["heart"]; ok {
		t.Fatalf("HEART error body must not be a candidate: %+v", mr.Candidates)
	}
}

// TestHeartModelBlankAnswerIsEmptyNotError (Q216c, kills mutant m6): the HEART route
// answers a blank HEART text with an empty answer and no error.
func TestHeartModelBlankAnswerIsEmptyNotError(t *testing.T) {
	f := &mirrorFake{heartRaw: `{"text":"","ready":true,"progress":1}`}
	c := f.server(t)
	h := &HeartModel{client: c, status: &statusCache{client: c}}
	res, err := h.Do(context.Background(), Task{Kind: KindGenerate, Input: "p"})
	if err != nil || res.Text != "" {
		t.Fatalf("blank HEART answer must be an empty answer, not an error: text=%q err=%v", res.Text, err)
	}
}

// TestHeartModelPaddedAnswerIsUntrimmed (Q216c o1, pins today's behaviour): the HEART route
// returns a non-blank answer exactly as HEART sent it. Whitespace is trimmed only to decide
// blank-ness (mirror.go heartGeneratePlain), never in the returned text, so the padding stays.
func TestHeartModelPaddedAnswerIsUntrimmed(t *testing.T) {
	const padded = "  padded answer \n"
	f := &mirrorFake{heartRaw: `{"text":"  padded answer \n","ready":true,"progress":1}`}
	c := f.server(t)
	h := &HeartModel{client: c, status: &statusCache{client: c}}
	res, err := h.Do(context.Background(), Task{Kind: KindGenerate, Input: "p"})
	if err != nil {
		t.Fatal(err)
	}
	if res.Text != padded {
		t.Fatalf("HEART text must be returned untrimmed: got %q, want %q", res.Text, padded)
	}
}

// TestHeartModelNotReadyResetsCheckTime (Q216c o3): a HEART 503 (ErrNotReady) clears the
// readiness-check timestamp, so the next call looks again instead of trusting a stale check.
func TestHeartModelNotReadyResetsCheckTime(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc(models.HeartPrefix+"/generate", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	c := models.NewClient(srv.URL, nil)
	h := &HeartModel{client: c, status: &statusCache{client: c}}
	h.lastCheck = time.Now()
	_, err := h.Do(context.Background(), Task{Kind: KindGenerate, Input: "p"})
	if !errors.Is(err, models.ErrNotReady) {
		t.Fatalf("HEART 503 must surface ErrNotReady, got %v", err)
	}
	h.mu.Lock()
	last := h.lastCheck
	h.mu.Unlock()
	if !last.IsZero() {
		t.Fatalf("ErrNotReady must reset lastCheck, got %v", last)
	}
}
