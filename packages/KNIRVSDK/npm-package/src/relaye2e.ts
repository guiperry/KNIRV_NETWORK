// TS mirror of the Rust core's relay end-to-end crypto (core/src/relay_e2e.rs, T-669, OQ-1284 option B;
// owner rule 2026-12-28: the Rust core is the source of truth). Each function calls one operation of the
// core's binding surface through callLocal. No crypto is implemented here.
// Vectors: testvectors/relaye2e/relay_e2e_v1.json.
import { callLocal } from "./local.js";

export interface DirectionKeys {
  cliToCtrl: Uint8Array;
  ctrlToCli: Uint8Array;
}

// Plain hex helpers: no Node Buffer, so the module also type-checks with lib=es2022,dom.
const toHex = (b: Uint8Array): string => Array.from(b, (x) => x.toString(16).padStart(2, "0")).join("");
const fromHex = (s: string): Uint8Array => {
  if (s.length % 2 !== 0 || !/^[0-9a-fA-F]*$/.test(s)) throw new Error("invalid hex");
  const out = new Uint8Array(s.length / 2);
  for (let i = 0; i < out.length; i++) out[i] = parseInt(s.substr(i * 2, 2), 16);
  return out;
};

/** X25519 public key for a 32-byte private key the caller generated from its own CSPRNG (32 bytes). */
export function keypair(privateKey: Uint8Array): Uint8Array {
  const out = callLocal<{ public_key: string }>("relay_e2e.keypair", { private_key: toHex(privateKey) });
  return fromHex(out.public_key);
}

/** X25519 shared secret of my private key and the peer's public key (32 bytes). */
export function sharedSecret(myPrivate: Uint8Array, peerPublic: Uint8Array): Uint8Array {
  const out = callLocal<{ shared_secret: string }>("relay_e2e.shared_secret", { my_private: toHex(myPrivate), peer_public: toHex(peerPublic) });
  return fromHex(out.shared_secret);
}

/** Per-direction keys for one pairing from the shared secret. */
export function deriveDirectionKeys(secret: Uint8Array, pairingId: string): DirectionKeys {
  const out = callLocal<{ cli_to_ctrl: string; ctrl_to_cli: string }>("relay_e2e.derive_keys", { shared_secret: toHex(secret), pairing_id: pairingId });
  return { cliToCtrl: fromHex(out.cli_to_ctrl), ctrlToCli: fromHex(out.ctrl_to_cli) };
}

/** Seal one frame: ciphertext || 16-byte tag. Never reuse (key, seq). */
export function sealFrame(key: Uint8Array, b: { pairingId: string; capability: string; seq: number }, plaintext: Uint8Array): Uint8Array {
  const out = callLocal<{ ciphertext: string }>("relay_e2e.seal", { key: toHex(key), pairing_id: b.pairingId, capability: b.capability, seq: b.seq, plaintext: toHex(plaintext) });
  return fromHex(out.ciphertext);
}

/** Open one frame. Throws on any failure. */
export function openFrame(key: Uint8Array, b: { pairingId: string; capability: string; seq: number }, ciphertext: Uint8Array): Uint8Array {
  const out = callLocal<{ plaintext: string }>("relay_e2e.open", { key: toHex(key), pairing_id: b.pairingId, capability: b.capability, seq: b.seq, ciphertext: toHex(ciphertext) });
  return fromHex(out.plaintext);
}

/**
 * Pin the peer's e2e public key per pairing. `pins` is owned by the caller and updated in place on accept.
 * Throws on refusal, and pins is then unchanged. signatureValid: null/undefined = absent.
 */
export function pinPeerKey(pins: Map<string, Uint8Array>, pairingId: string, incomingKey: Uint8Array, signatureValid: boolean | null | undefined): void {
  const wire: Record<string, string> = {};
  for (const [k, v] of pins) wire[k] = toHex(v);
  const payload: Record<string, unknown> = { pins: wire, pairing_id: pairingId, incoming_e2e_public_key: toHex(incomingKey) };
  if (signatureValid !== null && signatureValid !== undefined) payload.signature_valid = signatureValid;
  const out = callLocal<{ pins: Record<string, string> }>("relay_e2e.pin_peer_key", payload);
  for (const [k, v] of Object.entries(out.pins)) pins.set(k, fromHex(v));
}
