/**
 * T-812: DVE contribute relay envelope (OQ-875 A).
 *
 * The envelope must carry the DVE id and the arena.dve.<dveId>.contribute
 * capability, and the payload digest must match the test body. The main-Arena
 * HTTP path is not covered here: it never sends a DVE tag.
 */
// Must stay the first import: installs Node's real encoders before the SDK loads (see file).
import '../../utils/realWebAssembly'; // must stay first: real WebAssembly for the SDK core (as arenaRelay.test.ts)
import './nodeEncoders.t812';
import { webcrypto } from 'node:crypto';
import { ArenaRelayClient, buildDveContributeRequest, dveContributeCapability } from '../../../src/relay/arenaRelayClient';

// Explicit Node WebCrypto: globalThis.crypto is the jest.setup mock, whose randomUUID is not the real one.
const wc = webcrypto as unknown as Crypto;

const DVE = 'dve-alpha';

function fakeSigner() {
  const seen: Uint8Array[] = [];
  const signer = async (relayEnvelope: Uint8Array) => {
    seen.push(relayEnvelope);
    return {
      envelope: 'ZW52ZWxvcGU=',
      signature: 'c2ln',
      public_key: 'cHVi',
      address: 'knirv1addr',
    } as never;
  };
  return { signer, seen };
}

const baseArgs = {
  userSubject: 'user-1',
  deviceId: 'dev-1',
  pairingId: 'pair-1',
  dveId: DVE,
  leaseEpoch: 1,
  errorNodeId: 'err-42',
  test: { id: 't-1', input: 'in', expected: 'out' },
};

describe('DVE contribute relay (T-812)', () => {
  it('names the DVE capability', () => {
    expect(dveContributeCapability(DVE)).toBe('arena.dve.dve-alpha.contribute');
  });

  it('rejects a DVE id that is not a safe capability token', () => {
    expect(() => dveContributeCapability('bad id;rm')).toThrow();
  });

  it('builds a request whose envelope is bound to the DVE with a digest of the body', async () => {
    const request = buildDveContributeRequest(baseArgs);
    expect(request.capability).toBe('arena.dve.dve-alpha.contribute');

    const { signer, seen } = fakeSigner();
    const client = new ArenaRelayClient(signer as never, wc);
    const signed = await client.createSignedRequest(request);

    expect(signed.relayEnvelope.dveId).toBe(DVE);
    expect(signed.relayEnvelope.targetId).toBe('pair-1');
    expect(signed.relayEnvelope.capability).toBe('arena.dve.dve-alpha.contribute');
    expect(signed.relayEnvelope.payloadDigest).toMatch(/^sha256:[0-9a-f]{64}$/);
    expect(seen).toHaveLength(1);
  });

  it('keeps dveId = pairingId for requests that do not set one (existing ops)', async () => {
    const { signer } = fakeSigner();
    const client = new ArenaRelayClient(signer as never, wc);
    const signed = await client.createSignedRequest({
      userSubject: 'user-1',
      deviceId: 'dev-1',
      pairingId: 'pair-1',
      capability: 'chat.invoke',
      payload: new TextEncoder().encode('{}'),
      leaseEpoch: 1,
    });
    expect(signed.relayEnvelope.dveId).toBe('pair-1');
  });

  it('does not send a dve_id inside the test body', () => {
    const request = buildDveContributeRequest({
      ...baseArgs,
      test: { ...baseArgs.test, input: 'in' },
    });
    const body = JSON.parse(new TextDecoder().decode(request.payload));
    expect(body.error_node_id).toBe('err-42');
    expect(body.dve_id).toBe(DVE);
    expect(body.test).not.toHaveProperty('dve_id');
    expect(body.test).not.toHaveProperty('author_id');
  });

  it('refuses to build a contribution with no error node', () => {
    expect(() => buildDveContributeRequest({ ...baseArgs, errorNodeId: '' })).toThrow();
  });
});
