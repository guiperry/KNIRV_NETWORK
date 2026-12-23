package terminal

import (
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"sync"

	"github.com/gorilla/mux"
	"github.com/gorilla/websocket"
)

// sameOrigin accepts a WebSocket upgrade only from the API's own origin (E3).
// A request with no Origin header is not a cross-site browser request; it still
// needs the bearer token, which the router checks before this handler runs.
func sameOrigin(r *http.Request) bool {
	origin := r.Header.Get("Origin")
	if origin == "" {
		return true
	}
	u, err := url.Parse(origin)
	return err == nil && u.Host != "" && strings.EqualFold(u.Host, r.Host)
}

var upgrader = websocket.Upgrader{
	CheckOrigin: sameOrigin,
}

type WebSocketHub struct {
	sessionManager *SessionManager
	connections    map[string]*websocket.Conn
	mu             sync.RWMutex
}

func NewWebSocketHub(sessionManager *SessionManager) *WebSocketHub {
	return &WebSocketHub{
		sessionManager: sessionManager,
		connections:    make(map[string]*websocket.Conn),
	}
}

func (h *WebSocketHub) HandleTerminal(w http.ResponseWriter, r *http.Request) {
	vars := mux.Vars(r)
	serverID := vars["id"]

	conn, err := upgrader.Upgrade(w, r, nil)
	if err != nil {
		http.Error(w, "WebSocket upgrade failed", http.StatusBadRequest)
		return
	}
	defer conn.Close()

	session := h.sessionManager.GetSessionByServer(serverID)
	if session == nil {
		conn.WriteJSON(TerminalMessage{
			Type:    "error",
			Message: "No active installation session for this server",
		})
		return
	}

	clientID := conn.RemoteAddr().String()
	ch := session.Subscribe(clientID)
	defer session.Unsubscribe(clientID)

	done := make(chan struct{})

	go func() {
		defer close(done)
		for {
			_, _, err := conn.ReadMessage()
			if err != nil {
				return
			}
		}
	}()

	for {
		select {
		case msg, ok := <-ch:
			if !ok {
				return
			}
			if err := conn.WriteMessage(websocket.TextMessage, msg); err != nil {
				return
			}
		case <-done:
			return
		}
	}
}

func (h *WebSocketHub) RegisterHandlers(router *mux.Router) {
	mcpRouter := router.PathPrefix("/api/v1/mcp").Subrouter()
	mcpRouter.HandleFunc("/servers/{id}/terminal", h.HandleTerminal)
}

func writeJSON(conn *websocket.Conn, v interface{}) error {
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return conn.WriteMessage(websocket.TextMessage, data)
}
