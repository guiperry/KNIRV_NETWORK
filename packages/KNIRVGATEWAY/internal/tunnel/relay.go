package tunnel

import (
	"bufio"
	"encoding/json"
	"fmt"
	"net"
	"strings"
	"time"

	"go.uber.org/zap"
)

// bufferedConn wraps a net.Conn whose first line has already been consumed
// through a bufio.Reader, so any bytes the reader buffered past that line
// (common when a sender pipelines its first line and body in one write) are
// served before falling through to the raw connection. Without this, handing
// the raw net.Conn to io.Copy after reading a line through bufio would
// silently drop whatever the reader had already buffered.
type bufferedConn struct {
	net.Conn
	reader *bufio.Reader
}

func (c *bufferedConn) Read(p []byte) (int, error) { return c.reader.Read(p) }

// PublicRelayListener handles TCP connections from external clients
type PublicRelayListener struct {
	port          int
	server        net.Listener
	tunnelManager *TunnelManager
	logger        *zap.Logger
	config        *Config
}

// NewPublicRelayListener creates a new public relay listener
func NewPublicRelayListener(port int, tunnelManager *TunnelManager, config *Config, logger *zap.Logger) *PublicRelayListener {
	return &PublicRelayListener{
		port:          port,
		tunnelManager: tunnelManager,
		logger:        logger,
		config:        config,
	}
}

// Start starts the public relay listener
func (prl *PublicRelayListener) Start() error {
	var err error
	// PORT EXCEPTION (owner Q357): tunnel public relay TCP on all interfaces, allowed exception, stays enabled (see PORT_EXCEPTIONS.md).
	prl.server, err = net.Listen("tcp", fmt.Sprintf(":%d", prl.port))
	if err != nil {
		return fmt.Errorf("failed to start public relay listener: %w", err)
	}

	prl.logger.Info("Public relay listener started",
		zap.Int("port", prl.port))

	go prl.acceptConnections()
	return nil
}

// Stop stops the public relay listener
func (prl *PublicRelayListener) Stop() error {
	if prl.server != nil {
		return prl.server.Close()
	}
	return nil
}

func (prl *PublicRelayListener) acceptConnections() {
	for {
		conn, err := prl.server.Accept()
		if err != nil {
			if strings.Contains(err.Error(), "use of closed network connection") {
				break
			}
			prl.logger.Error("Failed to accept connection", zap.Error(err))
			continue
		}

		go prl.handleConnection(conn)
	}
}

func (prl *PublicRelayListener) handleConnection(externalClientConn net.Conn) {
	// ownConn is cleared when this connection's ownership transfers elsewhere
	// (bound as a dev's dedicated relay data connection, or handed to
	// TunnelManager.Relay as the external leg of an active relay) so this
	// deferred Close doesn't yank a connection out from under its new owner.
	ownConn := true
	defer func() {
		if ownConn {
			externalClientConn.Close()
		}
	}()

	tcpAddr, ok := externalClientConn.RemoteAddr().(*net.TCPAddr)
	if !ok {
		prl.logger.Error("Failed to get TCP address")
		return
	}

	prl.logger.Info("Incoming external connection",
		zap.String("remoteAddr", tcpAddr.String()))

	var targetPeerId string

	// Use bufio.Reader (not Scanner) and wrap the connection with it below
	// before handing off to Relay/BindRelayDataConn — otherwise any bytes a
	// sender pipelines immediately after its first line would already be
	// consumed into the reader's internal buffer and silently lost to
	// whatever reads the raw net.Conn next.
	reader := bufio.NewReader(externalClientConn)
	wrapped := &bufferedConn{Conn: externalClientConn, reader: reader}

	// Read first line to get target peer ID
	if line, err := reader.ReadString('\n'); err == nil || len(line) > 0 {
		dataStr := strings.TrimSpace(line)

		// A dev's dedicated second connection, opened in response to a
		// RELAY_REQUEST pushed down its control channel, identifies itself by
		// session token rather than target peer ID. Try that shape first:
		// once bound, ownership of the connection transfers to the tunnel
		// manager and this listener must not touch it again.
		var bindMessage RelayBindMessage
		if err := json.Unmarshal([]byte(dataStr), &bindMessage); err == nil && bindMessage.RelaySessionToken != "" {
			if !prl.tunnelManager.BindRelayDataConn(bindMessage.RelaySessionToken, wrapped) {
				// The request-supplied session token is NOT logged (Q509 V: it is
				// a bearer value); only its length is.
				prl.logger.Warn("Unknown or expired relay session token",
					zap.Int("length", len(bindMessage.RelaySessionToken)))
				externalClientConn.Write([]byte("ERROR: Unknown or expired relay session token.\n"))
				return
			}
			// Bound: the tunnel manager now owns this connection's
			// lifecycle (it is one leg of an active or pending relay).
			ownConn = false
			return
		}

		// External clients must identify their target as a JSON RelayMessage
		// carrying a valid, single-use gateway challenge ticket. The legacy
		// bare-peer-ID fallback (a raw "Qm..." / "12D3Koo..." line) has been
		// removed: accepting an unauthenticated bare peer ID let anyone probe
		// internal dev topology by trial, so we now fail closed (Q382).
		var relayMessage RelayMessage
		if err := json.Unmarshal([]byte(dataStr), &relayMessage); err != nil || relayMessage.TargetPeerID == "" {
			// The raw line is NOT logged: a malformed message may still carry a
			// ticket, proof or signature (Q509: never log ticket/proof/token).
			prl.logger.Warn("Invalid initial message from external client",
				zap.Int("length", len(dataStr)))
			externalClientConn.Write([]byte("ERROR: Invalid initial message. Expecting a signed gateway challenge ticket.\n"))
			return
		}

		// Fail closed if the gateway has no way to verify tickets (no trusted
		// keys configured): admitting relays without authentication is worse
		// than refusing them.
		if prl.tunnelManager.getTicketVerifier() == nil {
			prl.logger.Warn("Relay refused: no ticket verifier configured (fail closed)")
			externalClientConn.Write([]byte("ERROR: Relay service unavailable.\n"))
			return
		}

		if err := prl.tunnelManager.VerifyAndConsumeTicket(&relayMessage.GatewayChallengeTicket); err != nil {
			prl.logger.Warn("Relay refused: invalid gateway challenge ticket",
				zap.Error(err))
			externalClientConn.Write([]byte("ERROR: Invalid or reused gateway challenge ticket.\n"))
			return
		}

		// Resource ticket gate (Q509 Unit A, W2): when a gate is installed, the
		// message must also carry a valid signed resource ticket. This runs after the
		// legacy ticket check and BEFORE any resource is touched (Relay). A refusal
		// records nothing in the gate and logs the ticket id and the error class only,
		// never the ticket, the proof or any signature. NOTE: the legacy ticket's
		// single-use nonce was already consumed above; a refused resource ticket does
		// not give it back (a retry needs a fresh legacy ticket).
		if err := prl.tunnelManager.AdmitRelayResource(&relayMessage, time.Now()); err != nil {
			prl.logger.Warn("Relay refused: resource ticket",
				zap.String("ticketId", relayTicketIDForLog(&relayMessage)),
				zap.String("class", resourceRefusalClass(err)))
			externalClientConn.Write([]byte("ERROR: Resource ticket refused.\n"))
			return
		}

		targetPeerId = relayMessage.TargetPeerID

		prl.logger.Info("External client wants to connect",
			zap.String("targetPeerId", targetPeerId))

		// Attempt to establish relay
		if !prl.tunnelManager.Relay(wrapped, targetPeerId) {
			externalClientConn.Write([]byte(fmt.Sprintf("ERROR: Could not establish relay to %s.\n", targetPeerId)))
			return
		}
		// Relay established: TunnelManager.Relay has already taken ownership
		// of externalClientConn (it is one leg of the active relay) and will
		// close it when the relay ends. Returning here must not also close it.
		ownConn = false
		return
	}

	prl.logger.Info("External client connection closed")
}
