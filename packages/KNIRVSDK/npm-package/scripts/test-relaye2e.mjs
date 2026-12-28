// T-669 mirror test: the TS side must give the Rust core's results on the shared vectors.
// Needs a knirv_core.wasm containing the relay_e2e.* operations (the gate builds it into the gate tree only).
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { fileURLToPath } from "node:url";
import { dirname, join } from "node:path";
import { keypair, sharedSecret, deriveDirectionKeys, sealFrame, openFrame, pinPeerKey } from "../relaye2e.js";

const here = dirname(fileURLToPath(import.meta.url));
const vectorPath = join(here, "..", "..", "testvectors", "relaye2e", "relay_e2e_v1.json");
let raw;
try {
  raw = readFileSync(vectorPath, "utf8");
} catch (err) {
  throw new Error(`relaye2e: shared vectors missing at ${vectorPath} (needs parent KNIRVSDK/testvectors; the gate copies it): ${err.message}`);
}
const doc = JSON.parse(raw);
const hex = (s) => Uint8Array.from(Buffer.from(s, "hex"));
const toHex = (b) => Buffer.from(b).toString("hex");
const byName = Object.fromEntries(doc.vectors.map((v) => [v.name, v]));
let checked = 0;

{
  const v = byName.keypair;
  assert.equal(toHex(keypair(hex(v.private_key))), v.public_key); checked++;
}
{
  const v = byName.kex;
  assert.equal(toHex(sharedSecret(hex(v.alice_priv), hex(v.bob_pub))), v.shared_secret);
  assert.equal(toHex(sharedSecret(hex(v.bob_priv), hex(v.alice_pub))), v.shared_secret); checked++;
}
{
  const v = byName.kdf;
  const k = deriveDirectionKeys(hex(v.shared_secret), v.pairing_id);
  assert.equal(toHex(k.cliToCtrl), v.cli_to_ctrl_key);
  assert.equal(toHex(k.ctrlToCli), v.ctrl_to_cli_key); checked++;
}
{
  const v = byName.seal_open_roundtrip;
  const b = { pairingId: v.pairing_id, capability: v.capability, seq: v.seq };
  assert.equal(toHex(sealFrame(hex(v.key), b, hex(v.plaintext))), v.ciphertext, "seal must match the vector byte for byte");
  assert.equal(toHex(openFrame(hex(v.key), b, hex(v.ciphertext))), v.plaintext); checked++;
}
for (const name of ["tamper_ciphertext", "wrong_key", "replay_seq", "aad_mismatch_capability", "aad_mismatch_pairing"]) {
  const v = byName[name];
  assert.throws(() => openFrame(hex(v.key), { pairingId: v.pairing_id, capability: v.capability, seq: v.seq }, hex(v.ciphertext)), undefined, name); checked++;
}
{
  const v = byName.relay_cannot_decrypt;
  for (const k of v.attempt_keys) {
    assert.throws(() => openFrame(hex(k), { pairingId: v.pairing_id, capability: v.capability, seq: v.seq }, hex(v.ciphertext)), undefined, "relay attempt");
  }
  checked++;
}
for (const c of doc.relay_swaps_key.cases) {
  const pins = new Map(Object.entries(c.pins_before).map(([k, v]) => [k, hex(v)]));
  const incoming = hex(c.incoming_e2e_public_key);
  if (c.expect === "accept") pinPeerKey(pins, c.pairing_id, incoming, c.signature_valid);
  else assert.throws(() => pinPeerKey(pins, c.pairing_id, incoming, c.signature_valid), undefined, c.name);
  assert.deepEqual(Object.fromEntries([...pins].map(([k, v]) => [k, toHex(v)])), c.pins_after, c.name);
  checked++;
}
console.log(`relaye2e mirror vectors ok: ${checked} checks`);
