// Package arenahome serves the ArenaTraining Home API (S-2 plan section 4.1) from the client.
//
// Mounted under /arena/api/home. Rules from the plan:
//   - session cookie required (SessionCheck, supplied by the frontdoor), loopback clients only;
//   - the client is the only door: the Backend (the MOD daemon client) does the work, this package routes and guards;
//   - sealed test cases are never returned by the encounter list or detail before their Trial completes.
//
// The MOD daemon socket contract is not in the tree yet. Until a Backend is wired, Unavailable answers 503.
package arenahome

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
)

// Prefix is the mount point of the Home API.
const Prefix = "/arena/api/home"

var (
	// ErrNotFound: the id is unknown, or it is a sealed case before its Trial.
	ErrNotFound = errors.New("arenahome: not found")
	// ErrNotReady: the resource exists but is not available yet (for example a Trial still running).
	ErrNotReady = errors.New("arenahome: not ready")
	// ErrUnavailable: the MOD daemon is not configured or not reachable.
	ErrUnavailable = errors.New("arenahome: MOD daemon unavailable")
)

// Encounter is one episode the user can judge. Sealed cases carry TrialDone=false until their Trial completes.
type Encounter struct {
	ID              string `json:"id"`
	Prompt          string `json:"prompt"`
	Region          string `json:"region"`
	StablePosition  bool   `json:"stable_position"`
	RingState       string `json:"ring_state"`
	SplitVisibility string `json:"split_visibility"`
	Sealed          bool   `json:"sealed"`
	TrialDone       bool   `json:"trial_done"`
}

// Redaction reports what was removed before the encounter reached the Arena.
type Redaction struct {
	Redacted int      `json:"redacted"`
	Fields   []string `json:"fields"`
}

// EncounterDetail is one encounter plus its redaction report.
type EncounterDetail struct {
	Encounter
	Redaction Redaction `json:"redaction"`
}

// Judgment is the user's call on one encounter.
type Judgment struct {
	Call  string `json:"call"`
	Agent string `json:"agent"`
	Phase string `json:"phase"`
}

// TrainRequest starts a training job.
type TrainRequest struct {
	Model string `json:"model"`
}

// TrainEvent is one progress event; Data is sent as the SSE data line.
type TrainEvent struct {
	Data json.RawMessage `json:"data"`
}

// CaseResult is one case's score for the champion or the challenger.
type CaseResult struct {
	Case  string  `json:"case"`
	Score float64 `json:"score"`
}

// TrialResult is the per-case comparison, returned only after the Trial completes.
type TrialResult struct {
	ID         string       `json:"id"`
	Champion   []CaseResult `json:"champion"`
	Challenger []CaseResult `json:"challenger"`
}

// Flag is a region's trust flag.
type Flag struct {
	Region  string `json:"region"`
	Trusted bool   `json:"trusted"`
	Note    string `json:"note"`
}

// Backend is the work behind the routes. The MOD daemon client implements it.
type Backend interface {
	ListEncounters(ctx context.Context) ([]Encounter, error)
	GetEncounter(ctx context.Context, id string) (EncounterDetail, error)
	RecordJudgment(ctx context.Context, id string, j Judgment) (signed string, err error)
	WithdrawEncounter(ctx context.Context, id string) error
	Manifest(ctx context.Context) (json.RawMessage, error)
	Weights(ctx context.Context, version string) (io.ReadCloser, error)
	ActivateVersion(ctx context.Context, version string) error
	StartTrain(ctx context.Context, req TrainRequest) (jobID string, err error)
	StopTrain(ctx context.Context) error
	TrainEvents(ctx context.Context) (<-chan TrainEvent, error)
	Trial(ctx context.Context, id string) (TrialResult, error)
	Flag(ctx context.Context, region string) (Flag, error)
	SetFlag(ctx context.Context, region string, f Flag) error
}

// Config wires the handler.
type Config struct {
	Backend Backend
	// SessionCheck reports whether the request carries the launch session (the frontdoor cookie).
	SessionCheck func(*http.Request) bool
}

// Unavailable is the Backend used until the MOD daemon client is wired. Every call returns ErrUnavailable.
type Unavailable struct{}

func (Unavailable) ListEncounters(context.Context) ([]Encounter, error) { return nil, ErrUnavailable }
func (Unavailable) GetEncounter(context.Context, string) (EncounterDetail, error) {
	return EncounterDetail{}, ErrUnavailable
}
func (Unavailable) RecordJudgment(context.Context, string, Judgment) (string, error) {
	return "", ErrUnavailable
}
func (Unavailable) WithdrawEncounter(context.Context, string) error   { return ErrUnavailable }
func (Unavailable) Manifest(context.Context) (json.RawMessage, error) { return nil, ErrUnavailable }
func (Unavailable) Weights(context.Context, string) (io.ReadCloser, error) {
	return nil, ErrUnavailable
}
func (Unavailable) ActivateVersion(context.Context, string) error { return ErrUnavailable }
func (Unavailable) StartTrain(context.Context, TrainRequest) (string, error) {
	return "", ErrUnavailable
}
func (Unavailable) StopTrain(context.Context) error { return ErrUnavailable }
func (Unavailable) TrainEvents(context.Context) (<-chan TrainEvent, error) {
	return nil, ErrUnavailable
}
func (Unavailable) Trial(context.Context, string) (TrialResult, error) {
	return TrialResult{}, ErrUnavailable
}
func (Unavailable) Flag(context.Context, string) (Flag, error)  { return Flag{}, ErrUnavailable }
func (Unavailable) SetFlag(context.Context, string, Flag) error { return ErrUnavailable }

// Handler returns the Home API. It is mounted at Prefix by the caller.
func Handler(cfg Config) http.Handler {
	backend := cfg.Backend
	if backend == nil {
		backend = Unavailable{}
	}
	h := &home{b: backend, session: cfg.SessionCheck}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /encounters", h.guard(h.listEncounters))
	mux.HandleFunc("GET /encounters/{id}", h.guard(h.getEncounter))
	mux.HandleFunc("POST /encounters/{id}/judgment", h.guard(h.judgment))
	mux.HandleFunc("DELETE /encounters/{id}", h.guard(h.withdraw))
	mux.HandleFunc("GET /model", h.guard(h.manifest))
	mux.HandleFunc("GET /model/versions/{v}/weights", h.guard(h.weights))
	mux.HandleFunc("POST /model/versions/{v}/activate", h.guard(h.activate))
	mux.HandleFunc("POST /train", h.guard(h.train))
	mux.HandleFunc("POST /train/stop", h.guard(h.stop))
	mux.HandleFunc("GET /train/events", h.guard(h.events))
	mux.HandleFunc("GET /trials/{id}", h.guard(h.trial))
	mux.HandleFunc("GET /regions/{id}/flag", h.guard(h.getFlag))
	mux.HandleFunc("PUT /regions/{id}/flag", h.guard(h.putFlag))
	return http.StripPrefix(Prefix, mux)
}

type home struct {
	b       Backend
	session func(*http.Request) bool
}

// guard enforces loopback and the session cookie, then maps backend errors to status codes.
func (h *home) guard(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !loopback(r.RemoteAddr) {
			http.Error(w, "loopback only", http.StatusForbidden)
			return
		}
		if !trustedRequest(r) {
			http.Error(w, "untrusted origin or host", http.StatusForbidden)
			return
		}
		if h.session == nil || !h.session(r) {
			http.Error(w, "session required", http.StatusUnauthorized)
			return
		}
		next(w, r)
	}
}

// trustedRequest refuses a Host or Origin that is not the loopback front door (AT0.4).
func trustedRequest(r *http.Request) bool {
	if !loopbackHost(r.Host) {
		return false
	}
	if o := r.Header.Get("Origin"); o != "" {
		u, err := url.Parse(o)
		if err != nil || !loopbackHost(u.Host) {
			return false
		}
	}
	return true
}

func loopbackHost(hostport string) bool {
	host, _, err := net.SplitHostPort(hostport)
	if err != nil {
		host = hostport
	}
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func loopback(remote string) bool {
	host, _, err := net.SplitHostPort(remote)
	if err != nil {
		host = remote
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func writeErr(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, ErrNotFound):
		http.Error(w, "not found", http.StatusNotFound)
	case errors.Is(err, ErrNotReady):
		http.Error(w, "not ready", http.StatusNotFound)
	case errors.Is(err, ErrUnavailable):
		http.Error(w, "MOD daemon unavailable", http.StatusServiceUnavailable)
	default:
		http.Error(w, "internal error", http.StatusInternalServerError)
	}
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// visible hides sealed cases until their Trial is done.
func visible(e Encounter) bool { return !e.Sealed || e.TrialDone }

func (h *home) listEncounters(w http.ResponseWriter, r *http.Request) {
	all, err := h.b.ListEncounters(r.Context())
	if err != nil {
		writeErr(w, err)
		return
	}
	out := make([]Encounter, 0, len(all))
	for _, e := range all {
		if visible(e) {
			out = append(out, e)
		}
	}
	writeJSON(w, http.StatusOK, out)
}

func (h *home) getEncounter(w http.ResponseWriter, r *http.Request) {
	d, err := h.b.GetEncounter(r.Context(), r.PathValue("id"))
	if err != nil {
		writeErr(w, err)
		return
	}
	if !visible(d.Encounter) {
		writeErr(w, ErrNotFound)
		return
	}
	writeJSON(w, http.StatusOK, d)
}

func (h *home) judgment(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	// A sealed case is invisible until its Trial is done, so a judgment on it is a 404 and never reaches the backend.
	d, err := h.b.GetEncounter(r.Context(), id)
	if err != nil {
		writeErr(w, err)
		return
	}
	if !visible(d.Encounter) {
		writeErr(w, ErrNotFound)
		return
	}
	var j Judgment
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&j); err != nil || j.Call == "" {
		http.Error(w, "judgment needs call, agent and phase", http.StatusBadRequest)
		return
	}
	signed, err := h.b.RecordJudgment(r.Context(), id, j)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"signed_confirmation": signed})
}

func (h *home) withdraw(w http.ResponseWriter, r *http.Request) {
	if err := h.b.WithdrawEncounter(r.Context(), r.PathValue("id")); err != nil {
		writeErr(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *home) manifest(w http.ResponseWriter, r *http.Request) {
	m, err := h.b.Manifest(r.Context())
	if err != nil {
		writeErr(w, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(m)
}

func (h *home) weights(w http.ResponseWriter, r *http.Request) {
	rc, err := h.b.Weights(r.Context(), r.PathValue("v"))
	if err != nil {
		writeErr(w, err)
		return
	}
	defer rc.Close()
	w.Header().Set("Content-Type", "application/octet-stream")
	_, _ = io.Copy(w, rc)
}

func (h *home) activate(w http.ResponseWriter, r *http.Request) {
	if err := h.b.ActivateVersion(r.Context(), r.PathValue("v")); err != nil {
		writeErr(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *home) train(w http.ResponseWriter, r *http.Request) {
	var req TrainRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&req); err != nil {
		http.Error(w, "bad train request", http.StatusBadRequest)
		return
	}
	id, err := h.b.StartTrain(r.Context(), req)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]string{"job_id": id})
}

func (h *home) stop(w http.ResponseWriter, r *http.Request) {
	if err := h.b.StopTrain(r.Context()); err != nil {
		writeErr(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// events streams progress as server-sent events until the client goes away.
func (h *home) events(w http.ResponseWriter, r *http.Request) {
	ch, err := h.b.TrainEvents(r.Context())
	if err != nil {
		writeErr(w, err)
		return
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.WriteHeader(http.StatusOK)
	flusher.Flush()
	for {
		select {
		case <-r.Context().Done():
			return
		case ev, open := <-ch:
			if !open {
				return
			}
			_, _ = w.Write([]byte("data: " + strings.ReplaceAll(string(ev.Data), "\n", " ") + "\n\n"))
			flusher.Flush()
		}
	}
}

// trial returns results only after the Trial completes (ErrNotReady maps to 404 before that).
func (h *home) trial(w http.ResponseWriter, r *http.Request) {
	t, err := h.b.Trial(r.Context(), r.PathValue("id"))
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, t)
}

func (h *home) getFlag(w http.ResponseWriter, r *http.Request) {
	f, err := h.b.Flag(r.Context(), r.PathValue("id"))
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, f)
}

func (h *home) putFlag(w http.ResponseWriter, r *http.Request) {
	var f Flag
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&f); err != nil {
		http.Error(w, "bad flag", http.StatusBadRequest)
		return
	}
	f.Region = r.PathValue("id")
	if err := h.b.SetFlag(r.Context(), f.Region, f); err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, f)
}
