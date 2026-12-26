import axios, { AxiosInstance, AxiosError } from 'axios';
import { getKnirvServerUrl } from '../config/runtimeConfig';

export interface DVERequest {
  skillCode: string;
  failureContext: string;
  testCases?: DVETestCase[];
  priority?: number;
  requiredTEEType?: string;
}

export interface DVETestCase {
  id: string;
  input: string;
  expectedOutput: string;
  description: string;
}

export interface DVEResult {
  success: boolean;
  score: number;
  passed: boolean;
  output: string;
  executionTime: number;
  warnings?: string[];
  error?: string;
}

export interface DVETask {
  id: string;
  type: string;
  status: 'pending' | 'in_progress' | 'completed' | 'failed';
  priority: number;
  skillCode: string;
  failureContext: string;
  testCases: DVETestCase[];
  requiredTEEType?: string;
  assignedNodeID?: string;
  createdAt: number;
  completedAt?: number;
  result?: DVEResult;
}

export interface DVENode {
  id: string;
  name: string;
  status: 'online' | 'offline' | 'maintenance' | 'error';
  teeType: string;
  reputationScore: number;
  location: string;
  capabilities: string[];
}

export interface DVEValidationResponse {
  taskId: string;
  result: DVEResult;
  nodeId: string;
  timestamp: number;
}

export interface CDEEnvironment {
  id: string;
  name: string;
  userId: string;
  status: 'creating' | 'running' | 'stopped' | 'suspended' | 'terminated' | 'error';
  environmentType: 'general' | 'python' | 'nodejs' | 'go' | 'rust' | 'java' | 'docker' | 'kubernetes';
  baseImage: string;
  workspacePath: string;
  containerId?: string;
  ipAddress?: string;
  ports?: Record<string, number>;
  resources?: CDEResources;
}

export interface CDEResources {
  cpuCores: number;
  memoryBytes: number;
  diskBytes: number;
  cpuLimit: number;
  memoryLimit: number;
  diskLimit: number;
}

export interface CDESession {
  id: string;
  environmentId: string;
  userId: string;
  status: 'active' | 'idle' | 'expired' | 'terminated';
  connectionType: 'ssh' | 'websocket' | 'vnc';
  connectionInfo?: Record<string, string>;
  expiresAt: number;
}

export interface CDESandboxRequest {
  code: string;
  language: string;
  testCases?: CDETestCase[];
  maxExecutionTime?: number;
  constraints?: CDEConstraint[];
}

export interface CDETestCase {
  input: string;
  expectedOutput: string;
  description?: string;
}

export interface CDEConstraint {
  type: 'time_limit' | 'memory_limit' | 'network_access' | 'file_system';
  value: string;
}

export interface CDESandboxResult {
  success: boolean;
  output: string;
  errors?: string[];
  executionTime: number;
  constraintsSatisfied: boolean;
  violations?: string[];
  testResults?: CDETestResult[];
}

export interface CDETestResult {
  testCaseId: string;
  passed: boolean;
  actualOutput: string;
  expectedOutput: string;
  executionTime: number;
}

export type NetworkIdeaType = 'asset' | 'characteristic' | 'attribute' | 'innovation' | 'improvement' | 'feature';

/**
 * One idea capture for `POST /api/idea-nodes` (T-244 I5, design §3.1).
 * The Connection fields are the authorisation; the server derives the owner
 * Cortex and the capturing Stem from the Connection row, never from here.
 */
export interface NetworkIdeaInput {
  idea_type: NetworkIdeaType;
  description: string;
  feasibility_data?: unknown;
  /** T-231 Connection id. */
  connection_id?: string;
  /** The Connection's Stem (I1 checks it against the row). */
  stem_id?: string;
  /** Base64 grant bound to the Connection, when the caller presents one. */
  grant?: string;
  repo_path?: string;
  repo_id?: string;
  symbols?: string[];
  /** Display and audit only; `arena` from this client. */
  source?: 'phone' | 'cli' | 'arena';
}

export interface KNIRVSERVERConfig {
  baseUrl: string;
  apiKey?: string;
  timeout: number;
  retryAttempts: number;
}

// Testnet unless KNIRVSERVER runs with -prod; see config/runtimeConfig.
const getDefaultBaseUrl = (): string => getKnirvServerUrl();

const DEFAULT_KNIRV_SERVER_CONFIG: KNIRVSERVERConfig = {
  baseUrl: getDefaultBaseUrl(),
  timeout: 30000,
  retryAttempts: 3,
};

export class KNIRVSERVERClient {
  private client: AxiosInstance;
  private config: KNIRVSERVERConfig;
  private isConnected: boolean = false;

  constructor(config: Partial<KNIRVSERVERConfig> = {}) {
    this.config = { ...DEFAULT_KNIRV_SERVER_CONFIG, ...config };

    this.client = axios.create({
      baseURL: this.config.baseUrl,
      timeout: this.config.timeout,
      headers: {
        'Content-Type': 'application/json',
        ...(this.config.apiKey && { 'Authorization': `Bearer ${this.config.apiKey}` }),
      },
    });

    this.setupInterceptors();
  }

  private setupInterceptors(): void {
    this.client.interceptors.response.use(
      (response) => {
        this.isConnected = true;
        return response;
      },
      (error: AxiosError) => {
        if (error.code === 'ECONNREFUSED' || error.code === 'ERR_NETWORK') {
          this.isConnected = false;
          console.warn('KNIRVSERVER: Connection lost');
        }
        return Promise.reject(error);
      }
    );
  }

  public async healthCheck(): Promise<boolean> {
    try {
      const response = await this.client.get('/api/dve-nodes/health');
      this.isConnected = true;
      return response.status === 200;
    } catch {
      this.isConnected = false;
      return false;
    }
  }

  public isServerConnected(): boolean {
    return this.isConnected;
  }

  public updateConfig(config: Partial<KNIRVSERVERConfig>): void {
    this.config = { ...this.config, ...config };
    this.client.defaults.baseURL = this.config.baseUrl;
    this.client.defaults.timeout = this.config.timeout;
    if (config.apiKey) {
      this.client.defaults.headers['Authorization'] = `Bearer ${config.apiKey}`;
    }
  }

  public getConfig(): KNIRVSERVERConfig {
    return { ...this.config };
  }

  // DVE Methods

  public async validateWithDVE(request: DVERequest): Promise<DVEResult> {
    try {
      const response = await this.client.post<DVEResult>(
        '/api/dve-nodes/tasks/validate',
        request
      );
      return response.data;
    } catch (error) {
      return this.handleDVEError(error, request);
    }
  }

  private async handleDVEError(error: unknown, _request: DVERequest): Promise<DVEResult> {
    if (axios.isAxiosError(error)) {
      console.error('DVE validation error:', error.message);

      if (error.response?.status === 401) {
        throw new Error('Authentication required for DVE validation');
      }

      if (error.response?.status === 503) {
        throw new Error('DVE service unavailable — no DVE nodes available');
      }
    }

    throw new Error(`DVE validation failed: ${error instanceof Error ? error.message : 'unknown error'}`);
  }

  public async submitValidationResult(taskId: string, result: DVEResult): Promise<boolean> {
    try {
      await this.client.post(`/api/dve-nodes/tasks/${taskId}/result`, result);
      return true;
    } catch (error) {
      console.error('Failed to submit validation result:', error);
      return false;
    }
  }

  public async getDVETasks(status?: string): Promise<DVETask[]> {
    try {
      const params = status ? { status } : {};
      const response = await this.client.get<DVETask[]>('/api/dve-nodes/tasks', { params });
      return response.data;
    } catch (error) {
      console.error('Failed to get DVE tasks:', error);
      return [];
    }
  }

  public async allocateDVETask(request: DVERequest): Promise<DVETask | null> {
    try {
      const response = await this.client.post<DVETask>('/api/dve-nodes/tasks/allocate', request);
      return response.data;
    } catch (error) {
      console.error('Failed to allocate DVE task:', error);
      return null;
    }
  }

  public async getDVENodes(): Promise<DVENode[]> {
    try {
      const response = await this.client.get<DVENode[]>('/api/dve-nodes/nodes');
      return response.data;
    } catch (error) {
      console.error('Failed to get DVE nodes:', error);
      return [];
    }
  }

  public async getDVENodeMetrics(nodeId: string): Promise<Record<string, unknown> | null> {
    try {
      const response = await this.client.get(`/api/dve-nodes/nodes/${nodeId}/metrics`);
      return response.data;
    } catch (error) {
      console.error('Failed to get DVE node metrics:', error);
      return null;
    }
  }

  // CDE Methods

  public async createCDEEnvironment(
    name: string,
    envType: string,
    config?: Record<string, unknown>
  ): Promise<CDEEnvironment | null> {
    try {
      const response = await this.client.post<CDEEnvironment>('/cde/environments', {
        name,
        environmentType: envType,
        config,
      });
      return response.data;
    } catch (error) {
      console.error('Failed to create CDE environment:', error);
      return null;
    }
  }

  public async getCDEEnvironments(): Promise<CDEEnvironment[]> {
    try {
      const response = await this.client.get<CDEEnvironment[]>('/cde/environments');
      return response.data;
    } catch (error) {
      console.error('Failed to get CDE environments:', error);
      return [];
    }
  }

  public async getCDEEnvironment(envId: string): Promise<CDEEnvironment | null> {
    try {
      const response = await this.client.get<CDEEnvironment>(`/cde/environments/${envId}`);
      return response.data;
    } catch (error) {
      console.error('Failed to get CDE environment:', error);
      return null;
    }
  }

  public async deleteCDEEnvironment(envId: string): Promise<boolean> {
    try {
      await this.client.delete(`/cde/environments/${envId}`);
      return true;
    } catch (error) {
      console.error('Failed to delete CDE environment:', error);
      return false;
    }
  }

  public async startCDEEnvironment(envId: string): Promise<boolean> {
    try {
      await this.client.post(`/cde/environments/${envId}/start`);
      return true;
    } catch (error) {
      console.error('Failed to start CDE environment:', error);
      return false;
    }
  }

  public async stopCDEEnvironment(envId: string): Promise<boolean> {
    try {
      await this.client.post(`/cde/environments/${envId}/stop`);
      return true;
    } catch (error) {
      console.error('Failed to stop CDE environment:', error);
      return false;
    }
  }

  public async createCDESession(
    envId: string,
    connectionType: 'ssh' | 'websocket' | 'vnc' = 'websocket'
  ): Promise<CDESession | null> {
    try {
      const response = await this.client.post<CDESession>('/cde/sessions', {
        environmentId: envId,
        connectionType,
      });
      return response.data;
    } catch (error) {
      console.error('Failed to create CDE session:', error);
      return null;
    }
  }

  public async getCDESessions(): Promise<CDESession[]> {
    try {
      const response = await this.client.get<CDESession[]>('/cde/sessions');
      return response.data;
    } catch (error) {
      console.error('Failed to get CDE sessions:', error);
      return [];
    }
  }

  public async validateWithCDE(request: CDESandboxRequest): Promise<CDESandboxResult> {
    try {
      const response = await this.client.post<CDESandboxResult>('/cde/sandbox/validate', request);
      return response.data;
    } catch (error) {
      return this.handleCDEError(error, request);
    }
  }

  private handleCDEError(error: unknown, _request: CDESandboxRequest): CDESandboxResult {
    if (axios.isAxiosError(error)) {
      console.error('CDE validation error:', error.message);

      if (error.response?.status === 401) {
        throw new Error('Authentication required for CDE validation');
      }

      if (error.response?.status === 503) {
        throw new Error('CDE service unavailable');
      }
    }

    throw new Error(`CDE validation failed: ${error instanceof Error ? error.message : 'unknown error'}`);
  }

  // Cognitive Engine Integration

  public async reportCognitiveMetrics(metrics: Record<string, unknown>): Promise<boolean> {
    try {
      await this.client.post('/api/cognitive/report-metrics', metrics);
      return true;
    } catch (error) {
      console.error('Failed to report cognitive metrics:', error);
      return false;
    }
  }

  public async getCognitiveState(): Promise<Record<string, unknown> | null> {
    try {
      const response = await this.client.get('/api/cognitive/state');
      return response.data;
    } catch (error) {
      console.error('Failed to get cognitive state:', error);
      return null;
    }
  }

  public async submitGuardrailViolation(
    violation: Record<string, unknown>
  ): Promise<boolean> {
    try {
      await this.client.post('/api/cognitive/guardrail-violation', violation);
      return true;
    } catch (error) {
      console.error('Failed to submit guardrail violation:', error);
      return false;
    }
  }

  /**
   * Contribute one test to the error node a developer (or their agent) is
   * resolving. An error node's first 8 contributed tests seal into its suite:
   * the same tests grade the swarm's solutions and gate the skill's badge
   * (an agent earns the badge by passing all 8). The author is the signed-in
   * KNIRVSERVER user; `expected` is never shown back to test-takers.
   */
  public async contributeErrorNodeTest(
    errorNodeId: string,
    test: ErrorNodeTestContribution
  ): Promise<ErrorNodeTestSuite> {
    const response = await this.client.post<{ success: boolean; data: ErrorNodeTestSuite; error?: string }>(
      `/api/error-node-tests/${encodeURIComponent(errorNodeId)}`,
      test
    );
    return response.data.data;
  }

  /**
   * Register an error on the network KNIRVGRAPH (via KNIRVSERVER) and return
   * its canonical error-node id. Resolver attribution keys in `context` are
   * stripped server-side; the signed-in user is recorded as the submitter.
   */
  public async registerNetworkErrorNode(error: {
    error_type: string;
    description: string;
    context?: Record<string, unknown>;
    severity?: number;
  }): Promise<string> {
    const response = await this.client.post<{ success: boolean; data: { error_node_id: string } }>('/api/error-nodes', error);
    return response.data.data.error_node_id;
  }

  /**
   * Register an error and return the full outcome (DVE-U25). `role` and
   * `originatorDveId` come from the server duplicate protocol; until the
   * endpoint returns them, role is null. Unknown role values become null.
   * Throws when the response carries no error_node_id (no silent undefined).
   */
  public async registerNetworkErrorNodeOutcome(error: {
    error_type: string;
    description: string;
    context?: Record<string, unknown>;
    severity?: number;
    source_ref?: Record<string, unknown>;
    announcement_ref?: string;
  }): Promise<{
    errorNodeId: string;
    role: 'originator' | 'witness' | null;
    originatorDveId: string | null;
    announcementRef: string | null;
  }> {
    const response = await this.client.post<{ success: boolean; data: Record<string, unknown> }>('/api/error-nodes', error);
    const data = response.data.data ?? {};
    const errorNodeId = data.error_node_id;
    if (typeof errorNodeId !== 'string' || errorNodeId === '') {
      throw new Error('registerNetworkErrorNode: response has no error_node_id');
    }
    const role = data.role === 'originator' || data.role === 'witness' ? data.role : null;
    return {
      errorNodeId,
      role,
      originatorDveId: typeof data.originator_dve_id === 'string' ? data.originator_dve_id : null,
      announcementRef: typeof data.announcement_ref === 'string' ? data.announcement_ref : null
    };
  }

  /** Context node on the network KNIRVGRAPH (§3.6). */
  public async registerNetworkContextNode(context: {
    context_type: 'mcp_server' | 'api_endpoint' | 'tool';
    description: string;
    mcp_server_info?: Record<string, unknown>;
    category?: string;
    capability_slice?: unknown;
  }): Promise<string> {
    const response = await this.client.post<{ success: boolean; data: { context_node_id: string } }>(
      '/api/context-nodes',
      context
    );
    return response.data.data.context_node_id;
  }

  /**
   * Idea node on the network KNIRVGRAPH (§3.6, T-244 I5).
   *
   * The Connection is the authorisation: `connection_id` and the Connection's
   * `stem_id` (plus the bound `grant`, base64, when presented) go in the body,
   * and the server derives the owner Cortex and the capturing Stem from the
   * Connection row (design §3.1). The client never sends an owner.
   *
   * `repo_path`, `repo_id` and `symbols` tie the idea to a project;
   * `source` is display/audit only (`phone`, `cli`, `arena`).
   */
  public async registerNetworkIdeaNode(idea: NetworkIdeaInput): Promise<string> {
    // An allow-list, not a spread: an owner or any other extra field on the
    // input object is never sent.
    const body: Record<string, unknown> = {
      idea_type: idea.idea_type,
      description: idea.description,
      ...(idea.feasibility_data !== undefined ? { feasibility_data: idea.feasibility_data } : {}),
      ...(idea.connection_id ? { connection_id: idea.connection_id } : {}),
      ...(idea.stem_id ? { stem_id: idea.stem_id } : {}),
      ...(idea.grant ? { grant: idea.grant } : {}),
      ...(idea.repo_path ? { repo_path: idea.repo_path } : {}),
      ...(idea.repo_id ? { repo_id: idea.repo_id } : {}),
      ...(idea.symbols && idea.symbols.length > 0 ? { symbols: idea.symbols } : {}),
      ...(idea.source ? { source: idea.source } : {}),
    };
    const response = await this.client.post<{ success: boolean; data: { idea_node_id: string } }>(
      '/api/idea-nodes',
      body
    );
    return response.data.data.idea_node_id;
  }

  /**
   * Submit TRL dataset records for a network error node (§3.2). The server
   * encodes them to NRV brackets in KNIRVBASE and returns what was added.
   */
  public async submitErrorNodeDataset(errorNodeId: string, format: ArenaDatasetFormat, records: unknown[]): Promise<ArenaDatasetSubmission> {
    const response = await this.client.post<{ success: boolean; data: ArenaDatasetSubmission }>(
      `/api/error-nodes/${encodeURIComponent(errorNodeId)}/datasets`,
      { format, records }
    );
    return response.data.data;
  }

  /** Datasets stored for a network error node (manifests only). */
  public async listErrorNodeDatasets(errorNodeId: string): Promise<ArenaDatasetInfo[]> {
    const response = await this.client.get<{ success: boolean; data: ArenaDatasetInfo[] }>(
      `/api/error-nodes/${encodeURIComponent(errorNodeId)}/datasets`
    );
    return response.data.data;
  }

  /** The error node's suite as test-takers see it (no expected values). */
  public async getErrorNodeTests(errorNodeId: string): Promise<ErrorNodeTestSuite | null> {
    try {
      const response = await this.client.get<{ success: boolean; data: ErrorNodeTestSuite }>(
        `/api/error-node-tests/${encodeURIComponent(errorNodeId)}`
      );
      return response.data.data;
    } catch (error) {
      if ((error as AxiosError).response?.status === 404) return null;
      throw error;
    }
  }
}

export type ArenaDatasetFormat =
  | 'language-modeling'
  | 'prompt-only'
  | 'prompt-completion'
  | 'preference'
  | 'conversational-preference';

export interface ArenaDatasetSubmission {
  error_node_id: string;
  format: ArenaDatasetFormat;
  records: number;
  names: string[];
  datasets: Array<{ frame_ids: string[]; submitted_by: string; submitted_at: string; records: number; brackets: number }>;
}

export interface ArenaDatasetInfo {
  error_node_id: string;
  name: string;
  format: ArenaDatasetFormat;
  embedder: string;
  records: number;
  brackets: number;
  updated_at: string;
}

/** One KNIRVARENA-authored test for an error node (input → expected). */
export interface ErrorNodeTestContribution {
  id: string;
  name?: string;
  description?: string;
  input: string;
  expected: string;
  /** How expected is compared; defaults to 'exact'. */
  assertion?: 'exact' | 'contains' | 'not_contains' | 'regex';
  case_sensitive?: boolean;
}

export interface ErrorNodeTestSuite {
  error_node_id: string;
  tests: Array<{ id: string; name: string; description?: string; input: string; author_id: string }>;
  status: 'collecting' | 'sealed';
  required: number;
  version: number;
  suite_hash?: string;
}

let knirvServerClientInstance: KNIRVSERVERClient | null = null;

export const getKNIRVSERVERClient = (
  config?: Partial<KNIRVSERVERConfig>
): KNIRVSERVERClient => {
  if (!knirvServerClientInstance) {
    knirvServerClientInstance = new KNIRVSERVERClient(config);
  }
  return knirvServerClientInstance;
};

export default getKNIRVSERVERClient;
