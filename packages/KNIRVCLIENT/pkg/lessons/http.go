package lessons

import (
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/url"
	"strings"

	"knirv-installer/pkg/profile"
)

// Prefix is the mount point of the lesson API on the client front door (PM3.3).
const Prefix = "/arena/api/lessons"

// maxBodyBytes caps every request body. A lesson text is at most 4000 characters.
const maxBodyBytes = 16 << 10

// Config wires the lesson API to its store and to the front door session check.
type Config struct {
	Store *Store
	// SessionCheck is the front door cookie check. A nil check refuses every request.
	SessionCheck func(*http.Request) bool
}

type api struct {
	s       *Store
	session func(*http.Request) bool
}

// Handler returns the lesson API. It is mounted at Prefix by the caller.
//
// Rules: loopback clients only, loopback Host and Origin only, session cookie
// required. Profile and lesson IDs are validated by the store before any path is
// built. Lesson bodies are never logged.
func Handler(cfg Config) http.Handler {
	a := &api{s: cfg.Store, session: cfg.SessionCheck}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /profiles/{pid}/lessons", a.guard(a.list))
	mux.HandleFunc("GET /profiles/{pid}/lessons/export", a.guard(a.export))
	mux.HandleFunc("GET /profiles/{pid}/lessons/{lid}", a.guard(a.read))
	mux.HandleFunc("PATCH /profiles/{pid}/lessons/{lid}", a.guard(a.edit))
	mux.HandleFunc("DELETE /profiles/{pid}/lessons/{lid}", a.guard(a.remove))
	mux.HandleFunc("POST /profiles/{pid}/lessons/{lid}/exclude", a.guard(a.setExcluded(true)))
	mux.HandleFunc("POST /profiles/{pid}/lessons/{lid}/include", a.guard(a.setExcluded(false)))
	return http.StripPrefix(Prefix, mux)
}

func (a *api) guard(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if a.s == nil {
			http.Error(w, "lesson store unavailable", http.StatusServiceUnavailable)
			return
		}
		if !loopbackAddr(r.RemoteAddr) {
			http.Error(w, "loopback only", http.StatusForbidden)
			return
		}
		if !trustedRequest(r) {
			http.Error(w, "untrusted origin or host", http.StatusForbidden)
			return
		}
		if a.session == nil || !a.session(r) {
			http.Error(w, "session required", http.StatusUnauthorized)
			return
		}
		next(w, r)
	}
}

func loopbackAddr(remote string) bool {
	host, _, err := net.SplitHostPort(remote)
	if err != nil {
		host = remote
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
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

func writeErr(w http.ResponseWriter, err error) {
	var tooBig *http.MaxBytesError
	switch {
	case errors.As(err, &tooBig):
		http.Error(w, "body too large", http.StatusRequestEntityTooLarge)
	case errors.Is(err, ErrNotFound), errors.Is(err, profile.ErrNotFound):
		http.Error(w, "not found", http.StatusNotFound)
	case errors.Is(err, ErrInvalid):
		http.Error(w, "invalid request", http.StatusBadRequest)
	case errors.Is(err, ErrUnsafe):
		http.Error(w, "unsafe path refused", http.StatusForbidden)
	default:
		http.Error(w, "internal error", http.StatusInternalServerError)
	}
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func (a *api) list(w http.ResponseWriter, r *http.Request) {
	out, err := a.s.List(r.PathValue("pid"))
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (a *api) read(w http.ResponseWriter, r *http.Request) {
	l, err := a.s.Get(r.PathValue("pid"), r.PathValue("lid"))
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, l)
}

func (a *api) export(w http.ResponseWriter, r *http.Request) {
	raw, err := a.s.Export(r.PathValue("pid"))
	if err != nil {
		writeErr(w, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Content-Disposition", `attachment; filename="lessons.json"`)
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(raw)
}

type editBody struct {
	Text string `json:"text"`
}

func (a *api) edit(w http.ResponseWriter, r *http.Request) {
	var b editBody
	if err := decodeBody(w, r, &b); err != nil {
		writeErr(w, err)
		return
	}
	l, err := a.s.Edit(r.PathValue("pid"), r.PathValue("lid"), b.Text)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, l)
}

func (a *api) remove(w http.ResponseWriter, r *http.Request) {
	if err := a.s.Delete(r.PathValue("pid"), r.PathValue("lid")); err != nil {
		writeErr(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (a *api) setExcluded(excluded bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		l, err := a.s.SetExcluded(r.PathValue("pid"), r.PathValue("lid"), excluded)
		if err != nil {
			writeErr(w, err)
			return
		}
		writeJSON(w, http.StatusOK, l)
	}
}

// decodeBody reads one JSON object capped at maxBodyBytes. Unknown fields are refused.
func decodeBody(w http.ResponseWriter, r *http.Request, v any) error {
	if !strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
		return ErrInvalid
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxBodyBytes)
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			return err
		}
		return ErrInvalid
	}
	return nil
}
