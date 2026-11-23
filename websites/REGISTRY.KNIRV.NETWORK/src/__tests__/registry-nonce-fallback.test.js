import { describe, it, expect, beforeAll } from "vitest";
import { randomBytes } from "crypto";
import { sha256 } from "@noble/hashes/sha2.js";
import { hmac } from "@noble/hashes/hmac.js";
import * as secp256k1 from "@noble/secp256k1";
import { RegistryStore } from "../index.js";
import {
  initLocal,
  signRegistryRecord,
  publicKeyToKNIRVAddress,
} from "../../../../packages/KNIRVSDK/npm-package/signing.js";

secp256k1.hashes.sha256 = sha256;
secp256k1.hashes.hmacSha256 = (key, msg) => hmac(sha256, key, msg);

// Durable Object storage WITHOUT `transaction` (forces registerSignedInner's
// non-transaction fallback). A multi-key put(object) is all-or-nothing, matching
// Durable Object semantics; `failNextMultiPut` simulates a failed combined write.
function createFallbackStorage() {
  const data = new Map();
  const s = {
    failNextMultiPut: false,
    data,
    async get(key) { return data.get(key) ?? null; },
    async put(keyOrEntries, value) {
      if (keyOrEntries && typeof keyOrEntries === "object") {
        if (s.failNextMultiPut) {
          s.failNextMultiPut = false;
          throw new Error("simulated combined put failure");
        }
        for (const [k, v] of Object.entries(keyOrEntries)) data.set(k, v);
        return;
      }
      data.set(keyOrEntries, value);
    },
    async delete(keys) { for (const k of Array.isArray(keys) ? keys : [keys]) data.delete(k); },
    async setAlarm() {},
    async deleteAlarm() {},
    async list({ prefix }) {
      const e = [];
      for (const [k, v] of data) if (prefix === undefined || k.startsWith(prefix)) e.push([k, v]);
      return new Map(e);
    },
  };
  return s;
}

// Durable Object storage WITH `transaction` (the transactional path).
function createTransactionalStorage() {
  const base = createFallbackStorage();
  base.transaction = async (fn) => {
    const temp = new Map();
    const txn = {
      get: (k) => (temp.has(k) ? temp.get(k) : base.data.get(k) ?? null),
      put: (k, v) => { temp.set(k, v); },
      delete: (k) => { temp.delete(k); },
    };
    const result = await fn(txn);
    for (const [k, v] of temp) base.data.set(k, v);
    return result;
  };
  return base;
}

function storeOver(storage) {
  const store = new RegistryStore({ storage });
  store.ctx = { storage };
  return store;
}

let root;
async function makeRoot() {
  const priv = randomBytes(32);
  const pub = secp256k1.getPublicKey(priv, true);
  const ownerPubKey = Buffer.from(pub).toString("base64");
  const address = await publicKeyToKNIRVAddress(pub);
  return { priv, pub, ownerPubKey, address, rootRegId: "root-registry-genesis" };
}

async function signRecord(r, { chainId, nonce }) {
  const now = Math.floor(Date.now() / 1000);
  const record = {
    chainId,
    txChainAddress: r.address,
    ownerPubKey: r.ownerPubKey,
    nonce,
    expiresAtUnix: now + 600,
  };
  const signed = await signRegistryRecord(r.priv, chainId, record, now);
  return { record, signed };
}

function envFor() {
  return { ROOT_PUBLIC_ADDRESS: root.address, ROOT_REGISTRY_ID: root.rootRegId };
}

beforeAll(async () => {
  await initLocal();
  root = await makeRoot();
});

describe("registerSignedInner nonce rule on the non-transaction fallback", () => {
  it("accepts a fresh nonce once and refuses the identical replay", async () => {
    const storage = createFallbackStorage();
    const store = storeOver(storage);
    const a = await signRecord(root, { chainId: root.rootRegId, nonce: 5 });
    expect((await store.registerSigned({ signed: a.signed }, envFor())).status).toBe(201);
    const replay = await signRecord(root, { chainId: root.rootRegId, nonce: 5 });
    expect((await store.registerSigned({ signed: replay.signed }, envFor())).status).toBe(409);
  });

  it("consumes the nonce: the high-water mark is persisted under registryNonce", async () => {
    const storage = createFallbackStorage();
    const store = storeOver(storage);
    const a = await signRecord(root, { chainId: root.rootRegId, nonce: 5 });
    expect((await store.registerSigned({ signed: a.signed }, envFor())).status).toBe(201);
    expect(await storage.get(`registryNonce:${root.rootRegId}`)).toBe(5);
  });

  it("rejects a lower nonce and accepts a strictly greater one", async () => {
    const storage = createFallbackStorage();
    const store = storeOver(storage);
    const a = await signRecord(root, { chainId: root.rootRegId, nonce: 5 });
    expect((await store.registerSigned({ signed: a.signed }, envFor())).status).toBe(201);
    const older = await signRecord(root, { chainId: root.rootRegId, nonce: 4 });
    expect((await store.registerSigned({ signed: older.signed }, envFor())).status).toBe(409);
    const newer = await signRecord(root, { chainId: root.rootRegId, nonce: 6 });
    expect((await store.registerSigned({ signed: newer.signed }, envFor())).status).toBe(201);
  });

  it("refuses a replay after a fresh instance over the same fallback storage", async () => {
    const storage = createFallbackStorage();
    const storeA = storeOver(storage);
    const a = await signRecord(root, { chainId: root.rootRegId, nonce: 3 });
    expect((await storeA.registerSigned({ signed: a.signed }, envFor())).status).toBe(201);
    const storeB = storeOver(storage);
    const replay = await signRecord(root, { chainId: root.rootRegId, nonce: 3 });
    expect((await storeB.registerSigned({ signed: replay.signed }, envFor())).status).toBe(409);
  });

  it("fails closed with no partial state when the combined write fails", async () => {
    const storage = createFallbackStorage();
    const store = storeOver(storage);
    const a = await signRecord(root, { chainId: root.rootRegId, nonce: 5 });
    storage.failNextMultiPut = true;
    expect((await store.registerSigned({ signed: a.signed }, envFor())).status).toBe(500);
    expect(await storage.get(`registryNonce:${root.rootRegId}`)).toBeNull();
    expect(await storage.get(`signedEnvelope:${root.rootRegId}`)).toBeNull();
    // Nothing was consumed, so the same nonce is still accepted once the store recovers.
    expect((await store.registerSigned({ signed: a.signed }, envFor())).status).toBe(201);
  });

  it("a successful fallback makes exactly one multi-key put and no single-key put", async () => {
    const storage = createFallbackStorage();
    const store = storeOver(storage);
    const a = await signRecord(root, { chainId: root.rootRegId, nonce: 5 });
    const calls = [];
    const realPut = storage.put;
    storage.put = async (keyOrEntries, value) => {
      calls.push(keyOrEntries && typeof keyOrEntries === "object" ? "multi" : "single");
      return realPut.call(storage, keyOrEntries, value);
    };
    expect((await store.registerSigned({ signed: a.signed }, envFor())).status).toBe(201);
    expect(calls).toEqual(["multi"]);
  });

  it("the fallback's one multi-key put stores signedEnvelope and the registry nonce together", async () => {
    const storage = createFallbackStorage();
    const store = storeOver(storage);
    const a = await signRecord(root, { chainId: root.rootRegId, nonce: 5 });
    expect((await store.registerSigned({ signed: a.signed }, envFor())).status).toBe(201);
    expect(await storage.get(`signedEnvelope:${root.rootRegId}`)).toEqual(a.signed);
    expect(await storage.get(`registryNonce:${root.rootRegId}`)).toBe(5);
    expect(await storage.get(`registryRecord:${root.rootRegId}`)).toBeNull();
  });
});

describe("registerSignedInner nonce rule on the transactional path (unchanged)", () => {
  it("accepts a fresh nonce once, refuses replay, and writes envelope + nonce together", async () => {
    const storage = createTransactionalStorage();
    const store = storeOver(storage);
    const a = await signRecord(root, { chainId: root.rootRegId, nonce: 5 });
    expect((await store.registerSigned({ signed: a.signed }, envFor())).status).toBe(201);
    expect(await storage.get(`registryNonce:${root.rootRegId}`)).toBe(5);
    expect(await storage.get(`signedEnvelope:${root.rootRegId}`)).toEqual(a.signed);
    expect(await storage.get(`registryRecord:${root.rootRegId}`)).toBeNull();
    const replay = await signRecord(root, { chainId: root.rootRegId, nonce: 5 });
    expect((await store.registerSigned({ signed: replay.signed }, envFor())).status).toBe(409);
  });
});

// Q145 (owner decision): a nonce recorded by the OLD fallback lives in
// `registryRecord:<chain>.nonce` with no `registryNonce:<chain>` key. It counts as used.
// The effective floor is max(registryNonce, legacy nonce). Applies to both storage paths.
describe("Q145: legacy fallback nonces count as used", () => {
  // Seed the record shape the pre-Q105 fallback wrote: { signed, nonce } under registryRecord:<chain>.
  async function seedLegacy(storage, chainId, nonce) {
    const seeded = await signRecord(root, { chainId, nonce });
    storage.data.set(`registryRecord:${chainId}`, { signed: seeded.signed, nonce });
  }

  it("legacy-only record with nonce 5: resubmitting 5 is refused with 409", async () => {
    const storage = createFallbackStorage();
    const store = storeOver(storage);
    await seedLegacy(storage, root.rootRegId, 5);
    const replay = await signRecord(root, { chainId: root.rootRegId, nonce: 5 });
    expect((await store.registerSigned({ signed: replay.signed }, envFor())).status).toBe(409);
  });

  it("legacy-only record with nonce 5: a lower nonce 4 is refused with 409", async () => {
    const storage = createFallbackStorage();
    const store = storeOver(storage);
    await seedLegacy(storage, root.rootRegId, 5);
    const older = await signRecord(root, { chainId: root.rootRegId, nonce: 4 });
    expect((await store.registerSigned({ signed: older.signed }, envFor())).status).toBe(409);
  });

  it("legacy-only record with nonce 5: nonce 6 succeeds and writes registryNonce 6", async () => {
    const storage = createFallbackStorage();
    const store = storeOver(storage);
    await seedLegacy(storage, root.rootRegId, 5);
    const newer = await signRecord(root, { chainId: root.rootRegId, nonce: 6 });
    expect((await store.registerSigned({ signed: newer.signed }, envFor())).status).toBe(201);
    expect(await storage.get(`registryNonce:${root.rootRegId}`)).toBe(6);
  });

  it("both keys present, registryNonce 7 higher than legacy 5: floor is 7", async () => {
    const storage = createFallbackStorage();
    const store = storeOver(storage);
    await seedLegacy(storage, root.rootRegId, 5);
    storage.data.set(`registryNonce:${root.rootRegId}`, 7);
    const belowRegistry = await signRecord(root, { chainId: root.rootRegId, nonce: 6 });
    expect((await store.registerSigned({ signed: belowRegistry.signed }, envFor())).status).toBe(409);
    const above = await signRecord(root, { chainId: root.rootRegId, nonce: 8 });
    expect((await store.registerSigned({ signed: above.signed }, envFor())).status).toBe(201);
  });

  it("both keys present, legacy 5 higher than registryNonce 3: floor is 5", async () => {
    const storage = createFallbackStorage();
    const store = storeOver(storage);
    await seedLegacy(storage, root.rootRegId, 5);
    storage.data.set(`registryNonce:${root.rootRegId}`, 3);
    const atLegacy = await signRecord(root, { chainId: root.rootRegId, nonce: 5 });
    expect((await store.registerSigned({ signed: atLegacy.signed }, envFor())).status).toBe(409);
    const above = await signRecord(root, { chainId: root.rootRegId, nonce: 6 });
    expect((await store.registerSigned({ signed: above.signed }, envFor())).status).toBe(201);
  });

  it("chain with neither key still accepts its first nonce", async () => {
    const storage = createFallbackStorage();
    const store = storeOver(storage);
    expect(await storage.get(`registryRecord:${root.rootRegId}`)).toBeNull();
    expect(await storage.get(`registryNonce:${root.rootRegId}`)).toBeNull();
    const first = await signRecord(root, { chainId: root.rootRegId, nonce: 1 });
    expect((await store.registerSigned({ signed: first.signed }, envFor())).status).toBe(201);
    expect(await storage.get(`registryNonce:${root.rootRegId}`)).toBe(1);
  });

  it("transactional path: legacy-only record also refuses nonce 5 and nonce 4 with 409", async () => {
    const storage = createTransactionalStorage();
    const store = storeOver(storage);
    await seedLegacy(storage, root.rootRegId, 5);
    const replay = await signRecord(root, { chainId: root.rootRegId, nonce: 5 });
    expect((await store.registerSigned({ signed: replay.signed }, envFor())).status).toBe(409);
    const older = await signRecord(root, { chainId: root.rootRegId, nonce: 4 });
    expect((await store.registerSigned({ signed: older.signed }, envFor())).status).toBe(409);
    const newer = await signRecord(root, { chainId: root.rootRegId, nonce: 6 });
    expect((await store.registerSigned({ signed: newer.signed }, envFor())).status).toBe(201);
  });
});

// Q145 fix1 (test-only): kill surviving mutants on the legacy-floor and rejected-replay paths.
describe("Q145 fix1: legacy floor type strictness and no state change on 409", () => {
  async function seedRawLegacy(storage, chainId, rawNonce) {
    const seeded = await signRecord(root, { chainId, nonce: 5 });
    storage.data.set(`registryRecord:${chainId}`, { signed: seeded.signed, nonce: rawNonce });
  }

  it("legacy string nonce \"9\" is ignored as a floor: nonce 6 is accepted with 201", async () => {
    const storage = createFallbackStorage();
    const store = storeOver(storage);
    await seedRawLegacy(storage, root.rootRegId, "9");
    const newer = await signRecord(root, { chainId: root.rootRegId, nonce: 6 });
    expect((await store.registerSigned({ signed: newer.signed }, envFor())).status).toBe(201);
    expect(await storage.get(`registryNonce:${root.rootRegId}`)).toBe(6);
  });

  it("legacy non-integer nonce 5.5 is ignored as a floor: nonces 5 and 6 are both accepted", async () => {
    const storage = createFallbackStorage();
    const store = storeOver(storage);
    await seedRawLegacy(storage, root.rootRegId, 5.5);
    const at = await signRecord(root, { chainId: root.rootRegId, nonce: 5 });
    expect((await store.registerSigned({ signed: at.signed }, envFor())).status).toBe(201);
    const newer = await signRecord(root, { chainId: root.rootRegId, nonce: 6 });
    expect((await store.registerSigned({ signed: newer.signed }, envFor())).status).toBe(201);
  });

  it("rejected legacy-floor replay (409) writes neither registryNonce nor signedEnvelope", async () => {
    const storage = createFallbackStorage();
    const store = storeOver(storage);
    await seedRawLegacy(storage, root.rootRegId, 5);
    const replay = await signRecord(root, { chainId: root.rootRegId, nonce: 5 });
    expect((await store.registerSigned({ signed: replay.signed }, envFor())).status).toBe(409);
    expect(await storage.get(`registryNonce:${root.rootRegId}`)).toBeNull();
    expect(await storage.get(`signedEnvelope:${root.rootRegId}`)).toBeNull();
  });

  it("rejected replay (409) after an accepted nonce leaves registryNonce and signedEnvelope unchanged", async () => {
    const storage = createFallbackStorage();
    const store = storeOver(storage);
    const a = await signRecord(root, { chainId: root.rootRegId, nonce: 7 });
    expect((await store.registerSigned({ signed: a.signed }, envFor())).status).toBe(201);
    const before = await storage.get(`signedEnvelope:${root.rootRegId}`);
    const replay = await signRecord(root, { chainId: root.rootRegId, nonce: 7 });
    expect((await store.registerSigned({ signed: replay.signed }, envFor())).status).toBe(409);
    const older = await signRecord(root, { chainId: root.rootRegId, nonce: 6 });
    expect((await store.registerSigned({ signed: older.signed }, envFor())).status).toBe(409);
    expect(await storage.get(`registryNonce:${root.rootRegId}`)).toBe(7);
    expect(await storage.get(`signedEnvelope:${root.rootRegId}`)).toEqual(before);
    expect(await storage.get(`signedEnvelope:${root.rootRegId}`)).toEqual(a.signed);
  });
});
