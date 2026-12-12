/**
 * arenaStore: browser-owned arena data (round-7 A1, IndexedDB backend).
 *
 * Server-authoritative data (error nodes, error-node tests, .nrv
 * datasets, badges) lives in KNIRVSERVER; this store holds only what
 * the browser owns: the personal graph, trained cortex models, agent
 * configs and local preferences.
 *
 * Backend: IndexedDB via Dexie, database `knirv-arena`. The public API is
 * unchanged from the localStorage version: agents keep insertion order, and
 * createAgent with an existing agentId appends a second record, as before.
 * Preferences stay synchronous (getPref/setPref/removePref) through an
 * in-memory cache that is loaded on first use and written through to IndexedDB.
 *
 * Migration: on first use, the legacy `knirv.arena.*` localStorage keys this
 * store owns (`personalGraph:*`, `cortexModels`, `agents`, `pref:*`) are copied
 * into IndexedDB and a flag in the `meta` table prevents a second import. Only
 * the keys that were copied are removed from localStorage; keys that failed to
 * parse or were superseded are left in place. Other `knirv.arena.*` keys (DVE
 * staging, relay CLI key pins) belong to other modules and are never read or
 * removed here. Until the preference cache is loaded, getPref falls back to the
 * legacy key for that preference.
 */
import Dexie, { type Table } from 'dexie';

export const ARENA_DB_NAME = 'knirv-arena';

const LEGACY_PREFIX = 'knirv.arena.';
const GRAPH_PREFIX = 'personalGraph:';
const PREF_PREFIX = 'pref:';
const MIGRATION_KEY = 'legacyLocalStorageMigrated';

type Json = Record<string, unknown>;
type AgentRecord = Record<string, unknown> & { agentId?: string };

interface GraphRow {
  userId: string;
  graph: Json;
}

interface ModelRow {
  seq?: number; // auto-increment: insertion order
  dedupKey: string | null; // id ?? modelId; null means no dedup
  model: Json;
}

interface AgentRow {
  seq?: number; // auto-increment: insertion order, duplicates allowed
  agentId: string;
  agent: AgentRecord;
}

interface PrefRow {
  key: string;
  value: unknown;
}

interface MetaRow {
  key: string;
  value: unknown;
}

class ArenaDb extends Dexie {
  personalGraphs!: Table<GraphRow, string>;
  cortexModels!: Table<ModelRow, number>;
  agents!: Table<AgentRow, number>;
  prefs!: Table<PrefRow, string>;
  meta!: Table<MetaRow, string>;

  constructor() {
    super(ARENA_DB_NAME);
    this.version(1).stores({
      personalGraphs: 'userId',
      cortexModels: '++seq, dedupKey',
      agents: '++seq, agentId',
      prefs: 'key',
      meta: 'key'
    });
  }
}

const db = new ArenaDb();

const isRecord = (value: unknown): value is Json =>
  typeof value === 'object' && value !== null && !Array.isArray(value);

const dedupKeyOf = (model: Json): string | null => {
  const id = String(model.id ?? model.modelId ?? '');
  return id ? id : null;
};

const agentIdOf = (record: AgentRecord): string =>
  String(record.agentId ?? Math.random().toString(36));

/** Run a storage operation; on failure, return the fallback (storage unavailable or quota). */
const tolerate = async <T>(fallback: T, op: () => Promise<T>): Promise<T> => {
  try {
    return await op();
  } catch (error) {
    console.warn('arenaStore: storage operation failed', error);
    return fallback;
  }
};

const isOwnedLegacyKey = (key: string): boolean =>
  key === 'cortexModels' ||
  key === 'agents' ||
  key.startsWith(GRAPH_PREFIX) ||
  key.startsWith(PREF_PREFIX);

const readLegacyEntries = (): Array<{ fullKey: string; raw: string }> => {
  const entries: Array<{ fullKey: string; raw: string }> = [];
  try {
    for (let i = 0; i < localStorage.length; i++) {
      const fullKey = localStorage.key(i);
      if (fullKey && fullKey.startsWith(LEGACY_PREFIX) && isOwnedLegacyKey(fullKey.slice(LEGACY_PREFIX.length))) {
        const raw = localStorage.getItem(fullKey);
        if (raw !== null) entries.push({ fullKey, raw });
      }
    }
  } catch {
    /* storage unavailable */
  }
  return entries;
};

const parseJson = (raw: string): unknown => {
  try {
    return JSON.parse(raw);
  } catch {
    return undefined; // corrupt legacy value: not copied, left in place
  }
};

// Preferences: synchronous reads from this cache. `touchedPrefs` keeps a
// preference set or removed before the migration finished from being
// overwritten by an older value. `prefsLoaded` is false until the cache holds
// everything the migration can see; until then getPref reads the legacy key.
const prefCache = new Map<string, unknown>();
const touchedPrefs = new Set<string>();
let prefsLoaded = false;

const readLegacyPref = (key: string): unknown => {
  try {
    const raw = localStorage.getItem(LEGACY_PREFIX + PREF_PREFIX + key);
    return raw === null ? undefined : parseJson(raw);
  } catch {
    return undefined;
  }
};

const putCortexModel = async (model: Json): Promise<void> => {
  const dedupKey = dedupKeyOf(model);
  if (dedupKey !== null) {
    await db.cortexModels.where('dedupKey').equals(dedupKey).delete();
  }
  await db.cortexModels.add({ dedupKey, model });
};

/** Copy the owned legacy values; returns the localStorage keys that were copied. */
const copyLegacyValues = async (): Promise<string[]> => {
  const copied: string[] = [];

  for (const { fullKey, raw } of readLegacyEntries()) {
    const key = fullKey.slice(LEGACY_PREFIX.length);
    const value = parseJson(raw);

    if (key.startsWith(GRAPH_PREFIX) && isRecord(value)) {
      await db.personalGraphs.put({ userId: key.slice(GRAPH_PREFIX.length), graph: value });
      copied.push(fullKey);
    } else if (key === 'cortexModels' && Array.isArray(value)) {
      // Rewritten whole: nothing reaches IndexedDB before the migration
      // (every operation awaits it), so clearing here is safe and makes a
      // retry idempotent.
      await db.transaction('rw', db.cortexModels, async () => {
        await db.cortexModels.clear();
        for (const model of value) {
          if (isRecord(model)) await putCortexModel(model);
        }
      });
      copied.push(fullKey);
    } else if (key === 'agents' && Array.isArray(value)) {
      await db.transaction('rw', db.agents, async () => {
        await db.agents.clear();
        for (const record of value as AgentRecord[]) {
          if (!isRecord(record)) continue;
          const agentId = agentIdOf(record);
          await db.agents.add({ agentId, agent: { ...record, agentId } });
        }
      });
      copied.push(fullKey);
    } else if (key.startsWith(PREF_PREFIX) && value !== null && value !== undefined) {
      const prefKey = key.slice(PREF_PREFIX.length);
      // Superseded by a write made before the migration: not copied, left in place.
      if (touchedPrefs.has(prefKey)) continue;
      await db.prefs.put({ key: prefKey, value });
      copied.push(fullKey);
    }
  }

  return copied;
};

const removeLegacyKeys = (fullKeys: string[]): void => {
  for (const fullKey of fullKeys) {
    try {
      localStorage.removeItem(fullKey);
    } catch {
      /* storage unavailable */
    }
  }
};

const loadPrefsIntoCache = async (): Promise<void> => {
  const rows = await db.prefs.toArray();
  for (const row of rows) {
    if (!touchedPrefs.has(row.key)) prefCache.set(row.key, row.value);
  }
};

const migrateOnce = async (): Promise<void> => {
  const done = await db.meta.get(MIGRATION_KEY);
  if (!done) {
    const copied = await copyLegacyValues();
    // Flag first: a crash between the two steps leaves keys behind, never lost data.
    await db.meta.put({ key: MIGRATION_KEY, value: true });
    removeLegacyKeys(copied);
  }
  await loadPrefsIntoCache();
  prefsLoaded = true;
};

let migration: Promise<void> | null = null;

/** Open the database and run the one-time migration. Safe to call repeatedly. */
const ready = async (): Promise<void> => {
  if (!db.isOpen()) await db.open();
  if (!migration) {
    migration = migrateOnce().catch(error => {
      migration = null; // retry on the next operation
      throw error;
    });
  }
  await migration;
};

let warmStarted = false;

/** Start loading the preference cache once, so later synchronous reads see stored values. */
const warm = (): void => {
  if (warmStarted) return;
  warmStarted = true;
  void tolerate<void>(undefined, ready);
};

const putPrefRow = (key: string, value: unknown): void => {
  void tolerate<void>(undefined, async () => {
    await ready();
    await db.prefs.put({ key, value });
  });
};

const listAgentRecords = (): Promise<AgentRecord[]> =>
  tolerate<AgentRecord[]>([], async () => {
    await ready();
    const rows = await db.agents.toArray();
    return rows.map(row => row.agent);
  });

let initialized = false;

export const arenaStore = {
  initialize(): Promise<void> {
    initialized = true;
    return tolerate<void>(undefined, ready);
  },

  isInitialized(): boolean {
    return initialized;
  },

  // Personal graphs, keyed by user id.
  getPersonalGraph(userId: string): Promise<Record<string, unknown> | null> {
    return tolerate<Json | null>(null, async () => {
      await ready();
      const row = await db.personalGraphs.get(userId);
      return row ? row.graph : null;
    });
  },

  savePersonalGraph(graph: Record<string, unknown>): Promise<void> {
    const userId = typeof graph.userId === 'string' ? graph.userId : 'current_user';
    return tolerate<void>(undefined, async () => {
      await ready();
      await db.personalGraphs.put({ userId, graph });
    });
  },

  // Trained cortex models.
  getAllArenaModels(): Promise<Record<string, unknown>[]> {
    return tolerate<Json[]>([], async () => {
      await ready();
      const rows = await db.cortexModels.orderBy('seq').toArray();
      return rows.map(row => row.model);
    });
  },

  saveCortexModel(model: Record<string, unknown>): Promise<void> {
    return tolerate<void>(undefined, async () => {
      await ready();
      await db.transaction('rw', db.cortexModels, () => putCortexModel(model));
    });
  },

  // Agent configs. Like the localStorage version, an existing agentId appends a
  // second record; getAgent/updateAgent act on the first match.
  createAgent(agentData: AgentRecord): Promise<AgentRecord> {
    const agentId = agentIdOf(agentData);
    const agent: AgentRecord = { ...agentData, agentId };
    return tolerate<AgentRecord>(agent, async () => {
      await ready();
      await db.agents.add({ agentId, agent });
      return agent;
    });
  },

  getAgent(agentId: string): Promise<AgentRecord | null> {
    return tolerate<AgentRecord | null>(null, async () => {
      await ready();
      const row = await db.agents.where('agentId').equals(agentId).first();
      return row ? row.agent : null;
    });
  },

  updateAgent(agentId: string, updateData: Record<string, unknown>): Promise<AgentRecord | null> {
    return tolerate<AgentRecord | null>(null, async () => {
      await ready();
      return db.transaction('rw', db.agents, async () => {
        const row = await db.agents.where('agentId').equals(agentId).first();
        if (!row) return null;
        const updated: AgentRecord = { ...row.agent, ...updateData, agentId };
        await db.agents.put({ ...row, agent: updated });
        return updated;
      });
    });
  },

  listAgents(): Promise<AgentRecord[]> {
    return listAgentRecords();
  },

  getAllAgents(): Promise<AgentRecord[]> {
    return listAgentRecords();
  },

  deleteAgent(agentId: string): Promise<boolean> {
    return tolerate<boolean>(false, async () => {
      await ready();
      return db.transaction('rw', db.agents, async () => {
        const removed = await db.agents.where('agentId').equals(agentId).delete();
        return removed > 0;
      });
    });
  },

  // Local preferences (never server-owned). Synchronous; see prefCache.
  getPref<T>(key: string, fallback: T): T {
    warm();
    let stored: unknown;
    if (prefCache.has(key)) {
      stored = prefCache.get(key);
    } else if (!prefsLoaded && !touchedPrefs.has(key)) {
      stored = readLegacyPref(key);
    }
    return stored === null || stored === undefined ? fallback : (stored as T);
  },

  setPref(key: string, value: unknown): void {
    prefCache.set(key, value);
    touchedPrefs.add(key);
    putPrefRow(key, value);
  },

  removePref(key: string): void {
    prefCache.delete(key);
    touchedPrefs.add(key);
    void tolerate<void>(undefined, async () => {
      await ready();
      await db.prefs.delete(key);
    });
  }
};
