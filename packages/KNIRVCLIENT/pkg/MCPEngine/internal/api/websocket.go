package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"sync"

	"github.com/gorilla/mux"
	"github.com/gorilla/websocket"
)

var upgrader = websocket.Upgrader{
	// Same-origin only (E3). A request with no Origin is a non-browser client and
	// still needs the bearer token.
	CheckOrigin: sameOrigin,
}

type WSMessage struct {
	Type    string          `json:"type"`
	Payload json.RawMessage `json:"payload,omitempty"`
}

type WSClient struct {
	conn *websocket.Conn
	hub  *WebSocketHub
	done chan struct{}
	mu   sync.Mutex
}

type WebSocketHub struct {
	clients    map[string]*WSClient
	register   chan *WSClient
	unregister chan *WSClient
	broadcast  chan []byte
	mu         sync.RWMutex
}

func NewWebSocketHub() *WebSocketHub {
	return &WebSocketHub{
		clients:    make(map[string]*WSClient),
		register:   make(chan *WSClient),
		unregister: make(chan *WSClient),
		broadcast:  make(chan []byte, 256),
	}
}

func (h *WebSocketHub) Run() {
	for {
		select {
		case client := <-h.register:
			h.mu.Lock()
			h.clients[client.conn.RemoteAddr().String()] = client
			h.mu.Unlock()

		case client := <-h.unregister:
			h.mu.Lock()
			if _, ok := h.clients[client.conn.RemoteAddr().String()]; ok {
				delete(h.clients, client.conn.RemoteAddr().String())
				close(client.done)
			}
			h.mu.Unlock()

		case message := <-h.broadcast:
			h.mu.RLock()
			for _, client := range h.clients {
				client.mu.Lock()
				if err := client.conn.WriteMessage(websocket.TextMessage, message); err != nil {
					client.conn.Close()
					go func(c *WSClient) { h.unregister <- c }(client)
				}
				client.mu.Unlock()
			}
			h.mu.RUnlock()
		}
	}
}

func (h *WebSocketHub) SendTo(clientID string, msg []byte) error {
	h.mu.RLock()
	client, ok := h.clients[clientID]
	h.mu.RUnlock()

	if !ok {
		return fmt.Errorf("client not found: %s", clientID)
	}

	client.mu.Lock()
	defer client.mu.Unlock()
	return client.conn.WriteMessage(websocket.TextMessage, msg)
}

func (h *WebSocketHub) Broadcast(msg []byte) {
	h.broadcast <- msg
}

func (h *WebSocketHub) HandleWebSocket(w http.ResponseWriter, r *http.Request) {
	conn, err := upgrader.Upgrade(w, r, nil)
	if err != nil {
		http.Error(w, "WebSocket upgrade failed", http.StatusBadRequest)
		return
	}

	client := &WSClient{
		conn: conn,
		hub:  h,
		done: make(chan struct{}),
	}

	h.register <- client

	defer func() {
		h.unregister <- client
	}()

	go func() {
		// Exit through the hub: Run is the only place that closes client.done,
		// so the channel is closed exactly once (a second close panicked the server).
		defer func() { h.unregister <- client }()
		for {
			_, message, err := conn.ReadMessage()
			if err != nil {
				return
			}

			var msg WSMessage
			if err := json.Unmarshal(message, &msg); err != nil {
				continue
			}

			switch msg.Type {
			case "ping":
				client.mu.Lock()
				client.conn.WriteMessage(websocket.TextMessage, []byte(`{"type":"pong"}`))
				client.mu.Unlock()
			}
		}
	}()

	<-client.done
}

func (h *WebSocketHub) RegisterHandlers(router *mux.Router) {
	router.HandleFunc("/ws", h.HandleWebSocket)
}
