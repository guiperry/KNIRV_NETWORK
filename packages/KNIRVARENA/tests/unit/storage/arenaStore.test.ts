/**
 * Baseline contract for src/storage/arenaStore.ts (round-7 unit A2).
 *
 * Pins the localStorage-backed behaviour that A1 must keep when the store moves to
 * IndexedDB: personal graphs by user id, cortex models with id/modelId dedup, agent
 * CRUD, preferences, the `knirv.arena.` key prefix, and tolerance of corrupt values.
 * Test-only: no production code is changed here.
 */
import { arenaStore } from '../../../src/storage/arenaStore';

const PREFIX = 'knirv.arena.';

const rawKey = (key: string): string | null => localStorage.getItem(PREFIX + key);

// jest/polyfills.ts replaces localStorage with a mock whose getItem always returns null,
// so the store would read nothing. This file installs a real in-memory Storage instead.
const installMemoryStorage = (): void => {
  const data = new Map<string, string>();
  const storage = {
    getItem: (key: string) => (data.has(key) ? (data.get(key) as string) : null),
    setItem: (key: string, value: string) => { data.set(key, String(value)); },
    removeItem: (key: string) => { data.delete(key); },
    clear: () => { data.clear(); },
    key: (index: number) => Array.from(data.keys())[index] ?? null,
    get length() { return data.size; }
  };
  Object.defineProperty(global, 'localStorage', { value: storage, writable: true, configurable: true });
};

beforeAll(() => {
  installMemoryStorage();
});

beforeEach(() => {
  localStorage.clear();
});

describe('arenaStore: personal graphs', () => {
  it('saves a graph under its userId and reads it back', async () => {
    await arenaStore.savePersonalGraph({ userId: 'u1', nodes: [{ id: 'n1' }] });

    await expect(arenaStore.getPersonalGraph('u1')).resolves.toEqual({
      userId: 'u1',
      nodes: [{ id: 'n1' }]
    });
  });

  it('keeps graphs for different users separate', async () => {
    await arenaStore.savePersonalGraph({ userId: 'u1', nodes: ['a'] });
    await arenaStore.savePersonalGraph({ userId: 'u2', nodes: ['b'] });

    await expect(arenaStore.getPersonalGraph('u1')).resolves.toMatchObject({ nodes: ['a'] });
    await expect(arenaStore.getPersonalGraph('u2')).resolves.toMatchObject({ nodes: ['b'] });
    await expect(arenaStore.getPersonalGraph('u3')).resolves.toBeNull();
  });

  it('files a graph without a userId under current_user', async () => {
    await arenaStore.savePersonalGraph({ nodes: [] });

    await expect(arenaStore.getPersonalGraph('current_user')).resolves.toEqual({ nodes: [] });
    expect(rawKey('personalGraph:current_user')).not.toBeNull();
  });

  it('overwrites the graph for the same userId', async () => {
    await arenaStore.savePersonalGraph({ userId: 'u1', version: 1 });
    await arenaStore.savePersonalGraph({ userId: 'u1', version: 2 });

    await expect(arenaStore.getPersonalGraph('u1')).resolves.toEqual({ userId: 'u1', version: 2 });
  });
});

describe('arenaStore: cortex models', () => {
  it('returns an empty list when nothing is stored', async () => {
    await expect(arenaStore.getAllArenaModels()).resolves.toEqual([]);
  });

  it('stores models and returns them all', async () => {
    await arenaStore.saveCortexModel({ id: 'm1', score: 0.5 });
    await arenaStore.saveCortexModel({ id: 'm2', score: 0.7 });

    const models = await arenaStore.getAllArenaModels();
    expect(models.map(m => m.id)).toEqual(['m1', 'm2']);
  });

  it('replaces a model that has the same id, keeping one record', async () => {
    await arenaStore.saveCortexModel({ id: 'm1', score: 0.5 });
    await arenaStore.saveCortexModel({ id: 'm1', score: 0.9 });

    const models = await arenaStore.getAllArenaModels();
    expect(models).toHaveLength(1);
    expect(models[0]).toMatchObject({ id: 'm1', score: 0.9 });
  });

  it('dedups by modelId when a model has no id', async () => {
    await arenaStore.saveCortexModel({ modelId: 'llama-x', score: 0.1 });
    await arenaStore.saveCortexModel({ modelId: 'llama-x', score: 0.2 });

    const models = await arenaStore.getAllArenaModels();
    expect(models).toHaveLength(1);
    expect(models[0]).toMatchObject({ modelId: 'llama-x', score: 0.2 });
  });

  it('treats an id and a modelId with the same value as one model', async () => {
    await arenaStore.saveCortexModel({ modelId: 'shared', score: 0.1 });
    await arenaStore.saveCortexModel({ id: 'shared', score: 0.3 });

    const models = await arenaStore.getAllArenaModels();
    expect(models).toHaveLength(1);
    expect(models[0]).toMatchObject({ id: 'shared', score: 0.3 });
  });

  it('appends models that carry neither id nor modelId (no dedup key)', async () => {
    await arenaStore.saveCortexModel({ score: 0.1 });
    await arenaStore.saveCortexModel({ score: 0.2 });

    await expect(arenaStore.getAllArenaModels()).resolves.toHaveLength(2);
  });
});

describe('arenaStore: agents', () => {
  it('createAgent assigns an agentId when none is given and stores the agent', async () => {
    const created = await arenaStore.createAgent({ name: 'scout' });

    expect(typeof created.agentId).toBe('string');
    expect(created.agentId).not.toBe('');
    expect(created.name).toBe('scout');
    await expect(arenaStore.getAgent(String(created.agentId))).resolves.toMatchObject({ name: 'scout' });
  });

  it('createAgent keeps a caller-supplied agentId', async () => {
    const created = await arenaStore.createAgent({ agentId: 'a-1', name: 'builder' });

    expect(created.agentId).toBe('a-1');
    await expect(arenaStore.getAgent('a-1')).resolves.toMatchObject({ name: 'builder' });
  });

  it('getAgent returns null for an unknown id', async () => {
    await expect(arenaStore.getAgent('missing')).resolves.toBeNull();
  });

  it('updateAgent merges the update and keeps the agentId', async () => {
    await arenaStore.createAgent({ agentId: 'a-2', name: 'old', status: 'idle' });

    const updated = await arenaStore.updateAgent('a-2', { status: 'running' });

    expect(updated).toMatchObject({ agentId: 'a-2', name: 'old', status: 'running' });
    await expect(arenaStore.getAgent('a-2')).resolves.toMatchObject({ status: 'running' });
  });

  it('updateAgent returns null for an unknown id and stores nothing', async () => {
    await expect(arenaStore.updateAgent('ghost', { status: 'x' })).resolves.toBeNull();
    await expect(arenaStore.listAgents()).resolves.toEqual([]);
  });

  it('listAgents and getAllAgents return the same agents', async () => {
    await arenaStore.createAgent({ agentId: 'a-3', name: 'one' });
    await arenaStore.createAgent({ agentId: 'a-4', name: 'two' });

    const listed = await arenaStore.listAgents();
    const all = await arenaStore.getAllAgents();
    expect(listed.map(a => a.agentId)).toEqual(['a-3', 'a-4']);
    expect(all).toEqual(listed);
  });

  it('deleteAgent removes the agent and reports whether it existed', async () => {
    await arenaStore.createAgent({ agentId: 'a-5', name: 'gone' });

    await expect(arenaStore.deleteAgent('a-5')).resolves.toBe(true);
    await expect(arenaStore.getAgent('a-5')).resolves.toBeNull();
    await expect(arenaStore.deleteAgent('a-5')).resolves.toBe(false);
  });
});

describe('arenaStore: preferences', () => {
  it('getPref returns the fallback when no value is stored', () => {
    expect(arenaStore.getPref('theme', 'dark')).toBe('dark');
  });

  it('setPref then getPref round-trips a JSON value', () => {
    arenaStore.setPref('layout', { columns: 3, dense: true });

    expect(arenaStore.getPref('layout', null)).toEqual({ columns: 3, dense: true });
  });

  it('removePref makes getPref fall back again', () => {
    arenaStore.setPref('theme', 'light');
    arenaStore.removePref('theme');

    expect(arenaStore.getPref('theme', 'dark')).toBe('dark');
  });
});

describe('arenaStore: storage contract', () => {
  it('writes every value under the knirv.arena. prefix', async () => {
    await arenaStore.savePersonalGraph({ userId: 'u9' });
    await arenaStore.saveCortexModel({ id: 'm9' });
    await arenaStore.createAgent({ agentId: 'a9' });
    arenaStore.setPref('p9', 1);

    expect(rawKey('personalGraph:u9')).not.toBeNull();
    expect(rawKey('cortexModels')).not.toBeNull();
    expect(rawKey('agents')).not.toBeNull();
    expect(rawKey('pref:p9')).not.toBeNull();
    // Nothing is written without the prefix.
    expect(localStorage.getItem('personalGraph:u9')).toBeNull();
  });

  it('reads a value that another module instance wrote (persists across loads)', async () => {
    await arenaStore.saveCortexModel({ id: 'persisted' });

    let reloaded: typeof arenaStore | undefined;
    jest.isolateModules(() => {
      reloaded = require('../../../src/storage/arenaStore').arenaStore as typeof arenaStore;
    });

    await expect(reloaded?.getAllArenaModels()).resolves.toEqual([{ id: 'persisted' }]);
  });

  it('treats a corrupt stored value as empty instead of throwing', async () => {
    localStorage.setItem(PREFIX + 'cortexModels', '{not json');
    localStorage.setItem(PREFIX + 'agents', '{not json');

    await expect(arenaStore.getAllArenaModels()).resolves.toEqual([]);
    await expect(arenaStore.listAgents()).resolves.toEqual([]);
  });

  it('initialize resolves and marks the store initialized', async () => {
    await expect(arenaStore.initialize()).resolves.toBeUndefined();
    expect(arenaStore.isInitialized()).toBe(true);
  });
});
