package network

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"strings"
	"sync"
	"time"

	"KNIRVCHAIN/config"
)

// TunnelClientImpl manages the connection to a central relay server for NAT traversal
type TunnelClientImpl struct {
	config          *config.TunnelClientConfig
	nodeID          string
	chainID         string
	internalIP      string
	internalP2PPort uint
	nodeType        string
	authToken       string
	conn            net.Conn
	isConnected     bool
	reconnectCount  int
	mutex           sync.Mutex
	stopOnce        sync.Once
	stopChan        chan struct{}
	pingTicker      *time.Ticker
	dial            func(network, address string) (net.Conn, error)
}

const (
	tunnelTokenEnv    = "KNIRV_GATEWAY_TOKEN"
	maxReconnectDelay = 30 * time.Second
)

// IdentifyMessage is sent to the tunnel server to identify this node
type IdentifyMessage struct {
	Action          string `json:"action"`
	PeerID          string `json:"devId"`
	ChainID         string `json:"chainId"`
	InternalIP      string `json:"internalIp"`
	InternalP2PPort uint   `json:"internalP2pPort"`
	Type            string `json:"type"`
	Token           string `json:"token,omitempty"`
}

// PingMessage is sent periodically to keep the connection alive
type PingMessage struct {
	Action string `json:"action"`
}

// ServerMessage represents messages received from the tunnel server
type ServerMessage struct {
	Status  string `json:"status,omitempty"`
	Message string `json:"message,omitempty"`
	Action  string `json:"action,omitempty"`
}

// NewTunnelClient creates a new tunnel client
func NewTunnelClient(cfg *config.TunnelClientConfig, nodeID, chainID, internalIP string, internalP2PPort uint, nodeType string) *TunnelClientImpl {
	return &TunnelClientImpl{
		config:          cfg,
		nodeID:          nodeID,
		chainID:         chainID,
		internalIP:      internalIP,
		internalP2PPort: internalP2PPort,
		nodeType:        nodeType,
		isConnected:     false,
		reconnectCount:  0,
		stopChan:        make(chan struct{}),
		dial:            net.Dial,
	}
}

// Connect establishes a connection to the tunnel server
func (c *TunnelClientImpl) Connect() error {
	c.mutex.Lock()
	connected := c.isConnected
	c.mutex.Unlock()
	if connected {
		return nil
	}

	token, err := c.controlToken()
	if err != nil {
		return err
	}

	var serverAddr string
	if strings.Contains(c.config.ServerAddress, ":") {
		serverAddr = fmt.Sprintf("[%s]:%d", c.config.ServerAddress, c.config.ControlPort)
	} else {
		serverAddr = fmt.Sprintf("%s:%d", c.config.ServerAddress, c.config.ControlPort)
	}
	log.Printf("Connecting to tunnel server at %s...", serverAddr)

	dial := c.dial
	if dial == nil {
		dial = net.Dial
	}
	conn, err := dial("tcp", serverAddr)
	if err != nil {
		c.scheduleReconnect()
		return fmt.Errorf("failed to connect to tunnel server: %w", err)
	}

	c.mutex.Lock()
	c.conn = conn
	c.authToken = token
	c.mutex.Unlock()

	identifyMsg := IdentifyMessage{
		Action:          "IDENTIFY",
		PeerID:          c.nodeID,
		ChainID:         c.chainID,
		InternalIP:      c.internalIP,
		InternalP2PPort: c.internalP2PPort,
		Type:            c.nodeType,
		Token:           token,
	}

	identifyBytes, err := json.Marshal(identifyMsg)
	if err != nil {
		c.closeConn()
		c.scheduleReconnect()
		return fmt.Errorf("failed to marshal identify message: %w", err)
	}

	if _, err = conn.Write(append(identifyBytes, '\n')); err != nil {
		c.closeConn()
		c.scheduleReconnect()
		return fmt.Errorf("failed to send identify message: %w", err)
	}

	reader := bufio.NewReader(conn)
	line, err := reader.ReadString('\n')
	if err != nil {
		c.closeConn()
		c.scheduleReconnect()
		return fmt.Errorf("failed to read tunnel identification response: %w", err)
	}

	var serverMsg ServerMessage
	if err := json.Unmarshal([]byte(strings.TrimSpace(line)), &serverMsg); err != nil {
		c.closeConn()
		c.scheduleReconnect()
		return fmt.Errorf("failed to parse tunnel identification response: %w", err)
	}

	switch serverMsg.Action {
	case "SUCCESS":
		c.mutex.Lock()
		c.isConnected = true
		c.reconnectCount = 0
		c.mutex.Unlock()
		log.Printf("Connected to tunnel server and identified")
		c.startPingTicker()
		go c.readResponses(reader)
		return nil
	case "ERROR":
		safeMessage := redactTunnelToken(serverMsg.Message, token)
		log.Printf("Tunnel server rejected IDENTIFY: %s", safeMessage)
		c.closeConn()
		c.scheduleReconnect()
		return fmt.Errorf("tunnel server rejected IDENTIFY: %s", safeMessage)
	default:
		log.Printf("Unexpected tunnel identification response action %q", serverMsg.Action)
		c.closeConn()
		c.scheduleReconnect()
		return fmt.Errorf("unexpected tunnel identification response action %q", serverMsg.Action)
	}
}

func (c *TunnelClientImpl) controlToken() (string, error) {
	token := strings.TrimSpace(c.config.AuthToken)
	if token == "" {
		token = strings.TrimSpace(os.Getenv(tunnelTokenEnv))
	}
	if token == "" {
		return "", fmt.Errorf("tunnel control token is empty: set %s or TunnelClientConfig.AuthToken", tunnelTokenEnv)
	}
	if strings.HasPrefix(strings.ToLower(token), "bearer ") {
		token = strings.TrimSpace(token[len("Bearer "):])
	}
	if token == "" {
		return "", fmt.Errorf("tunnel control token is empty: set %s or TunnelClientConfig.AuthToken", tunnelTokenEnv)
	}
	return "Bearer " + token, nil
}

func redactTunnelToken(message, token string) string {
	if token == "" {
		return message
	}
	redacted := strings.ReplaceAll(message, token, "[redacted]")
	raw := strings.TrimPrefix(token, "Bearer ")
	if raw != "" && raw != token {
		redacted = strings.ReplaceAll(redacted, raw, "[redacted]")
	}
	return redacted
}

// readResponses reads and processes messages from the tunnel server
func (c *TunnelClientImpl) readResponses(reader *bufio.Reader) {
	for {
		line, err := reader.ReadString('\n')
		if err != nil {
			if err != io.EOF {
				log.Printf("Error reading from tunnel server: %v", err)
			}
			break
		}

		var serverMsg ServerMessage
		if err := json.Unmarshal([]byte(strings.TrimSpace(line)), &serverMsg); err != nil {
			log.Printf("Error parsing server message: %v", err)
			continue
		}

		c.mutex.Lock()
		token := c.authToken
		c.mutex.Unlock()
		safeMessage := redactTunnelToken(serverMsg.Message, token)

		if serverMsg.Action == "ERROR" {
			log.Printf("Tunnel server ERROR: %s", safeMessage)
			c.closeConn()
			c.scheduleReconnect()
			return
		}

		if serverMsg.Action == "PONG" {
			log.Printf("Received PONG from tunnel server")
			continue
		}

		log.Printf("Received from tunnel server: action=%s message=%s", serverMsg.Action, safeMessage)
	}

	c.mutex.Lock()
	c.isConnected = false
	c.mutex.Unlock()
	c.scheduleReconnect()
}

func (c *TunnelClientImpl) closeConn() {
	c.mutex.Lock()
	defer c.mutex.Unlock()
	if c.conn != nil {
		c.conn.Close()
		c.conn = nil
	}
	c.isConnected = false
}

// attemptReconnect tries to reconnect to the tunnel server
func (c *TunnelClientImpl) scheduleReconnect() {
	c.mutex.Lock()
	if c.pingTicker != nil {
		c.pingTicker.Stop()
		c.pingTicker = nil
	}
	select {
	case <-c.stopChan:
		c.mutex.Unlock()
		return
	default:
	}
	c.reconnectCount++
	delay := nextReconnectDelay(c.reconnectCount, c.config.ReconnectDelay)
	c.mutex.Unlock()

	log.Printf("Connection to tunnel server lost. Attempting reconnect %d in %v...",
		c.reconnectCount, delay)

	time.AfterFunc(delay, func() {
		select {
		case <-c.stopChan:
			return
		default:
		}
		if err := c.Connect(); err != nil {
			log.Printf("Failed to reconnect to tunnel server: %v", err)
		}
	})
}

func nextReconnectDelay(reconnectCount int, baseSeconds uint) time.Duration {
	base := time.Duration(baseSeconds) * time.Second
	if base <= 0 {
		base = time.Second
	}
	delay := base
	for i := 1; i < reconnectCount; i++ {
		delay *= 2
		if delay >= maxReconnectDelay {
			return maxReconnectDelay
		}
	}
	if delay > maxReconnectDelay {
		return maxReconnectDelay
	}
	return delay
}

// startPingTicker starts a ticker to send periodic pings
func (c *TunnelClientImpl) startPingTicker() {
	c.mutex.Lock()
	defer c.mutex.Unlock()

	if c.pingTicker != nil {
		c.pingTicker.Stop()
	}

	pingInterval := time.Duration(c.config.PingInterval) * time.Second
	ticker := time.NewTicker(pingInterval)
	c.pingTicker = ticker

	go func() {
		for {
			select {
			case <-ticker.C:
				c.sendPing()
			case <-c.stopChan:
				return
			}
		}
	}()
}

// sendPing sends a ping message to keep the connection alive
func (c *TunnelClientImpl) sendPing() {
	c.mutex.Lock()
	defer c.mutex.Unlock()

	if !c.isConnected || c.conn == nil {
		return
	}

	pingMsg := PingMessage{
		Action: "PING",
	}

	pingBytes, err := json.Marshal(pingMsg)
	if err != nil {
		log.Printf("Failed to marshal ping message: %v", err)
		return
	}

	_, err = c.conn.Write(append(pingBytes, '\n'))
	if err != nil {
		log.Printf("Failed to send ping: %v", err)
		// Connection might be broken, close it to trigger reconnect
		c.conn.Close()
		c.isConnected = false
		return
	}

	log.Printf("Sent PING to tunnel server")
}

// Disconnect closes the connection to the tunnel server
func (c *TunnelClientImpl) Disconnect() {
	c.mutex.Lock()
	defer c.mutex.Unlock()

	// Signal to stop reconnect attempts and ping ticker
	c.stopOnce.Do(func() { close(c.stopChan) })

	if c.pingTicker != nil {
		c.pingTicker.Stop()
		c.pingTicker = nil
	}

	if c.conn != nil {
		c.conn.Close()
		c.conn = nil
	}

	c.isConnected = false
	log.Printf("Disconnected from tunnel server")
}

// IsConnected returns whether the client is currently connected
func (c *TunnelClientImpl) IsConnected() bool {
	c.mutex.Lock()
	defer c.mutex.Unlock()
	return c.isConnected
}
