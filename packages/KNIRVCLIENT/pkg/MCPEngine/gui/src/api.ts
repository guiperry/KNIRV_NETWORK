const BASE = '/api/v1';

async function request<T>(url: string, options?: RequestInit): Promise<T> {
  const res = await fetch(`${BASE}${url}`, {
    headers: { 'Content-Type': 'application/json' },
    ...options,
  });
  if (!res.ok) {
    throw new Error(`API error: ${res.status} ${res.statusText}`);
  }
  return res.json();
}

export interface MCPServer {
  id: string;
  name: string;
  repo_url: string;
  server_type: string;
  install_path?: string;
  run_command?: string;
  status: string;
  installed_at?: string;
  updated_at?: string;
}

export interface Registration {
  server_id: string;
  agent_name: string;
  config_path: string;
  registered_at: string;
}

export interface AgentInfo {
  agent_name: string;
  config_path: string;
  found: boolean;
}

export interface MetricEntry {
  timestamp: string;
  cpu_percent: number;
  memory_mb: number;
  response_time_ms: number;
  throughput: number;
  success_rate: number;
}

export interface LogEntry {
  timestamp: string;
  level: string;
  message: string;
}

export interface AlertEntry {
  id: string;
  timestamp: string;
  severity: string;
  message: string;
  server_id: string;
  resolved: boolean;
}

export async function fetchServers(): Promise<MCPServer[]> {
  const data = await request<{ servers: MCPServer[] }>('/mcp/servers');
  return data.servers ?? [];
}

export interface RegistryServer {
  name: string;
  description: string;
  version: string;
  status: string;
  registry_url: string;
}

export async function fetchRegistryServers(): Promise<RegistryServer[]> {
  const data = await request<{ servers: RegistryServer[] }>('/mcp/servers/registry');
  return data.servers ?? [];
}

export interface SemanticSearchResult {
  name: string;
  description: string;
  version: string;
  registry_url: string;
  score: number;
}

export async function semanticSearchServers(query: string, limit = 10) {
  const params = new URLSearchParams({ q: query, limit: String(limit) });
  const res = await fetch(`${BASE}/mcp/servers/semantic-search?${params}`);
  if (!res.ok) throw new Error(await res.text());
  return res.json();
}

export async function analyzeServer(repoUrl: string) {
  return request('/mcp/servers/analyze', {
    method: 'POST',
    body: JSON.stringify({ repo_url: repoUrl }),
  });
}

export async function installServer(id: string) {
  return request(`/mcp/servers/${id}/install`, { method: 'POST' });
}

export async function getInstallStatus(id: string) {
  return request(`/mcp/servers/${id}/status`);
}

export async function startServer(id: string) {
  return request(`/mcp/servers/${id}/start`, { method: 'POST' });
}

export async function stopServer(id: string) {
  return request(`/mcp/servers/${id}/stop`, { method: 'POST' });
}

export async function restartServer(id: string) {
  return request(`/mcp/servers/${id}/restart`, { method: 'POST' });
}

export async function registerWithAgent(serverId: string, agentName: string) {
  return request(`/mcp/servers/${serverId}/register`, {
    method: 'POST',
    body: JSON.stringify({ agent_name: agentName }),
  });
}

export async function unregisterFromAgent(serverId: string, agentName: string) {
  return request(`/mcp/servers/${serverId}/register`, {
    method: 'DELETE',
    body: JSON.stringify({ agent_name: agentName }),
  });
}

export async function getRegistrations(serverId: string): Promise<Registration[]> {
  const data = await request<{ registrations: Registration[] }>(`/mcp/servers/${serverId}/registrations`);
  return data.registrations ?? [];
}

export async function listAgents(): Promise<AgentInfo[]> {
  const data = await request<{ agents: AgentInfo[] }>('/agents');
  return data.agents ?? [];
}

export async function rollbackAgent(agentName: string) {
  return request(`/agents/${agentName}/rollback`, { method: 'POST' });
}

interface BackendMetric {
  cpu_usage: number;
  memory_usage: number;
  response_time_ms: number;
  throughput_rps: number;
  success_rate: number;
  updated_at: string;
}

export async function fetchMetrics(): Promise<MetricEntry[]> {
  const data = await request<{ metrics: Record<string, BackendMetric> }>('/mcp/metrics');
  const entries = Object.values(data.metrics ?? {});
  return entries.map(m => ({
    timestamp: m.updated_at,
    cpu_percent: m.cpu_usage,
    memory_mb: Math.round(m.memory_usage / (1024 * 1024)),
    response_time_ms: m.response_time_ms,
    throughput: m.throughput_rps,
    success_rate: m.success_rate,
  }));
}

export async function fetchLogs(): Promise<LogEntry[]> {
  const data = await request<{ logs: LogEntry[] }>('/mcp/logs');
  return data.logs ?? [];
}

export async function fetchAlerts(): Promise<AlertEntry[]> {
  const data = await request<{ alerts: AlertEntry[] }>('/mcp/alerts');
  return data.alerts ?? [];
}

export async function resolveAlert(alertId: string) {
  return request(`/mcp/alerts/${alertId}/resolve`, { method: 'POST' });
}
