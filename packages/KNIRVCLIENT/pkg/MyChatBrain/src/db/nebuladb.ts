import { createDb, type Document, type Query, type UpdateOperation, type ICollection, type Adapter } from '@nebula-db/core';
import { promises as fs } from 'fs';
import path from 'path';
import bcrypt from 'bcryptjs';

// C7.1 (B1): the database stays on this computer. Nothing is written to public
// storage. CHATBRAIN_DATA_DIR selects the folder; the default is ./data.
const DATA_DIR = process.env.CHATBRAIN_DATA_DIR || path.join(process.cwd(), 'data');
const STATE_FILE = path.join(DATA_DIR, 'nebuladb', 'state.json');

class FileAdapter implements Adapter {
  async load(): Promise<Record<string, Document[]>> {
    try {
      return JSON.parse(await fs.readFile(STATE_FILE, 'utf8'));
    } catch (error: any) {
      if (error?.code === 'ENOENT') return {};
      // A state file that cannot be read is not replaced with an empty database.
      throw error;
    }
  }

  async save(data: Record<string, Document[]>): Promise<void> {
    await fs.mkdir(path.dirname(STATE_FILE), { recursive: true, mode: 0o700 });
    const tmp = `${STATE_FILE}.${process.pid}.tmp`;
    await fs.writeFile(tmp, JSON.stringify(data), { mode: 0o600 });
    await fs.rename(tmp, STATE_FILE);
  }
}

let dbInstance: ReturnType<typeof createDb> | null = null;
let initInProgress = false;

export async function getDatabase(): Promise<ReturnType<typeof createDb>> {
  if (dbInstance) return dbInstance;
  if (initInProgress) {
    while (initInProgress) await new Promise(r => setTimeout(r, 10));
    if (dbInstance) return dbInstance;
  }
  initInProgress = true;
  try {
    dbInstance = createDb({ adapter: new FileAdapter() });
    console.log(`✓ NebulaDB initialized with FileAdapter (${STATE_FILE})`);
    return dbInstance;
  } finally { initInProgress = false; }
}

let collectionsReady = false;
const _collections: Record<string, ICollection> = {};

async function initCollections() {
  if (collectionsReady) return _collections;
  const db = await getDatabase();

  _collections.users = db.collection('users');
  _collections.chat_sessions = db.collection('chat_sessions');
  _collections.chat_messages = db.collection('chat_messages');
  _collections.settings = db.collection('settings');
  _collections.prompts = db.collection('prompts');
  _collections.notes = db.collection('notes');
  _collections.memory_nodes = db.collection('memory_nodes');
  _collections.memory_edges = db.collection('memory_edges');
  _collections.counters = db.collection('counters');
  _collections.tool_usages = db.collection('tool_usages');
  _collections.sentiment_metrics = db.collection('sentiment_metrics');
  _collections.personality_traits = db.collection('personality_traits');
  _collections.interest_metrics = db.collection('interest_metrics');
  _collections.goal_metrics = db.collection('goal_metrics');
  _collections.idea_nodes = db.collection('idea_nodes');
  _collections.error_events = db.collection('error_events');
  _collections.creator_sessions = db.collection('creator_sessions');
  _collections.embedding_index = db.collection('embedding_index');

  collectionsReady = true;
  return _collections;
}

export async function getCollections() {
  await initCollections();
  return _collections;
}

export async function insertBatch(collectionName: string, docs: Document[]) {
  const cols = await getCollections();
  const c = cols[collectionName];
  if (!c) throw new Error(`Collection ${collectionName} not found`);
  return c.insertBatch(docs);
}

export async function updateBatch(collectionName: string, updates: Array<{ query: Query; update: UpdateOperation }>) {
  const cols = await getCollections();
  const c = cols[collectionName];
  if (!c) throw new Error(`Collection ${collectionName} not found`);
  return c.updateBatch(updates.map(u => u.query), updates.map(u => u.update));
}

export async function deleteBatch(collectionName: string, queries: Query[]) {
  const cols = await getCollections();
  const c = cols[collectionName];
  if (!c) throw new Error(`Collection ${collectionName} not found`);
  return c.deleteBatch(queries);
}

export async function subscribeToQuery(collectionName: string, query: Query, callback: (docs: Document[]) => void) {
  const cols = await getCollections();
  const c = cols[collectionName];
  if (!c) throw new Error(`Collection ${collectionName} not found`);
  return c.subscribe(query, callback);
}

async function seedAdmin() {
  const cols = await getCollections();
  const existing = await cols.users.findOne({ username: 'admin' });
  if (!existing) {
    // C7.2: no built-in admin password. The admin account is created only when
    // the owner sets CHATBRAIN_ADMIN_PASSWORD for the first start.
    const initialPassword = process.env.CHATBRAIN_ADMIN_PASSWORD;
    if (!initialPassword) {
      console.warn('No admin account created: set CHATBRAIN_ADMIN_PASSWORD for the first start.');
      return;
    }
    const salt = await bcrypt.genSalt(10);
    const hashedPassword = await bcrypt.hash(initialPassword, salt);
    await cols.users.insert({
      id: 'admin-' + Date.now(),
      username: 'admin',
      password: hashedPassword,
      role: 'admin',
      createdAt: new Date().toISOString(),
      updatedAt: new Date().toISOString()
    });
    console.log('✓ Admin user seeded');
  }
}

export async function initializeDatabase() {
  try {
    await getDatabase();
    await seedAdmin();
    console.log('✓ Database initialized successfully');
  } catch (error) {
    console.error('✗ Database initialization failed:', error);
    throw error;
  }
}

export const collections: any = new Proxy({} as Record<string, ICollection>, {
  get(_target, prop) {
    if (typeof prop === 'symbol') return undefined;
    return {
      insert: async (doc: Document) => (await getCollections())[prop as string]?.insert(doc),
      find: (query?: Query) => ({
        sort: () => ({ toArray: async () => (await getCollections())[prop as string]?.find(query) }),
        toArray: async () => (await getCollections())[prop as string]?.find(query)
      }),
      findOne: async (query: Query) => (await getCollections())[prop as string]?.findOne(query),
      update: async (query: Query, update: UpdateOperation) => (await getCollections())[prop as string]?.update(query, update),
      delete: async (query: Query) => (await getCollections())[prop as string]?.delete(query),
      deleteMany: async (query: Query) => (await getCollections())[prop as string]?.delete(query)
    };
  }
});

export const db: any = new Proxy({}, {
  get(_target, prop) {
    if (typeof prop === 'symbol') return undefined;
    return async (...args: any[]) => {
      if (!dbInstance) await getDatabase();
      if (dbInstance) return (dbInstance as any)[prop](...args);
      throw new Error(`Database not available for method ${String(prop)}`);
    };
  }
});

export default getDatabase;