// Verifies the shared knirv.dve vectors (D6A-1) from the SDK TypeScript signing
// module. Go (go-package/signing TestDveVectors) and Rust (core/tests/dve_vectors.rs)
// read the same JSON and must give the same verdict for every case.
import assert from "node:assert/strict";
import { readFile } from "node:fs/promises";
import {
  initLocal, verifyMessage, verifyMessagePayload,
  DVE_DOMAIN, PURPOSE_DVE_CAPSULE, PURPOSE_DVE_ERROR_COMMIT, PURPOSE_DVE_EVIDENCE_BUNDLE,
  PURPOSE_DVE_LEASE_EVENT, PURPOSE_DVE_VALIDATION_RESULT, PURPOSE_DVE_VISIT_CREDENTIAL,
  PURPOSE_DVE_SESSION_PAIR,
} from "../signing.js";

assert.equal(DVE_DOMAIN, "knirv.dve");
assert.equal(PURPOSE_DVE_EVIDENCE_BUNDLE, "evidence-bundle");
assert.equal(PURPOSE_DVE_VALIDATION_RESULT, "validation-result");
assert.equal(PURPOSE_DVE_ERROR_COMMIT, "error-commit");
assert.equal(PURPOSE_DVE_CAPSULE, "capsule");
assert.equal(PURPOSE_DVE_VISIT_CREDENTIAL, "visit-credential");
assert.equal(PURPOSE_DVE_LEASE_EVENT, "lease-event");
assert.equal(PURPOSE_DVE_SESSION_PAIR, "session-pair");

const vectors = JSON.parse(await readFile(new URL("../../testvectors/signing/knirv_dve_v1.json", import.meta.url), "utf8"));
await initLocal();
const at = new Date(vectors.now_unix * 1000);
let count = 0;
for (const c of vectors.cases) {
  const signed = {
    envelope: c.signed.envelope_base64,
    signature: c.signed.signature_base64,
    public_key: c.signed.public_key_base64,
    address: c.signed.address,
  };
  const payload = Uint8Array.from(Buffer.from(c.payload_base64, "base64"));
  let verdict;
  try {
    await verifyMessage(signed, vectors.domain, c.verify_purpose, vectors.chain_id, c.nonce, at);
    await verifyMessagePayload(signed, vectors.domain, c.verify_purpose, vectors.chain_id, payload, at);
    verdict = "accept";
  } catch {
    verdict = "reject";
  }
  assert.equal(verdict, c.expect, `case ${c.name}: verdict ${verdict}, expected ${c.expect}`);
  count++;
}
console.log(`dve vectors: ${count} cases agree with the Go and Rust verifiers`);
