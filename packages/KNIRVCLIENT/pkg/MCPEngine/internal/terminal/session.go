package terminal

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"

	"mcp_engine/internal/inference"

	"github.com/creack/pty"
	"github.com/google/uuid"
)

type TerminalMessage struct {
	Type        string `json:"type"`
	Data        string `json:"data,omitempty"`
	Step        int    `json:"step,omitempty"`
	Total       int    `json:"total,omitempty"`
	Description string `json:"description,omitempty"`
	ExitCode    int    `json:"exit_code,omitempty"`
	DurationMs  int64  `json:"duration_ms,omitempty"`
	Success     bool   `json:"success,omitempty"`
	Message     string `json:"message,omitempty"`
}

type InstallSession struct {
	SessionID string
	ServerID  string
	pty       *os.File
	cmd       *exec.Cmd
	outputBuf []byte
	clients   map[string]chan []byte
	mu        sync.Mutex
	active    bool
	logBuf    []string
}

type SessionManager struct {
	sessions map[string]*InstallSession
	mu       sync.RWMutex
}

func NewSessionManager() *SessionManager {
	return &SessionManager{
		sessions: make(map[string]*InstallSession),
	}
}

func (m *SessionManager) CreateSession(serverID string) (*InstallSession, error) {
	session := &InstallSession{
		SessionID: uuid.New().String(),
		ServerID:  serverID,
		clients:   make(map[string]chan []byte),
		active:    true,
		logBuf:    make([]string, 0),
	}

	m.mu.Lock()
	m.sessions[session.SessionID] = session
	m.mu.Unlock()

	return session, nil
}

func (m *SessionManager) GetSession(sessionID string) (*InstallSession, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()

	session, exists := m.sessions[sessionID]
	if !exists {
		return nil, fmt.Errorf("session not found: %s", sessionID)
	}
	return session, nil
}

func (m *SessionManager) GetSessionByServer(serverID string) *InstallSession {
	m.mu.RLock()
	defer m.mu.RUnlock()

	for _, session := range m.sessions {
		if session.ServerID == serverID && session.active {
			return session
		}
	}
	return nil
}

// Publish sends msg to the server's terminal stream, creating the server's
// session on first use (E17). Install progress and log lines go through here.
func (m *SessionManager) Publish(serverID string, msg TerminalMessage) {
	session := m.GetSessionByServer(serverID)
	if session == nil {
		created, err := m.CreateSession(serverID)
		if err != nil {
			return
		}
		session = created
	}
	session.sendMessage(msg)
}

func (m *SessionManager) RemoveSession(sessionID string) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if session, exists := m.sessions[sessionID]; exists {
		session.active = false
		if session.pty != nil {
			session.pty.Close()
		}
		if session.cmd != nil && session.cmd.Process != nil {
			session.cmd.Process.Kill()
		}
		delete(m.sessions, sessionID)
	}
}

func (s *InstallSession) Subscribe(clientID string) chan []byte {
	s.mu.Lock()
	defer s.mu.Unlock()

	ch := make(chan []byte, 100)
	s.clients[clientID] = ch
	return ch
}

func (s *InstallSession) Unsubscribe(clientID string) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if ch, exists := s.clients[clientID]; exists {
		close(ch)
		delete(s.clients, clientID)
	}
}

func (s *InstallSession) broadcast(msg []byte) {
	s.mu.Lock()
	defer s.mu.Unlock()

	for _, ch := range s.clients {
		select {
		case ch <- msg:
		default:
		}
	}
}

func (s *InstallSession) broadcastJSON(v interface{}) {
	if msg, ok := v.([]byte); ok {
		s.broadcast(msg)
		return
	}
}

func (s *InstallSession) sendMessage(msg TerminalMessage) {
	data := fmt.Sprintf(`{"type":"%s"`, msg.Type)
	if msg.Data != "" {
		data += fmt.Sprintf(`,"data":%s`, mustJSONString(msg.Data))
	}
	if msg.Step > 0 {
		data += fmt.Sprintf(`,"step":%d`, msg.Step)
	}
	if msg.Total > 0 {
		data += fmt.Sprintf(`,"total":%d`, msg.Total)
	}
	if msg.Description != "" {
		data += fmt.Sprintf(`,"description":%s`, mustJSONString(msg.Description))
	}
	if msg.ExitCode > 0 || msg.Type == "step_done" {
		data += fmt.Sprintf(`,"exit_code":%d`, msg.ExitCode)
	}
	if msg.DurationMs > 0 {
		data += fmt.Sprintf(`,"duration_ms":%d`, msg.DurationMs)
	}
	if msg.Type == "complete" {
		data += fmt.Sprintf(`,"success":%v,"duration_ms":%d`, msg.Success, msg.DurationMs)
	}
	if msg.Message != "" {
		data += fmt.Sprintf(`,"message":%s`, mustJSONString(msg.Message))
	}
	data += "}"

	s.broadcast([]byte(data))
}

func (s *InstallSession) ExecutePlan(ctx context.Context, plan *inference.InstallationPlan) error {
	totalSteps := len(plan.InstallSteps)
	startTime := time.Now()

	allSteps := append(plan.Prerequisites, plan.InstallSteps...)
	totalSteps = len(allSteps)

	for i, step := range allSteps {
		select {
		case <-ctx.Done():
			s.sendMessage(TerminalMessage{
				Type:    "error",
				Message: "Installation cancelled",
				Step:    i + 1,
			})
			return ctx.Err()
		default:
		}

		s.sendMessage(TerminalMessage{
			Type:        "step_start",
			Step:        i + 1,
			Total:       totalSteps,
			Description: step.Description,
		})

		stepStart := time.Now()

		parts := strings.Fields(step.Command)
		if len(parts) == 0 {
			continue
		}

		cmd := exec.CommandContext(ctx, parts[0], parts[1:]...)
		if step.WorkingDir != "" {
			cmd.Dir = step.WorkingDir
		}
		cmd.Env = os.Environ()

		if step.Elevated {
			s.sendMessage(TerminalMessage{
				Type:        "elevation_request",
				Step:        i + 1,
				Description: step.Description,
			})
		}

		stdout, err := cmd.StdoutPipe()
		if err != nil {
			s.sendMessage(TerminalMessage{
				Type:    "error",
				Message: fmt.Sprintf("Failed to create stdout pipe: %v", err),
				Step:    i + 1,
			})
			continue
		}

		stderr, err := cmd.StderrPipe()
		if err != nil {
			s.sendMessage(TerminalMessage{
				Type:    "error",
				Message: fmt.Sprintf("Failed to create stderr pipe: %v", err),
				Step:    i + 1,
			})
			continue
		}

		if err := cmd.Start(); err != nil {
			s.sendMessage(TerminalMessage{
				Type:    "error",
				Message: fmt.Sprintf("Command failed: %v", err),
				Step:    i + 1,
			})
			continue
		}

		var wg sync.WaitGroup
		wg.Add(2)

		go func() {
			defer wg.Done()
			scanner := bufio.NewScanner(stdout)
			for scanner.Scan() {
				line := scanner.Text()
				s.mu.Lock()
				s.logBuf = append(s.logBuf, fmt.Sprintf("[step %d] %s", i+1, line))
				s.mu.Unlock()
				s.sendMessage(TerminalMessage{
					Type: "output",
					Data: line + "\n",
					Step: i + 1,
				})
			}
		}()

		go func() {
			defer wg.Done()
			scanner := bufio.NewScanner(stderr)
			for scanner.Scan() {
				line := scanner.Text()
				s.mu.Lock()
				s.logBuf = append(s.logBuf, fmt.Sprintf("[step %d] %s", i+1, line))
				s.mu.Unlock()
				s.sendMessage(TerminalMessage{
					Type: "output",
					Data: line + "\n",
					Step: i + 1,
				})
			}
		}()

		wg.Wait()
		exitCode := 0
		if err := cmd.Wait(); err != nil {
			if exitErr, ok := err.(*exec.ExitError); ok {
				exitCode = exitErr.ExitCode()
			}
		}

		duration := time.Since(stepStart)
		s.sendMessage(TerminalMessage{
			Type:       "step_done",
			Step:       i + 1,
			ExitCode:   exitCode,
			DurationMs: duration.Milliseconds(),
		})
	}

	totalDuration := time.Since(startTime)
	s.sendMessage(TerminalMessage{
		Type:       "complete",
		Success:    true,
		DurationMs: totalDuration.Milliseconds(),
	})

	return nil
}

func (s *InstallSession) GetLogs() []string {
	s.mu.Lock()
	defer s.mu.Unlock()

	logs := make([]string, len(s.logBuf))
	copy(logs, s.logBuf)
	return logs
}

func mustJSONString(s string) string {
	return `"` + strings.ReplaceAll(s, `"`, `\"`) + `"`
}

func isCommandAvailable(name string) bool {
	_, err := exec.LookPath(name)
	return err == nil
}

func init() {
}

type PtySession struct {
	ID      string
	pty     *os.File
	cmd     *exec.Cmd
	reader  *bufio.Reader
	mu      sync.Mutex
	output  chan []byte
	done    chan struct{}
}

func NewPtySession(command string, args []string) (*PtySession, error) {
	cmd := exec.Command(command, args...)
	cmd.Env = append(os.Environ(), "TERM=xterm-256color")

	ptyFile, err := pty.Start(cmd)
	if err != nil {
		return nil, fmt.Errorf("failed to start PTY: %w", err)
	}

	session := &PtySession{
		ID:     uuid.New().String(),
		pty:    ptyFile,
		cmd:    cmd,
		reader: bufio.NewReader(ptyFile),
		output: make(chan []byte, 100),
		done:   make(chan struct{}),
	}

	go session.readLoop()

	return session, nil
}

func (s *PtySession) readLoop() {
	defer close(s.output)
	defer close(s.done)

	buffer := make([]byte, 4096)
	for {
		n, err := s.reader.Read(buffer)
		if err != nil {
			if err != io.EOF {
				fmt.Printf("PTY read error: %v\n", err)
			}
			break
		}
		if n > 0 {
			data := make([]byte, n)
			copy(data, buffer[:n])
			s.output <- data
		}
	}
}

func (s *PtySession) Write(data []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.pty.Write(data)
}

func (s *PtySession) Output() <-chan []byte {
	return s.output
}

func (s *PtySession) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.pty != nil {
		s.pty.Close()
	}
	if s.cmd != nil && s.cmd.Process != nil {
		s.cmd.Process.Kill()
		s.cmd.Wait()
	}
	<-s.done
	return nil
}
