package inferencer

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	models "github.com/guiperry/knirv-sdk-go/models"
)

// handsFake is a daemon that serves HANDS, and a HEART whose decision and generate
// routes record what they receive, so the tests can assert on the requests sent.
type handsFake struct {
	mu          sync.Mutex
	registry    []models.ModelStatus
	order       []string // route hits in arrival order: "decide", "generate", "hands"
	handsCode   int      // HTTP status HANDS' generate answers with (0 = 200)
	handsBody   []byte   // last body HANDS' generate received
	heartBody   []byte   // last body HEART' generate received
	decideDown  bool     // HEART's decision route answers 503
	handsAnswer []byte   // HANDS' generate 200 body (nil = {"text":"from hands"})
}

func (f *handsFake) record(name string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.order = append(f.order, name)
}

func (f *handsFake) client(t *testing.T) *models.Client {
	mux := http.NewServeMux()
	mux.HandleFunc(models.RegistryPath, func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(f.registry)
	})
	mux.HandleFunc(models.HeadPrefix+"/models", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"version":"head-9","config":{"max_seq_len":40,"summary_slots":8}}`))
	})
	mux.HandleFunc(models.HeartDecisionPrefix+"/reason", func(w http.ResponseWriter, _ *http.Request) {
		f.record("decide")
		f.mu.Lock()
		down := f.decideDown
		f.mu.Unlock()
		if down {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		_, _ = w.Write([]byte(`{"plan_tokens":[],"halting_steps":1,"confidence":0.5,` +
			`"decisions":[{"name":"route","kind":"choice","options":["heart","llama"],` +
			`"probabilities":[0.1,0.9],"selected":"llama","confidence":0.9,"abstain":false}],` +
			`"model_version":"head-9"}`))
	})
	mux.HandleFunc(models.HeartPrefix+"/generate", func(w http.ResponseWriter, r *http.Request) {
		f.record("generate")
		body, _ := io.ReadAll(r.Body)
		f.mu.Lock()
		f.heartBody = body
		f.mu.Unlock()
		_, _ = w.Write([]byte(`{"text":"from heart"}`))
	})
	mux.HandleFunc(models.HandsPrefix+"/generate", func(w http.ResponseWriter, r *http.Request) {
		f.record("hands")
		body, _ := io.ReadAll(r.Body)
		f.mu.Lock()
		f.handsBody = body
		code, answer := f.handsCode, f.handsAnswer
		f.mu.Unlock()
		if code != 0 {
			w.WriteHeader(code)
			return
		}
		if answer != nil {
			_, _ = w.Write(answer)
			return
		}
		_, _ = w.Write([]byte(`{"text":"from hands"}`))
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return models.NewClient(srv.URL, nil)
}

// heartGenBody is the part of a HEART generate request these tests inspect.
type heartGenBody struct {
	Prompt   string `json:"prompt"`
	Decision *struct {
		Decisions []struct {
			Name     string  `json:"name"`
			Selected *string `json:"selected"`
		} `json:"decisions"`
	} `json:"decision"`
}

func readHeartGen(t *testing.T, f *handsFake) heartGenBody {
	t.Helper()
	f.mu.Lock()
	raw := f.heartBody
	f.mu.Unlock()
	var b heartGenBody
	if err := json.Unmarshal(raw, &b); err != nil {
		t.Fatalf("heart generate body %q: %v", raw, err)
	}
	return b
}

// ---- HEART generate is plain text (Q120): the decision core is not on this route ----

// TestHeartGenerateDoesNotCallDecide (Q120 contract): HEART /generate is called directly,
// with no decision call before it, and the body carries only the prompt.
func TestHeartGenerateDoesNotCallDecide(t *testing.T) {
	f := &handsFake{registry: rows(true, true, true)}
	_, heart, _, _ := DaemonModelsAll(f.client(t))
	res, err := heart.Do(context.Background(), Task{Kind: KindGenerate, Input: "hi"})
	if err != nil {
		t.Fatal(err)
	}
	if res.Text != "from heart" || len(res.Notes) != 0 {
		t.Fatalf("%+v", res)
	}
	if got := strings.Join(f.order, ","); got != "generate" {
		t.Fatalf("the HEART generate route must not call decide, got order %s", got)
	}
	b := readHeartGen(t, f)
	if b.Prompt != "hi" || b.Decision != nil {
		t.Fatalf("generate must be the plain prompt with no decision envelope: %+v", b)
	}
	f.mu.Lock()
	raw := string(f.heartBody)
	f.mu.Unlock()
	if strings.Contains(raw, `"decision"`) {
		t.Fatalf("no decision may be sent on the generate route: %s", raw)
	}
}

// TestHeartGenerateIgnoresDecideFailure (Q120 contract): the decision route is not on the
// generate path, so a decision core that is down (or never called) does not change the
// generate answer. Both cases must answer identically.
func TestHeartGenerateIgnoresDecideFailure(t *testing.T) {
	for _, down := range []bool{false, true} {
		f := &handsFake{registry: rows(true, true, true), decideDown: down}
		_, heart, _, _ := DaemonModelsAll(f.client(t))
		res, err := heart.Do(context.Background(), Task{Kind: KindGenerate, Input: "hi"})
		if err != nil {
			t.Fatalf("decideDown=%v: the generate must not fail: %v", down, err)
		}
		if res.Text != "from heart" || len(res.Notes) != 0 {
			t.Fatalf("decideDown=%v: HEART answer changed: %+v", down, res)
		}
		if got := strings.Join(f.order, ","); got != "generate" {
			t.Fatalf("decideDown=%v: order %s", down, got)
		}
		f.mu.Lock()
		raw := string(f.heartBody)
		f.mu.Unlock()
		if strings.Contains(raw, `"decision"`) {
			t.Fatalf("decideDown=%v: no envelope may be sent: %s", down, raw)
		}
	}
}

// ---- DaemonModelsAll / HANDS ------------------------------------------------

func TestDaemonModelsAllIncludesHands(t *testing.T) {
	f := &handsFake{registry: []models.ModelStatus{
		{Name: "head", Version: "head-ver", Ready: true},
		{Name: "heart", Version: "heart-ver", Ready: true},
		{Name: "hasher", Version: "hasher-ver", Ready: true},
		{Name: "hands", Version: "hands-ver", Ready: true},
	}}
	head, heart, hasher, hands := DaemonModelsAll(f.client(t))
	if head == nil || heart == nil || hasher == nil || hands == nil {
		t.Fatal("DaemonModelsAll must build all four models")
	}
	ctx := context.Background()
	if r := hands.Ready(ctx); !r.Ready || r.Version != "hands-ver" {
		t.Fatalf("hands %+v", r)
	}
	if hands.Name() != "hands" {
		t.Fatalf("name %q", hands.Name())
	}
	if !head.Ready(ctx).Ready || !hasher.Ready(ctx).Ready {
		t.Fatal("the other daemon models must still be ready")
	}
	_ = heart // HEART's health route is not served by this fake; its readiness is covered elsewhere.
}

func TestHandsServesServerTaskWhenReady(t *testing.T) {
	f := &handsFake{registry: []models.ModelStatus{{Name: "hands", Version: "hands-ver", Ready: true}}}
	_, _, _, hands := DaemonModelsAll(f.client(t))
	res, err := hands.Do(context.Background(), Task{Kind: KindServerTask,
		Input: LlamaInput{Prompt: "dream", System: "sys", MaxTokens: 64}})
	if err != nil {
		t.Fatal(err)
	}
	if res.Text != "from hands" || res.Model != "hands" || res.Version != "hands-ver" {
		t.Fatalf("%+v", res)
	}
	f.mu.Lock()
	raw := string(f.handsBody)
	f.mu.Unlock()
	var sent models.HandsGenerateRequest
	if err := json.Unmarshal([]byte(raw), &sent); err != nil {
		t.Fatalf("hands body %q: %v", raw, err)
	}
	if sent.Prompt != "CONTEXT:\nsys\n\nTASK:\ndream" || sent.N != 64 {
		t.Fatalf("hands must get the system context and the token limit: %+v", sent)
	}
}

func TestHandsRejectsOtherKinds(t *testing.T) {
	f := &handsFake{registry: []models.ModelStatus{{Name: "hands", Ready: true}}}
	_, _, _, hands := DaemonModelsAll(f.client(t))
	if _, err := hands.Do(context.Background(), Task{Kind: KindGenerate, Input: "x"}); err == nil {
		t.Fatal("hands only takes server tasks")
	}
	if _, err := hands.Do(context.Background(), Task{Kind: KindServerTask, Input: 42}); err == nil {
		t.Fatal("hands needs a prompt")
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.order) != 0 {
		t.Fatalf("rejected tasks must not reach the daemon: %v", f.order)
	}
}

func TestHandsAbsentFallsThroughToLlama(t *testing.T) {
	// The daemon runs without KNIRV_HANDS_ENABLED: no "hands" row in the registry.
	f := &handsFake{registry: rows(true, true, true)}
	_, _, _, hands := DaemonModelsAll(f.client(t))
	fl := &fakeLlama{}
	llama := fl.model(t, nil)
	h := NewHarness([]HarnessModel{hands, llama})

	res, tr, err := h.Do(context.Background(), Task{Kind: KindServerTask, Input: "dream"})
	if err != nil {
		t.Fatal(err)
	}
	if res.Model != "llama" || res.Text != "base says dream" || tr.Chosen != "llama" {
		t.Fatalf("expected llama to answer: %+v chosen=%s", res, tr.Chosen)
	}
	var excluded string
	for _, c := range tr.Candidates {
		if c.Model == "hands" {
			excluded = c.Excluded
		}
	}
	if !strings.Contains(excluded, "not ready") {
		t.Fatalf("hands must be recorded as not ready, got %q", excluded)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.order) != 0 {
		t.Fatalf("an absent HANDS must not be called: %v", f.order)
	}
}

func TestHandsUnavailableFallsThroughToLlama(t *testing.T) {
	// HANDS is listed as ready, but its generate route answers 503 (untrained) or 404
	// (not mounted). Either way the hop fails, is recorded, and llama answers.
	for name, code := range map[string]int{"untrained": http.StatusServiceUnavailable, "not mounted": http.StatusNotFound} {
		f := &handsFake{registry: []models.ModelStatus{{Name: "hands", Version: "hands-ver", Ready: true}}, handsCode: code}
		_, _, _, hands := DaemonModelsAll(f.client(t))
		fl := &fakeLlama{}
		h := NewHarness([]HarnessModel{hands, fl.model(t, nil)})

		res, tr, err := h.Do(context.Background(), Task{Kind: KindServerTask, Input: "dream"})
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if res.Model != "llama" || tr.Chosen != "llama" {
			t.Fatalf("%s: llama must answer: %+v chosen=%s", name, res, tr.Chosen)
		}
		if len(tr.Fallbacks) != 1 || tr.Fallbacks[0].From != "hands" || !strings.Contains(tr.Fallbacks[0].Error, "model unavailable") {
			t.Fatalf("%s: the failed HANDS hop must be recorded: %+v", name, tr.Fallbacks)
		}
	}
}

func TestHandsUnavailableErrorIsReturned(t *testing.T) {
	f := &handsFake{registry: []models.ModelStatus{{Name: "hands", Ready: true}}, handsCode: http.StatusServiceUnavailable}
	_, _, _, hands := DaemonModelsAll(f.client(t))
	_, err := hands.Do(context.Background(), Task{Kind: KindServerTask, Input: "dream"})
	if err == nil || !errors.Is(err, models.ErrNotReady) {
		t.Fatalf("an untrained HANDS must return an error wrapping ErrNotReady, got %v", err)
	}
}

func TestHandsEmptyAnswerFallsThroughToLlama(t *testing.T) {
	// A HANDS generate that answers 200 with no text is not an answer. The hop must fail
	// and be recorded, and llama must answer, instead of an empty Result succeeding.
	for name, body := range map[string]string{
		"empty":      `{"text":""}`,
		"whitespace": `{"text":" \n\t  "}`,
	} {
		t.Run(name, func(t *testing.T) {
			f := &handsFake{registry: []models.ModelStatus{{Name: "hands", Version: "hands-ver", Ready: true}}, handsAnswer: []byte(body)}
			_, _, _, hands := DaemonModelsAll(f.client(t))
			fl := &fakeLlama{}
			h := NewHarness([]HarnessModel{hands, fl.model(t, nil)})
			// Call HANDS directly so the error value (not the recorded string) is checked:
			// the empty answer must wrap ErrNotReady, the same sentinel HEART uses.
			if _, derr := hands.Do(context.Background(), Task{Kind: KindServerTask, Input: "dream"}); !errors.Is(derr, models.ErrNotReady) {
				t.Fatalf("an empty HANDS answer must return an error wrapping ErrNotReady, got %v", derr)
			}

			res, tr, err := h.Do(context.Background(), Task{Kind: KindServerTask, Input: "dream"})
			if err != nil {
				t.Fatal(err)
			}
			if res.Model != "llama" || tr.Chosen != "llama" || res.Text != "base says dream" {
				t.Fatalf("llama must answer after an empty HANDS answer: %+v chosen=%s", res, tr.Chosen)
			}
			if len(tr.Fallbacks) != 1 || tr.Fallbacks[0].From != "hands" || !strings.Contains(tr.Fallbacks[0].Error, "empty answer") {
				t.Fatalf("the empty HANDS hop must be recorded: %+v", tr.Fallbacks)
			}
		})
	}
}

func TestHandsNonEmptyAnswerStillSucceeds(t *testing.T) {
	f := &handsFake{registry: []models.ModelStatus{{Name: "hands", Version: "hands-ver", Ready: true}}, handsAnswer: []byte(`{"text":"  ok  "}`)}
	_, _, _, hands := DaemonModelsAll(f.client(t))
	fl := &fakeLlama{}
	h := NewHarness([]HarnessModel{hands, fl.model(t, nil)})

	res, tr, err := h.Do(context.Background(), Task{Kind: KindServerTask, Input: "dream"})
	if err != nil {
		t.Fatal(err)
	}
	if res.Model != "hands" || tr.Chosen != "hands" || len(tr.Fallbacks) != 0 {
		t.Fatalf("a non-empty HANDS answer must be served by hands: %+v chosen=%s fallbacks=%+v", res, tr.Chosen, tr.Fallbacks)
	}
	if res.Text != "  ok  " {
		t.Fatalf("a non-empty HANDS answer must be returned unchanged, got %q", res.Text)
	}
}
