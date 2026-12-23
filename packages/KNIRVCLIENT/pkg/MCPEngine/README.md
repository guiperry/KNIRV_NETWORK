# MCP Engine

Discover, install, configure, and manage MCP (Model Context Protocol) servers across your AI agent ecosystem.

## Overview

MCP Engine is a control plane for the MCP server ecosystem. It provides a registry of available MCP servers, AI-powered analysis of GitHub repos to generate installation plans, automated installation with live terminal streaming, process lifecycle management, and agent config registration — all through a unified HTTP API and web GUI.

### Architecture

```
┌──────────────────────────────────────────────────┐
│                  GUI (React/Vite)                │
│         Server Browser · Dashboard · Install     │
└────────────────────┬─────────────────────────────┘
                     │ HTTP / WS
┌────────────────────▼─────────────────────────────┐
│              API Server (Go + gorilla/mux)       │
│                                                  │
│  Registry  │  Inference  │  Config   │  Terminal │
│  Lifecycle │  Monitoring │  Install  │  Database │
│  ConfigWriter (agent config registration)        │
└──────────┬───────────────────────────┬───────────┘
           │                           │
     ┌─────▼──────┐           ┌───────▼───────┐
     │ MCP Servers│           │ AI Providers  │
     │ (npx/uvx)  │           │ DeepSeek      │
     │            │           │ Gemini        │
     └────────────┘           └───────────────┘
```

## Features

- **MCP Registry** — Curated list of MCP servers, auto-synced from GitHub (~100), plus full MCP registry cache (~3000+ servers)
- **Semantic Search** — Natural language search across 3000+ servers using vector embeddings (cosine similarity) — no external API needed
- **MCP stdio Server** — Exposes `list_servers`, `search_servers`, `get_server`, `get_registry_status`, `list_registry_servers`, and `semantic_search_servers` tools to AI agents
- **MCP Resources** — Agents can read curated server list and registry status as JSON resources
- **Embedding Persistence** — Pre-computed embeddings are cached to disk for instant startup
- **AI-Powered Analysis** — Submits a GitHub repo URL to an LLM (DeepSeek → Gemini fallback) which returns a structured installation plan, or falls back to a heuristic default plan
- **Installation** — Executes install plans step-by-step via PTY terminals, streams live output over WebSockets, handles `sudo` elevation requests
- **Lifecycle Management** — Start, stop, and restart MCP servers with SIGTERM→SIGKILL grace periods and health monitoring
- **Agent Config Registration** — Discovers local AI agent config files (Claude Code, OpenCode, Codex CLI, Cursor, Continue.dev, Windsurf) and registers/unregisters MCP servers with atomic writes, timestamped backups, and rollback
- **Monitoring** — Per-server metrics (CPU, memory, response time, throughput, success rate), structured logs, and alerting with severity levels
- **Persistence** — SQLite-backed storage for servers, registrations, and plan cache
- **Desktop App** — Electron wrapper that spawns the backend and loads the GUI

## Quick Start

### Prerequisites

- Go 1.25+
- Node.js 18+
- (Optional) API keys for AI inference: DeepSeek, Gemini

### Setup & Run

```bash
# Clone and enter the directory
git clone <repo> && cd MCPEngine

# Install GUI dependencies
cd gui && npm install && cd ..

# Copy and configure environment
cp .env.example .env
# Edit .env with your API keys (optional)

# Build and run
make build-all
go run ./cmd/mcpengine/ --port 9801
```

Open http://localhost:9801 in your browser.

### Development

```bash
# Run backend with hot-reload
go run ./cmd/mcpengine/ --port 9801

# In another terminal, run the GUI dev server
cd gui && npm run dev
```

The GUI dev server (port 5173) proxies `/api` and `/ws` requests to the backend.

## API Overview

| Method | Endpoint | Description |
|--------|----------|-------------|
| GET | `/api/v1/mcp/servers` | List all MCP servers (curated) |
| GET | `/api/v1/mcp/servers/registry` | List full registry cache |
| GET | `/api/v1/mcp/servers/semantic-search?q=...&limit=10` | Semantic search over full registry |
| POST | `/api/v1/mcp/servers/analyze` | Analyze a GitHub repo for installation |
| POST | `/api/v1/mcp/servers/{id}/install` | Install a server |
| GET | `/api/v1/mcp/servers/{id}/terminal` | WebSocket — live install stream |
| POST | `/api/v1/mcp/servers/{id}/start` | Start a server |
| POST | `/api/v1/mcp/servers/{id}/stop` | Stop a server |
| POST | `/api/v1/mcp/servers/{id}/register` | Register server with an agent |
| DELETE | `/api/v1/mcp/servers/{id}/register` | Unregister from agent |
| GET | `/api/v1/agents` | List discovered AI agents and configs |
| GET | `/api/v1/mcp/metrics` | Server metrics |
| GET | `/api/v1/mcp/logs` | Server logs |
| GET | `/api/v1/mcp/alerts` | Active alerts |
| GET | `/ws` | WebSocket — real-time events |

### Environment Variables

| Variable | Default | Description |
|----------|---------|-------------|
| `MCP_ENGINE_PORT` | `9801` | API server port |
| `DEEPSEEK_API_KEY` | — | Primary LLM provider |
| `GEMINI_API_KEY` | — | Fallback LLM provider |
| `GITHUB_TOKEN` | — | GitHub API token (rate limit) |

## Makefile Targets

| Target | Description |
|--------|-------------|
| `build` | Build Go backend binary |
| `build-gui` | Build GUI production bundle |
| `build-all` | Build both backend and GUI |
| `run` | Run backend on port 9801 |
| `run-dev` | Backend + GUI dev server |
| `test` | Run all Go tests |
| `lint` | Run `go vet` |
| `clean` | Remove build artifacts |

## MCP Server Mode

Run as a Model Context Protocol stdio server to expose registry tools to AI agents:

```bash
go build -o build/mcp-engine ./cmd/mcpengine/
./build/mcp-engine --mcp-server
```

The MCP server provides the following tools to AI agents:

| Tool | Description |
|------|-------------|
| `list_servers` | List curated MCP servers (~100 with rich metadata) |
| `get_server` | Get details of a specific server by ID |
| `search_servers` | Keyword search across both curated and full registry |
| `get_registry_status` | Check registry fetch progress, counts, and index coverage |
| `list_registry_servers` | Paginated browse of the full 3000+ registry |
| `semantic_search_servers` | Natural language search over 3000+ servers using vector embeddings |

Resources are also exposed for agent consumption:
- `mcp://registry/curated` — Full curated server list as JSON
- `mcp://registry/status` — Current registry sync status

At initialization, agents receive a `status` field in `serverInfo` with live counts and index coverage.

## Project Structure

```
cmd/mcpengine/main.go     — Entry point, wiring all services
internal/
  api/server.go           — HTTP server, routes, middleware
  config/                 — Config CRUD with JSON file persistence
  configwriter/           — Agent discovery, atomic config writes, rollback
  database/               — SQLite schema and persistence
  inference/              — GitHub fetcher, LLM agent (chain), plan cache
  installation/           — Async install with log streaming
  lifecycle/              — Process lifecycle (start/stop/restart)
  mcpserver/              — MCP stdio protocol handler (JSON-RPC 2.0)
  monitoring/             — CPU/memory/logs/alerting
  paths/                  — XDG-compliant directory helpers
  registry/               — MCP server catalog, GitHub auto-sync, semantic index, REST handlers
  terminal/               — PTY install sessions, WebSocket streaming
gui/                      — React/TypeScript SPA (Vite)
electron/                 — Desktop wrapper (Electron)
```

## Configuration Files

MCP Engine can register servers with any of these AI agent configs:

- **Claude Code** — `~/.claude/claude_desktop_config.json` (`mcpServers`)
- **OpenCode** — `~/.config/opencode/config.json` (`mcp.servers`)
- **Codex CLI** — `~/.codex/config.json` (`mcpServers`)
- **Cursor** — `~/.cursor/mcp.json` (`mcpServers`)
- **Continue.dev** — `~/.continue/config.json` (`mcpServers`)
- **Windsurf** — `~/.codeium/windsurf/mcp_config.json` (`mcpServers`)
- **Kilo** — `~/.config/kilo/kilo.jsonc` (`mcp`, JSONC format)
- **Hermes CLI** — `~/.hermes/config.yaml` (`mcp_servers`, YAML format; registration uses `hermes mcp add` CLI)

## Building the Desktop App

```bash
# Build the backend binary
make build-all

# Package with Electron (requires electron-packager or electron-builder)
npx electron-packager . --platform=linux --arch=x64 \
  --out=dist --executableName=mcp-engine
```

The Electron app spawns the backend binary automatically and loads the GUI (or the dev server in development mode).
