// T-1009 K3: fail-closed owner-confirmation verification through the wasm-backed
// verifyMessageAtIssue (signing.verify_message_at_issue). Every mutated input must be
// REJECTED; only the untouched envelope is accepted. Runs against the embedded wasm
// (no OQ-1339 refresh needed: the binding is present in the embedded build).
import assert from "node:assert/strict";
import {
  initLocal,
  signMessageEnvelope,
  verifyMessageAtIssue,
  OWNER_DOMAIN,
  PURPOSE_OWNER_CONFIRMATION,
  CONTROLLER_DOMAIN,
} from "../signing.js";

const key = new Uint8Array(32);
key[31] = 1;
const otherKey = new Uint8Array(32);
otherKey[31] = 2;

await initLocal();

const env = {
  domain: OWNER_DOMAIN,
  purpose: PURPOSE_OWNER_CONFIRMATION,
  chainId: "knirv-testnet-1",
  nonce: "owner-k3-1",
  issuedAtUnix: 1_750_000_000,
  expiresAtUnix: 1_750_000_300,
  payload: new TextEncoder().encode("owner-confirm:choice=approve"),
};
const signed = await signMessageEnvelope(key, env);
const verify = (s, domain = env.domain, purpose = env.purpose, chain = env.chainId, nonce = env.nonce) =>
  verifyMessageAtIssue(s, domain, purpose, chain, nonce);

// Accept: the untouched envelope verifies with the owner domain and purpose.
await verify(signed);

// A rejection must come from the verifier, not from a harness bug (TypeError etc.).
async function assertFailClosed(name, promise) {
  try {
    await promise;
  } catch (err) {
    assert.ok(err instanceof Error, `${name}: rejection is not an Error`);
    assert.doesNotMatch(err.message, /is not a function|of undefined|Cannot read/, `${name}: harness error: ${err.message}`);
    return;
  }
  assert.fail(`${name}: verification ACCEPTED a mutated input (fail-open)`);
}

const altPayload = await signMessageEnvelope(key, { ...env, payload: new TextEncoder().encode("owner-confirm:choice=deny") });
const otherSigned = await signMessageEnvelope(otherKey, env);

await assertFailClosed("wrong purpose", verify(signed, env.domain, "cli-sign"));
await assertFailClosed("wrong domain", verify(signed, CONTROLLER_DOMAIN));
await assertFailClosed("wrong chain", verify(signed, env.domain, env.purpose, "knirv-other-chain"));
await assertFailClosed("wrong nonce (replay on another episode)", verify(signed, env.domain, env.purpose, env.chainId, "owner-k3-2"));
await assertFailClosed("altered payload (envelope swapped, signature kept)", verify({ ...signed, envelope: altPayload.envelope }));
await assertFailClosed("wrong signature (other key)", verify({ ...signed, signature: otherSigned.signature }));
await assertFailClosed("wrong public key", verify({ ...signed, public_key: otherSigned.public_key }));
await assertFailClosed("wrong address", verify({ ...signed, address: otherSigned.address }));
await assertFailClosed("empty signature", verify({ ...signed, signature: "" }));
await assertFailClosed("garbage envelope", verify({ ...signed, envelope: "AAAA" }));

console.log("test-owner-fail-closed: ok (1 accept, 10 fail-closed rejections)");
