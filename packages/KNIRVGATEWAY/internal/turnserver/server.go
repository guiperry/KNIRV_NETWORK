package turnserver

import (
	"context"
	"fmt"
	"net"
	"sync"
	"time"

	"github.com/pion/turn/v2"
	"go.uber.org/zap"
)

type Server struct {
	config      *TurnServerConfig
	udpListener net.PacketConn
	tcpListener net.Listener
	turnServer  *turn.Server
	txPool      TxSubmitter
	logger      *zap.Logger
	mu          sync.RWMutex
	running     bool
	startTime   time.Time

	statsMutex   sync.RWMutex
	sessionCount int64
	activeRelays int64
}

func NewServer(config *TurnServerConfig, txPool TxSubmitter, logger *zap.Logger) (*Server, error) {
	if config.AuthSecret == "" {
		return nil, fmt.Errorf("TURN authentication secret is required")
	}
	if config.Realm == "" {
		config.Realm = "knirvgateway.local"
	}

	// PORT EXCEPTION (owner Q357): TURN UDP on all interfaces, allowed gateway-owned exception (see PORT_EXCEPTIONS.md).
	udpListener, err := net.ListenPacket("udp4", fmt.Sprintf("0.0.0.0:%d", config.UDPPort))
	if err != nil {
		return nil, fmt.Errorf("failed to listen on UDP port %d: %w", config.UDPPort, err)
	}

	// PORT EXCEPTION (owner Q357): TURN TCP on all interfaces, allowed gateway-owned exception (see PORT_EXCEPTIONS.md).
	tcpListener, err := net.Listen("tcp4", fmt.Sprintf("0.0.0.0:%d", config.TCPPort))
	if err != nil {
		udpListener.Close()
		return nil, fmt.Errorf("failed to listen on TCP port %d: %w", config.TCPPort, err)
	}

	server := &Server{
		config:      config,
		udpListener: udpListener,
		tcpListener: tcpListener,
		txPool:      txPool,
		logger:      logger,
		startTime:   time.Now(),
	}

	relayIP := net.ParseIP(config.PublicIP)
	if relayIP == nil {
		relayIP = net.ParseIP("0.0.0.0")
	}

	turnServer, err := turn.NewServer(turn.ServerConfig{
		Realm: config.Realm,
		AuthHandler: func(username, realm string, srcAddr net.Addr) ([]byte, bool) {
			return server.authHandler(username, realm, srcAddr)
		},
		PacketConnConfigs: []turn.PacketConnConfig{
			{
				PacketConn: udpListener,
				RelayAddressGenerator: &turn.RelayAddressGeneratorStatic{
					RelayAddress: relayIP,
					Address:      "0.0.0.0",
				},
			},
		},
		ListenerConfigs: []turn.ListenerConfig{
			{
				Listener: tcpListener,
				RelayAddressGenerator: &turn.RelayAddressGeneratorStatic{
					RelayAddress: relayIP,
					Address:      "0.0.0.0",
				},
			},
		},
	})

	if err != nil {
		udpListener.Close()
		tcpListener.Close()
		return nil, fmt.Errorf("failed to create TURN server: %w", err)
	}

	server.turnServer = turnServer
	return server, nil
}

func (s *Server) authHandler(username, realm string, srcAddr net.Addr) ([]byte, bool) {
	s.logger.Debug("TURN Auth request",
		zap.String("user", username),
		zap.String("realm", realm),
		zap.String("src", srcAddr.String()))

	key := turn.GenerateAuthKey(username, realm, s.config.AuthSecret)

	// Time-limited credentials minted by the gateway (owner Q373): the password
	// is derived from the shared secret and the username carries its expiry.
	// An expired credential is refused outright; it never falls back to the key.
	if expiry, ok := ephemeralExpiry(username); ok {
		if time.Now().After(expiry) {
			s.logger.Debug("TURN ephemeral credential expired", zap.String("user", username))
			return nil, false
		}
		key = turn.GenerateAuthKey(username, realm, EphemeralPassword(s.config.AuthSecret, username))
	}

	sessionData := map[string]interface{}{
		"type":        "TURN_SESSION_START",
		"timestamp":   time.Now().UTC().Format(time.RFC3339),
		"client_addr": srcAddr.String(),
		"username":    username,
		"realm":       realm,
	}

	go func() {
		if s.txPool != nil {
			if err := s.txPool.SubmitTurnSessionTx(sessionData); err != nil {
				s.logger.Error("Error creating TURN transaction",
					zap.Error(err))
			} else {
				s.logger.Info("Created blockchain transaction for TURN session",
					zap.String("client", srcAddr.String()))

				s.statsMutex.Lock()
				s.sessionCount++
				s.activeRelays++
				s.statsMutex.Unlock()
			}
		}
	}()

	return key, true
}

func (s *Server) Start(ctx context.Context) error {
	s.mu.Lock()
	if s.running {
		s.mu.Unlock()
		return fmt.Errorf("TURN server already running")
	}
	s.running = true
	s.mu.Unlock()

	s.logger.Info("Starting TURN Server",
		zap.Int("udp_port", s.config.UDPPort),
		zap.Int("tcp_port", s.config.TCPPort),
		zap.String("realm", s.config.Realm))

	s.logger.Info("TURN Server listening",
		zap.String("udp", s.udpListener.LocalAddr().String()),
		zap.String("tcp", s.tcpListener.Addr().String()))

	return nil
}

func (s *Server) Stop(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if !s.running {
		return nil
	}

	s.logger.Info("Stopping TURN Server")

	if s.turnServer != nil {
		s.turnServer.Close()
	}

	if s.udpListener != nil {
		s.udpListener.Close()
	}
	if s.tcpListener != nil {
		s.tcpListener.Close()
	}

	s.running = false
	s.logger.Info("TURN Server stopped")
	return nil
}

func (s *Server) IsRunning() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.running
}

func (s *Server) GetStatus() *TurnServerStatus {
	s.statsMutex.RLock()
	defer s.statsMutex.RUnlock()

	uptime := time.Since(s.startTime)
	uptimeStr := fmt.Sprintf("%dd %dh %dm %ds",
		int(uptime.Hours()/24),
		int(uptime.Hours())%24,
		int(uptime.Minutes())%60,
		int(uptime.Seconds())%60)

	return &TurnServerStatus{
		Status:       "online",
		Running:      s.IsRunning(),
		UDPPort:      s.config.UDPPort,
		TCPPort:      s.config.TCPPort,
		Realm:        s.config.Realm,
		SessionCount: s.sessionCount,
		ActiveRelays: s.activeRelays,
		Uptime:       uptimeStr,
		Timestamp:    time.Now(),
	}
}
