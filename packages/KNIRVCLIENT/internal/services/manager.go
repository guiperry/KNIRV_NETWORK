package services

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"sort"
	"sync"
	"time"
)

// State is the manager's view of one service.
type State string

const (
	StateStopped  State = "stopped"
	StateStarting State = "starting"
	StateRunning  State = "running"
	StateBackoff  State = "backoff"
	StateFailed   State = "failed"
)

var (
	ErrUnknownService = errors.New("unknown service")
	ErrAlreadyRunning = errors.New("service already running")
	ErrNotRunning     = errors.New("service not running")
)

const (
	logLinesKept = 200
	stopGrace    = 10 * time.Second
)

// Status is a snapshot of one service for callers and the client routes.
type Status struct {
	Name      string `json:"name"`
	State     State  `json:"state"`
	PID       int    `json:"pid,omitempty"`
	Restarts  int    `json:"restarts"`
	LastError string `json:"lastError,omitempty"`
	Ports     []int  `json:"ports,omitempty"`
}

type entry struct {
	svc Service

	mu       sync.Mutex
	state    State
	cmd      *exec.Cmd
	restarts int
	lastErr  string
	stopping bool
	stopCh   chan struct{}
	done     chan struct{}
	logs     []string
}

// Manager starts, stops and reports on registered services. Only the client
// process should own one Manager: it is the single parent of every child.
type Manager struct {
	mu      sync.Mutex
	entries map[string]*entry
}

// NewManager returns an empty manager.
func NewManager() *Manager {
	return &Manager{entries: map[string]*entry{}}
}

// Register adds a service definition in the stopped state.
func (m *Manager) Register(svc Service) error {
	if err := svc.Validate(); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.entries[svc.Name]; ok {
		return fmt.Errorf("service %q already registered", svc.Name)
	}
	m.entries[svc.Name] = &entry{svc: svc, state: StateStopped}
	return nil
}

func (m *Manager) get(name string) (*entry, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	e, ok := m.entries[name]
	if !ok {
		return nil, fmt.Errorf("%w: %s", ErrUnknownService, name)
	}
	return e, nil
}

// Start launches the service and keeps it running under its restart policy.
func (m *Manager) Start(name string) error {
	e, err := m.get(name)
	if err != nil {
		return err
	}
	done := make(chan struct{})
	// Reserve the entry under the same lock as the state check, so a second
	// concurrent Start is refused instead of spawning a second child.
	e.mu.Lock()
	if e.state != StateStopped && e.state != StateFailed {
		e.mu.Unlock()
		return ErrAlreadyRunning
	}
	e.state = StateStarting
	e.stopping = false
	e.restarts = 0
	e.lastErr = ""
	e.stopCh = make(chan struct{})
	e.done = done
	e.mu.Unlock()

	cmd, err := m.spawn(e)
	if err != nil {
		e.mu.Lock()
		e.state = StateFailed
		e.lastErr = err.Error()
		e.mu.Unlock()
		close(done)
		return err
	}
	// Stop may have run while spawn was in progress. It saw no child yet, so
	// the new child must be signalled here; otherwise nothing would stop it.
	e.mu.Lock()
	stopping := e.stopping
	e.mu.Unlock()
	if stopping {
		_ = stopProcess(cmd)
	}
	go m.run(e, cmd, done)
	return nil
}

// spawn starts one child process and records it on the entry.
func (m *Manager) spawn(e *entry) (*exec.Cmd, error) {
	s := e.svc
	if s.DataDir != "" {
		if err := os.MkdirAll(s.DataDir, 0o700); err != nil {
			return nil, fmt.Errorf("service %q: data dir: %w", s.Name, err)
		}
	}
	cmd := exec.Command(s.Command, s.Args...)
	cmd.Dir = s.DataDir
	cmd.Env = append(os.Environ(), s.Env...)
	// Separate writers per stream: exec runs one goroutine per writer.
	cmd.Stdout = &logWriter{e: e}
	cmd.Stderr = &logWriter{e: e}
	// If a grandchild keeps the output pipes open after the child exits, Wait
	// closes them after stopGrace instead of blocking forever.
	cmd.WaitDelay = stopGrace
	DetachProc(cmd)
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("service %q: start: %w", s.Name, err)
	}
	// Record the child before anything else can fail, so a client killed
	// before a clean stop leaves a record for CleanOrphans at the next start.
	if err := writePIDRecord(s, cmd.Process.Pid); err != nil {
		e.appendLog(fmt.Sprintf("warning: pid record not written: %v", err))
	}
	e.mu.Lock()
	e.cmd = cmd
	e.state = StateRunning
	e.mu.Unlock()
	return cmd, nil
}

// run waits for each child and restarts it with backoff until it is stopped,
// exhausts MaxRestarts, or cannot be spawned again.
func (m *Manager) run(e *entry, cmd *exec.Cmd, done chan struct{}) {
	defer close(done)
	// Runs once, when the service is finished for good (restarts overwrite
	// the record in spawn, so they never reach this).
	defer removePIDRecord(e.svc)
	for {
		waitErr := cmd.Wait()

		e.mu.Lock()
		if e.stopping {
			e.state = StateStopped
			e.cmd = nil
			e.mu.Unlock()
			return
		}
		if waitErr == nil {
			// A clean exit means the service is finished. It is not a crash, so
			// it does not count toward MaxRestarts and is not restarted.
			e.state = StateStopped
			e.lastErr = "exited with code 0"
			e.cmd = nil
			e.mu.Unlock()
			return
		}
		e.lastErr = waitErr.Error()
		if e.restarts >= e.svc.Restart.MaxRestarts {
			e.state = StateFailed
			e.cmd = nil
			e.mu.Unlock()
			return
		}
		delay := e.svc.Restart.Delay(e.restarts)
		e.restarts++
		e.state = StateBackoff
		e.cmd = nil
		stopCh := e.stopCh
		e.mu.Unlock()

		select {
		case <-time.After(delay):
		case <-stopCh:
			e.mu.Lock()
			e.state = StateStopped
			e.mu.Unlock()
			return
		}

		next, err := m.spawn(e)
		if err != nil {
			e.mu.Lock()
			e.state = StateFailed
			e.lastErr = err.Error()
			e.mu.Unlock()
			return
		}
		// Stop may have been requested while spawn ran. Kill the new child
		// so Wait returns and the loop exits through the stopping branch.
		e.mu.Lock()
		stopping := e.stopping
		e.mu.Unlock()
		if stopping {
			_ = stopProcess(next)
		}
		cmd = next
	}
}

// Stop terminates the service and its process group, then waits for the
// child to be reaped. It returns once no child from this run remains.
func (m *Manager) Stop(name string) error {
	e, err := m.get(name)
	if err != nil {
		return err
	}
	e.mu.Lock()
	if e.state == StateStopped || e.state == StateFailed {
		e.mu.Unlock()
		return ErrNotRunning
	}
	if !e.stopping {
		e.stopping = true
		close(e.stopCh)
	}
	cmd := e.cmd
	done := e.done
	e.mu.Unlock()

	_ = stopProcess(cmd)
	select {
	case <-done:
	case <-time.After(stopGrace):
		e.mu.Lock()
		cur := e.cmd
		e.mu.Unlock()
		if cur != nil && cur.Process != nil {
			_ = cur.Process.Kill()
		}
		<-done
	}
	return nil
}

// StopAll stops every running service and returns the first error other than
// ErrNotRunning.
func (m *Manager) StopAll() error {
	var first error
	for _, name := range m.names() {
		if err := m.Stop(name); err != nil && !errors.Is(err, ErrNotRunning) && first == nil {
			first = err
		}
	}
	return first
}

// Status returns a snapshot for one service.
func (m *Manager) Status(name string) (Status, error) {
	e, err := m.get(name)
	if err != nil {
		return Status{}, err
	}
	return e.status(), nil
}

// List returns snapshots for all services, sorted by name.
func (m *Manager) List() []Status {
	names := m.names()
	out := make([]Status, 0, len(names))
	for _, name := range names {
		if st, err := m.Status(name); err == nil {
			out = append(out, st)
		}
	}
	return out
}

// Logs returns the last n captured output lines (all of them if n <= 0).
func (m *Manager) Logs(name string, n int) ([]string, error) {
	e, err := m.get(name)
	if err != nil {
		return nil, err
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	lines := e.logs
	if n > 0 && n < len(lines) {
		lines = lines[len(lines)-n:]
	}
	return append([]string(nil), lines...), nil
}

func (m *Manager) names() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	names := make([]string, 0, len(m.entries))
	for name := range m.entries {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

func (e *entry) status() Status {
	e.mu.Lock()
	defer e.mu.Unlock()
	st := Status{
		Name:      e.svc.Name,
		State:     e.state,
		Restarts:  e.restarts,
		LastError: e.lastErr,
		Ports:     append([]int(nil), e.svc.Ports...),
	}
	if e.cmd != nil && e.cmd.Process != nil {
		st.PID = e.cmd.Process.Pid
	}
	return st
}

func (e *entry) appendLog(line string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.logs = append(e.logs, line)
	if len(e.logs) > logLinesKept {
		e.logs = e.logs[len(e.logs)-logLinesKept:]
	}
}

// logWriter splits child output into lines. One instance per stream.
type logWriter struct {
	e   *entry
	buf []byte
}

func (w *logWriter) Write(p []byte) (int, error) {
	w.buf = append(w.buf, p...)
	for {
		i := bytes.IndexByte(w.buf, '\n')
		if i < 0 {
			break
		}
		w.e.appendLog(string(bytes.TrimRight(w.buf[:i], "\r")))
		w.buf = w.buf[i+1:]
	}
	return len(p), nil
}
