import { describe, it, expect } from '@jest/globals';
import * as fs from 'fs';
import * as path from 'path';
import { loadPQCKeyPair, marshalWithPrivateKeys } from '../keys';

// Shared key-file vectors (Rust core is the source of truth): KNIRVBASE/testdata/keyfile.
const VECTOR_DIR = path.resolve(__dirname, '../../../../../../testdata/keyfile');
const BYTE_FIELDS = ['kyber_public_key', 'kyber_private_key', 'mldsa_public_key', 'mldsa_private_key'] as const;
// Written verbatim. mldsa_private_key is the exception: a seed file loads to the full
// ML-DSA-65 secret key (4032 bytes), and that is what this binding writes back.
const VERBATIM_FIELDS = ['kyber_public_key', 'kyber_private_key', 'mldsa_public_key'] as const;
const FULL_MLDSA_SECRET_KEY_LEN = 4032;

const readVector = (name: string): string => fs.readFileSync(path.join(VECTOR_DIR, name), 'utf8');

describe('shared key-file vectors', () => {
  it('legacy number-array and base64 vectors load to identical byte fields', () => {
    const legacy = loadPQCKeyPair(readVector('pqc_key_legacy.json'));
    const b64 = loadPQCKeyPair(readVector('pqc_key_base64.json'));
    expect(Buffer.from(legacy.kyberPublicKeyBytes).equals(Buffer.from(b64.kyberPublicKeyBytes))).toBe(true);
    expect(Buffer.from(legacy.kyberPrivateKeyBytes ?? []).equals(Buffer.from(b64.kyberPrivateKeyBytes ?? []))).toBe(true);
    expect(Buffer.from(legacy.dilithiumPublicKeyBytes).equals(Buffer.from(b64.dilithiumPublicKeyBytes))).toBe(true);
    expect(Buffer.from(legacy.dilithiumPrivateKeyBytes ?? []).equals(Buffer.from(b64.dilithiumPrivateKeyBytes ?? []))).toBe(true);
    expect(b64.kyberPublicKeyBytes.length).toBe(1184);
    // The 32-byte seed in the file is expanded to the full secret key on load.
    expect(b64.dilithiumPrivateKeyBytes?.length).toBe(FULL_MLDSA_SECRET_KEY_LEN);
  });

  it('base64 vector round-trips: verbatim fields are byte-for-byte, the ML-DSA secret is the expanded key', () => {
    const raw = readVector('pqc_key_base64.json');
    const want = JSON.parse(raw);
    const kp = loadPQCKeyPair(raw);
    const got = JSON.parse(marshalWithPrivateKeys(kp));
    for (const field of VERBATIM_FIELDS) {
      expect(got[field]).toBe(want[field]);
    }
    const written = Buffer.from(got.mldsa_private_key, 'base64');
    expect(written.length).toBe(FULL_MLDSA_SECRET_KEY_LEN);
    expect(written.equals(Buffer.from(kp.dilithiumPrivateKeyBytes ?? []))).toBe(true);
  });

  it('legacy vector is written back as the base64 vector', () => {
    const want = JSON.parse(readVector('pqc_key_base64.json'));
    const fromBase64 = JSON.parse(marshalWithPrivateKeys(loadPQCKeyPair(readVector('pqc_key_base64.json'))));
    const got = JSON.parse(marshalWithPrivateKeys(loadPQCKeyPair(readVector('pqc_key_legacy.json'))));
    for (const field of BYTE_FIELDS) {
      expect(typeof got[field]).toBe('string');
    }
    for (const field of VERBATIM_FIELDS) {
      expect(got[field]).toBe(want[field]);
    }
    expect(got.mldsa_private_key).toBe(fromBase64.mldsa_private_key);
  });
});
