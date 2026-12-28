package arenahome

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

type fake struct {
	enc      []Encounter
	trialOK  bool
	judged   Judgment
	withdrew string
	flags    map[string]Flag
	started  TrainRequest
	stopped  bool
	activate string
}

func (f *fake) ListEncounters(context.Context) ([]Encounter, error) { return f.enc, nil }
func (f *fake) GetEncounter(_ context.Context, id string) (EncounterDetail, error) {
	for _, e := range f.enc {
		if e.ID == id {
			return EncounterDetail{Encounter: e, Redaction: Redaction{Redacted: 1, Fields: []string{"path"}}}, nil
		}
	}
	return EncounterDetail{}, ErrNotFound
}
func (f *fake) RecordJudgment(_ context.Context, id string, j Judgment) (string, error) {
	f.judged = j
	return "signed:" + id, nil
}
func (f *fake) WithdrawEncounter(_ context.Context, id string) error { f.withdrew = id; return nil }
func (f *fake) Manifest(context.Context) (json.RawMessage, error) {
	return json.RawMessage(`{"version":"v1"}`), nil
}
func (f *fake) Weights(_ context.Context, v string) (io.ReadCloser, error) {
	return io.NopCloser(strings.NewReader("W:" + v)), nil
}
func (f *fake) ActivateVersion(_ context.Context, v string) error { f.activate = v; return nil }
func (f *fake) StartTrain(_ context.Context, r TrainRequest) (string, error) {
	f.started = r
	return "job-1", nil
}
func (f *fake) StopTrain(context.Context) error { f.stopped = true; return nil }
func (f *fake) TrainEvents(context.Context) (<-chan TrainEvent, error) {
	ch := make(chan TrainEvent, 1)
	ch <- TrainEvent{Data: json.RawMessage(`{"step":1}`)}
	close(ch)
	return ch, nil
}
func (f *fake) Trial(_ context.Context, id string) (TrialResult, error) {
	if !f.trialOK {
		return TrialResult{}, ErrNotReady
	}
	return TrialResult{ID: id, Champion: []CaseResult{{Case: "c1", Score: 0.5}}}, nil
}
func (f *fake) Flag(_ context.Context, r string) (Flag, error) {
	if v, ok := f.flags[r]; ok {
		return v, nil
	}
	return Flag{}, ErrNotFound
}
func (f *fake) SetFlag(_ context.Context, r string, fl Flag) error {
	if f.flags == nil {
		f.flags = map[string]Flag{}
	}
	f.flags[r] = fl
	return nil
}

func newHandler(b Backend, session bool) http.Handler {
	return Handler(Config{Backend: b, SessionCheck: func(*http.Request) bool { return session }})
}

func do(t *testing.T, h http.Handler, method, path, body string, remote string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, Prefix+path, strings.NewReader(body))
	req.Host = "127.0.0.1:8080"
	req.RemoteAddr = remote
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

const loop = "127.0.0.1:50000"

func TestSessionAndLoopbackRequired(t *testing.T) {
	f := &fake{}
	if rec := do(t, newHandler(f, false), "GET", "/encounters", "", loop); rec.Code != http.StatusUnauthorized {
		t.Fatalf("no session: %d", rec.Code)
	}
	if rec := do(t, newHandler(f, true), "GET", "/encounters", "", "203.0.113.5:443"); rec.Code != http.StatusForbidden {
		t.Fatalf("non-loopback: %d", rec.Code)
	}
}

func TestSealedCasesHiddenUntilTrial(t *testing.T) {
	f := &fake{enc: []Encounter{{ID: "open"}, {ID: "sealed", Sealed: true}}}
	h := newHandler(f, true)
	var list []Encounter
	rec := do(t, h, "GET", "/encounters", "", loop)
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil || len(list) != 1 || list[0].ID != "open" {
		t.Fatalf("list before trial: %v %s", err, rec.Body.String())
	}
	if rec := do(t, h, "GET", "/encounters/sealed", "", loop); rec.Code != http.StatusNotFound {
		t.Fatalf("sealed detail before trial: %d", rec.Code)
	}
	f.enc[1].TrialDone = true
	rec = do(t, h, "GET", "/encounters", "", loop)
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil || len(list) != 2 {
		t.Fatalf("list after trial: %v", err)
	}
}

func TestEncounterDetailAndRedaction(t *testing.T) {
	f := &fake{enc: []Encounter{{ID: "e1"}}}
	rec := do(t, newHandler(f, true), "GET", "/encounters/e1", "", loop)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"redacted":1`) {
		t.Fatalf("detail: %d %s", rec.Code, rec.Body.String())
	}
}

func TestJudgmentWithdrawAndValidation(t *testing.T) {
	f := &fake{enc: []Encounter{{ID: "e1"}}}
	h := newHandler(f, true)
	rec := do(t, h, "POST", "/encounters/e1/judgment", `{"call":"allow","agent":"a1","phase":"p1"}`, loop)
	if rec.Code != http.StatusOK || f.judged.Call != "allow" || !strings.Contains(rec.Body.String(), "signed:e1") {
		t.Fatalf("judgment: %d %s", rec.Code, rec.Body.String())
	}
	if rec := do(t, h, "POST", "/encounters/e1/judgment", `{"agent":"a1"}`, loop); rec.Code != http.StatusBadRequest {
		t.Fatalf("judgment without call: %d", rec.Code)
	}
	if rec := do(t, h, "DELETE", "/encounters/e1", "", loop); rec.Code != http.StatusNoContent || f.withdrew != "e1" {
		t.Fatalf("withdraw: %d", rec.Code)
	}
}

func TestModelEndpoints(t *testing.T) {
	f := &fake{}
	h := newHandler(f, true)
	if rec := do(t, h, "GET", "/model", "", loop); !strings.Contains(rec.Body.String(), `"version":"v1"`) {
		t.Fatalf("manifest: %s", rec.Body.String())
	}
	if rec := do(t, h, "GET", "/model/versions/v2/weights", "", loop); rec.Body.String() != "W:v2" {
		t.Fatalf("weights: %s", rec.Body.String())
	}
	if rec := do(t, h, "POST", "/model/versions/v2/activate", "", loop); rec.Code != http.StatusNoContent || f.activate != "v2" {
		t.Fatalf("activate: %d", rec.Code)
	}
}

func TestTrainStartStopAndEvents(t *testing.T) {
	f := &fake{}
	h := newHandler(f, true)
	if rec := do(t, h, "POST", "/train", `{"model":"m1"}`, loop); rec.Code != http.StatusAccepted || f.started.Model != "m1" {
		t.Fatalf("train: %d", rec.Code)
	}
	if rec := do(t, h, "POST", "/train/stop", "", loop); rec.Code != http.StatusNoContent || !f.stopped {
		t.Fatalf("stop: %d", rec.Code)
	}
	rec := do(t, h, "GET", "/train/events", "", loop)
	if ct := rec.Header().Get("Content-Type"); ct != "text/event-stream" || !strings.Contains(rec.Body.String(), `data: {"step":1}`) {
		t.Fatalf("events: %q %s", ct, rec.Body.String())
	}
}

func TestTrialOnlyAfterCompletion(t *testing.T) {
	f := &fake{}
	h := newHandler(f, true)
	if rec := do(t, h, "GET", "/trials/t1", "", loop); rec.Code != http.StatusNotFound {
		t.Fatalf("trial before completion: %d", rec.Code)
	}
	f.trialOK = true
	if rec := do(t, h, "GET", "/trials/t1", "", loop); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"champion"`) {
		t.Fatalf("trial after completion: %d", rec.Code)
	}
}

func TestRegionFlag(t *testing.T) {
	f := &fake{}
	h := newHandler(f, true)
	if rec := do(t, h, "PUT", "/regions/r1/flag", `{"trusted":true,"note":"ok"}`, loop); rec.Code != http.StatusOK || !f.flags["r1"].Trusted {
		t.Fatalf("put flag: %d", rec.Code)
	}
	if rec := do(t, h, "GET", "/regions/r1/flag", "", loop); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"region":"r1"`) {
		t.Fatalf("get flag: %d", rec.Code)
	}
}

func TestUnwiredBackendIs503(t *testing.T) {
	h := newHandler(nil, true)
	if rec := do(t, h, "GET", "/encounters", "", loop); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("unwired: %d", rec.Code)
	}
}
