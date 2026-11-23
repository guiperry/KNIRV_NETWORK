import { describe, it, expect } from '@jest/globals';
import * as fs from 'fs';
import * as path from 'path';
import {
  generatePQCKeyPair,
  loadPQCKeyPair,
  marshalWithPrivateKeys,
  sign,
  verify,
} from '../keys';

// Shared key-file vectors (Rust core is the source of truth), see KNIRVBASE/testdata/keyfile.
const VECTOR_DIR = path.resolve(__dirname, '../../../../../../testdata/keyfile');
const readVector = (name: string): string => fs.readFileSync(path.join(VECTOR_DIR, name), 'utf8');
const fromBase64 = (s: string): Uint8Array => new Uint8Array(Buffer.from(s, 'base64'));
const toBase64 = (u: Uint8Array): string => Buffer.from(u).toString('base64');

// Rust-written key file: mldsa_private_key is the 32-byte FIPS 204 seed.
describe('Rust-written seed key file', () => {
  it('loads, expands the seed, and verifies the Rust signature', () => {
    const raw = readVector('rust_mldsa_seed_v2.json');
    const fixture = JSON.parse(raw);
    expect(fromBase64(fixture.mldsa_private_key).length).toBe(32);

    const kp = loadPQCKeyPair(raw);
    expect(kp.dilithiumPrivateKeyBytes?.length).toBe(4032);
    // The public key derived from the seed equals the one Rust wrote.
    expect(toBase64(kp.dilithiumPublicKeyBytes)).toBe(fixture.mldsa_public_key);

    const vec = JSON.parse(readVector('rust_mldsa_seed_v2.signature.json'));
    const message = fromBase64(vec.message);
    expect(verify(kp, message, fromBase64(vec.signature))).toBe(true);

    // Signs with the expanded key; the signature verifies, and survives a rewrite and reload.
    const mine = sign(kp, message);
    expect(verify(kp, message, mine)).toBe(true);
    const again = loadPQCKeyPair(marshalWithPrivateKeys(kp));
    expect(verify(again, message, mine)).toBe(true);
  });

  it('refuses a seed whose derived public key does not match mldsa_public_key', () => {
    const obj = JSON.parse(readVector('rust_mldsa_seed_v2.json'));
    const other = generatePQCKeyPair('other', 'signature');
    obj.mldsa_public_key = toBase64(other.dilithiumPublicKeyBytes);
    expect(() => loadPQCKeyPair(JSON.stringify(obj))).toThrow(/does not match/);
  });

  it('refuses a wrong format string or legacy algorithm name under the v2 header', () => {
    const base = JSON.parse(readVector('rust_mldsa_seed_v2.json'));
    const cases: Array<[string, (o: Record<string, unknown>) => void]> = [
      ['format knirv-pqc-key/v1', (o) => (o.format = 'knirv-pqc-key/v1')],
      ['empty format', (o) => (o.format = '')],
      ['missing format', (o) => delete o.format],
      ['legacy algorithm name', (o) => (o.algorithm = 'Kyber-768+ML-DSA-65')],
    ];
    for (const [name, edit] of cases) {
      const obj = { ...base };
      edit(obj);
      expect([name, (() => { try { loadPQCKeyPair(JSON.stringify(obj)); return 'loaded'; } catch { return 'refused'; } })()])
        .toEqual([name, 'refused']);
    }
  });
});

// Key files this binding writes (full ML-DSA-65 secret key) keep loading.
describe('TS-written full-key file', () => {
  it('still loads, signs and verifies', () => {
    const kp = generatePQCKeyPair('ts-full', 'signature');
    const loaded = loadPQCKeyPair(marshalWithPrivateKeys(kp));
    expect(loaded.dilithiumPrivateKeyBytes?.length).toBe(4032);
    const message = new TextEncoder().encode('ts-written full-key file');
    expect(verify(loaded, message, sign(loaded, message))).toBe(true);
  });
});
