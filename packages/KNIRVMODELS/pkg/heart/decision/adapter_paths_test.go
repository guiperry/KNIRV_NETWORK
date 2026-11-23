package decision

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// Adapter paths the embedded WASI bin takes that Go's Service never sends:
// adapter_path (P2), refused loads keeping the previous model (P3), clear (P4)
// and reason_sets after an adapter load (P5). Go only sends the inline
// "adapter" field, so the raw cases below call Runner.call with the op fields.

const v1Version = "v1-deadbeef"

var adapterRoles4 = []string{"self_attn.q_proj", "self_attn.k_proj", "self_attn.v_proj", "self_attn.o_proj"}

// writeInModelDir puts an adapter file where the bin can read it. The module
// only sees the model dir, mounted at /m, so adapter_path must live there.
func writeInModelDir(t *testing.T, dir, name string, body []byte) string {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), body, 0o644); err != nil {
		t.Fatal(err)
	}
	return "/m/" + name
}

func newTestRunner(t *testing.T, dir string) *Runner {
	t.Helper()
	r, err := NewRunner(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { r.Close(context.Background()) })
	return r
}

// rawLoad sends a load op with arbitrary fields, the way only the bin's own
// protocol can express it. Config and weights are the v1 publish() layout.
func rawLoad(r *Runner, version string, fields map[string]any) (Info, error) {
	req := map[string]any{
		"op":           "load",
		"config_path":  "/m/head_config.json",
		"weights_path": "/m/model-" + version + ".safetensors",
	}
	for k, v := range fields {
		req[k] = v
	}
	var info Info
	err := r.call(context.Background(), req, &info)
	return info, err
}

func mustRawLoad(t *testing.T, r *Runner, version string, fields map[string]any) Info {
	t.Helper()
	info, err := rawLoad(r, version, fields)
	if err != nil {
		t.Fatalf("load %v: %v", fields, err)
	}
	return info
}

var adapterProbeTokens = []uint32{3, 1, 4, 1, 5, 9, 2, 6}

func reasonOf(t *testing.T, r *Runner) reasoning {
	t.Helper()
	raw, err := r.ReasonCtx(context.Background(), adapterProbeTokens)
	if err != nil {
		t.Fatal(err)
	}
	var out reasoning
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func adapterOnly(t *testing.T, sha string, strength float64) []byte {
	t.Helper()
	return testAdapter(t, sha, strength, adapterRoles4...)
}

// (a) adapter_path loads the adapter from disk; the output matches the same
// adapter sent inline, and differs from the base model.
func TestAdapterPathLoadsTheAdapterFromDisk(t *testing.T) {
	dir := publish(t, v1Version)
	ad := adapterOnly(t, goldenBaseSHA(t), 1.0)
	apath := writeInModelDir(t, dir, "adapter.json", ad)

	rBase := newTestRunner(t, dir)
	baseInfo := mustRawLoad(t, rBase, v1Version, nil)
	if baseInfo.Adapter != nil {
		t.Fatalf("base load reported an adapter: %+v", baseInfo.Adapter)
	}
	base := reasonOf(t, rBase)

	rPath := newTestRunner(t, dir)
	info := mustRawLoad(t, rPath, v1Version, map[string]any{"adapter_path": apath})
	if info.Adapter == nil {
		t.Fatal("adapter_path load reported no adapter")
	}
	if len(info.Adapter.RolesApplied) != 4 || info.Adapter.TensorsChanged != 8 {
		t.Fatalf("applied adapter = %+v", info.Adapter)
	}
	fromPath := reasonOf(t, rPath)
	if probsEqual(base, fromPath) {
		t.Fatal("adapter_path load did not change the output")
	}

	rInline := newTestRunner(t, dir)
	mustRawLoad(t, rInline, v1Version, map[string]any{"adapter": json.RawMessage(ad)})
	if !probsEqual(fromPath, reasonOf(t, rInline)) {
		t.Fatal("adapter_path and the same adapter sent inline give different outputs")
	}
}

// (b) inline "adapter" present together with adapter_path: the inline one wins.
// Both adapters report the same content_hash, so the output is what tells them
// apart: the inline-only output must equal the both-present output and must
// differ from the path-only output (strength 0.5 vs 1.0).
func TestInlineAdapterWinsOverAdapterPath(t *testing.T) {
	dir := publish(t, v1Version)
	sha := goldenBaseSHA(t)
	inline := adapterOnly(t, sha, 1.0)
	path := adapterOnly(t, sha, 0.5)
	apath := writeInModelDir(t, dir, "path_adapter.json", path)

	rInline := newTestRunner(t, dir)
	mustRawLoad(t, rInline, v1Version, map[string]any{"adapter": json.RawMessage(inline)})
	inlineOut := reasonOf(t, rInline)

	rPath := newTestRunner(t, dir)
	mustRawLoad(t, rPath, v1Version, map[string]any{"adapter_path": apath})
	pathOut := reasonOf(t, rPath)

	rBoth := newTestRunner(t, dir)
	both := mustRawLoad(t, rBoth, v1Version, map[string]any{
		"adapter":      json.RawMessage(inline),
		"adapter_path": apath,
	})
	if both.Adapter == nil || both.Adapter.TensorsChanged != 8 {
		t.Fatalf("both-present load applied %+v", both.Adapter)
	}
	bothOut := reasonOf(t, rBoth)

	if probsEqual(inlineOut, pathOut) {
		t.Fatal("test is not discriminating: inline and path adapters give the same output")
	}
	if !probsEqual(bothOut, inlineOut) {
		t.Fatal("with both fields present the bin did not use the inline adapter")
	}
}

// (c) refused loads keep the previous model answering, checked while the bad
// load is refused (no clear in between).
func TestRefusedAdapterLoadsKeepThePreviousModelServing(t *testing.T) {
	dir := publish(t, v1Version)
	r := newTestRunner(t, dir)
	mustRawLoad(t, r, v1Version, nil)
	before := reasonOf(t, r)

	// 1. adapter_path names a file that does not exist.
	_, err := rawLoad(r, v1Version, map[string]any{"adapter_path": "/m/missing-adapter.json"})
	if err == nil {
		t.Fatal("missing adapter_path file was accepted")
	}
	if got := reasonOf(t, r); !probsEqual(before, got) {
		t.Fatal("after a missing adapter_path file the previous model stopped answering as before")
	}

	// 2. wrong-base adapter, read through adapter_path.
	wrong := testAdapter(t, strings.Repeat("0", 64), 1.0, adapterRoles4...)
	wpath := writeInModelDir(t, dir, "wrong_base.json", wrong)
	_, err = rawLoad(r, v1Version, map[string]any{"adapter_path": wpath})
	if err == nil || !strings.Contains(err.Error(), "targets base") {
		t.Fatalf("wrong-base adapter_path was not refused: %v", err)
	}
	if got := reasonOf(t, r); !probsEqual(before, got) {
		t.Fatal("after a refused wrong-base adapter the previous model stopped answering as before")
	}

	// 3. malformed inline adapter (valid JSON, no layers) sent to the bin.
	_, err = rawLoad(r, v1Version, map[string]any{"adapter": json.RawMessage(`{"adapter_rank":2}`)})
	if err == nil {
		t.Fatal("layerless inline adapter was accepted by the bin")
	}
	if got := reasonOf(t, r); !probsEqual(before, got) {
		t.Fatal("after a refused inline adapter the previous model stopped answering as before")
	}

	// The runner is not poisoned: a good adapter_path load still applies.
	good := writeInModelDir(t, dir, "good.json", adapterOnly(t, goldenBaseSHA(t), 1.0))
	info := mustRawLoad(t, r, v1Version, map[string]any{"adapter_path": good})
	if info.Adapter == nil || probsEqual(before, reasonOf(t, r)) {
		t.Fatal("a good adapter load after refusals did not apply")
	}
}

// (d) reason_sets through the Go service follows the installed adapter, and
// clearing it returns exactly the base output. Needs a v2 model: the golden
// fixture is knirv-heart/v1, which rejects set questions by design.
func TestReasonSetsFollowsTheInstalledAdapter(t *testing.T) {
	dir, wsha := publishV2(t)
	svc := NewService(dir)
	defer svc.Close(context.Background())

	qs := json.RawMessage(`[{"name":"route","question":"pick","state":"fail","choices":[{"id":"c1","text":"wait"},{"id":"c2","text":"stop"}]}]`)
	setsOut := func(label string) json.RawMessage {
		t.Helper()
		raw, err := svc.ReasonSets(context.Background(), qs)
		if err != nil {
			t.Fatalf("%s: reason_sets: %v", label, err)
		}
		return raw
	}

	base := setsOut("base")
	if err := svc.SetAdapter(testAdapter(t, wsha, 1.0, adapterRoles4...)); err != nil {
		t.Fatal(err)
	}
	tuned := setsOut("adapter")
	if bytes.Equal(base, tuned) {
		t.Fatal("reason_sets ignored the installed adapter")
	}

	if err := svc.SetAdapter(nil); err != nil {
		t.Fatal(err)
	}
	if cleared := setsOut("cleared"); !bytes.Equal(base, cleared) {
		t.Fatalf("after SetAdapter(nil) reason_sets != base:\nbase    %s\ncleared %s", base, cleared)
	}
}

// --- v2 fixture: the golden v1 weights plus the set-scorer tensors ----------

const v2Version = "v2-cafef00d"

// v2Vocab is tokenizer::VOCAB (tokenizer.rs): the set prompts use the special
// ids BOS/SEP/OPT_OPEN, which lie above the golden model's 32-row vocabulary.
const v2Vocab = 262

// publishV2 lays out a knirv-heart/v2 model: golden config with choice_set_heads
// and golden weights with the set scorer tensors added (names and shapes from
// model.rs SetScorer / DiffRmsNorm). It returns the dir and the SHA-256 of the
// weights file, which is what an adapter's base_sha256 must name.
func publishV2(t *testing.T) (string, string) {
	t.Helper()
	dir := t.TempDir()
	cfgRaw, err := os.ReadFile("testdata/golden_config.json")
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(cfgRaw, &m); err != nil {
		t.Fatal(err)
	}
	m["format"] = "knirv-heart/v2"
	m["model_version"] = v2Version
	m["vocab_size"] = v2Vocab
	m["choice_set_heads"] = []map[string]any{
		{"name": "route", "kind": "choice", "max_choices": 4},
		{"name": "risk_level", "kind": "score", "max_choices": 4},
	}
	cfg, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	w := withSetTensors(t, "testdata/golden.safetensors", goldenDModel(t), v2Vocab)
	sum := sha256.Sum256(w)

	if err := os.WriteFile(filepath.Join(dir, "head_config.json"), cfg, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "model-"+v2Version+".safetensors"), w, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("model-"+v2Version+".safetensors", filepath.Join(dir, "model_latest")); err != nil {
		t.Fatal(err)
	}
	return dir, hex.EncodeToString(sum[:])
}

// withSetTensors rewrites a safetensors file with the set-scorer tensors added.
// Existing tensors are copied byte for byte.
func withSetTensors(t *testing.T, path string, d, vocab int) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	n := binary.LittleEndian.Uint64(b[:8])
	var hdr map[string]json.RawMessage
	if err := json.Unmarshal(b[8:8+n], &hdr); err != nil {
		t.Fatal(err)
	}
	data := b[8+n:]

	type entry struct {
		Dtype   string `json:"dtype"`
		Shape   []int  `json:"shape"`
		Offsets [2]int `json:"data_offsets"`
	}
	names := make([]string, 0, len(hdr))
	for k := range hdr {
		if k != "__metadata__" {
			names = append(names, k)
		}
	}
	sort.Strings(names)

	out := map[string]any{}
	var body []byte
	add := func(name, dtype string, shape []int, vals []float32) {
		start := len(body)
		for _, v := range vals {
			body = binary.LittleEndian.AppendUint32(body, math.Float32bits(v))
		}
		out[name] = entry{Dtype: dtype, Shape: shape, Offsets: [2]int{start, len(body)}}
	}
	fill := func(rows, cols int, seed float64) []float32 {
		v := make([]float32, rows*cols)
		for i := range v {
			v[i] = float32(0.3 * math.Sin(0.37*float64(i)+seed))
		}
		return v
	}
	for _, name := range names {
		var e entry
		if err := json.Unmarshal(hdr[name], &e); err != nil {
			t.Fatal(err)
		}
		if name == "tok.weight" {
			// Grow the embedding to the v2 vocabulary: keep the golden rows, add the rest.
			if len(e.Shape) != 2 || e.Shape[1] != d || e.Shape[0] > vocab {
				t.Fatalf("tok.weight shape %v", e.Shape)
			}
			orig := make([]float32, e.Shape[0]*d)
			for i := range orig {
				orig[i] = math.Float32frombits(binary.LittleEndian.Uint32(data[e.Offsets[0]+4*i:]))
			}
			add(name, "F32", []int{vocab, d}, append(orig, fill(vocab-e.Shape[0], d, 6)...))
			continue
		}
		start := len(body)
		body = append(body, data[e.Offsets[0]:e.Offsets[1]]...)
		e.Offsets = [2]int{start, len(body)}
		out[name] = e
	}
	ones := func(n int) []float32 {
		v := make([]float32, n)
		for i := range v {
			v[i] = 1
		}
		return v
	}
	add("set.task.0", "F32", []int{d}, fill(1, d, 1))
	add("set.task.1", "F32", []int{d}, fill(1, d, 2))
	add("set.role", "F32", []int{2, d}, fill(2, d, 3))
	add("set.norm.weight", "F32", []int{d}, ones(d))
	add("set.w", "F32", []int{d, d}, fill(d, d, 4))
	add("set.match_emb", "F32", []int{d}, fill(1, d, 5))

	hjson, err := json.Marshal(out)
	if err != nil {
		t.Fatal(err)
	}
	res := make([]byte, 8, 8+len(hjson)+len(body))
	binary.LittleEndian.PutUint64(res, uint64(len(hjson)))
	res = append(res, hjson...)
	return append(res, body...)
}
