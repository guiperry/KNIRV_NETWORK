/**
 * Contract for src/storage/arenaStore.ts.
 *
 * Originally the round-7 A2 baseline against the localStorage backend (ARENA_STORE_TESTS).
 * Round-7 A1 (ARENA_STORE_IDB, r2) moves the backend to IndexedDB (Dexie, database
 * `knirv-arena`). The method-level cases are unchanged except createAgent, which keeps
 * the old append behaviour for a repeated agentId. The storage-internal cases are
 * rewritten, and the one-time migration from `knirv.arena.*` is covered, including a
 * partial failure followed by a retry. fake-indexeddb supplies IndexedDB under jsdom.
 */
import 'fake-indexeddb/auto';
import Dexie from 'dexie';
import { arenaStore, ARENA_DB_NAME } from '../../../src/storage/arenaStore';
import { deserialize, serialize } from 'v8';

// jest-environment-jsdom does not expose Node's structuredClone, and fake-indexeddb
// calls it on every put/add. Without it each write rejects with a ReferenceError that
// the store's tolerate() swallows, so every write-then-read test saw an empty store.
// Real browsers provide structuredClone; this is a test-environment shim only.
if (typeof (globalThis as { structuredClone?: unknown }).structuredClone !== 'function') {
  (globalThis as { structuredClone?: unknown }).structuredClone = (value: unknown) =>
    deserialize(serialize(value));
}

const PREFIX = 'knirv.arena.';

// Uses length/key(i) (not Object.keys), so it works with the in-memory Storage below.
const readLegacyKeys = (): string[] => {
  const keys: string[] = [];
  for (let i = 0; i < localStorage.length; i++) {
    const key = localStorage.key(i);
    if (key !== null && key.startsWith(PREFIX)) {
      keys.push(key);
    }
  }
  return keys;
};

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

/** A module instance with its own migration state, over the same IndexedDB database. */
const loadFreshStore = (): typeof arenaStore => {
  let fresh: typeof arenaStore | undefined;
  jest.isolateModules(() => {
    fresh = require('../../../src/storage/arenaStore').arenaStore as typeof arenaStore;
  });
  return fresh as typeof arenaStore;
};

beforeEach(async () => {
  localStorage.clear();
  await Dexie.delete(ARENA_DB_NAME);
});

afterEach(() => {
  jest.restoreAllMocks();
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

  it('createAgent with an existing agentId appends a second record, as before', async () => {
    await arenaStore.createAgent({ agentId: 'a-6', name: 'first' });
    await arenaStore.createAgent({ agentId: 'a-7', name: 'second' });
    await arenaStore.createAgent({ agentId: 'a-6', name: 'first-again' });

    const listed = await arenaStore.listAgents();
    expect(listed.map(a => a.agentId)).toEqual(['a-6', 'a-7', 'a-6']);
    await expect(arenaStore.getAgent('a-6')).resolves.toMatchObject({ name: 'first' });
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
  it('does not write the legacy localStorage keys', async () => {
    await arenaStore.savePersonalGraph({ userId: 'u9' });
    await arenaStore.saveCortexModel({ id: 'm9' });
    await arenaStore.createAgent({ agentId: 'a9' });
    arenaStore.setPref('p9', 1);

    expect(readLegacyKeys()).toEqual([]);
  });

  it('reads a value that another module instance wrote (persists across loads)', async () => {
    await arenaStore.saveCortexModel({ id: 'persisted' });

    const reloaded = loadFreshStore();

    await expect(reloaded.getAllArenaModels()).resolves.toEqual([{ id: 'persisted' }]);
  });

  it('initialize resolves and marks the store initialized', async () => {
    await expect(arenaStore.initialize()).resolves.toBeUndefined();
    expect(arenaStore.isInitialized()).toBe(true);
  });
});

describe('arenaStore: legacy localStorage migration', () => {
  it('copies owned legacy values into IndexedDB and removes only the copied keys', async () => {
    localStorage.setItem(PREFIX + 'personalGraph:u1', JSON.stringify({ userId: 'u1', nodes: ['x'] }));
    localStorage.setItem(PREFIX + 'cortexModels', JSON.stringify([{ id: 'm1' }, { modelId: 'm2' }]));
    localStorage.setItem(PREFIX + 'agents', JSON.stringify([{ agentId: 'a1', name: 'legacy' }]));
    localStorage.setItem(PREFIX + 'pref:theme', JSON.stringify('light'));
    // Owned by other modules (DVE staging, relay CLI key pins): must survive the migration.
    localStorage.setItem(PREFIX + 'dve.dve-1.err-1', JSON.stringify({ staged: true }));
    localStorage.setItem(PREFIX + 'relay.cliKey.pair-1', JSON.stringify({ kid: 'k1' }));

    const fresh = loadFreshStore();
    await fresh.initialize();

    await expect(fresh.getPersonalGraph('u1')).resolves.toEqual({ userId: 'u1', nodes: ['x'] });
    await expect(fresh.getAllArenaModels()).resolves.toEqual([{ id: 'm1' }, { modelId: 'm2' }]);
    await expect(fresh.listAgents()).resolves.toEqual([{ agentId: 'a1', name: 'legacy' }]);
    expect(fresh.getPref('theme', 'dark')).toBe('light');
    expect(readLegacyKeys().sort()).toEqual([PREFIX + 'dve.dve-1.err-1', PREFIX + 'relay.cliKey.pair-1']);
    expect(JSON.parse(localStorage.getItem(PREFIX + 'dve.dve-1.err-1') as string)).toEqual({ staged: true });
  });

  it('skips corrupt legacy values and leaves them in place', async () => {
    localStorage.setItem(PREFIX + 'cortexModels', '{not json');

    const fresh = loadFreshStore();
    await fresh.initialize();

    await expect(fresh.getAllArenaModels()).resolves.toEqual([]);
    expect(readLegacyKeys()).toEqual([PREFIX + 'cortexModels']);
  });

  it('imports legacy values only once', async () => {
    const first = loadFreshStore();
    await first.initialize();

    localStorage.setItem(PREFIX + 'cortexModels', JSON.stringify([{ id: 'late' }]));

    const second = loadFreshStore();
    await second.initialize();

    await expect(second.getAllArenaModels()).resolves.toEqual([]);
  });

  it('retries after a partial failure and keeps legacy keys until the copy succeeds', async () => {
    localStorage.setItem(PREFIX + 'personalGraph:u1', JSON.stringify({ userId: 'u1', nodes: ['x'] }));
    localStorage.setItem(PREFIX + 'cortexModels', JSON.stringify([{ id: 'm1' }]));
    jest.spyOn(console, 'warn').mockImplementation(() => undefined);

    // Fail the first personal-graph write only; every later write goes through.
    let failuresLeft = 1;
    const realPut = IDBObjectStore.prototype.put;
    jest
      .spyOn(IDBObjectStore.prototype, 'put')
      .mockImplementation(function (this: IDBObjectStore, value: unknown, key?: IDBValidKey) {
        if (this.name === 'personalGraphs' && failuresLeft > 0) {
          failuresLeft -= 1;
          throw new Error('simulated quota failure');
        }
        return realPut.call(this, value, key);
      });

    const fresh = loadFreshStore();
    await fresh.initialize(); // first migration attempt fails; initialize tolerates it

    expect(failuresLeft).toBe(0);
    expect(readLegacyKeys().sort()).toEqual([PREFIX + 'cortexModels', PREFIX + 'personalGraph:u1'].sort());

    // The next operation retries the migration and succeeds.
    await expect(fresh.getPersonalGraph('u1')).resolves.toEqual({ userId: 'u1', nodes: ['x'] });
    await expect(fresh.getAllArenaModels()).resolves.toEqual([{ id: 'm1' }]);
    expect(readLegacyKeys()).toEqual([]);
  });

  it('getPref reads a legacy preference synchronously, before the migration has run', async () => {
    localStorage.setItem(PREFIX + 'pref:theme', JSON.stringify('light'));

    const fresh = loadFreshStore();
    expect(fresh.getPref('theme', 'dark')).toBe('light');

    await fresh.initialize();
    expect(fresh.getPref('theme', 'dark')).toBe('light');
    expect(readLegacyKeys()).toEqual([]);
  });

  it('a legacy preference removed before the migration stays removed', async () => {
    localStorage.setItem(PREFIX + 'pref:theme', JSON.stringify('light'));

    const fresh = loadFreshStore();
    fresh.removePref('theme');
    expect(fresh.getPref('theme', 'dark')).toBe('dark');

    await fresh.initialize();
    expect(fresh.getPref('theme', 'dark')).toBe('dark');
  });
});
