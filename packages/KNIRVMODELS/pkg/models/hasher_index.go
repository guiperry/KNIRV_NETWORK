package models

import (
	"context"
	"encoding/json"
	"log"
	"net/http"
	"strings"
	"sync"
	"time"

	"knirvmodels/internal/policy"
	"knirvmodels/pkg/evidence"
	"knirvmodels/pkg/livesearch"
	"knirvmodels/pkg/orgontology"
)

// maxIngestBody bounds one batch on POST /index/ingest (the evidence CLI sends 500 documents at a time).
const maxIngestBody = 64 << 20

// IngestRequest is the body of POST /index/ingest: one batch of reference or user documents.
// Tenant is required for the user tier and ignored for reference.
type IngestRequest struct {
	Tier   evidence.Tier  `json:"tier"`
	Tenant string         `json:"tenant,omitempty"`
	Docs   []evidence.Doc `json:"docs"`
}

// indexHolder opens the evidence index on first use, like the other HASHER parts,
// so a daemon that never answers an index request never touches the directory.
// A failed open is retried after a bounded backoff (retryGate), not cached for the life
// of the process, so a repaired directory is picked up without a restart.
type indexHolder struct {
	dir        string
	embedderID string
	mu         sync.Mutex
	ix         *evidence.Index
	openErr    error
	openGate   retryGate

	// live builds the retriever once the index is open; nil disables live lookup.
	// The build runs outside mu (see Retriever); building marks one in flight.
	live     func(ix *evidence.Index, dir string) (*livesearch.Retriever, error)
	ret      *livesearch.Retriever
	building bool
	liveGate retryGate
}

// UseIndex points HASHER at an evidence index directory. embedderID is only used
// when the directory is new; an existing index keeps the embedder it was built with.
func (h *Hasher) UseIndex(dir, embedderID string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.index = &indexHolder{
		dir:        dir,
		embedderID: embedderID,
		openGate:   newRetryGate(openRetryBase, openRetryMax),
		liveGate:   newRetryGate(liveRetryBase, liveRetryMax),
	}
}

// UseLive enables live lookup (Wikipedia/arXiv) on top of the index. build is called once,
// after the index opens; pass livesearch.NewProduction in the daemon.
func (h *Hasher) UseLive(build func(ix *evidence.Index, dir string) (*livesearch.Retriever, error)) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.index != nil {
		h.index.live = build
	}
}

// Retriever returns the live retriever, or nil when live lookup is not configured.
//
// The build runs outside holder.mu, so Index callers are never stalled behind a slow
// build. A caller that finds a build already in flight, or a failed build still inside
// its backoff, gets errLiveUnavailable at once. A failed build is retried after the
// backoff, not on every request, and its details are logged here, not returned.
func (h *Hasher) Retriever() (*livesearch.Retriever, error) {
	ix, err := h.Index()
	if err != nil {
		if err == errNoIndex {
			return nil, err
		}
		// Index logged the open failure with its cause; the caller gets the fixed text.
		return nil, errLiveUnavailable
	}
	h.mu.Lock()
	holder := h.index
	h.mu.Unlock()
	holder.mu.Lock()
	if holder.ret != nil {
		ret := holder.ret
		holder.mu.Unlock()
		return ret, nil
	}
	if holder.live == nil {
		holder.mu.Unlock()
		return nil, nil
	}
	if holder.building || !holder.liveGate.allow(time.Now()) {
		holder.mu.Unlock()
		return nil, errLiveUnavailable
	}
	holder.building = true
	build, dir := holder.live, holder.dir
	holder.mu.Unlock()

	ret, err := build(ix, dir)
	ret, err = buildResult(ret, err)

	holder.mu.Lock()
	defer holder.mu.Unlock()
	holder.building = false
	if err != nil {
		holder.liveGate.failed(time.Now())
		log.Printf("HASHER: live lookup build failed; next attempt not before %s: error class %s",
			holder.liveGate.next.Format(time.RFC3339), evidence.ErrorClass(err))
		return nil, errLiveUnavailable
	}
	holder.ret = ret
	holder.liveGate.reset()
	return ret, nil
}

// Index returns the evidence index, opening it on first use. It is nil, with an
// error, when no directory was configured or the index cannot be opened. A failed open
// is retried after a bounded backoff; each failed attempt is logged with its cause.
func (h *Hasher) Index() (*evidence.Index, error) {
	h.mu.Lock()
	holder := h.index
	h.mu.Unlock()
	if holder == nil {
		return nil, errNoIndex
	}
	holder.mu.Lock()
	defer holder.mu.Unlock()
	if holder.ix != nil {
		return holder.ix, nil
	}
	now := time.Now()
	if !holder.openGate.allow(now) {
		return nil, holder.openErr
	}
	// The daemon is the index's writer for its lifetime: it takes the directory's writer lock,
	// so a CLI batch already writing (or a second daemon) is refused, not interleaved.
	ix, err := evidence.OpenWritable(holder.dir, holder.embedderID)
	if err != nil {
		holder.openErr = err
		holder.openGate.failed(now)
		log.Printf("HASHER: evidence index did not open (attempt %d); next attempt not before %s: error class %s",
			holder.openGate.fails, holder.openGate.next.Format(time.RFC3339), evidence.ErrorClass(err))
		return nil, err
	}
	holder.ix, holder.openErr = ix, nil
	holder.openGate.reset()
	return ix, nil
}

type indexError string

func (e indexError) Error() string { return string(e) }

const (
	errNoIndex         = indexError("no evidence index is configured")
	errLiveUnavailable = indexError("live lookup is unavailable")
)

// writeIndexUnavailable answers 503 with a fixed text. The cause was logged where it
// happened, so file paths and wrapped errors never reach the caller.
func writeIndexUnavailable(w http.ResponseWriter) {
	WriteJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "evidence index is unavailable"})
}

// StartWitnessing starts the background scheduler that drains the witness queue
// through the default seeder-backed Witnesser (Task 3.9 follow-up). It opens the
// index on first use and is safe to call more than once; the loop runs off the
// request path until ctx is cancelled.
func (h *Hasher) StartWitnessing(ctx context.Context) {
	ix, err := h.Index()
	if err != nil || ix == nil {
		return
	}
	ix.StartWitnessScheduler(ctx, &evidence.SeederWitnesser{})
}

// StopWitnessing cancels the background drain loop (if any) and waits for it to
// exit, so callers can tear down without racing the evidence writer.
func (h *Hasher) StopWitnessing() {
	if ix, err := h.Index(); err == nil && ix != nil {
		ix.StopWitnessScheduler()
	}
}

// Request headers set by the authenticating backend, as for HEART.
const TenantHeader = "X-KNIRV-Tenant"

func (h *Hasher) mountIndex(mux *http.ServeMux, prefix string) {
	mux.HandleFunc(prefix+"/index/status", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			WriteJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
			return
		}
		ix, err := h.Index()
		if err != nil {
			writeIndexUnavailable(w)
			return
		}
		WriteJSON(w, http.StatusOK, ix.Status())
	})
	mux.HandleFunc(prefix+"/index/search", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			WriteJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
			return
		}
		ix, err := h.Index()
		if err != nil {
			writeIndexUnavailable(w)
			return
		}
		var req struct {
			evidence.Claim
			K                 int    `json:"k"`
			IncludeQuarantine bool   `json:"include_quarantine"`
			Mode              string `json:"mode"` // index (default) | flash | hybrid
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil || req.Text == "" {
			WriteJSON(w, http.StatusBadRequest, map[string]string{"error": "a claim text is required"})
			return
		}
		if req.K > 50 {
			req.K = 50
		}
		if m := livesearch.Mode(req.Mode); m == livesearch.ModeFlash || m == livesearch.ModeHybrid {
			ret, err := h.Retriever()
			if err != nil {
				// The build error was logged where it happened; the client gets a fixed text.
				WriteJSON(w, http.StatusServiceUnavailable, map[string]string{"error": errLiveUnavailable.Error()})
				return
			}
			if ret == nil {
				WriteJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "live lookup is not configured"})
				return
			}
			// Bounded: a claim must not hold the route open for longer than a verdict can wait.
			ctx, cancel := context.WithTimeout(r.Context(), 45*time.Second)
			defer cancel()
			res, err := ret.Retrieve(ctx, req.Claim, livesearch.Options{K: req.K, Tenant: r.Header.Get(TenantHeader), Mode: m})
			if err != nil {
				WriteJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
				return
			}
			WriteJSON(w, http.StatusOK, res)
			return
		}
		opt := evidence.Options{K: req.K, Tenant: r.Header.Get(TenantHeader)}
		// Quarantine (live-web write-through) is for operators; it is never mixed into
		// an ordinary user's evidence.
		if req.IncludeQuarantine && privilegeOf(r.Header.Get(PrivilegeHeader)) >= 1 {
			opt.Tiers = []evidence.Tier{evidence.TierReference, evidence.TierUser, evidence.TierQuarantine}
		}
		res, err := ix.Search(req.Claim, opt)
		if err != nil {
			WriteJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}
		WriteJSON(w, http.StatusOK, res)
	})
	// POST /index/ingest writes one batch through this daemon's own index handle, so the
	// next search on the same handle sees it. The evidence CLI sends its writes here while a
	// daemon runs; a second process writing the directory would leave this handle stale.
	// Operator only, like the other writes. Quarantine is live-web only, and ontology goes
	// through /ontology/sync.
	mux.HandleFunc(prefix+"/index/ingest", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			WriteJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
			return
		}
		if privilegeOf(r.Header.Get(PrivilegeHeader)) < policy.Operator {
			WriteJSON(w, http.StatusForbidden, map[string]string{"error": "operator privilege is required"})
			return
		}
		var req IngestRequest
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxIngestBody)).Decode(&req); err != nil {
			WriteJSON(w, http.StatusBadRequest, map[string]string{"error": "body must be a batch with tier, tenant and docs: " + err.Error()})
			return
		}
		if req.Tier != evidence.TierReference && req.Tier != evidence.TierUser {
			WriteJSON(w, http.StatusBadRequest, map[string]string{"error": "tier must be reference or user"})
			return
		}
		if len(req.Docs) == 0 {
			WriteJSON(w, http.StatusBadRequest, map[string]string{"error": "docs is required"})
			return
		}
		if req.Tier == evidence.TierUser && strings.TrimSpace(req.Tenant) == "" {
			WriteJSON(w, http.StatusBadRequest, map[string]string{"error": "tenant is required for user-tier documents"})
			return
		}
		for _, d := range req.Docs {
			if len(d.Text) > evidence.MaxDocBytes {
				WriteJSON(w, http.StatusBadRequest, map[string]string{"error": "a document is larger than the per-document limit"})
				return
			}
		}
		ix, err := h.Index()
		if err != nil {
			writeIndexUnavailable(w)
			return
		}
		res, err := ix.Ingest(evidence.Batch{Tier: req.Tier, Tenant: req.Tenant, Docs: req.Docs})
		if err != nil {
			// The cause is logged here (it may name a filesystem path); the client gets a fixed text.
			log.Printf("HASHER: index ingest failed: error class %s", evidence.ErrorClass(err))
			WriteJSON(w, http.StatusInternalServerError, map[string]string{"error": "evidence index write failed"})
			return
		}
		WriteJSON(w, http.StatusOK, res)
	})
	// GET /index/verify re-hashes every stored snapshot. It reads only, like status.
	mux.HandleFunc(prefix+"/index/verify", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			WriteJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
			return
		}
		ix, err := h.Index()
		if err != nil {
			writeIndexUnavailable(w)
			return
		}
		n, bad, err := ix.VerifySnapshots()
		if err != nil {
			log.Printf("HASHER: index verify failed: error class %s", evidence.ErrorClass(err))
			WriteJSON(w, http.StatusInternalServerError, map[string]string{"error": "evidence index verify failed"})
			return
		}
		if bad == nil {
			bad = []string{}
		}
		WriteJSON(w, http.StatusOK, map[string]any{"checked": n, "corrupt": bad})
	})
}

// mountOntology serves the organization-ontology routes (plan §4.7):
//
//	POST   /ontology/sync   operator: load an organization's onboarding ontology (body: orgontology.Config)
//	DELETE /ontology        operator: retire an organization's ontology (?tenant=ORG)
//	POST   /ontology/check  caller's tenant: compare {subject, property, value} with the ontology, no model involved
//
// sync and delete are for the backend that owns onboarding; check runs as the
// caller's tenant and can only ever see that tenant's ontology.
func (h *Hasher) mountOntology(mux *http.ServeMux, prefix string) {
	op := func(w http.ResponseWriter, r *http.Request) bool {
		if privilegeOf(r.Header.Get(PrivilegeHeader)) < 1 {
			WriteJSON(w, http.StatusForbidden, map[string]string{"error": "operator privilege is required"})
			return false
		}
		return true
	}
	mux.HandleFunc(prefix+"/ontology/sync", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			WriteJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
			return
		}
		if !op(w, r) {
			return
		}
		ix, err := h.Index()
		if err != nil {
			writeIndexUnavailable(w)
			return
		}
		var cfg orgontology.Config
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<20)).Decode(&cfg); err != nil {
			WriteJSON(w, http.StatusBadRequest, map[string]string{"error": "body must be an organization configuration: " + err.Error()})
			return
		}
		res, err := orgontology.Sync(ix, cfg)
		if err != nil {
			WriteJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		WriteJSON(w, http.StatusOK, res)
	})
	mux.HandleFunc(prefix+"/ontology", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodDelete {
			WriteJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
			return
		}
		if !op(w, r) {
			return
		}
		ix, err := h.Index()
		if err != nil {
			writeIndexUnavailable(w)
			return
		}
		tenant := r.URL.Query().Get("tenant")
		if tenant == "" {
			WriteJSON(w, http.StatusBadRequest, map[string]string{"error": "tenant is required"})
			return
		}
		if err := orgontology.Remove(ix, tenant); err != nil {
			WriteJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}
		WriteJSON(w, http.StatusOK, map[string]string{"tenant": tenant, "status": "removed"})
	})
	mux.HandleFunc(prefix+"/ontology/check", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			WriteJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
			return
		}
		ix, err := h.Index()
		if err != nil {
			writeIndexUnavailable(w)
			return
		}
		var c evidence.Claim
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&c); err != nil {
			WriteJSON(w, http.StatusBadRequest, map[string]string{"error": "a claim with subject, property and value is required"})
			return
		}
		v, err := orgontology.Check(ix, r.Header.Get(TenantHeader), c)
		if err != nil {
			WriteJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}
		WriteJSON(w, http.StatusOK, v)
	})
}
