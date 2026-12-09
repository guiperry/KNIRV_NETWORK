// Runs the shared Ed25519 evidence vectors (testvectors/evidence/ed25519_v1.json)
// through the wasm-bindgen core's evidence.* operations. The Rust core and the Go
// binding read the same file; Go's crypto/ed25519 produced the expected results.
import { readFile } from "node:fs/promises";
import { callLocal } from "../local.js";

const fixture = JSON.parse(
  await readFile(new URL("../../testvectors/evidence/ed25519_v1.json", import.meta.url), "utf8"),
);

let checked = 0;
for (const c of fixture.verify) {
  const verdict = callLocal("evidence.ed25519_verify", {
    public_key_base64: c.public_key_base64,
    message_base64: c.message_base64,
    signature_base64: c.signature_base64,
  });
  if (verdict.valid !== c.valid || verdict.code !== c.code) {
    throw new Error(`ed25519 verify ${c.name}: got ${JSON.stringify(verdict)}, want valid=${c.valid} code=${c.code}`);
  }
  checked++;
}
for (const c of fixture.public_key) {
  const verdict = callLocal("evidence.ed25519_public_key", { public_key_base64: c.public_key_base64 });
  if (verdict.valid !== c.valid || verdict.code !== c.code) {
    throw new Error(`ed25519 public key ${c.name}: got ${JSON.stringify(verdict)}, want valid=${c.valid} code=${c.code}`);
  }
  if (c.canonical_base64 && verdict.public_key_base64 !== c.canonical_base64) {
    throw new Error(`ed25519 public key ${c.name}: canonical form differs`);
  }
  checked++;
}
console.log(`evidence ed25519 vectors: ${checked} cases`);

// Q443 (t21): evidence-kind set parity across languages. The Rust core owns the
// kind set (O-DVE-15); this asserts the shared vector's vocabulary stays in parity
// with kinds.rs so the three languages agree on the evidence event kinds.
{
  const CANONICAL_EVENT_KINDS = [
    "decision",
    "error",
    "validation_result",
    "error_staged",
    "reproducer_trace",
    "failing_test_delta",
    "lease_issued",
    "lease_extended",
    "lease_expired",
    "lease_released",
  ];
  const want = new Set(CANONICAL_EVENT_KINDS);
  const vector = JSON.parse(
    await readFile(new URL("../../testvectors/evidence/event_kinds_v1.json", import.meta.url), "utf8"),
  );
  const seen = new Set();
  for (const e of vector.events) {
    if (!want.has(e.type)) throw new Error(`shared vector references unknown event kind ${e.type}`);
    seen.add(e.type);
  }
  for (const k of ["reproducer_trace", "failing_test_delta"]) {
    if (!seen.has(k)) throw new Error(`shared vector does not exercise new kind ${k}`);
  }
  console.log(`evidence kinds parity: ${seen.size} kinds exercised, set size ${CANONICAL_EVENT_KINDS.length}`);
}

