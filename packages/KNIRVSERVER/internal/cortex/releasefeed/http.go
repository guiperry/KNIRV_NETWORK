package releasefeed

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
)

// RoutePath is where the feed is read. It sits under /api/v1/knirv/, which
// KNIRVSERVER serves only on its internal Unix socket and KNIRVGATEWAY forwards.
const (
	RoutePath       = "/api/v1/knirv/cortex/release-feed"
	ExportRoutePath = RoutePath + "/export"
)

// Authorizer decides whether the caller of r may read the feed of cortexID. It
// returns nil to allow the read.
type Authorizer func(r *http.Request, cortexID string) error

// Handler serves the read side of the feed:
//
//	GET RoutePath?cortex_id=<id>&after=<seq>&limit=<n>      one page, JSON
//	GET ExportRoutePath?cortex_id=<id>&format=csv|json      whole feed of one Cortex
//
// No read signs anything: the JSON export carries the lines' own signatures only.
//
// Every request is passed to authorize first. A nil authorize refuses every request,
// so the feed cannot be mounted open by mistake. A refused request gets the same
// 404 whether or not the Cortex has any lines.
func Handler(store *Store, authorize Authorizer) http.Handler {
	mux := http.NewServeMux()
	guard := func(next func(http.ResponseWriter, *http.Request, string)) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Cache-Control", "no-store")
			if r.Method != http.MethodGet {
				w.Header().Set("Allow", http.MethodGet)
				writeError(w, http.StatusMethodNotAllowed, "method not allowed")
				return
			}
			cortexID := r.URL.Query().Get("cortex_id")
			if err := validID("cortex_id", cortexID); err != nil {
				writeError(w, http.StatusBadRequest, "cortex_id is required")
				return
			}
			if authorize == nil || authorize(r, cortexID) != nil {
				writeError(w, http.StatusNotFound, "not found")
				return
			}
			next(w, r, cortexID)
		}
	}
	mux.HandleFunc(RoutePath, guard(func(w http.ResponseWriter, r *http.Request, cortexID string) {
		q := r.URL.Query()
		var after uint64
		if v := q.Get("after"); v != "" {
			n, err := strconv.ParseUint(v, 10, 64)
			if err != nil {
				writeError(w, http.StatusBadRequest, "after must be a sequence number")
				return
			}
			after = n
		}
		limit := 0
		if v := q.Get("limit"); v != "" {
			n, err := strconv.Atoi(v)
			if err != nil || n <= 0 {
				writeError(w, http.StatusBadRequest, "limit must be a positive number")
				return
			}
			limit = n
		}
		page, err := store.List(cortexID, after, limit)
		if err != nil {
			writeListError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, page)
	}))
	mux.HandleFunc(ExportRoutePath, guard(func(w http.ResponseWriter, r *http.Request, cortexID string) {
		switch r.URL.Query().Get("format") {
		case "csv":
			data, err := store.ExportCSV(cortexID)
			if err != nil {
				writeListError(w, err)
				return
			}
			w.Header().Set("Content-Type", "text/csv; charset=utf-8")
			w.Header().Set("Content-Disposition", `attachment; filename="release-feed.csv"`)
			w.Header().Set("X-Content-Type-Options", "nosniff")
			_, _ = w.Write(data)
		case "json":
			export, err := store.ExportJSON(cortexID)
			if err != nil {
				writeListError(w, err)
				return
			}
			w.Header().Set("Content-Disposition", `attachment; filename="release-feed.json"`)
			writeJSON(w, http.StatusOK, export)
		default:
			writeError(w, http.StatusBadRequest, "format must be csv or json")
		}
	}))
	return mux
}

func writeListError(w http.ResponseWriter, err error) {
	if errors.Is(err, ErrInvalid) {
		writeError(w, http.StatusBadRequest, "invalid request")
		return
	}
	writeError(w, http.StatusInternalServerError, "release feed unavailable")
}

func writeError(w http.ResponseWriter, status int, message string) {
	writeJSON(w, status, map[string]string{"error": message})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
