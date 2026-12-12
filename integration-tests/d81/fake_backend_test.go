package d81

// fakeBackend is an in-process stand-in for the KNIRV backend's D8 routes. It
// pins today's documented behaviour (DIRECT_AUTHOR_D8_U29_v3_t22.md,
// V_U29_t2h.md): one ErrorNode per error_type+description signature, per-DVE
// reads that return only the caller's own row, and a test suite that seals at
// the 8th contribution with a suite_hash, now that KNIRVGRAPH wires the NRV
// bracket encoder (card T-212).
//
// The httptest server listens on an ephemeral loopback port owned by this test
// and closed with it: no external service, no fixed port, no env var.

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// fakeToken is the bearer token the harness sends and the fake requires.
const fakeToken = "d81-in-process-token"

type fakeBackend struct {
	server *httptest.Server
	dveA   string
	dveB   string

	mu       sync.Mutex
	nodes    map[string]*fakeNode
	bySig    map[string]string
	order    []string
	nextNode int
}

type fakeNode struct {
	id     string
	rows   map[string]string
	tests  []fakeTest
	status string
	hash   string
}

type fakeTest struct {
	id    string
	name  string
	input string
}

func newFakeBackend(t *testing.T) *fakeBackend {
	t.Helper()
	f := &fakeBackend{
		dveA:  "dve-aaaaaaaaaaaa",
		dveB:  "dve-bbbbbbbbbbbb",
		nodes: map[string]*fakeNode{},
		bySig: map[string]string{},
	}
	f.server = httptest.NewServer(http.HandlerFunc(f.handle))
	t.Cleanup(f.server.Close)
	return f
}

func (f *fakeBackend) handle(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Authorization") != "Bearer "+fakeToken {
		http.Error(w, "authentication required", http.StatusUnauthorized)
		return
	}
	parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	switch {
	case len(parts) == 4 && parts[0] == "api" && parts[1] == "dves" && parts[3] == "error-nodes":
		f.handleDVEErrorNodes(w, r, parts[2])
	case len(parts) == 5 && parts[0] == "api" && parts[1] == "dves" && parts[3] == "error-nodes":
		f.handleDVEErrorNode(w, r, parts[2], parts[4])
	case len(parts) == 3 && parts[0] == "api" && parts[1] == "error-node-tests":
		f.handleErrorNodeTests(w, r, parts[2])
	default:
		http.NotFound(w, r)
	}
}

// canonical mirrors the owner check: only the two registered DVEs resolve,
// anything else is refused (dve_error_node_handlers.go:107-110).
func (f *fakeBackend) canonical(w http.ResponseWriter, dveID string) (string, bool) {
	switch dveID {
	case f.dveA, f.dveB:
		return dveID, true
	}
	http.Error(w, "not allowed for this DVE", http.StatusForbidden)
	return "", false
}

// rowsLocked returns the caller's own rows only: one entry per sighted node,
// never another DVE's id (dve_error_node_handlers.go:160-190). Callers hold mu.
func (f *fakeBackend) rowsLocked(dve, nodeID string) []map[string]string {
	out := []map[string]string{}
	for _, id := range f.order {
		if nodeID != "" && id != nodeID {
			continue
		}
		if role, ok := f.nodes[id].rows[dve]; ok {
			out = append(out, map[string]string{"dve_id": dve, "error_node_id": id, "role": role})
		}
	}
	return out
}

func (f *fakeBackend) handleDVEErrorNodes(w http.ResponseWriter, r *http.Request, dveID string) {
	dve, ok := f.canonical(w, dveID)
	if !ok {
		return
	}
	switch r.Method {
	case http.MethodGet:
		f.mu.Lock()
		rows := f.rowsLocked(dve, "")
		f.mu.Unlock()
		writeJSON(w, http.StatusOK, map[string]interface{}{"dve_id": dve, "error_nodes": rows})
	case http.MethodPost:
		var body struct {
			ErrorType   string `json:"error_type"`
			Description string `json:"description"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&body); err != nil {
			var tooBig *http.MaxBytesError
			if errors.As(err, &tooBig) {
				http.Error(w, "error node body too large", http.StatusRequestEntityTooLarge)
				return
			}
			http.Error(w, "invalid error node body", http.StatusBadRequest)
			return
		}
		f.mu.Lock()
		sig := body.ErrorType + "\x00" + body.Description
		id, known := f.bySig[sig]
		role := "witness"
		if !known {
			f.nextNode++
			id = fmt.Sprintf("en-%04d", f.nextNode)
			f.bySig[sig] = id
			f.nodes[id] = &fakeNode{id: id, rows: map[string]string{}, status: "collecting"}
			f.order = append(f.order, id)
			role = "originator"
		}
		n := f.nodes[id]
		if existing, seen := n.rows[dve]; seen {
			role = existing
		} else {
			n.rows[dve] = role
		}
		distinct := len(n.rows)
		f.mu.Unlock()
		writeJSON(w, http.StatusOK, map[string]interface{}{
			"dve_id":             dve,
			"error_node_id":      id,
			"role":               role,
			"outcome":            "recorded",
			"failure_count":      1,
			"count_incremented":  true,
			"distinct_dve_count": distinct,
		})
	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

func (f *fakeBackend) handleDVEErrorNode(w http.ResponseWriter, r *http.Request, dveID, nodeID string) {
	dve, ok := f.canonical(w, dveID)
	if !ok {
		return
	}
	if r.Method != http.MethodGet {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	if nodeID == "" || len(nodeID) > 128 || strings.ContainsAny(nodeID, " \t\r\n") {
		http.Error(w, "invalid error node id", http.StatusBadRequest)
		return
	}
	f.mu.Lock()
	rows := f.rowsLocked(dve, nodeID)
	f.mu.Unlock()
	writeJSON(w, http.StatusOK, map[string]interface{}{"dve_id": dve, "error_node_id": nodeID, "error_nodes": rows})
}

// handleErrorNodeTests serves the suite read and the contributions.
//
// The 8th contribution seals the suite (KNIRVGRAPH error_test_suite.go:455-458):
// card T-212 builds the store with the NRV bracket encoder, so sealLocked no
// longer fails closed. The reply carries status "sealed" and a suite_hash, and
// a later contribution is refused with 409. The fake's hash is a stand-in
// (sha256 over the ordered test ids and inputs), not the NRV bracket hash: the
// harness checks that a hash is present and stable, never its value.
func (f *fakeBackend) handleErrorNodeTests(w http.ResponseWriter, r *http.Request, nodeID string) {
	f.mu.Lock()
	n := f.nodes[nodeID]
	f.mu.Unlock()
	if n == nil {
		writeEnvelopeError(w, http.StatusNotFound, "no error tests for this node")
		return
	}
	switch r.Method {
	case http.MethodGet:
		f.mu.Lock()
		data := f.suiteLocked(n)
		f.mu.Unlock()
		writeEnvelope(w, http.StatusOK, data, "")
	case http.MethodPost:
		var body struct {
			ID    string `json:"id"`
			Name  string `json:"name"`
			Input string `json:"input"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&body); err != nil || body.ID == "" {
			writeEnvelopeError(w, http.StatusBadRequest, "invalid test case")
			return
		}
		f.mu.Lock()
		if n.status == "sealed" {
			f.mu.Unlock()
			writeEnvelopeError(w, http.StatusConflict, "the test suite is already sealed")
			return
		}
		n.tests = append(n.tests, fakeTest{id: body.ID, name: body.Name, input: body.Input})
		if len(n.tests) == 8 {
			n.status = "sealed"
			n.hash = fakeSuiteHash(n.tests)
		}
		data := f.suiteLocked(n)
		f.mu.Unlock()
		writeEnvelope(w, http.StatusCreated, data, "Test contributed")
	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

// suiteLocked returns the redacted suite the backend relays: the public view
// with no expected values (PublicErrorTestSuite). Callers hold mu.
func (f *fakeBackend) suiteLocked(n *fakeNode) map[string]interface{} {
	tests := make([]map[string]interface{}, len(n.tests))
	for i, tc := range n.tests {
		tests[i] = map[string]interface{}{"id": tc.id, "name": tc.name, "input": tc.input, "author_id": "d81-fake"}
	}
	out := map[string]interface{}{
		"error_node_id": n.id,
		"tests":         tests,
		"status":        n.status,
		"required":      8,
		"version":       2,
	}
	if n.hash != "" {
		out["suite_hash"] = n.hash
	}
	return out
}

// fakeSuiteHash is the fake's stand-in suite hash: sha256 over the ordered
// test ids and inputs, hex-encoded. It is deterministic for one suite.
func fakeSuiteHash(tests []fakeTest) string {
	h := sha256.New()
	for _, tc := range tests {
		h.Write([]byte(tc.id))
		h.Write([]byte{0})
		h.Write([]byte(tc.input))
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil))
}

// fakeEnvelope is the SupervisorTeamAPIResponse shape (supervisor_team_handlers.go:32-36).
type fakeEnvelope struct {
	Success   bool        `json:"success"`
	Data      interface{} `json:"data,omitempty"`
	Error     string      `json:"error,omitempty"`
	Message   string      `json:"message,omitempty"`
	Timestamp string      `json:"timestamp"`
}

func writeJSON(w http.ResponseWriter, code int, v interface{}) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func writeEnvelope(w http.ResponseWriter, code int, data interface{}, message string) {
	writeJSON(w, code, fakeEnvelope{Success: true, Data: data, Message: message, Timestamp: "2026-01-01T00:00:00Z"})
}

func writeEnvelopeError(w http.ResponseWriter, code int, msg string) {
	writeJSON(w, code, fakeEnvelope{Success: false, Error: msg, Timestamp: "2026-01-01T00:00:00Z"})
}
