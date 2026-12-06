import { readFileSync } from 'node:fs';
import { fileURLToPath } from 'node:url';
import { assertLowS, verifyMessage, verifyMessageAtIssue, type SignedMessageEnvelope } from './signing.js';

const N = BigInt('0xFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFEBAAEDCE6AF48A03BBFD25E8CD0364141');
const HALF = N >> 1n;

function sigWithS(s: bigint): Uint8Array {
  const out = new Uint8Array(64);
  out[31] = 1; // r = 1, irrelevant to the s bound
  let v = s;
  for (let i = 63; i >= 32; i--) {
    out[i] = Number(v & 0xffn);
    v >>= 8n;
  }
  return out;
}

function expectThrows(fn: () => void, label: string): void {
  let threw = false;
  try {
    fn();
  } catch {
    threw = true;
  }
  if (!threw) throw new Error(`${label}: expected a throw`);
}

// Boundaries of the low-S rule.
assertLowS(sigWithS(1n));
assertLowS(sigWithS(HALF));
expectThrows(() => assertLowS(sigWithS(HALF + 1n)), 's = n/2 + 1');
expectThrows(() => assertLowS(sigWithS(N - 1n)), 's = n - 1');
expectThrows(() => assertLowS(sigWithS(0n)), 's = 0');
// Non-64-byte input is left to the core.
assertLowS(new Uint8Array([1, 2, 3]));

// The high-S vector is rejected before any native call.
const vector = JSON.parse(
  readFileSync(fileURLToPath(new URL('../../testvectors/signing/low_s_v1.json', import.meta.url)), 'utf8'),
) as {
  domain: string; purpose: string; chain_id: string; nonce: string; now_unix: number;
  high_s: { signed: { envelope_base64: string; public_key_base64: string; address: string; signature_base64: string } };
};
const high: SignedMessageEnvelope = {
  envelope: vector.high_s.signed.envelope_base64,
  public_key: vector.high_s.signed.public_key_base64,
  address: vector.high_s.signed.address,
  signature: vector.high_s.signed.signature_base64,
};

verifyMessage(high, vector.domain, vector.purpose, vector.chain_id, vector.nonce, new Date(vector.now_unix * 1000))
  .then(
    () => {
      throw new Error('high-S vector was accepted');
    },
    (err: unknown) => {
      if (!String(err).includes('low-S')) throw new Error(`unexpected error: ${String(err)}`);
      console.log('lowS.test: ok');
    },
  );

// verifyMessageAtIssue shares the same low-S pre-check: the high-S vector must be
// rejected before any core binding is reached (so this holds even though the
// shipped wasm has not been rebuilt with signing.verify_message_at_issue).
verifyMessageAtIssue(high, vector.domain, vector.purpose, vector.chain_id, vector.nonce)
  .then(
    () => {
      throw new Error('high-S vector was accepted by verifyMessageAtIssue');
    },
    (err: unknown) => {
      if (!String(err).includes('low-S')) throw new Error(`unexpected error: ${String(err)}`);
      console.log('lowS.test verifyMessageAtIssue: ok');
    },
  );
