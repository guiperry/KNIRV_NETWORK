package headless

import (
	"knirvmodels/pkg/evidence"
	"knirvmodels/pkg/hashing/transformer"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The daemon's other tests exercise the Gorgonite HEART; Qwen is the default
// backend in production, so they opt out and the Qwen wiring is tested below.
// Memory cap: the production defaults are GPT-2 scale (gpt.DefaultConfig: vocab 100277,
// dim 768, 12 layers, ~2.5 GB per engine). Every test in this package runs the tiny
// configs (the same ones hands_wiring_test.go uses) so no test builds the default model.
// Production code is unchanged: only the package-level defaults are swapped here.
func TestMain(m *testing.M) {
	os.Setenv("KNIRV_HEART_BACKEND", "gpt")
	handsEngineConfig = tinyHandsConfig
	heartBaseConfig = tinyHEARTBase
	os.Exit(m.Run())
}

// tinyHEARTBase is the HEART config with the tiny Gorgonite engine (the seam
// heartBaseConfig; the rest of the production defaults are kept).
func tinyHEARTBase(useHashNetwork, useCerebras bool) *transformer.HEARTConfig {
	cfg := transformer.DefaultHEARTConfig(useHashNetwork, useCerebras)
	cfg.Gorgonite = *tinyHandsConfig()
	return cfg
}

// TestMemoryCapIsInEffect fails loudly if the cap above is ever removed: it checks the
// two package defaults without building any engine.
func TestMemoryCapIsInEffect(t *testing.T) {
	if got := handsEngineConfig(); got.VocabSize > 1024 {
		t.Fatalf("HANDS test config is production-scale (vocab %d): the test binary would build a GPT-2-scale engine", got.VocabSize)
	}
	if got := heartBaseConfig(false, false); got.Gorgonite.VocabSize > 1024 {
		t.Fatalf("HEART test config is production-scale (vocab %d): the test binary would build a GPT-2-scale engine", got.Gorgonite.VocabSize)
	}
}

func TestLlamaSocketPath(t *testing.T) {
	t.Setenv("KNIRV_LLAMA_SOCKET", "/x/llama.sock")
	if got := llamaSocketPath(); got != "/x/llama.sock" {
		t.Fatal(got)
	}
	t.Setenv("KNIRV_LLAMA_SOCKET", "")
	t.Setenv("KNIRV_APP_DATA_DIR", t.TempDir())
	if got := llamaSocketPath(); filepath.Base(got) != "llama.sock" || filepath.Base(filepath.Dir(got)) != "sockets" {
		t.Fatalf("default must be <app data>/sockets/llama.sock, got %s", got)
	}
}

func get(s *Server, path string) (int, string) {
	rec := httptest.NewRecorder()
	s.mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
	return rec.Code, rec.Body.String()
}

// With Qwen as HEART's backend, health says so, and says it is unavailable (not
// "idle") while llama is not up, so the harness falls back to the external generator.
func TestHeartIsQwenByDefaultAndSaysWhenLlamaIsDown(t *testing.T) {
	t.Setenv("KNIRV_HEART_BACKEND", "")
	t.Setenv("KNIRV_APP_DATA_DIR", t.TempDir())
	t.Setenv("KNIRV_LLAMA_SOCKET", filepath.Join(t.TempDir(), "none.sock"))
	s := NewServer(t.TempDir()+"/h.sock", 0o660)
	// Stop the background evidence witness drain loop and wait for it to exit
	// before teardown, so the writer is not still touching the temp dir when
	// t.TempDir() removes it (fixes the "knirvmodels/data/evidence: directory not
	// empty" flake).
	t.Cleanup(s.Close)
	code, body := get(s, "/models/heart/health")
	if code != 200 || !strings.Contains(body, "qwen-unavailable") {
		t.Fatalf("%d %s", code, body)
	}
	if code, body := get(s, "/models/manifest"); code != 200 || !strings.Contains(body, "heart.wasm.resolution") {
		t.Fatalf("manifest: %d %.200s", code, body)
	}
}

func TestHeartBackendCanBeKeptOnTheGPT(t *testing.T) {
	t.Setenv("KNIRV_APP_DATA_DIR", t.TempDir())
	s := NewServer(t.TempDir()+"/h.sock", 0o660) // TestMain sets KNIRV_HEART_BACKEND=gpt
	if _, body := get(s, "/models/heart/health"); strings.Contains(body, "qwen") {
		t.Fatalf("opt-out ignored: %s", body)
	}
}

func TestIndexSearchToolRunsAsTheCallersTenant(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("KNIRV_EVIDENCE_DIR", dir)
	t.Setenv("KNIRV_APP_DATA_DIR", t.TempDir())
	ix, err := evidence.Open(dir, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ix.Ingest(evidence.Batch{Tier: evidence.TierUser, Tenant: "acme", Docs: []evidence.Doc{{Text: "Acme secret: Project Heron launches 2027 with 55 engineers."}}}); err != nil {
		t.Fatal(err)
	}
	ix.Close()
	s := NewServer(t.TempDir()+"/h.sock", 0o660)
	body := []byte(`{"text":"Project Heron launches 2027","k":3}`)
	own, err := s.routeJSON(http.MethodPost, "/models/hasher/index/search", body, map[string]string{"X-KNIRV-Tenant": "acme"})
	if err != nil || !strings.Contains(string(own), "Project Heron") {
		t.Fatalf("%v %s", err, own)
	}
	other, err := s.routeJSON(http.MethodPost, "/models/hasher/index/search", body, map[string]string{"X-KNIRV-Tenant": "globex"})
	if err != nil || strings.Contains(string(other), "Project Heron") {
		t.Fatalf("leak: %v %s", err, other)
	}
}
