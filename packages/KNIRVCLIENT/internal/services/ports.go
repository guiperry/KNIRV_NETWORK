package services

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"sync"
)

// Fixed client ports (spec §1.2).
const (
	PortClientControl     = 47100
	PortCommandCenter     = 47101
	PortArena             = 47102
	PortChatBrain         = 47103
	PortCommandBackendAPI = 47104
	PortCommandBackendGUI = 47105
	PortMCPEngine         = 47106
	PortChainAPI          = 47107
	PortChainP2P          = 47108
	PortChainRPC          = 47109
	PortCommandPlugin     = 47110
	PortModelsFallback    = 47111
	FallbackPortFirst     = 47112
	FallbackPortLast      = 47119
)

// Assignment records the port a named service got.
type Assignment struct {
	Name      string `json:"name"`
	Preferred int    `json:"preferred"`
	Actual    int    `json:"actual"`
	Fallback  bool   `json:"fallback"`
}

// PortRegistry hands out loopback ports. It never kills whatever holds a port.
type PortRegistry struct {
	mu          sync.Mutex
	path        string
	assignments map[string]Assignment
	probe       func(port int) bool
}

// NewPortRegistry returns an empty registry that saves to path. An empty path
// keeps assignments in memory only.
func NewPortRegistry(path string) *PortRegistry {
	return &PortRegistry{path: path, assignments: map[string]Assignment{}, probe: probeLoopback}
}

// LoadPortRegistry reads saved assignments from path. A missing file is an
// empty registry, not an error.
func LoadPortRegistry(path string) (*PortRegistry, error) {
	r := NewPortRegistry(path)
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return r, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read port registry: %w", err)
	}
	var list []Assignment
	if err := json.Unmarshal(raw, &list); err != nil {
		return nil, fmt.Errorf("parse port registry %s: %w", path, err)
	}
	for _, a := range list {
		r.assignments[a.Name] = a
	}
	return r, nil
}

// Allocate returns the port for name. The preferred port is used when it is
// free. Otherwise the next free port in 47112-47119 is used, recorded and
// reported with Fallback set. A stored assignment with the same preferred port
// is returned unchanged, so a service keeps its port across restarts.
func (r *PortRegistry) Allocate(name string, preferred int) (Assignment, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if a, ok := r.assignments[name]; ok && a.Preferred == preferred {
		return a, nil
	}
	a := Assignment{Name: name, Preferred: preferred, Actual: preferred}
	if !r.freeLocked(name, preferred) {
		port, ok := r.nextFreeLocked(name)
		if !ok {
			return Assignment{}, fmt.Errorf("no free port for %s: %d taken and %d-%d exhausted",
				name, preferred, FallbackPortFirst, FallbackPortLast)
		}
		a.Actual = port
		a.Fallback = true
	}
	r.assignments[name] = a
	return a, r.saveLocked()
}

// Assignments returns all recorded assignments, sorted by name.
func (r *PortRegistry) Assignments() []Assignment {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]Assignment, 0, len(r.assignments))
	for _, a := range r.assignments {
		out = append(out, a)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// freeLocked reports whether port can be given to name: no other service has
// it, and the loopback probe can bind it.
func (r *PortRegistry) freeLocked(name string, port int) bool {
	for _, a := range r.assignments {
		if a.Name != name && a.Actual == port {
			return false
		}
	}
	return r.probe(port)
}

func (r *PortRegistry) nextFreeLocked(name string) (int, bool) {
	for p := FallbackPortFirst; p <= FallbackPortLast; p++ {
		if r.freeLocked(name, p) {
			return p, true
		}
	}
	return 0, false
}

func (r *PortRegistry) saveLocked() error {
	if r.path == "" {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(r.path), 0o700); err != nil {
		return fmt.Errorf("port registry dir: %w", err)
	}
	list := make([]Assignment, 0, len(r.assignments))
	for _, a := range r.assignments {
		list = append(list, a)
	}
	sort.Slice(list, func(i, j int) bool { return list[i].Name < list[j].Name })
	raw, err := json.MarshalIndent(list, "", "  ")
	if err != nil {
		return err
	}
	tmp := r.path + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return fmt.Errorf("write port registry: %w", err)
	}
	return os.Rename(tmp, r.path)
}

// probeLoopback reports whether 127.0.0.1:port can be bound right now.
func probeLoopback(port int) bool {
	ln, err := net.Listen("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
	if err != nil {
		return false
	}
	_ = ln.Close()
	return true
}
