package dataengine

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"sync"
	"time"

	"github.com/gorilla/websocket"

	"KNIRVCHAIN/internal/safego"
)

// WebSocketServer handles WebSocket connections for real-time updates
type WebSocketServer struct {
	clients      map[*websocket.Conn]bool
	clientsMutex sync.RWMutex
	broadcast    chan interface{}
	upgrader     websocket.Upgrader
	server       *http.Server
	dataEngine   *DataEngine
	config       WebSocketConfig
	isRunning    bool
	ctx          context.Context
	cancel       context.CancelFunc
	// writeLocks holds one write mutex per connection (*websocket.Conn ->
	// *sync.Mutex). gorilla/websocket allows one concurrent writer, and a
	// connection is written by its handler (initial data, replies) and by the
	// broadcast loop, so every write goes through writeJSON.
	writeLocks sync.Map
}

// WebSocketConfig contains configuration for the WebSocket server
type WebSocketConfig struct {
	Port            int
	ReadBufferSize  int
	WriteBufferSize int
	CheckOrigin     bool
}

// NewWebSocketServer creates a new WebSocket server
func NewWebSocketServer(config WebSocketConfig, dataEngine *DataEngine) *WebSocketServer {
	if config.Port == 0 {
		config.Port = 8080
	}

	if config.ReadBufferSize == 0 {
		config.ReadBufferSize = 1024
	}

	if config.WriteBufferSize == 0 {
		config.WriteBufferSize = 1024
	}

	ctx, cancel := context.WithCancel(context.Background())

	return &WebSocketServer{
		clients:   make(map[*websocket.Conn]bool),
		broadcast: make(chan interface{}, 100),
		upgrader: websocket.Upgrader{
			ReadBufferSize:  config.ReadBufferSize,
			WriteBufferSize: config.WriteBufferSize,
			CheckOrigin: func(r *http.Request) bool {
				return config.CheckOrigin
			},
		},
		dataEngine: dataEngine,
		config:     config,
		ctx:        ctx,
		cancel:     cancel,
	}
}

// Start starts the WebSocket server
func (s *WebSocketServer) Start() error {
	if s.isRunning {
		return fmt.Errorf("WebSocket server is already running")
	}

	// Create HTTP server
	mux := http.NewServeMux()
	mux.HandleFunc("/ws", s.handleWebSocket)
	mux.HandleFunc("/metrics", s.handleMetrics)
	mux.HandleFunc("/alerts", s.handleAlerts)
	mux.HandleFunc("/events", s.handleEvents)
	mux.HandleFunc("/health", s.handleHealth)

	s.server = &http.Server{
		Addr:    fmt.Sprintf(":%d", s.config.Port),
		Handler: mux,
	}

	// Start HTTP server in a supervised goroutine. ListenAndServe returns on its
	// own when the bind fails or Shutdown is called, and a restart after a panic
	// is refused by the server (already closed), so this is restart-safe.
	safego.SuperviseGo("dataengine.listener", func() {
		err := s.server.ListenAndServe()
		if err != nil && err != http.ErrServerClosed {
			fmt.Printf("WebSocket server error: %s\n", err.Error())
		}
	}, safego.SuperviseOpts{Ctx: s.ctx})

	// Start broadcast handler. It is a select loop over ctx and the broadcast
	// channel with no per-run state, so it is restart-safe.
	safego.SuperviseGo("dataengine.handleBroadcasts", s.handleBroadcasts, safego.SuperviseOpts{Ctx: s.ctx})

	// Subscribe to data engine events
	if s.dataEngine != nil {
		// Handle alerts. The channel is a fixed field of the data engine, so a
		// restarted loop reads the same channel.
		safego.SuperviseGo("dataengine.alerts", func() {
			alertChan := s.dataEngine.GetAlertChannel()
			for {
				select {
				case <-s.ctx.Done():
					return
				case alert := <-alertChan:
					// Select on ctx so a stopped broadcast loop cannot block this send forever.
					select {
					case s.broadcast <- map[string]interface{}{
						"type":  "alert",
						"alert": alert,
					}:
					case <-s.ctx.Done():
						return
					}
				}
			}
		}, safego.SuperviseOpts{Ctx: s.ctx})

		// Handle metrics (same restart-safety as alerts).
		safego.SuperviseGo("dataengine.metrics", func() {
			metricsChan := s.dataEngine.GetMetricsChannel()
			for {
				select {
				case <-s.ctx.Done():
					return
				case metrics := <-metricsChan:
					// Select on ctx so a stopped broadcast loop cannot block this send forever.
					select {
					case s.broadcast <- map[string]interface{}{
						"type":    "metrics",
						"metrics": metrics,
					}:
					case <-s.ctx.Done():
						return
					}
				}
			}
		}, safego.SuperviseOpts{Ctx: s.ctx})
	}

	s.isRunning = true
	return nil
}

// Stop stops the WebSocket server
func (s *WebSocketServer) Stop() error {
	if !s.isRunning {
		return nil
	}

	// Cancel context
	s.cancel()

	// Close all client connections. The unlock is deferred so a panicking
	// Close cannot leave clientsMutex held.
	func() {
		s.clientsMutex.Lock()
		defer s.clientsMutex.Unlock()
		for client := range s.clients {
			client.Close()
			s.writeLocks.Delete(client)
		}
		s.clients = make(map[*websocket.Conn]bool)
	}()

	// Shutdown HTTP server
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	err := s.server.Shutdown(ctx)
	if err != nil {
		return fmt.Errorf("failed to shutdown WebSocket server: %w", err)
	}

	s.isRunning = false
	return nil
}

// handleWebSocket handles WebSocket connections
func (s *WebSocketServer) handleWebSocket(w http.ResponseWriter, r *http.Request) {
	// Upgrade HTTP connection to WebSocket
	conn, err := s.upgrader.Upgrade(w, r, nil)
	if err != nil {
		fmt.Printf("Failed to upgrade connection: %s\n", err.Error())
		return
	}

	// Register client
	s.clientsMutex.Lock()
	s.clients[conn] = true
	s.clientsMutex.Unlock()

	// Send initial data
	if s.dataEngine != nil {
		// Send metrics
		metrics := s.dataEngine.GetMetrics()
		if metrics != nil {
			err := s.writeJSON(conn, map[string]interface{}{
				"type":    "metrics",
				"metrics": metrics,
			})
			if err != nil {
				fmt.Printf("Failed to send initial metrics: %s\n", err.Error())
			}
		}

		// Send alerts
		alerts := s.dataEngine.GetActiveAlerts()
		if len(alerts) > 0 {
			err := s.writeJSON(conn, map[string]interface{}{
				"type":   "alerts",
				"alerts": alerts,
			})
			if err != nil {
				fmt.Printf("Failed to send initial alerts: %s\n", err.Error())
			}
		}
	}

	// Handle client messages
	safego.Go("dataengine.handleClient", func() { s.handleClient(conn) })
}

// handleClient handles messages from a WebSocket client
func (s *WebSocketServer) handleClient(conn *websocket.Conn) {
	defer func() {
		// Unregister client on disconnect
		s.clientsMutex.Lock()
		delete(s.clients, conn)
		s.clientsMutex.Unlock()
		s.writeLocks.Delete(conn)
		conn.Close()
	}()

	for {
		// Read message
		_, message, err := conn.ReadMessage()
		if err != nil {
			if websocket.IsUnexpectedCloseError(err, websocket.CloseGoingAway, websocket.CloseAbnormalClosure) {
				fmt.Printf("WebSocket error: %s\n", err.Error())
			}
			break
		}

		// Parse message
		var data map[string]interface{}
		err = json.Unmarshal(message, &data)
		if err != nil {
			fmt.Printf("Failed to parse message: %s\n", err.Error())
			continue
		}

		// Handle message
		s.handleClientMessage(conn, data)
	}
}

// handleClientMessage handles a message from a WebSocket client
func (s *WebSocketServer) handleClientMessage(conn *websocket.Conn, data map[string]interface{}) {
	// Check message type
	msgType, ok := data["type"].(string)
	if !ok {
		fmt.Printf("Invalid message type\n")
		return
	}

	switch msgType {
	case "ping":
		// Respond with pong
		err := s.writeJSON(conn, map[string]interface{}{
			"type": "pong",
			"time": time.Now().Format(time.RFC3339),
		})
		if err != nil {
			fmt.Printf("Failed to send pong: %s\n", err.Error())
		}

	case "subscribe":
		// Handle subscription
		topic, ok := data["topic"].(string)
		if !ok {
			fmt.Printf("Invalid subscription topic\n")
			return
		}

		// Acknowledge subscription
		err := s.writeJSON(conn, map[string]interface{}{
			"type":   "subscribed",
			"topic":  topic,
			"status": "success",
		})
		if err != nil {
			fmt.Printf("Failed to acknowledge subscription: %s\n", err.Error())
		}

	case "resolve_alert":
		// Handle alert resolution
		if s.dataEngine == nil {
			return
		}

		alertID, ok := data["alert_id"].(string)
		if !ok {
			fmt.Printf("Invalid alert ID\n")
			return
		}

		// Resolve alert
		resolved := s.dataEngine.ResolveAlert(alertID)

		// Send response
		err := s.writeJSON(conn, map[string]interface{}{
			"type":     "alert_resolved",
			"alert_id": alertID,
			"success":  resolved,
		})
		if err != nil {
			fmt.Printf("Failed to send alert resolution response: %s\n", err.Error())
		}
	}
}

// handleBroadcasts handles broadcasting messages to all clients
func (s *WebSocketServer) handleBroadcasts() {
	for {
		select {
		case <-s.ctx.Done():
			return
		case message := <-s.broadcast:
			failed := s.writeToClients(message)
			if len(failed) > 0 {
				s.clientsMutex.Lock()
				for _, client := range failed {
					delete(s.clients, client)
					s.writeLocks.Delete(client)
				}
				s.clientsMutex.Unlock()
			}
		}
	}
}

// writeToClients sends message to every registered client and returns the clients
// whose write failed (already closed). The read lock is released by a deferred
// call, so a panic while writing, recovered by safego one level up, cannot leave
// clientsMutex read-locked and hang every later writer.
func (s *WebSocketServer) writeToClients(message interface{}) []*websocket.Conn {
	s.clientsMutex.RLock()
	defer s.clientsMutex.RUnlock()

	var failed []*websocket.Conn
	for client := range s.clients {
		if err := s.writeJSON(client, message); err != nil {
			fmt.Printf("Failed to broadcast message: %s\n", err.Error())
			client.Close()
			failed = append(failed, client)
		}
	}
	return failed
}

// writeJSON writes v to conn under conn's write lock, so the handler and the
// broadcast loop never write the same connection at the same time (one writer
// per connection; gorilla panics on concurrent writes). The unlock is deferred,
// so a panicking write cannot leave the lock held.
func (s *WebSocketServer) writeJSON(conn *websocket.Conn, v interface{}) error {
	mu := s.connWriteLock(conn)
	mu.Lock()
	defer mu.Unlock()
	return conn.WriteJSON(v)
}

// connWriteLock returns conn's write mutex, creating it on first use. It is
// dropped when the connection is unregistered.
func (s *WebSocketServer) connWriteLock(conn *websocket.Conn) *sync.Mutex {
	mu, _ := s.writeLocks.LoadOrStore(conn, &sync.Mutex{})
	return mu.(*sync.Mutex)
}

// handleMetrics handles HTTP requests for metrics
func (s *WebSocketServer) handleMetrics(w http.ResponseWriter, r *http.Request) {
	if s.dataEngine == nil {
		http.Error(w, "Data engine not available", http.StatusServiceUnavailable)
		return
	}

	// Get metrics
	metrics := s.dataEngine.GetMetrics()
	if metrics == nil {
		http.Error(w, "No metrics available", http.StatusNotFound)
		return
	}

	// Set content type
	w.Header().Set("Content-Type", "application/json")

	// Write response
	err := json.NewEncoder(w).Encode(metrics)
	if err != nil {
		http.Error(w, fmt.Sprintf("Failed to encode metrics: %s", err.Error()), http.StatusInternalServerError)
	}
}

// handleAlerts handles HTTP requests for alerts
func (s *WebSocketServer) handleAlerts(w http.ResponseWriter, r *http.Request) {
	if s.dataEngine == nil {
		http.Error(w, "Data engine not available", http.StatusServiceUnavailable)
		return
	}

	// Get alerts
	alerts := s.dataEngine.GetActiveAlerts()

	// Set content type
	w.Header().Set("Content-Type", "application/json")

	// Write response
	err := json.NewEncoder(w).Encode(alerts)
	if err != nil {
		http.Error(w, fmt.Sprintf("Failed to encode alerts: %s", err.Error()), http.StatusInternalServerError)
	}
}

// handleEvents handles HTTP requests for events
func (s *WebSocketServer) handleEvents(w http.ResponseWriter, r *http.Request) {
	if s.dataEngine == nil || s.dataEngine.chromaDB == nil || !s.dataEngine.chromaDB.IsConnected() {
		http.Error(w, "ChromaDB not available", http.StatusServiceUnavailable)
		return
	}

	// Parse query parameters
	query := r.URL.Query().Get("query")
	limitStr := r.URL.Query().Get("limit")
	eventType := r.URL.Query().Get("type")

	// Set default limit
	limit := 10
	if limitStr != "" {
		fmt.Sscanf(limitStr, "%d", &limit)
		if limit <= 0 {
			limit = 10
		}
		if limit > 100 {
			limit = 100
		}
	}

	var docs []ChromaDocument
	var err error

	// Query events
	if query != "" {
		// Search by query
		docs, err = s.dataEngine.chromaDB.QueryEvents(r.Context(), query, limit)
	} else if eventType != "" {
		// Filter by event type
		docs, err = s.dataEngine.chromaDB.GetEventsByType(r.Context(), EventType(eventType), limit)
	} else {
		// Get recent events
		docs, err = s.dataEngine.chromaDB.GetRecentEvents(r.Context(), limit)
	}

	if err != nil {
		http.Error(w, fmt.Sprintf("Failed to query events: %s", err.Error()), http.StatusInternalServerError)
		return
	}

	// Set content type
	w.Header().Set("Content-Type", "application/json")

	// Write response
	err = json.NewEncoder(w).Encode(docs)
	if err != nil {
		http.Error(w, fmt.Sprintf("Failed to encode events: %s", err.Error()), http.StatusInternalServerError)
	}
}

// handleHealth handles HTTP requests for health check
func (s *WebSocketServer) handleHealth(w http.ResponseWriter, r *http.Request) {
	// Create health status
	health := map[string]interface{}{
		"status":    "ok",
		"timestamp": time.Now().Format(time.RFC3339),
	}

	// Add data engine status
	if s.dataEngine != nil {
		health["data_engine"] = map[string]interface{}{
			"running": s.dataEngine.IsRunning(),
		}

		// Add Kafka status
		if s.dataEngine.producer != nil {
			health["kafka"] = map[string]interface{}{
				"connected": s.dataEngine.producer.IsConnected(),
			}
		}

		// Add ChromaDB status
		if s.dataEngine.chromaDB != nil {
			health["chromadb"] = map[string]interface{}{
				"connected": s.dataEngine.chromaDB.IsConnected(),
			}
		}
	}

	// Add WebSocket status
	health["websocket"] = map[string]interface{}{
		"running":      s.isRunning,
		"client_count": len(s.clients),
	}

	// Set content type
	w.Header().Set("Content-Type", "application/json")

	// Write response
	err := json.NewEncoder(w).Encode(health)
	if err != nil {
		http.Error(w, fmt.Sprintf("Failed to encode health status: %s", err.Error()), http.StatusInternalServerError)
	}
}

// Broadcast broadcasts a message to all clients
func (s *WebSocketServer) Broadcast(message interface{}) {
	select {
	case s.broadcast <- message:
		// Message sent successfully
	default:
		// Channel is full, log and continue
		fmt.Printf("Broadcast channel is full, dropping message\n")
	}
}

// GetClientCount returns the number of connected clients
func (s *WebSocketServer) GetClientCount() int {
	s.clientsMutex.RLock()
	defer s.clientsMutex.RUnlock()

	return len(s.clients)
}

// IsRunning returns whether the WebSocket server is running
func (s *WebSocketServer) IsRunning() bool {
	return s.isRunning
}
