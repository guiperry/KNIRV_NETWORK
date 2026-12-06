// U22: archival verify at issue time for verifyMessageAtIssue (behaviour 6) —
// positive, wrong-domain and expired-now cases. These require the wasm to be
// rebuilt with the signing.verify_message_at_issue binding, so they are kept out
// of test-signing.mjs (whose low-S pre-check path runs offline). Run this file
// after `make wasm` / the U22 wasm rebuild.
import assert from "node:assert/strict";
import {
  initLocal,
  signMessageEnvelope,
  verifyMessageAtIssue,
  CONTROLLER_DOMAIN,
} from "../signing.js";

// Splits a protobuf message into ordered { fieldNo, tagByte, valueStart, end, raw }
// spans so individual varint fields can be swapped without re-marshaling (which
// would re-validate the window and reject an inverted envelope).
function splitMessageFields(buf) {
  const fields = [];
  let i = 0;
  while (i < buf.length) {
    const tagStart = i;
    let tag = 0, shift = 0;
    while (true) { const b = buf[i++]; tag |= (b & 0x7f) << shift; if (!(b & 0x80)) break; shift += 7; }
    const wireType = tag & 0x7;
    const valueStart = i;
    if (wireType === 0) { while (true) { const b = buf[i++]; if (!(b & 0x80)) break; } }
    else if (wireType === 2) { let len = 0, lshift = 0; while (true) { const b = buf[i++]; len |= (b & 0x7f) << lshift; lshift += 7; if (!(b & 0x80)) break; } i += len; }
    else throw new Error("unsupported wire type in message envelope");
    fields.push({ fieldNo: tag >> 3, tagByte: buf[tagStart], valueStart, end: i, raw: buf.subarray(tagStart, i) });
  }
  return fields;
}

const key = new Uint8Array(32);
key[31] = 1;

await initLocal();
await initLocal();

// (a) Valid at its issued-at time, even though it is now past expiry if checked "now".
const env = {
  domain: CONTROLLER_DOMAIN,
  purpose: "cli-sign",
  chainId: "knirv-testnet-1",
  nonce: "at-issue-pos",
  issuedAtUnix: 1_750_000_000,
  expiresAtUnix: 1_750_000_300,
  payload: new TextEncoder().encode("approve"),
};
const signed = await signMessageEnvelope(key, env);
await verifyMessageAtIssue(signed, env.domain, env.purpose, env.chainId, env.nonce);

// Wrong expected domain is rejected.
await assert.rejects(
  verifyMessageAtIssue(signed, "wrong.domain", env.purpose, env.chainId, env.nonce),
  /domain/,
);

// (b) An envelope issued after it expires is rejected at SIGNING time — the
// signing path validates the window before any signature is produced.
const inverted = { ...env, nonce: "at-issue-inv", issuedAtUnix: 1_750_000_300, expiresAtUnix: 1_750_000_000 };
await assert.rejects(
  signMessageEnvelope(key, inverted),
  /message envelope validity window is invalid/,
);

// (c) The verify-side window check is reachable only by mutating a validly signed
// envelope AFTER signing (signing itself rejects an inverted window via marshal).
// We take a valid signed envelope, then swap its issued-at and expires-at varint
// fields in the raw protobuf bytes — leaving the original signature intact — so
// that verifyMessageAtIssue evaluates the window at the (now inverted) issued-at
// time and fails it before the signature is checked.
{
  const winEnv = { ...env, nonce: "at-issue-win" };
  const winSigned = await signMessageEnvelope(key, winEnv);
  const bytes = Uint8Array.from(Buffer.from(winSigned.envelope, "base64"));
  const fields = splitMessageFields(bytes);
  let f6, f7;
  for (const f of fields) { if (f.fieldNo === 6) f6 = f; else if (f.fieldNo === 7) f7 = f; }
  const v6 = bytes.subarray(f6.valueStart, f6.end);
  const v7 = bytes.subarray(f7.valueStart, f7.end);
  const out = [];
  for (const f of fields) {
    if (f.fieldNo === 6) { out.push(f.tagByte, ...v7); }
    else if (f.fieldNo === 7) { out.push(f.tagByte, ...v6); }
    else { out.push(...f.raw); }
  }
  const mutated = { ...winSigned, envelope: Buffer.from(Uint8Array.from(out)).toString("base64") };
  await assert.rejects(
    verifyMessageAtIssue(mutated, winEnv.domain, winEnv.purpose, winEnv.chainId, winEnv.nonce),
    /window/,
  );
}

console.log("test-signing-atissue: ok");
