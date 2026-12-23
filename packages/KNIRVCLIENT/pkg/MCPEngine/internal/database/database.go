package database

import (
	"database/sql"
	"fmt"
	"sync"
	"time"

	"mcp_engine/internal/paths"

	_ "modernc.org/sqlite"
)

type Server struct {
	ID          string    `json:"id"`
	Name        string    `json:"name"`
	RepoURL     string    `json:"repo_url"`
	ServerType  string    `json:"server_type"`
	InstallPath string    `json:"install_path"`
	RunCommand  string    `json:"run_command"`
	Status      string    `json:"status"`
	InstalledAt time.Time `json:"installed_at"`
	UpdatedAt   time.Time `json:"updated_at"`
}

type Registration struct {
	ServerID     string    `json:"server_id"`
	AgentName    string    `json:"agent_name"`
	ConfigPath   string    `json:"config_path"`
	RegisteredAt time.Time `json:"registered_at"`
}

type PlanCacheEntry struct {
	RepoURL  string    `json:"repo_url"`
	PlanJSON string    `json:"plan_json"`
	CachedAt time.Time `json:"cached_at"`
}

type Database struct {
	db  *sql.DB
	mu  sync.RWMutex
}

func NewDatabase() (*Database, error) {
	dbPath, err := paths.GetDBPath()
	if err != nil {
		dbPath = "mcp_engine.db"
	}

	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		return nil, fmt.Errorf("failed to open database: %w", err)
	}

	d := &Database{db: db}
	if err := d.migrate(); err != nil {
		return nil, fmt.Errorf("failed to migrate database: %w", err)
	}

	return d, nil
}

func (d *Database) Close() error {
	return d.db.Close()
}

func (d *Database) migrate() error {
	queries := []string{
		`CREATE TABLE IF NOT EXISTS servers (
			id TEXT PRIMARY KEY,
			name TEXT NOT NULL,
			repo_url TEXT NOT NULL,
			server_type TEXT NOT NULL,
			install_path TEXT,
			run_command TEXT,
			status TEXT NOT NULL DEFAULT 'installed',
			installed_at DATETIME,
			updated_at DATETIME
		)`,
		`CREATE TABLE IF NOT EXISTS registrations (
			server_id TEXT REFERENCES servers(id) ON DELETE CASCADE,
			agent_name TEXT NOT NULL,
			config_path TEXT NOT NULL,
			registered_at DATETIME,
			PRIMARY KEY (server_id, agent_name)
		)`,
		`CREATE TABLE IF NOT EXISTS plan_cache (
			repo_url TEXT PRIMARY KEY,
			plan_json TEXT NOT NULL,
			cached_at DATETIME NOT NULL
		)`,
		// kv_state holds install and run state so it survives a restart (E11).
		`CREATE TABLE IF NOT EXISTS kv_state (
			key TEXT PRIMARY KEY,
			value TEXT NOT NULL
		)`,
	}

	for _, q := range queries {
		if _, err := d.db.Exec(q); err != nil {
			return fmt.Errorf("migration failed: %w", err)
		}
	}

	return nil
}

func (d *Database) SaveServer(server *Server) error {
	d.mu.Lock()
	defer d.mu.Unlock()

	_, err := d.db.Exec(
		`INSERT INTO servers (id, name, repo_url, server_type, install_path, run_command, status, installed_at, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
		 ON CONFLICT(id) DO UPDATE SET
			name=excluded.name, status=excluded.status, updated_at=excluded.updated_at,
			install_path=excluded.install_path, run_command=excluded.run_command`,
		server.ID, server.Name, server.RepoURL, server.ServerType,
		server.InstallPath, server.RunCommand, server.Status,
		server.InstalledAt, server.UpdatedAt,
	)

	return err
}

func (d *Database) GetServer(id string) (*Server, error) {
	d.mu.RLock()
	defer d.mu.RUnlock()

	row := d.db.QueryRow(`SELECT id, name, repo_url, server_type, install_path, run_command, status, installed_at, updated_at FROM servers WHERE id = ?`, id)

	var s Server
	err := row.Scan(&s.ID, &s.Name, &s.RepoURL, &s.ServerType, &s.InstallPath, &s.RunCommand, &s.Status, &s.InstalledAt, &s.UpdatedAt)
	if err != nil {
		return nil, fmt.Errorf("server not found: %w", err)
	}

	return &s, nil
}

func (d *Database) GetAllServers() ([]Server, error) {
	d.mu.RLock()
	defer d.mu.RUnlock()

	rows, err := d.db.Query(`SELECT id, name, repo_url, server_type, install_path, run_command, status, installed_at, updated_at FROM servers ORDER BY installed_at DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var servers []Server
	for rows.Next() {
		var s Server
		if err := rows.Scan(&s.ID, &s.Name, &s.RepoURL, &s.ServerType, &s.InstallPath, &s.RunCommand, &s.Status, &s.InstalledAt, &s.UpdatedAt); err != nil {
			return nil, err
		}
		servers = append(servers, s)
	}

	return servers, nil
}

func (d *Database) DeleteServer(id string) error {
	d.mu.Lock()
	defer d.mu.Unlock()

	_, err := d.db.Exec(`DELETE FROM servers WHERE id = ?`, id)
	return err
}

func (d *Database) SaveRegistration(reg *Registration) error {
	d.mu.Lock()
	defer d.mu.Unlock()

	_, err := d.db.Exec(
		`INSERT INTO registrations (server_id, agent_name, config_path, registered_at)
		 VALUES (?, ?, ?, ?)
		 ON CONFLICT(server_id, agent_name) DO UPDATE SET config_path=excluded.config_path`,
		reg.ServerID, reg.AgentName, reg.ConfigPath, reg.RegisteredAt,
	)

	return err
}

func (d *Database) DeleteRegistration(serverID, agentName string) error {
	d.mu.Lock()
	defer d.mu.Unlock()

	_, err := d.db.Exec(`DELETE FROM registrations WHERE server_id = ? AND agent_name = ?`, serverID, agentName)
	return err
}

func (d *Database) GetRegistrations(serverID string) ([]Registration, error) {
	d.mu.RLock()
	defer d.mu.RUnlock()

	rows, err := d.db.Query(`SELECT server_id, agent_name, config_path, registered_at FROM registrations WHERE server_id = ?`, serverID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var regs []Registration
	for rows.Next() {
		var r Registration
		if err := rows.Scan(&r.ServerID, &r.AgentName, &r.ConfigPath, &r.RegisteredAt); err != nil {
			return nil, err
		}
		regs = append(regs, r)
	}

	return regs, nil
}

func (d *Database) SavePlanCache(repoURL, planJSON string) error {
	d.mu.Lock()
	defer d.mu.Unlock()

	_, err := d.db.Exec(
		`INSERT INTO plan_cache (repo_url, plan_json, cached_at)
		 VALUES (?, ?, ?)
		 ON CONFLICT(repo_url) DO UPDATE SET plan_json=excluded.plan_json, cached_at=excluded.cached_at`,
		repoURL, planJSON, time.Now(),
	)

	return err
}

func (d *Database) GetPlanCache(repoURL string) (string, error) {
	d.mu.RLock()
	defer d.mu.RUnlock()

	var planJSON string
	var cachedAt time.Time

	err := d.db.QueryRow(`SELECT plan_json, cached_at FROM plan_cache WHERE repo_url = ?`, repoURL).Scan(&planJSON, &cachedAt)
	if err != nil {
		return "", err
	}

	if time.Since(cachedAt) > 24*time.Hour {
		d.db.Exec(`DELETE FROM plan_cache WHERE repo_url = ?`, repoURL)
		return "", fmt.Errorf("cache expired")
	}

	return planJSON, nil
}

// SetState stores a value under key, replacing any previous value (E11).
func (d *Database) SetState(key, value string) error {
	d.mu.Lock()
	defer d.mu.Unlock()

	_, err := d.db.Exec(
		`INSERT INTO kv_state (key, value) VALUES (?, ?)
		 ON CONFLICT(key) DO UPDATE SET value=excluded.value`,
		key, value,
	)
	return err
}

// ListState returns every stored key with the given prefix (E11).
func (d *Database) ListState(prefix string) (map[string]string, error) {
	d.mu.RLock()
	defer d.mu.RUnlock()

	rows, err := d.db.Query(`SELECT key, value FROM kv_state WHERE substr(key, 1, length(?)) = ?`, prefix, prefix)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make(map[string]string)
	for rows.Next() {
		var k, v string
		if err := rows.Scan(&k, &v); err != nil {
			return nil, err
		}
		out[k] = v
	}
	return out, rows.Err()
}
