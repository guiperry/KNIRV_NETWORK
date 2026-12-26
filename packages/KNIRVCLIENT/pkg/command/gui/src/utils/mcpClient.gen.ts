// Code generated from packages/KNIRVCLIENT/pkg/MCPEngine/openapi/mcpengine.openapi.yaml by scripts/mcp_contract/gen_client.py. DO NOT EDIT.
// Spec version 0.2.0. Base path /svc/mcp.

export const MCP_BASE = "/svc/mcp";

export type Json = Record<string, unknown> | unknown[] | string | number | boolean | null;

export class MCPApiError extends Error {
  constructor(public status: number, message: string) {
    super(message);
    this.name = 'MCPApiError';
  }
}

type Query = Record<string, string | number | boolean | undefined>;

async function call<T = Json>(method: string, path: string, query?: Query, body?: unknown): Promise<T> {
  let url = MCP_BASE + path;
  if (query) {
    const qs = new URLSearchParams();
    for (const [k, v] of Object.entries(query)) {
      if (v !== undefined) qs.set(k, String(v));
    }
    const s = qs.toString();
    if (s) url += '?' + s;
  }
  const init: RequestInit = { method, credentials: 'include', headers: {} as Record<string, string> };
  if (body !== undefined) {
    (init.headers as Record<string, string>)['Content-Type'] = 'application/json';
    init.body = JSON.stringify(body);
  }
  const res = await fetch(url, init);
  if (!res.ok) {
    let msg = res.statusText;
    try { const j = await res.json(); if (j && typeof j.error === 'string') msg = j.error; } catch { /* keep statusText */ }
    throw new MCPApiError(res.status, msg);
  }
  if (res.status === 204) return undefined as T;
  return (await res.json()) as T;
}

/** DELETE /agents/{agent}/servers/{id} — Undo registration for one agent, returns config diff */
export function unregisterServerFromAgent(agent: string, id: string): Promise<Json> {
  return call('DELETE', `/agents/${encodeURIComponent(agent)}/servers/${encodeURIComponent(id)}`, undefined, undefined);
}

/** GET /alerts — Alerts */
export function listAlerts(query?: { server_id?: string, status?: string }): Promise<Json> {
  return call('GET', `/alerts`, query, undefined);
}

/** POST /alerts/{id}/resolve — Resolve an alert */
export function resolveAlert(id: string): Promise<Json> {
  return call('POST', `/alerts/${encodeURIComponent(id)}/resolve`, undefined, undefined);
}

/** GET /configs — All per-server configs */
export function listServerConfigs(): Promise<Json> {
  return call('GET', `/configs`, undefined, undefined);
}

/** GET /jobs/{id} — Progress and state of an install or uninstall job (job id = server id) */
export function getJob(id: string): Promise<Json> {
  return call('GET', `/jobs/${encodeURIComponent(id)}`, undefined, undefined);
}

/** GET /logs — Logs */
export function getLogs(query?: { server_id?: string, level?: string, limit?: number }): Promise<Json> {
  return call('GET', `/logs`, query, undefined);
}

/** GET /metrics — Metrics, optionally per server */
export function getMetrics(query?: { server_id?: string }): Promise<Json> {
  return call('GET', `/metrics`, query, undefined);
}

/** GET /registry/status — Registry status (counts, last refresh, index state) */
export function getRegistryStatus(): Promise<Json> {
  return call('GET', `/registry/status`, undefined, undefined);
}

/** GET /servers — Browse, paginate, text search */
export function browseServers(query?: { q?: string, offset?: number, limit?: number, category?: string, type?: string, status?: string, tags?: string }): Promise<Json> {
  return call('GET', `/servers`, query, undefined);
}

/** POST /servers/analyze — Analyze a repository URL into an installation plan (cached) */
export function analyzeRepository(body: { repo_url: string, force?: boolean }): Promise<Json> {
  return call('POST', `/servers/analyze`, undefined, body);
}

/** GET /servers/running — Running list */
export function listRunningServers(): Promise<Json> {
  return call('GET', `/servers/running`, undefined, undefined);
}

/** GET /servers/search/semantic — Semantic search */
export function semanticSearchServers(query?: { q: string }): Promise<Json> {
  return call('GET', `/servers/search/semantic`, query, undefined);
}

/** POST /servers/sync — Re-sync the registry from upstream */
export function syncServers(): Promise<Json> {
  return call('POST', `/servers/sync`, undefined, undefined);
}

/** GET /servers/{id} — Detail (metadata, install state, run state) */
export function getServer(id: string): Promise<Json> {
  return call('GET', `/servers/${encodeURIComponent(id)}`, undefined, undefined);
}

/** GET /servers/{id}/capabilities — Tools, resources and prompts with schemas (probed from a fresh process) */
export function getServerCapabilities(id: string): Promise<Json> {
  return call('GET', `/servers/${encodeURIComponent(id)}/capabilities`, undefined, undefined);
}

/** GET /servers/{id}/config — Per-server run configuration */
export function getServerConfig(id: string): Promise<Json> {
  return call('GET', `/servers/${encodeURIComponent(id)}/config`, undefined, undefined);
}

/** PUT /servers/{id}/config — Update per-server run configuration */
export function updateServerConfig(id: string, body: unknown): Promise<Json> {
  return call('PUT', `/servers/${encodeURIComponent(id)}/config`, undefined, body);
}

/** PUT /servers/{id}/env — Set environment values for a server. Response carries names only, never values. */
export function setServerSecrets(id: string, body: Record<string, string>): Promise<Json> {
  return call('PUT', `/servers/${encodeURIComponent(id)}/env`, undefined, body);
}

/** POST /servers/{id}/install — Install, returns job ID */
export function installServer(id: string): Promise<Json> {
  return call('POST', `/servers/${encodeURIComponent(id)}/install`, undefined, undefined);
}

/** DELETE /servers/{id}/install — Uninstall, returns job ID */
export function uninstallServer(id: string): Promise<Json> {
  return call('DELETE', `/servers/${encodeURIComponent(id)}/install`, undefined, undefined);
}

/** POST /servers/{id}/plan — Plan an install (commands, env var names, ports) for a registry server */
export function planServerInstall(id: string): Promise<Json> {
  return call('POST', `/servers/${encodeURIComponent(id)}/plan`, undefined, undefined);
}

/** POST /servers/{id}/register — Register a server with agents (agents in body), returns config diff */
export function registerServerWithAgents(id: string, body: { agents: unknown[], env?: Record<string, string> }): Promise<Json> {
  return call('POST', `/servers/${encodeURIComponent(id)}/register`, undefined, body);
}

/** POST /servers/{id}/restart — Restart */
export function restartServer(id: string): Promise<Json> {
  return call('POST', `/servers/${encodeURIComponent(id)}/restart`, undefined, undefined);
}

/** POST /servers/{id}/start — Start */
export function startServer(id: string): Promise<Json> {
  return call('POST', `/servers/${encodeURIComponent(id)}/start`, undefined, undefined);
}

/** GET /servers/{id}/status — Install state of a server */
export function getInstallationStatus(id: string): Promise<Json> {
  return call('GET', `/servers/${encodeURIComponent(id)}/status`, undefined, undefined);
}

/** POST /servers/{id}/stop — Stop */
export function stopServer(id: string): Promise<Json> {
  return call('POST', `/servers/${encodeURIComponent(id)}/stop`, undefined, undefined);
}
