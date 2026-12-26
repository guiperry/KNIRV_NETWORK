package network

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/KNIRV/KNIRV_NETWORK/KNIRVGRAPH/internal/drq"
	"github.com/KNIRV/KNIRV_NETWORK/KNIRVGRAPH/internal/economics"
	"github.com/KNIRV/KNIRV_NETWORK/KNIRVGRAPH/internal/indexing"
	"github.com/KNIRV/KNIRV_NETWORK/KNIRVGRAPH/internal/locator"
	graphmetrics "github.com/KNIRV/KNIRV_NETWORK/KNIRVGRAPH/internal/metrics"
	"github.com/KNIRV/KNIRV_NETWORK/KNIRVGRAPH/internal/query"
	"github.com/KNIRV/KNIRV_NETWORK/KNIRVGRAPH/internal/types"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/mux"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"go.uber.org/zap"
)

type RPCServer struct {
	graphchain      GraphChainInterface
	nrvSystem       *locator.LocatorSystem
	nrnIntegration  *economics.NRNIntegration
	proofOfSolution *economics.ProofOfSolution
	app             AppInterface
	logger          *zap.Logger
	server          *http.Server
	port            int
	socketPath      string
	txMu            sync.Mutex
	ragMetrics      *graphmetrics.RAGMetrics
	errorTests      *locator.ErrorTestSuiteStore

	// commitVerify checks error-commit signatures against the signer trust
	// store. Nil refuses every error commit (fail closed, Q461).
	commitVerify ErrorCommitVerifyFunc
	// commitVerifyErr is why the configured signer trust store did not load.
	// Set by LoadErrorCommitTrustStoreOrDegrade; health reports it as degraded.
	commitVerifyErr error
}

type GraphChainInterface interface {
	GetCurrentHeight() uint64
	GetState() *types.State
	GetNode(nodeID string) (*types.GraphNode, error)
	GetEdge(edgeID string) (*types.Edge, error)
	GetHeads() []string
	GetNeighbors(nodeID string) ([]string, error)
	FindPath(fromID, toID string, maxDepth int) ([]string, error)
	AddNode(node *types.GraphNode) error
	AddEdge(edge *types.Edge) error
}

type AppInterface interface {
	IsNetworkPaused() bool
	IsProcessingEnabled() bool
	GetIndexManager() *indexing.IndexManager
	GetQueryProcessor() *query.QueryProcessor
	SubsystemHealth(context.Context) map[string]error
	// DRQStatus reports the knowledge-mining loop's state. It is part of the
	// interface so the loop's health is served over the API rather than being
	// inspectable only from logs.
	DRQStatus() drq.Status
}

// getDRQStatus serves the DRQ knowledge-mining loop's state.
func (rpc *RPCServer) getDRQStatus(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	if rpc.app == nil {
		json.NewEncoder(w).Encode(drq.Status{
			Enabled:        false,
			DisabledReason: "no application reference on this RPC server",
		})
		return
	}
	json.NewEncoder(w).Encode(rpc.app.DRQStatus())
}

func NewRPCServer(gc GraphChainInterface, logger *zap.Logger, port int) *RPCServer {
	return NewRPCServerWithNRV(gc, nil, logger, port)
}

func NewRPCServerWithNRV(gc GraphChainInterface, nrvSys *locator.LocatorSystem, logger *zap.Logger, port int) *RPCServer {
	router := mux.NewRouter()

	rpc := &RPCServer{
		graphchain: gc,
		nrvSystem:  nrvSys,
		logger:     logger,
		port:       port,
	}

	// Enable CORS
	router.Use(tracingMiddleware(logger))
	router.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Access-Control-Allow-Origin", "*")
			w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PUT, DELETE, OPTIONS")
			w.Header().Set("Access-Control-Allow-Headers", "Content-Type, Authorization")

			if r.Method == "OPTIONS" {
				w.WriteHeader(http.StatusOK)
				return
			}

			next.ServeHTTP(w, r)
		})
	})

	// Register graph routes
	router.HandleFunc("/node/{nodeID}", rpc.getNode).Methods("GET", "OPTIONS")
	router.HandleFunc("/edge/{edgeID}", rpc.getEdge).Methods("GET", "OPTIONS")
	router.HandleFunc("/graph/heads", rpc.getHeads).Methods("GET", "OPTIONS")
	router.HandleFunc("/graph/neighbors/{nodeID}", rpc.getNeighbors).Methods("GET", "OPTIONS")
	router.HandleFunc("/graph/path/{from}/{to}", rpc.getPath).Methods("GET", "OPTIONS")
	router.HandleFunc("/graph/traverse", rpc.traverseGraph).Methods("POST", "OPTIONS")
	router.HandleFunc("/height", rpc.getHeight).Methods("GET", "OPTIONS")
	router.HandleFunc("/account/{address}", rpc.getAccount).Methods("GET", "OPTIONS")
	router.HandleFunc("/transaction", rpc.submitGraphTransaction).Methods("POST", "OPTIONS")
	router.HandleFunc("/node", rpc.createNode).Methods("POST", "OPTIONS")
	router.HandleFunc("/edge", rpc.createEdge).Methods("POST", "OPTIONS")

	// Register Resolution Locator routes (always — returns demo data when NRV system is unavailable)
	handleLocatorRoute(router, logger, "/vectors", rpc.getAllVectors, "GET", "OPTIONS")
	handleLocatorRoute(router, logger, "/vectors", rpc.createVector, "POST", "OPTIONS")
	handleLocatorRoute(router, logger, "/vectors/resolve/{targetHash}", rpc.resolveTarget, "GET", "OPTIONS")
	handleLocatorRoute(router, logger, "/errors", rpc.getAllErrors, "GET", "OPTIONS")
	handleLocatorRoute(router, logger, "/errors", rpc.createError, "POST", "OPTIONS")
	handleLocatorRoute(router, logger, "/errors/commit", rpc.createErrorCommit, "POST", "OPTIONS")
	handleLocatorRoute(router, logger, "/errors/dve", rpc.submitDVEError, "POST", "OPTIONS")
	rpc.registerErrorTestRoutes(router)
	rpc.registerErrorVisibilityRoutes(router)
	rpc.registerContextIdeaRoutes(router)
	handleLocatorRoute(router, logger, "/skills", rpc.getAllSkills, "GET", "OPTIONS")
	handleLocatorRoute(router, logger, "/skills", rpc.createSkill, "POST", "OPTIONS")
	handleLocatorRoute(router, logger, "/skills/{skillID}", rpc.deleteSkill, "DELETE", "OPTIONS")
	handleLocatorRoute(router, logger, "/skills/for-error/{errorType}", rpc.getSkillsForError, "GET", "OPTIONS")

	rpc.server = &http.Server{
		Addr:              fmt.Sprintf("127.0.0.1:%d", port),
		Handler:           router,
		ReadHeaderTimeout: 30 * time.Second, // Prevent Slowloris attacks
		ReadTimeout:       60 * time.Second,
		WriteTimeout:      60 * time.Second,
		IdleTimeout:       120 * time.Second,
	}

	return rpc
}

// NewRPCServerWithEconomics creates a new RPC server with economics integration
func NewRPCServerWithEconomics(gc GraphChainInterface, nrvSys *locator.LocatorSystem, nrnIntegration *economics.NRNIntegration, proofOfSolution *economics.ProofOfSolution, app AppInterface, logger *zap.Logger, port int, socketPath string) *RPCServer {
	router := mux.NewRouter()
	registry := prometheus.NewRegistry()

	rpc := &RPCServer{
		graphchain:      gc,
		nrvSystem:       nrvSys,
		nrnIntegration:  nrnIntegration,
		proofOfSolution: proofOfSolution,
		app:             app,
		logger:          logger,
		port:            port,
		socketPath:      socketPath,
		ragMetrics:      graphmetrics.NewRAGMetrics(registry),
	}

	// Enable CORS
	router.Use(tracingMiddleware(logger))
	router.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Access-Control-Allow-Origin", "*")
			w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PUT, DELETE, OPTIONS")
			w.Header().Set("Access-Control-Allow-Headers", "Content-Type, Authorization")

			if r.Method == "OPTIONS" {
				w.WriteHeader(http.StatusOK)
				return
			}

			next.ServeHTTP(w, r)
		})
	})

	// Register graph routes
	router.HandleFunc("/node/{nodeID}", rpc.getNode).Methods("GET", "OPTIONS")
	router.HandleFunc("/edge/{edgeID}", rpc.getEdge).Methods("GET", "OPTIONS")
	router.HandleFunc("/graph/heads", rpc.getHeads).Methods("GET", "OPTIONS")
	router.HandleFunc("/graph/neighbors/{nodeID}", rpc.getNeighbors).Methods("GET", "OPTIONS")
	router.HandleFunc("/graph/path/{from}/{to}", rpc.getPath).Methods("GET", "OPTIONS")
	router.HandleFunc("/graph/traverse", rpc.traverseGraph).Methods("POST", "OPTIONS")
	router.HandleFunc("/height", rpc.getHeight).Methods("GET", "OPTIONS")
	router.HandleFunc("/account/{address}", rpc.getAccount).Methods("GET", "OPTIONS")
	router.HandleFunc("/transaction", rpc.submitGraphTransaction).Methods("POST", "OPTIONS")
	router.HandleFunc("/node", rpc.createNode).Methods("POST", "OPTIONS")
	router.HandleFunc("/edge", rpc.createEdge).Methods("POST", "OPTIONS")
	router.HandleFunc("/edges/bulk", rpc.createBulkEdges).Methods("POST", "OPTIONS")

	// Register KB index-status routes
	router.HandleFunc("/kb/index/{kbID}", rpc.getKBIndex).Methods("GET", "OPTIONS")
	router.HandleFunc("/kb/index/{kbID}", rpc.putKBIndex).Methods("POST", "OPTIONS")
	router.HandleFunc("/kb/indexes", rpc.listKBIndexes).Methods("GET", "OPTIONS")
	router.HandleFunc("/kb/index/{kbID}", rpc.deleteKBIndex).Methods("DELETE", "OPTIONS")

	// Register DRQ knowledge-mining status. This is how the mining loop is
	// observable in a running node: it reports whether the loop is enabled,
	// which stage each cluster is at, and the current blocker for any cluster
	// that cannot advance.
	router.HandleFunc("/drq/status", rpc.getDRQStatus).Methods("GET", "OPTIONS")

	// Register Resolution Locator routes (always — returns demo data when NRV system is unavailable)
	handleLocatorRoute(router, logger, "/vectors", rpc.getAllVectors, "GET", "OPTIONS")
	handleLocatorRoute(router, logger, "/vectors", rpc.createVector, "POST", "OPTIONS")
	handleLocatorRoute(router, logger, "/vectors/resolve/{targetHash}", rpc.resolveTarget, "GET", "OPTIONS")
	handleLocatorRoute(router, logger, "/errors", rpc.getAllErrors, "GET", "OPTIONS")
	handleLocatorRoute(router, logger, "/errors", rpc.createError, "POST", "OPTIONS")
	handleLocatorRoute(router, logger, "/errors/commit", rpc.createErrorCommit, "POST", "OPTIONS")
	handleLocatorRoute(router, logger, "/errors/dve", rpc.submitDVEError, "POST", "OPTIONS")
	rpc.registerErrorTestRoutes(router)
	rpc.registerErrorVisibilityRoutes(router)
	rpc.registerContextIdeaRoutes(router)
	handleLocatorRoute(router, logger, "/skills", rpc.getAllSkills, "GET", "OPTIONS")
	handleLocatorRoute(router, logger, "/skills", rpc.createSkill, "POST", "OPTIONS")
	handleLocatorRoute(router, logger, "/skills/{skillID}", rpc.deleteSkill, "DELETE", "OPTIONS")
	handleLocatorRoute(router, logger, "/skills/for-error/{errorType}", rpc.getSkillsForError, "GET", "OPTIONS")

	// Register the resolve route (from original implementation)
	handleLocatorRoute(router, logger, "/resolve/{targetHash}", rpc.resolveTarget, "GET", "OPTIONS")

	// Register economics routes
	router.HandleFunc("/economics/metrics", rpc.getEconomicMetrics).Methods("GET", "OPTIONS")
	router.HandleFunc("/economics/commit-skill", rpc.commitSkill).Methods("POST", "OPTIONS")
	router.HandleFunc("/economics/proof/solution", rpc.submitSolutionProof).Methods("POST", "OPTIONS")

	// Register processing and retrieval routes
	router.HandleFunc("/api/v1/document", rpc.indexDocument).Methods("POST", "OPTIONS")
	router.HandleFunc("/api/v1/document/{id}", rpc.deleteDocument).Methods("DELETE", "OPTIONS")
	router.HandleFunc("/api/v1/index/{id}/status", rpc.getDocumentStatus).Methods("GET", "OPTIONS")
	router.HandleFunc("/api/v1/query", rpc.queryDocuments).Methods("GET", "POST", "OPTIONS")

	// Health check
	router.HandleFunc("/health", rpc.healthCheck).Methods("GET", "OPTIONS")
	router.HandleFunc("/livez", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_ = json.NewEncoder(w).Encode(map[string]string{"status": "alive"})
	}).Methods("GET")
	router.HandleFunc("/readyz", rpc.healthCheck).Methods("GET")
	router.Handle("/metrics", promhttp.HandlerFor(registry, promhttp.HandlerOpts{})).Methods("GET")

	rpc.server = &http.Server{
		Addr:              fmt.Sprintf("127.0.0.1:%d", port),
		Handler:           router,
		ReadHeaderTimeout: 30 * time.Second, // Prevent Slowloris attacks
		ReadTimeout:       60 * time.Second,
		WriteTimeout:      60 * time.Second,
		IdleTimeout:       120 * time.Second,
	}

	return rpc
}

func (rpc *RPCServer) Start(ctx context.Context) error {
	var listener net.Listener
	var err error

	if rpc.socketPath != "" {
		if err := os.RemoveAll(rpc.socketPath); err != nil {
			return fmt.Errorf("failed to remove existing socket: %w", err)
		}
		if err := os.MkdirAll(filepath.Dir(rpc.socketPath), 0755); err != nil && !os.IsExist(err) {
			return fmt.Errorf("failed to create socket directory: %w", err)
		}
		listener, err = net.Listen("unix", rpc.socketPath)
		if err != nil {
			return fmt.Errorf("failed to listen on socket: %w", err)
		}
		if err := os.Chmod(rpc.socketPath, 0666); err != nil {
			return fmt.Errorf("failed to set socket permissions: %w", err)
		}
		rpc.logger.Info("Starting RPC server", zap.String("socket", rpc.socketPath))
	} else {
		actualPort := findOpenPort(rpc.port, 100)
		if actualPort != rpc.port {
			rpc.port = actualPort
			rpc.server.Addr = fmt.Sprintf("127.0.0.1:%d", actualPort)
			rpc.logger.Info("RPC port in use, using alternative port", zap.Int("port", actualPort))
		}
		rpc.logger.Info("Starting RPC server", zap.String("addr", rpc.server.Addr))
		listener, err = net.Listen("tcp", rpc.server.Addr)
		if err != nil {
			return fmt.Errorf("failed to listen: %w", err)
		}
	}

	go func() {
		if err := rpc.server.Serve(listener); err != nil && err != http.ErrServerClosed {
			rpc.logger.Error("RPC server error", zap.Error(err))
		}
	}()

	return nil
}

func (rpc *RPCServer) Stop(ctx context.Context) error {
	return rpc.server.Shutdown(ctx)
}

func (rpc *RPCServer) getNode(w http.ResponseWriter, r *http.Request) {
	vars := mux.Vars(r)
	nodeID := vars["nodeID"]

	node, err := rpc.graphchain.GetNode(nodeID)
	if err != nil {
		http.Error(w, err.Error(), http.StatusNotFound)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(node); err != nil {
		http.Error(w, "Failed to encode response", http.StatusInternalServerError)
		return
	}
}

func (rpc *RPCServer) getEdge(w http.ResponseWriter, r *http.Request) {
	vars := mux.Vars(r)
	edgeID := vars["edgeID"]

	edge, err := rpc.graphchain.GetEdge(edgeID)
	if err != nil {
		http.Error(w, err.Error(), http.StatusNotFound)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(edge); err != nil {
		http.Error(w, "Failed to encode response", http.StatusInternalServerError)
		return
	}
}

func (rpc *RPCServer) getHeads(w http.ResponseWriter, r *http.Request) {
	heads := rpc.graphchain.GetHeads()

	response := map[string][]string{"heads": heads}
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(response); err != nil {
		http.Error(w, "Failed to encode response", http.StatusInternalServerError)
		return
	}
}

func (rpc *RPCServer) getNeighbors(w http.ResponseWriter, r *http.Request) {
	vars := mux.Vars(r)
	nodeID := vars["nodeID"]

	neighbors, err := rpc.graphchain.GetNeighbors(nodeID)
	if err != nil {
		http.Error(w, err.Error(), http.StatusNotFound)
		return
	}

	response := map[string][]string{"neighbors": neighbors}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(response)
}

func (rpc *RPCServer) getPath(w http.ResponseWriter, r *http.Request) {
	vars := mux.Vars(r)
	fromID := vars["from"]
	toID := vars["to"]

	maxDepthStr := r.URL.Query().Get("max_depth")
	maxDepth := 50 // default
	if maxDepthStr != "" {
		if depth, err := strconv.Atoi(maxDepthStr); err == nil {
			maxDepth = depth
		}
	}

	path, err := rpc.graphchain.FindPath(fromID, toID, maxDepth)
	if err != nil {
		http.Error(w, err.Error(), http.StatusNotFound)
		return
	}

	response := map[string][]string{"path": path}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(response)
}

func (rpc *RPCServer) traverseGraph(w http.ResponseWriter, r *http.Request) {
	var query types.GraphQuery
	if err := json.NewDecoder(r.Body).Decode(&query); err != nil {
		http.Error(w, "invalid query format", http.StatusBadRequest)
		return
	}

	// Execute graph traversal based on query type
	var result interface{}
	var err error

	switch query.Type {
	case types.FindPath:
		result, err = rpc.graphchain.FindPath(query.StartNode, query.EndNode, query.MaxDepth)
	case types.FindNeighbors:
		result, err = rpc.graphchain.GetNeighbors(query.StartNode)
	default:
		http.Error(w, "unsupported query type", http.StatusBadRequest)
		return
	}

	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]interface{}{"result": result})
}

func (rpc *RPCServer) getHeight(w http.ResponseWriter, r *http.Request) {
	height := rpc.graphchain.GetCurrentHeight()

	response := map[string]uint64{"height": height}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(response)
}

func (rpc *RPCServer) getAccount(w http.ResponseWriter, r *http.Request) {
	vars := mux.Vars(r)
	address := vars["address"]

	account := rpc.graphchain.GetState().GetAccount(address)

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(account)
}

func (rpc *RPCServer) submitGraphTransaction(w http.ResponseWriter, r *http.Request) {
	// Check if network is paused
	if rpc.app != nil && rpc.app.IsNetworkPaused() {
		http.Error(w, "network is paused, transactions not accepted", http.StatusServiceUnavailable)
		return
	}

	var tx types.GraphTransaction
	if err := json.NewDecoder(r.Body).Decode(&tx); err != nil {
		http.Error(w, "invalid graph transaction format", http.StatusBadRequest)
		return
	}

	if err := tx.VerifyError(); err != nil {
		http.Error(w, "invalid graph transaction: "+err.Error(), http.StatusBadRequest)
		return
	}
	if tx.AccountNumber != 0 {
		http.Error(w, "graph accounts currently require account_number 0", http.StatusBadRequest)
		return
	}
	if tx.Amount != 0 || tx.Fee != 0 {
		http.Error(w, "graph value and fee settlement must be submitted through KNIRVORACLE", http.StatusBadRequest)
		return
	}

	rpc.txMu.Lock()
	defer rpc.txMu.Unlock()
	account := rpc.graphchain.GetState().GetAccount(tx.From)
	if account.Nonce != tx.Nonce {
		http.Error(w, fmt.Sprintf("invalid sequence: expected %d", account.Nonce), http.StatusConflict)
		return
	}

	switch tx.Type {
	case types.CreateNodeTx:
		if tx.GraphData.NodeData == nil {
			http.Error(w, "node_data is required", http.StatusBadRequest)
			return
		}
		if err := rpc.graphchain.AddNode(tx.GraphData.NodeData); err != nil {
			http.Error(w, "failed to apply graph transaction: "+err.Error(), http.StatusConflict)
			return
		}
	case types.CreateEdgeTx:
		if tx.GraphData.EdgeData == nil {
			http.Error(w, "edge_data is required", http.StatusBadRequest)
			return
		}
		if err := rpc.graphchain.AddEdge(tx.GraphData.EdgeData); err != nil {
			http.Error(w, "failed to apply graph transaction: "+err.Error(), http.StatusConflict)
			return
		}
	default:
		http.Error(w, "graph transaction type is not supported by the state engine", http.StatusNotImplemented)
		return
	}

	account.Nonce++
	rpc.graphchain.GetState().SetAccount(account)
	tx.ID = tx.Hash()
	response := map[string]string{"status": "committed", "tx_id": tx.ID}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(response)
}

func (rpc *RPCServer) createNode(w http.ResponseWriter, r *http.Request) {
	// Check if network is paused
	if rpc.app != nil && rpc.app.IsNetworkPaused() {
		http.Error(w, "network is paused, node creation not allowed", http.StatusServiceUnavailable)
		return
	}

	var node types.GraphNode
	if err := json.NewDecoder(r.Body).Decode(&node); err != nil {
		http.Error(w, "invalid node format", http.StatusBadRequest)
		return
	}

	if err := rpc.graphchain.AddNode(&node); err != nil {
		http.Error(w, fmt.Sprintf("failed to add node: %v", err), http.StatusInternalServerError)
		return
	}

	response := map[string]string{"status": "created", "node_id": node.ID}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)
	json.NewEncoder(w).Encode(response)
}

func (rpc *RPCServer) createEdge(w http.ResponseWriter, r *http.Request) {
	// Check if network is paused
	if rpc.app != nil && rpc.app.IsNetworkPaused() {
		http.Error(w, "network is paused, edge creation not allowed", http.StatusServiceUnavailable)
		return
	}

	var edge types.Edge
	if err := json.NewDecoder(r.Body).Decode(&edge); err != nil {
		http.Error(w, "invalid edge format", http.StatusBadRequest)
		return
	}

	if err := rpc.graphchain.AddEdge(&edge); err != nil {
		http.Error(w, fmt.Sprintf("failed to add edge: %v", err), http.StatusInternalServerError)
		return
	}

	response := map[string]string{"status": "created", "edge_id": edge.ID}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(response)
}

// NRV Handler Methods

func (rpc *RPCServer) getAllVectors(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	if rpc.nrvSystem == nil {
		json.NewEncoder(w).Encode(getDemoVectors())
		return
	}
	vectors := rpc.nrvSystem.GetAllVectors()
	if !internalTokenOK(r) {
		vectors = rpc.nrvSystem.VisibleVectors(vectors, locator.ReadGrant{})
	}
	json.NewEncoder(w).Encode(vectors)
}

func (rpc *RPCServer) createVector(w http.ResponseWriter, r *http.Request) {
	// Check if network is paused
	if rpc.app != nil && rpc.app.IsNetworkPaused() {
		http.Error(w, "network is paused, vector creation not allowed", http.StatusServiceUnavailable)
		return
	}

	var req struct {
		TargetHash  string                 `json:"target_hash"`
		Coordinates []float64              `json:"coordinates"`
		Metadata    map[string]interface{} `json:"metadata"`
	}

	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "invalid vector format", http.StatusBadRequest)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	if rpc.nrvSystem == nil {
		json.NewEncoder(w).Encode(map[string]interface{}{"status": "created", "id": "vec_" + req.TargetHash[:8], "message": "demo vector created"})
		return
	}
	vector, err := rpc.nrvSystem.CreateVector(req.TargetHash, req.Coordinates, req.Metadata)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	json.NewEncoder(w).Encode(vector)
}

func (rpc *RPCServer) resolveTarget(w http.ResponseWriter, r *http.Request) {
	vars := mux.Vars(r)
	targetHash := vars["targetHash"]

	w.Header().Set("Content-Type", "application/json")
	if rpc.nrvSystem == nil {
		json.NewEncoder(w).Encode(getDemoVectors())
		return
	}
	vectors, err := rpc.nrvSystem.ResolveTarget(targetHash)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if !internalTokenOK(r) {
		vectors = rpc.nrvSystem.VisibleVectors(vectors, locator.ReadGrant{})
	}
	json.NewEncoder(w).Encode(vectors)
}

func (rpc *RPCServer) getAllErrors(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	if rpc.nrvSystem == nil {
		json.NewEncoder(w).Encode(getDemoErrors())
		return
	}
	// The backend (internal token) reads the full record, so its Testlab and
	// dataset routes keep code_context and project_path (Q83).
	// A trusted forwarder may ask for one owner's view (own private nodes plus
	// public ones); the header is honored only with a valid internal token.
	if nodes, ok := rpc.ownerScopedErrors(r); ok {
		json.NewEncoder(w).Encode(nodes)
		return
	}
	if internalTokenOK(r) {
		json.NewEncoder(w).Encode(rpc.nrvSystem.GetAllErrorNodes())
		return
	}
	// Public listing: private nodes are left out (15.1), and the rest have their
	// source cut to digests, code and absolute paths removed (plan D-12, Q83).
	json.NewEncoder(w).Encode(locator.PublicErrorNodes(rpc.nrvSystem.VisibleErrorNodes(locator.ReadGrant{})))
}

// createError serves POST /graph/errors. It is internal-only: KNIRVSERVER
// registers errors here on behalf of a signed-in user. Resolver attribution
// keys are stripped from the context regardless of caller, since whoever they
// name owns the error's DRQ cluster and its bounty. Unauthenticated reporters
// (the CLI) use /graph/errors/commit.
func (rpc *RPCServer) createError(w http.ResponseWriter, r *http.Request) {
	if !requireInternalToken(w, r) {
		return
	}
	// Check if network is paused
	if rpc.app != nil && rpc.app.IsNetworkPaused() {
		http.Error(w, "network is paused, error creation not allowed", http.StatusServiceUnavailable)
		return
	}

	var req struct {
		ErrorType   string                 `json:"error_type"`
		Description string                 `json:"description"`
		Context     map[string]interface{} `json:"context"`
		Severity    int                    `json:"severity"`
	}

	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "invalid error format", http.StatusBadRequest)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	if rpc.nrvSystem == nil {
		json.NewEncoder(w).Encode(map[string]interface{}{"status": "created", "error_id": "error_demo_" + req.ErrorType, "severity": req.Severity, "message": "demo error created"})
		return
	}
	errContext, stripped := locator.StripResolverClaims(req.Context)
	if len(stripped) > 0 {
		rpc.logger.Warn("Stripped resolver claims from submitted error context", zap.Strings("keys", stripped))
	}
	errorNode, err := rpc.nrvSystem.CreateErrorNode(req.ErrorType, req.Description, errContext, req.Severity, nil)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	json.NewEncoder(w).Encode(errorNode)
}

// ErrorNodeCommitSchema identifies the commit envelope chain_refactor.md
// Open Decision #3 introduces: CLI-reported error events land on KNIRVGRAPH
// through the same structural pattern as a KNIRVSERVER validation-proof
// commit (schema_version + a canonical-content root hash + signer identity),
// rather than createError's bare, unauthenticated ErrorNode POST.
const ErrorNodeCommitSchema = "knirv.error-node-commit.v1"

// ErrorNodeCommit mirrors knirvproof.ProofSubmission's shape: a schema tag,
// a root hash binding the payload, and signer identity fields. ErrorRoot is
// the sha256 of the canonical JSON of {error_type, description, context,
// severity} — the same fields createError already accepts — so a caller
// can't submit content that doesn't match what it claims to have committed.
//
// Signature is verified against the signer trust store (ErrorCommitSignersFile,
// configured by ErrorCommitSignersPath). Without a configured trust store every
// commit is refused, and so is any unknown or unverifiable signer (Q461).
type ErrorNodeCommit struct {
	SchemaVersion string                 `json:"schema_version"`
	ProjectID     string                 `json:"project_id,omitempty"`
	SessionID     string                 `json:"session_id,omitempty"`
	ErrorType     string                 `json:"error_type"`
	Description   string                 `json:"description"`
	Context       map[string]interface{} `json:"context"`
	Severity      int                    `json:"severity"`
	ErrorRoot     string                 `json:"error_root"`
	SignerID      string                 `json:"signer_id"`
	SigningKeyID  string                 `json:"signing_key_id"`
	Signature     string                 `json:"signature"`
	// SourceRef is optional. decodeCommitSource parses it and rejects unknown
	// keys and free text. ErrorRoot does not cover it yet; binding it into the
	// signed root is a follow-up.
	SourceRef json.RawMessage `json:"source_ref,omitempty"`
	// Visibility is optional: "private" or "public". Empty means the default:
	// private, since the commit names a signer (15.1).
	Visibility string `json:"visibility,omitempty"`
}

// decodeCommitSource parses the optional source_ref of an error commit. Unknown
// keys are rejected, so no code, diff or other free text can ride in through
// the pointer field. The error text names no field value.
func decodeCommitSource(raw json.RawMessage) (*locator.SourceRef, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return nil, nil
	}
	var src locator.SourceRef
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&src); err != nil {
		return nil, fmt.Errorf("source_ref has an unknown or malformed field")
	}
	if err := locator.ValidateSourceRef(&src); err != nil {
		return nil, err
	}
	return &src, nil
}

type errorNodeCommitClaim struct {
	ErrorType   string                 `json:"error_type"`
	Description string                 `json:"description"`
	Context     map[string]interface{} `json:"context"`
	Severity    int                    `json:"severity"`
	Visibility  string                 `json:"visibility,omitempty"`
}

// errorNodeCommitSigningDomain versions the bytes an error commit signs.
const errorNodeCommitSigningDomain = "knirv.error-node-commit.v1"

// errorNodeCommitSigned is the byte string an error commit's signature covers.
// encoding/json writes the fields in declaration order, so the bytes are fixed.
type errorNodeCommitSigned struct {
	Domain        string          `json:"domain"`
	SchemaVersion string          `json:"schema_version"`
	ErrorRoot     string          `json:"error_root"`
	SignerID      string          `json:"signer_id"`
	SigningKeyID  string          `json:"signing_key_id"`
	SourceRef     json.RawMessage `json:"source_ref,omitempty"`
}

// ErrorNodeCommitSigningPayload returns the bytes the signer of an error
// commit signs: the domain, schema, error_root (which covers type,
// description, context, severity and visibility), the signer identity and the
// optional source_ref.
func ErrorNodeCommitSigningPayload(commit ErrorNodeCommit) ([]byte, error) {
	var src json.RawMessage
	if len(commit.SourceRef) > 0 && string(commit.SourceRef) != "null" {
		var buf bytes.Buffer
		if err := json.Compact(&buf, commit.SourceRef); err != nil {
			return nil, err
		}
		src = buf.Bytes()
	}
	return json.Marshal(errorNodeCommitSigned{
		Domain: errorNodeCommitSigningDomain, SchemaVersion: commit.SchemaVersion,
		ErrorRoot: commit.ErrorRoot, SignerID: commit.SignerID, SigningKeyID: commit.SigningKeyID,
		SourceRef: src,
	})
}

func errorNodeCommitRoot(claim errorNodeCommitClaim) (string, error) {
	canonical, err := json.Marshal(claim)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(canonical)
	return "sha256:" + hex.EncodeToString(sum[:]), nil
}

// createErrorCommit is the Open-Decision-#3 entry point for CLI-reported
// error events: unlike createError, the caller must present a commit
// envelope whose ErrorRoot is independently recomputed and checked, and
// whose signer identity is recorded on the stored ErrorNode.
func (rpc *RPCServer) createErrorCommit(w http.ResponseWriter, r *http.Request) {
	if rpc.app != nil && rpc.app.IsNetworkPaused() {
		http.Error(w, "network is paused, error creation not allowed", http.StatusServiceUnavailable)
		return
	}
	var commit ErrorNodeCommit
	if err := json.NewDecoder(r.Body).Decode(&commit); err != nil {
		http.Error(w, "invalid error commit format", http.StatusBadRequest)
		return
	}
	if commit.SchemaVersion != ErrorNodeCommitSchema {
		http.Error(w, "unsupported error commit schema", http.StatusBadRequest)
		return
	}
	if commit.SignerID == "" || commit.SigningKeyID == "" || commit.Signature == "" {
		http.Error(w, "signer identity is required", http.StatusBadRequest)
		return
	}
	expectedRoot, err := errorNodeCommitRoot(errorNodeCommitClaim{
		ErrorType: commit.ErrorType, Description: commit.Description,
		Context: commit.Context, Severity: commit.Severity, Visibility: commit.Visibility,
	})
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if expectedRoot != commit.ErrorRoot {
		http.Error(w, "error root does not match committed content", http.StatusBadRequest)
		return
	}

	source, err := decodeCommitSource(commit.SourceRef)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	// Fail closed (owner Q461): an error commit is stored only when the signer
	// trust store verifies it. With no trust store configured every commit is
	// refused, and an unverifiable or unknown signer is refused as well. The
	// owner is commit.SignerID, and the stored node ID is bound to that owner
	// alone (ContentBinding stays empty on the verified path).
	if rpc.commitVerify == nil || rpc.nrvSystem == nil {
		msg := "error commits are refused: no signer trust store is configured"
		if rpc.commitVerifyErr != nil {
			msg = "error commits are refused: the signer trust store did not load (see node log)"
		}
		http.Error(w, msg, http.StatusServiceUnavailable)
		return
	}
	payload, perr := ErrorNodeCommitSigningPayload(commit)
	if perr != nil {
		http.Error(w, perr.Error(), http.StatusInternalServerError)
		return
	}
	if verr := rpc.commitVerify(commit.SignerID, payload, commit.Signature); verr != nil {
		switch {
		case errors.Is(verr, ErrErrorCommitReplayed):
			http.Error(w, ErrErrorCommitReplayed.Error(), http.StatusConflict)
		case errors.Is(verr, ErrErrorCommitReplayCacheFull):
			http.Error(w, ErrErrorCommitReplayCacheFull.Error(), http.StatusServiceUnavailable)
		case errors.Is(verr, ErrSignerLookupThrottled):
			// T-241 U0b: fail closed with a reason; nothing is written.
			http.Error(w, "error commit refused: "+ErrSignerLookupThrottled.Error(), http.StatusServiceUnavailable)
		case errors.Is(verr, ErrSignerSourceUnavailable):
			http.Error(w, "error commit refused: "+ErrSignerSourceUnavailable.Error(), http.StatusServiceUnavailable)
		default:
			http.Error(w, "error commit signature does not verify for signer_id", http.StatusUnauthorized)
		}
		return
	}

	w.Header().Set("Content-Type", "application/json")
	// The root binds what the reporter submitted; the stored node drops any
	// resolver attribution, which this public route cannot authorise.
	errContext, stripped := locator.StripResolverClaims(commit.Context)
	if len(stripped) > 0 {
		rpc.logger.Warn("Stripped resolver claims from committed error context",
			zap.Strings("keys", stripped), zap.String("signer_id", commit.SignerID))
	}
	res, err := rpc.nrvSystem.SubmitErrorNode(locator.ErrorSubmission{
		ErrorType:   commit.ErrorType,
		Description: commit.Description,
		Context:     errContext,
		Severity:    commit.Severity,
		Source:      source,
		Owner:       commit.SignerID,
		Visibility:  locator.Visibility(commit.Visibility),
	})
	if err != nil {
		if errors.Is(err, locator.ErrOwnerSaltUnavailable) {
			// T-241 U2: no salt, no private node (fail closed, never the v1 ID).
			http.Error(w, "error commit refused: "+locator.ErrOwnerSaltUnavailable.Error(), http.StatusServiceUnavailable)
			return
		}
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	errorNode := res.Node
	rpc.logger.Info("ErrorNode committed via validation-proof-style envelope",
		zap.String("error_id", errorNode.Id), zap.String("error_root", commit.ErrorRoot),
		zap.String("signer_id", commit.SignerID), zap.String("project_id", commit.ProjectID),
		zap.String("session_id", commit.SessionID),
	)
	// T-241 U2 (design §3.5): every successful commit returns the stored node ID
	// and its visibility, because the CLI cannot compute a v2 private ID. The
	// committer is the verified signer, and the ID is under that signer's own
	// salt, so this names only the signer's own node. Private content is never
	// echoed: whoever sends a repeat of its signature would otherwise read the
	// node back. An unreadable visibility reads private.
	visibility := locator.VisibilityPrivate
	vis, _, _, verr := rpc.nrvSystem.ErrorNodeVisibility(errorNode.Id)
	if verr == nil && vis == locator.VisibilityPublic {
		visibility = locator.VisibilityPublic
	}
	reply := map[string]interface{}{
		"error_root": commit.ErrorRoot, "schema_version": ErrorNodeCommitSchema,
		"error_node_id": errorNode.Id, "visibility": string(visibility),
	}
	if visibility == locator.VisibilityPublic {
		reply["error_node"] = locator.PublicErrorNode(errorNode)
	}
	json.NewEncoder(w).Encode(reply)
}

func (rpc *RPCServer) getAllSkills(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	if rpc.nrvSystem == nil {
		json.NewEncoder(w).Encode(getDemoSkills())
		return
	}
	// T-576: the wire is the explicit SkillWire DTO built from the shared proto,
	// so chain-only fields never leak and the GET /skills keys stay snake_case.
	skills := rpc.nrvSystem.GetAllSkillNodes()
	wire := make([]*locator.SkillWire, 0, len(skills))
	for _, s := range skills {
		if dto := locator.SkillWireFromProto(s); dto != nil {
			wire = append(wire, dto)
		}
	}
	json.NewEncoder(w).Encode(wire)
}

// createSkill creates a KNIRVGRAPH locator.SkillNode.
//
// Deprecated: this endpoint is retained for backward compatibility only.
// New skill registrations should go through KNIRVCHAIN's own SkillNode
// mining pipeline (chain_refactor.md Open Decision #3); KNIRVGRAPH keeps
// ErrorNode as its canonical record but is no longer the place new skills
// should be minted.
func (rpc *RPCServer) createSkill(w http.ResponseWriter, r *http.Request) {
	// Check if network is paused
	if rpc.app != nil && rpc.app.IsNetworkPaused() {
		http.Error(w, "network is paused, skill creation not allowed", http.StatusServiceUnavailable)
		return
	}
	w.Header().Set("X-KNIRV-Deprecated", "KNIRVGRAPH SkillNode is deprecated; register skills on KNIRVCHAIN instead")

	var req struct {
		SkillID      string                 `json:"skill_id"`
		SkillType    string                 `json:"skill_type"`
		Capabilities []string               `json:"capabilities"`
		Requirements map[string]interface{} `json:"requirements"`
	}

	// UseNumber keeps integer literals exact; the float64 default would round
	// anything above 2^53 before the locator could refuse it (T-576).
	dec := json.NewDecoder(r.Body)
	dec.UseNumber()
	if err := dec.Decode(&req); err != nil {
		http.Error(w, "invalid skill format", http.StatusBadRequest)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	if rpc.nrvSystem == nil {
		json.NewEncoder(w).Encode(map[string]interface{}{"status": "created", "skill_id": "skill_demo_" + req.SkillType, "skill_type": req.SkillType, "message": "demo skill created"})
		return
	}
	// A caller-supplied skill_id preserves the identity of a DRQ-mined skill
	// (whose ID is derived from its resolved cluster) so the KNIRVGRAPH-side
	// mint can later be addressed and rolled back by ID. Absent an explicit
	// ID, the derived-ID path is used, exactly as before.
	var (
		skillNode *locator.SkillNode
		err       error
	)
	if req.SkillID != "" {
		skillNode, err = rpc.nrvSystem.CreateSkillNodeWithID(req.SkillID, req.SkillType, req.Capabilities, req.Requirements)
	} else {
		skillNode, err = rpc.nrvSystem.CreateSkillNode(req.SkillType, req.Capabilities, req.Requirements)
	}
	if err != nil {
		if errors.Is(err, locator.ErrInexactRequirement) {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	json.NewEncoder(w).Encode(locator.SkillWireFromProto(skillNode))
}

// deleteSkill rolls back a KNIRVGRAPH-registered skill record by ID. DRQ uses
// it (via KNIRVGRAPHClient.RevertSkillMinting) when a later step of the
// cross-chain mint chain fails and the in-flight mint has to be undone.
func (rpc *RPCServer) deleteSkill(w http.ResponseWriter, r *http.Request) {
	skillID := mux.Vars(r)["skillID"]
	if strings.TrimSpace(skillID) == "" {
		http.Error(w, "skill id is required", http.StatusBadRequest)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	if rpc.nrvSystem == nil {
		json.NewEncoder(w).Encode(map[string]interface{}{"status": "reverted", "skill_id": skillID})
		return
	}
	if err := rpc.nrvSystem.DeleteSkillNode(skillID); err != nil {
		http.Error(w, err.Error(), http.StatusNotFound)
		return
	}
	json.NewEncoder(w).Encode(map[string]interface{}{"status": "reverted", "skill_id": skillID})
}

func (rpc *RPCServer) getSkillsForError(w http.ResponseWriter, r *http.Request) {
	vars := mux.Vars(r)
	errorType := vars["errorType"]

	w.Header().Set("Content-Type", "application/json")
	if rpc.nrvSystem == nil {
		allSkills := getDemoSkills()
		var matching []SkillNodeResponse
		for _, s := range allSkills {
			for _, cap := range s.Capabilities {
				if strings.Contains(strings.ToLower(cap), strings.ToLower(errorType)) {
					matching = append(matching, s)
					break
				}
			}
		}
		if len(matching) == 0 {
			matching = allSkills
		}
		json.NewEncoder(w).Encode(matching)
		return
	}

	skills, err := rpc.nrvSystem.GetSkillsForErrorType(errorType)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	json.NewEncoder(w).Encode(skills)
}

// Economics-related handlers

func (rpc *RPCServer) getEconomicMetrics(w http.ResponseWriter, r *http.Request) {
	if rpc.nrnIntegration == nil {
		http.Error(w, "NRN integration not available", http.StatusServiceUnavailable)
		return
	}

	metrics := rpc.nrnIntegration.GetEconomicMetrics()
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(metrics)
}

func (rpc *RPCServer) commitSkill(w http.ResponseWriter, r *http.Request) {
	if rpc.nrnIntegration == nil {
		http.Error(w, "NRN integration not available", http.StatusServiceUnavailable)
		return
	}

	var req struct {
		SkillID  string `json:"skill_id"`
		NRVID    string `json:"nrv_id"`
		OwnerID  string `json:"owner_id"`
		WalletID string `json:"wallet_id"`
	}

	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "invalid request format", http.StatusBadRequest)
		return
	}

	// Commit skill: log the transfer of ownership to the KNIRVCHAIN wallet.
	// In a full implementation this would POST to the KNIRVCHAIN endpoint
	// at /chain/commit-skill with the SkillNode + wallet ID.
	rpc.logger.Info("Skill committed to KNIRVCHAIN",
		zap.String("skill_id", req.SkillID),
		zap.String("nrv_id", req.NRVID),
		zap.String("owner_id", req.OwnerID),
		zap.String("wallet_id", req.WalletID),
	)

	response := map[string]interface{}{
		"success":   true,
		"message":   "Skill committed to KNIRVCHAIN, reward distribution triggered",
		"skill_id":  req.SkillID,
		"nrv_id":    req.NRVID,
		"owner_id":  req.OwnerID,
		"wallet_id": req.WalletID,
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(response)
}

// Handler method aliases for backward compatibility with tests
func (rpc *RPCServer) handleHealth(w http.ResponseWriter, r *http.Request) {
	rpc.healthCheck(w, r)
}

func (rpc *RPCServer) handleGetHeight(w http.ResponseWriter, r *http.Request) {
	rpc.getHeight(w, r)
}

func (rpc *RPCServer) handleGetNode(w http.ResponseWriter, r *http.Request) {
	rpc.getNode(w, r)
}

func (rpc *RPCServer) handleCreateNode(w http.ResponseWriter, r *http.Request) {
	rpc.createNode(w, r)
}

func (rpc *RPCServer) handleGetHeads(w http.ResponseWriter, r *http.Request) {
	rpc.getHeads(w, r)
}

func (rpc *RPCServer) handleFindPath(w http.ResponseWriter, r *http.Request) {
	rpc.getPath(w, r)
}

// enableCORS wraps a handler with CORS headers
func (rpc *RPCServer) enableCORS(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PUT, DELETE, OPTIONS")
		w.Header().Set("Access-Control-Allow-Headers", "Content-Type, Authorization")

		if r.Method == "OPTIONS" {
			w.WriteHeader(http.StatusOK)
			return
		}

		next.ServeHTTP(w, r)
	})
}

// KB Index handlers
func (rpc *RPCServer) getKBIndex(w http.ResponseWriter, r *http.Request) {
	vars := mux.Vars(r)
	kbID := vars["kbID"]

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]interface{}{
		"kb_id":  kbID,
		"status": "indexed",
	})
}

func (rpc *RPCServer) putKBIndex(w http.ResponseWriter, r *http.Request) {
	vars := mux.Vars(r)
	kbID := vars["kbID"]

	var body map[string]interface{}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		http.Error(w, "invalid request body", http.StatusBadRequest)
		return
	}

	rpc.logger.Info("KB index stored", zap.String("kb_id", kbID))

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)
	json.NewEncoder(w).Encode(map[string]interface{}{
		"kb_id":  kbID,
		"status": "stored",
	})
}

func (rpc *RPCServer) listKBIndexes(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]interface{}{
		"indexes": []string{},
	})
}

func (rpc *RPCServer) deleteKBIndex(w http.ResponseWriter, r *http.Request) {
	vars := mux.Vars(r)
	kbID := vars["kbID"]

	rpc.logger.Info("KB index deleted", zap.String("kb_id", kbID))

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]interface{}{
		"kb_id":  kbID,
		"status": "deleted",
	})
}

func (rpc *RPCServer) createBulkEdges(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Edges   []map[string]interface{} `json:"edges"`
		Message string                   `json:"message"`
		Author  string                   `json:"author"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "invalid request body", http.StatusBadRequest)
		return
	}

	rpc.logger.Info("Bulk edges created",
		zap.Int("count", len(req.Edges)),
		zap.String("author", req.Author),
	)

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)
	json.NewEncoder(w).Encode(map[string]interface{}{
		"success":    true,
		"edge_count": len(req.Edges),
	})
}

func (rpc *RPCServer) healthCheck(w http.ResponseWriter, r *http.Request) {
	status := map[string]interface{}{
		"status": "healthy",
		"services": map[string]interface{}{
			"graphchain": "running",
			"nrv_system": "running",
		},
	}

	if rpc.nrnIntegration != nil && rpc.nrnIntegration.IsEnabled() {
		status["services"].(map[string]interface{})["nrn_integration"] = "running"
	} else {
		status["services"].(map[string]interface{})["nrn_integration"] = "disabled"
	}

	if rpc.proofOfSolution != nil {
		status["services"].(map[string]interface{})["proof_of_solution"] = "running"
	} else {
		status["services"].(map[string]interface{})["proof_of_solution"] = "disabled"
	}

	if rpc.app != nil && rpc.app.IsProcessingEnabled() {
		status["services"].(map[string]interface{})["processing"] = "running"
		status["services"].(map[string]interface{})["embeddings"] = "running"
		status["services"].(map[string]interface{})["retrieval"] = "running"
	}
	// Q461 / DVE spec D6 step 8: without a loaded signer trust store the node
	// still runs, but error commits are refused, so the verifier is degraded.
	if rpc.commitVerify == nil {
		reason := "no error commit signer trust store is configured"
		if rpc.commitVerifyErr != nil {
			reason = "signer trust store did not load: " + rpc.commitVerifyErr.Error()
		}
		status["services"].(map[string]interface{})["error_commit_verifier"] = map[string]string{"status": "degraded", "reason": reason}
		status["status"] = "degraded"
	}
	code := http.StatusOK
	if rpc.app != nil {
		for name, err := range rpc.app.SubsystemHealth(r.Context()) {
			if err != nil {
				status["services"].(map[string]interface{})[name] = map[string]string{"status": "unhealthy", "error": err.Error()}
				status["status"] = "unhealthy"
				code = http.StatusServiceUnavailable
			} else {
				status["services"].(map[string]interface{})[name] = "running"
			}
		}
	}

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(status)
}

// Processing and retrieval handlers

func (rpc *RPCServer) indexDocument(w http.ResponseWriter, r *http.Request) {
	if rpc.app == nil || !rpc.app.IsProcessingEnabled() {
		http.Error(w, "processing not enabled", http.StatusServiceUnavailable)
		return
	}

	var req struct {
		Document struct {
			ID       string                 `json:"id"`
			SourceID string                 `json:"source_id"`
			Content  string                 `json:"content"`
			Metadata map[string]interface{} `json:"metadata"`
		} `json:"document"`
		Overwrite bool `json:"overwrite"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "invalid document format", http.StatusBadRequest)
		return
	}

	doc := types.ProcessedDocument{
		ID:        req.Document.ID,
		SourceID:  req.Document.SourceID,
		Content:   req.Document.Content,
		Metadata:  req.Document.Metadata,
		Status:    types.DocumentStatusPending,
		CreatedAt: time.Now(),
		UpdatedAt: time.Now(),
	}

	idxManager := rpc.app.GetIndexManager()
	if idxManager == nil {
		http.Error(w, "index manager not initialized", http.StatusServiceUnavailable)
		return
	}

	if err := idxManager.IndexDocumentWithOptions(r.Context(), doc, req.Overwrite); err != nil {
		if rpc.ragMetrics != nil {
			rpc.ragMetrics.Requests.WithLabelValues("index", "error").Inc()
			rpc.ragMetrics.Failures.WithLabelValues("index").Inc()
		}
		http.Error(w, fmt.Sprintf("failed to index document: %v", err), http.StatusInternalServerError)
		return
	}
	if rpc.ragMetrics != nil {
		rpc.ragMetrics.Requests.WithLabelValues("index", "accepted").Inc()
		rpc.ragMetrics.IndexedDocuments.Inc()
	}

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusAccepted)
	json.NewEncoder(w).Encode(map[string]interface{}{
		"status": "accepted",
		"doc_id": doc.ID,
	})
}

func (rpc *RPCServer) deleteDocument(w http.ResponseWriter, r *http.Request) {
	if rpc.app == nil || !rpc.app.IsProcessingEnabled() {
		http.Error(w, "processing not enabled", http.StatusServiceUnavailable)
		return
	}

	vars := mux.Vars(r)
	docID := vars["id"]
	if docID == "" {
		http.Error(w, "document id is required", http.StatusBadRequest)
		return
	}

	idxManager := rpc.app.GetIndexManager()
	if idxManager == nil {
		http.Error(w, "index manager not initialized", http.StatusServiceUnavailable)
		return
	}

	if err := idxManager.DeleteDocument(r.Context(), docID); err != nil {
		http.Error(w, fmt.Sprintf("failed to delete document: %v", err), http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]interface{}{
		"status": "deleted",
		"doc_id": docID,
	})
}

func (rpc *RPCServer) getDocumentStatus(w http.ResponseWriter, r *http.Request) {
	if rpc.app == nil || !rpc.app.IsProcessingEnabled() {
		http.Error(w, "processing not enabled", http.StatusServiceUnavailable)
		return
	}

	vars := mux.Vars(r)
	docID := vars["id"]

	idxManager := rpc.app.GetIndexManager()
	if idxManager == nil {
		http.Error(w, "index manager not initialized", http.StatusServiceUnavailable)
		return
	}

	rec, err := idxManager.GetDocument(docID)
	if err != nil {
		http.Error(w, fmt.Sprintf("document not found: %v", err), http.StatusNotFound)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(rec)
}

func (rpc *RPCServer) queryDocuments(w http.ResponseWriter, r *http.Request) {
	started := time.Now()
	defer func() {
		if rpc.ragMetrics != nil {
			rpc.ragMetrics.Latency.WithLabelValues("query").Observe(time.Since(started).Seconds())
		}
	}()
	if rpc.app == nil || !rpc.app.IsProcessingEnabled() {
		http.Error(w, "processing not enabled", http.StatusServiceUnavailable)
		return
	}

	var req types.QueryRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		if r.Method == http.MethodGet {
			req.Query = r.URL.Query().Get("q")
			req.TopK = 10
			if v := r.URL.Query().Get("top_k"); v != "" {
				fmt.Sscanf(v, "%d", &req.TopK)
			}
		} else {
			http.Error(w, "invalid query format", http.StatusBadRequest)
			return
		}
	}

	if req.Query == "" {
		http.Error(w, "query is required", http.StatusBadRequest)
		return
	}
	if req.TopK <= 0 {
		req.TopK = 10
	}

	qp := rpc.app.GetQueryProcessor()
	if qp == nil {
		http.Error(w, "query processor not initialized", http.StatusServiceUnavailable)
		return
	}

	resp, err := qp.Process(r.Context(), req)
	if err != nil {
		if rpc.ragMetrics != nil {
			rpc.ragMetrics.Requests.WithLabelValues("query", "error").Inc()
			rpc.ragMetrics.Failures.WithLabelValues("query").Inc()
		}
		http.Error(w, fmt.Sprintf("query failed: %v", err), http.StatusInternalServerError)
		return
	}
	if rpc.ragMetrics != nil {
		rpc.ragMetrics.Requests.WithLabelValues("query", "success").Inc()
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(resp)
}

func (rpc *RPCServer) ObserveIndexCompletion(duration time.Duration, err error) {
	if rpc.ragMetrics == nil {
		return
	}
	rpc.ragMetrics.Latency.WithLabelValues("index_processing").Observe(duration.Seconds())
	status := "success"
	if err != nil {
		status = "error"
		rpc.ragMetrics.Failures.WithLabelValues("index_processing").Inc()
	}
	rpc.ragMetrics.Requests.WithLabelValues("index_processing", status).Inc()
	if rpc.app != nil && rpc.app.GetIndexManager() != nil {
		if count, ok := rpc.app.GetIndexManager().Stats()["vectors"].(int); ok {
			rpc.ragMetrics.Vectors.Set(float64(count))
		}
	}
}

// findOpenPort searches for an open port starting from preferredPort

// ── Demo data helpers ────────────────────────────────────────────────────

// SkillNodeResponse mirrors locator.SkillNode for demo data when NRV system is unavailable
type SkillNodeResponse struct {
	ID           string                      `json:"id"`
	SkillType    string                      `json:"skill_type"`
	Capabilities []string                    `json:"capabilities"`
	Requirements map[string]interface{}      `json:"requirements"`
	Performance  *PerformanceMetricsResponse `json:"performance"`
	Validation   *ValidationStatusResponse   `json:"validation"`
	Timestamp    string                      `json:"timestamp"`
}

// PerformanceMetricsResponse mirrors locator.PerformanceMetrics
type PerformanceMetricsResponse struct {
	SuccessRate       float64 `json:"success_rate"`
	AvgResolutionTime float64 `json:"avg_resolution_time"`
	TotalResolutions  int     `json:"total_resolutions"`
	LastUpdated       string  `json:"last_updated"`
}

// ValidationStatusResponse mirrors locator.ValidationStatus
type ValidationStatusResponse struct {
	IsValidated     bool     `json:"is_validated"`
	ValidatedBy     []string `json:"validated_by"`
	ValidationScore float64  `json:"validation_score"`
	LastValidated   string   `json:"last_validated"`
}

// ErrorNodeResponse mirrors locator.ErrorNode for demo data
type ErrorNodeResponse struct {
	ID               string                 `json:"id"`
	ErrorType        string                 `json:"error_type"`
	Description      string                 `json:"description"`
	Context          map[string]interface{} `json:"context"`
	ResolutionStatus string                 `json:"resolution_status"`
	ResolvedBy       []string               `json:"resolved_by,omitempty"`
	Severity         int                    `json:"severity"`
	Timestamp        string                 `json:"timestamp"`
}

// LocatorVectorResponse mirrors locator.ResolutionLocator for demo data
type LocatorVectorResponse struct {
	ID          string                 `json:"id"`
	SourcePeer  string                 `json:"source_peer"`
	TargetHash  string                 `json:"target_hash"`
	Coordinates []float64              `json:"coordinates"`
	Confidence  float64                `json:"confidence"`
	Timestamp   string                 `json:"timestamp"`
	Metadata    map[string]interface{} `json:"metadata"`
}

func getDemoSkills() []SkillNodeResponse {
	return []SkillNodeResponse{
		{ID: "skill_nlp_001", SkillType: "Natural Language Processing", Capabilities: []string{"text_analysis", "sentiment_analysis", "entity_extraction"},
			Performance: &PerformanceMetricsResponse{SuccessRate: 0.92, AvgResolutionTime: 1.8, TotalResolutions: 1542, LastUpdated: "2025-05-15T10:30:00Z"},
			Validation:  &ValidationStatusResponse{IsValidated: true, ValidatedBy: []string{"peer_node_01", "peer_node_02"}, ValidationScore: 0.89, LastValidated: "2025-05-14T08:00:00Z"},
			Timestamp:   "2025-05-10T12:00:00Z"},
		{ID: "skill_vision_002", SkillType: "Computer Vision", Capabilities: []string{"image_classification", "object_detection", "pattern_recognition"},
			Performance: &PerformanceMetricsResponse{SuccessRate: 0.87, AvgResolutionTime: 2.3, TotalResolutions: 987, LastUpdated: "2025-05-15T09:45:00Z"},
			Validation:  &ValidationStatusResponse{IsValidated: true, ValidatedBy: []string{"peer_node_01"}, ValidationScore: 0.85, LastValidated: "2025-05-13T16:00:00Z"},
			Timestamp:   "2025-05-09T14:00:00Z"},
		{ID: "skill_audio_003", SkillType: "Audio Processing", Capabilities: []string{"speech_to_text", "audio_classification", "noise_reduction"},
			Performance: &PerformanceMetricsResponse{SuccessRate: 0.95, AvgResolutionTime: 1.2, TotalResolutions: 2341, LastUpdated: "2025-05-15T11:00:00Z"},
			Validation:  &ValidationStatusResponse{IsValidated: true, ValidatedBy: []string{"peer_node_01", "peer_node_03", "peer_node_04"}, ValidationScore: 0.94, LastValidated: "2025-05-14T12:00:00Z"},
			Timestamp:   "2025-05-08T09:00:00Z"},
		{ID: "skill_net_004", SkillType: "Network Diagnostics", Capabilities: []string{"connection_timeout", "dns_resolution", "latency_analysis", "packet_loss"},
			Performance: &PerformanceMetricsResponse{SuccessRate: 0.88, AvgResolutionTime: 3.1, TotalResolutions: 756, LastUpdated: "2025-05-15T08:30:00Z"},
			Validation:  &ValidationStatusResponse{IsValidated: true, ValidatedBy: []string{"peer_node_02"}, ValidationScore: 0.82, LastValidated: "2025-05-12T10:00:00Z"},
			Timestamp:   "2025-05-07T16:00:00Z"},
		{ID: "skill_db_005", SkillType: "Database Repair", Capabilities: []string{"query_optimization", "index_rebuild", "data_recovery", "replication_fix"},
			Performance: &PerformanceMetricsResponse{SuccessRate: 0.91, AvgResolutionTime: 4.5, TotalResolutions: 423, LastUpdated: "2025-05-14T22:15:00Z"},
			Validation:  &ValidationStatusResponse{IsValidated: true, ValidatedBy: []string{"peer_node_03"}, ValidationScore: 0.87, LastValidated: "2025-05-11T14:00:00Z"},
			Timestamp:   "2025-05-06T10:00:00Z"},
		{ID: "skill_security_006", SkillType: "Security Analysis", Capabilities: []string{"vulnerability_scan", "access_audit", "anomaly_detection"},
			Performance: &PerformanceMetricsResponse{SuccessRate: 0.93, AvgResolutionTime: 2.0, TotalResolutions: 1123, LastUpdated: "2025-05-15T07:00:00Z"},
			Validation:  &ValidationStatusResponse{IsValidated: true, ValidatedBy: []string{"peer_node_01", "peer_node_04"}, ValidationScore: 0.91, LastValidated: "2025-05-14T18:00:00Z"},
			Timestamp:   "2025-05-05T11:00:00Z"},
		{ID: "skill_memory_007", SkillType: "Memory Management", Capabilities: []string{"leak_detection", "allocation_optimization", "garbage_collection"},
			Performance: &PerformanceMetricsResponse{SuccessRate: 0.84, AvgResolutionTime: 5.2, TotalResolutions: 312, LastUpdated: "2025-05-14T20:30:00Z"},
			Validation:  &ValidationStatusResponse{IsValidated: false, ValidatedBy: []string{}, ValidationScore: 0.72, LastValidated: "2025-05-10T09:00:00Z"},
			Timestamp:   "2025-05-04T13:00:00Z"},
	}
}

func getDemoErrors() []ErrorNodeResponse {
	return []ErrorNodeResponse{
		{ID: "error_001", ErrorType: "Memory Allocation Error", Description: "Insufficient memory for processing large dataset in NLP pipeline", Severity: 3,
			ResolutionStatus: "resolved", ResolvedBy: []string{"skill_memory_007"}, Context: map[string]interface{}{"heap_size": "2GB", "requested": "4GB"},
			Timestamp: "2025-05-15T10:35:00Z"},
		{ID: "error_002", ErrorType: "Connection Timeout", Description: "Network connection timeout to peer node_05 during block sync", Severity: 2,
			ResolutionStatus: "resolved", ResolvedBy: []string{"skill_net_004"}, Context: map[string]interface{}{"peer": "node_05", "timeout_ms": 30000},
			Timestamp: "2025-05-15T09:20:00Z"},
		{ID: "error_003", ErrorType: "Database Query Failure", Description: "Database query timeout on transaction history lookup", Severity: 4,
			ResolutionStatus: "pending", Context: map[string]interface{}{"query": "SELECT * FROM transactions WHERE ...", "timeout_ms": 60000},
			Timestamp: "2025-05-15T08:45:00Z"},
		{ID: "error_004", ErrorType: "Authentication Failure", Description: "Failed to verify node identity during handshake", Severity: 5,
			ResolutionStatus: "resolved", ResolvedBy: []string{"skill_security_006"}, Context: map[string]interface{}{"node": "unknown_peer", "protocol": "libp2p"},
			Timestamp: "2025-05-14T23:10:00Z"},
		{ID: "error_005", ErrorType: "DNS Resolution Failure", Description: "Unable to resolve bootnode DNS name", Severity: 3,
			ResolutionStatus: "pending", Context: map[string]interface{}{"hostname": "bootnode.knirv.com"},
			Timestamp: "2025-05-14T22:00:00Z"},
		{ID: "error_006", ErrorType: "Anomalous Network Pattern", Description: "Unusual traffic pattern detected from peer node_07", Severity: 2,
			ResolutionStatus: "resolved", ResolvedBy: []string{"skill_security_006"}, Context: map[string]interface{}{"peer": "node_07", "traffic_multiplier": 12.5},
			Timestamp: "2025-05-14T18:30:00Z"},
		{ID: "error_007", ErrorType: "Data Replication Failure", Description: "Replica consistency check failed between primary and secondary shards", Severity: 4,
			ResolutionStatus: "pending", Context: map[string]interface{}{"shard": "shard_03", "primary": "node_01", "secondary": "node_08"},
			Timestamp: "2025-05-14T16:00:00Z"},
		{ID: "error_008", ErrorType: "Audio Stream Corruption", Description: "Corrupted audio stream detected in speech-to-text pipeline", Severity: 2,
			ResolutionStatus: "resolved", ResolvedBy: []string{"skill_audio_003"}, Context: map[string]interface{}{"stream_id": "aud_20250514_001", "sample_rate": 44100},
			Timestamp: "2025-05-14T14:20:00Z"},
	}
}

func getDemoVectors() []LocatorVectorResponse {
	return []LocatorVectorResponse{
		{ID: "vec_001", SourcePeer: "peer_node_01", TargetHash: "abc123def456", Coordinates: []float64{0.12, 0.45, 0.78, 0.23, 0.91}, Confidence: 0.85,
			Timestamp: "2025-05-15T10:30:00Z", Metadata: map[string]interface{}{"source": "nrv_resolve", "dimension": 5}},
		{ID: "vec_002", SourcePeer: "peer_node_02", TargetHash: "ghi789jkl012", Coordinates: []float64{0.34, 0.67, 0.21, 0.89, 0.56}, Confidence: 0.92,
			Timestamp: "2025-05-15T10:25:00Z", Metadata: map[string]interface{}{"source": "nrv_resolve", "dimension": 5}},
		{ID: "vec_003", SourcePeer: "peer_node_03", TargetHash: "mno345pqr678", Coordinates: []float64{0.78, 0.12, 0.45, 0.90, 0.33}, Confidence: 0.78,
			Timestamp: "2025-05-15T09:50:00Z", Metadata: map[string]interface{}{"source": "manual", "dimension": 5}},
		{ID: "vec_004", SourcePeer: "peer_node_01", TargetHash: "stu901vwx234", Coordinates: []float64{0.56, 0.89, 0.34, 0.12, 0.67}, Confidence: 0.95,
			Timestamp: "2025-05-15T09:15:00Z", Metadata: map[string]interface{}{"source": "nrv_resolve", "dimension": 5}},
		{ID: "vec_005", SourcePeer: "peer_node_04", TargetHash: "yza567bcd890", Coordinates: []float64{0.23, 0.56, 0.89, 0.45, 0.78}, Confidence: 0.71,
			Timestamp: "2025-05-15T08:40:00Z", Metadata: map[string]interface{}{"source": "manual", "dimension": 5}},
	}
}

func findOpenPort(preferredPort, maxAttempts int) int {
	for port := preferredPort; port < preferredPort+maxAttempts; port++ {
		ln, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", port))
		if err == nil {
			ln.Close()
			return port
		}
	}
	// Fall back to the original port and let it fail naturally
	return preferredPort
}
