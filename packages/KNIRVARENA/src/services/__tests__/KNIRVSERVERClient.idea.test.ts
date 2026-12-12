import { describe, it, expect, beforeEach, jest } from '@jest/globals';

const mockAxiosInstance = {
  get: jest.fn(),
  post: jest.fn(),
  delete: jest.fn(),
  put: jest.fn(),
  defaults: {
    headers: { common: {} },
  },
  interceptors: {
    response: { use: jest.fn((fn) => fn) },
    request: { use: jest.fn((fn) => fn) },
  },
};

jest.mock('axios', () => ({
  create: jest.fn<() => typeof mockAxiosInstance>(() => mockAxiosInstance),
  isAxiosError: jest.fn<() => boolean>(() => false),
  default: jest.fn<() => typeof mockAxiosInstance>(() => mockAxiosInstance),
}));

import { KNIRVSERVERClient } from '../KNIRVSERVERClient';

describe('KNIRVSERVERClient idea capture (T-244 I5)', () => {
  let client: KNIRVSERVERClient;

  beforeEach(() => {
    jest.clearAllMocks();
    client = new KNIRVSERVERClient({ baseUrl: 'http://localhost:8082' });
    (mockAxiosInstance.post as any).mockResolvedValue({
      data: { success: true, data: { idea_node_id: 'idea-1' } },
    } as any);
  });

  const postedBody = (): Record<string, unknown> => (mockAxiosInstance.post as any).mock.calls[0][1];

  it('TestRegisterNetworkIdeaNodeSendsRepoFields', async () => {
    await client.registerNetworkIdeaNode({
      idea_type: 'feature',
      description: 'repo-aware capture',
      repo_path: '/home/dev/project',
      repo_id: 'github.com/knirv/project',
      symbols: ['registerNetworkIdeaNode', 'NetworkIdeaInput'],
    });

    expect(mockAxiosInstance.post).toHaveBeenCalledWith(
      '/api/idea-nodes',
      expect.objectContaining({
        repo_path: '/home/dev/project',
        repo_id: 'github.com/knirv/project',
        symbols: ['registerNetworkIdeaNode', 'NetworkIdeaInput'],
      })
    );
    // Absent optional fields are omitted, never sent empty.
    expect(postedBody()).not.toHaveProperty('connection_id');
    expect(postedBody()).not.toHaveProperty('source');
  });

  it('TestRegisterNetworkIdeaNodeSendsConnectionAuth', async () => {
    await client.registerNetworkIdeaNode({
      idea_type: 'improvement',
      description: 'authenticated capture',
      connection_id: 'conn-1',
      stem_id: 'stem-1',
      grant: 'Z3JhbnQ=',
      source: 'arena',
    });

    expect(mockAxiosInstance.post).toHaveBeenCalledWith(
      '/api/idea-nodes',
      expect.objectContaining({
        connection_id: 'conn-1',
        stem_id: 'stem-1',
        grant: 'Z3JhbnQ=',
        source: 'arena',
      })
    );
  });

  it('TestRegisterNetworkIdeaNodeNeverSendsAnOwner', async () => {
    const withOwner = {
      idea_type: 'feature' as const,
      description: 'owner smuggled in',
      connection_id: 'conn-1',
      submitted_by: 'cortex-attacker',
      owner_cortex_id: 'cortex-attacker',
      captured_by_stem_id: 'stem-attacker',
      visibility: 'public',
    };

    const id = await client.registerNetworkIdeaNode(withOwner);

    expect(id).toBe('idea-1');
    const body = postedBody();
    expect(body).not.toHaveProperty('submitted_by');
    expect(body).not.toHaveProperty('owner_cortex_id');
    expect(body).not.toHaveProperty('captured_by_stem_id');
    expect(body).not.toHaveProperty('visibility');
  });

  it('TestRegisterNetworkIdeaNodeReturnsTheServerID', async () => {
    const id = await client.registerNetworkIdeaNode({ idea_type: 'asset', description: 'x' });

    expect(id).toBe('idea-1');
    expect(mockAxiosInstance.post).toHaveBeenCalledTimes(1);
  });
});
