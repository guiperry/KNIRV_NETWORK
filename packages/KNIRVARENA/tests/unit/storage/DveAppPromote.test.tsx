import { createDveStaging, type DveStagingStorage } from '../../../src/storage/dveStaging';
import { promoteStagedError, parseDveSession, type PromotionRegistrar } from '../../../src/storage/dveSession';
import { decideErrorSubmission, buildStagePayload, knownErrorStatusLabel } from '../../../src/storage/dveAppWiring';

// In-memory Storage double, independent of jsdom localStorage.
const memoryStorage = (): DveStagingStorage => {
  const data = new Map<string, string>();
  return {
    get length() {
      return data.size;
    },
    key: (i: number) => Array.from(data.keys())[i] ?? null,
    getItem: (k: string) => (data.has(k) ? (data.get(k) as string) : null),
    setItem: (k: string, v: string) => {
      data.set(k, v);
    },
    removeItem: (k: string) => {
      data.delete(k);
    }
  };
};

// Stand-in for the digest: deterministic, no crypto.subtle needed in jsdom.
const digest = async (text: string): Promise<string> => `d:${text.length}`;

const okRegistrar = (errorNodeId = 'en-42'): PromotionRegistrar & { calls: unknown[] } => {
  const calls: unknown[] = [];
  return {
    calls,
    registerNetworkErrorNodeOutcome: jest.fn(async (body: unknown) => {
      calls.push(body);
      return { errorNodeId, role: 'originator' as const, originatorDveId: 'dve-7', announcementRef: null };
    })
  } as PromotionRegistrar & { calls: unknown[] };
};

// Mirrors the App.tsx promoteDveStaged loop: per record, promote, write back, count.
const runPromoteLoop = async (
  staging: ReturnType<typeof createDveStaging>,
  registrar: PromotionRegistrar,
  dveId: string,
  writeBack: (errorId: string, errorNodeId: string) => void
): Promise<number> => {
  let promoted = 0;
  for (const record of staging.list(dveId)) {
    if (record.state !== 'staged' && record.state !== 'submitted') continue;
    try {
      const result = await promoteStagedError({ staging, registrar, digest }, dveId, record.errorId);
      writeBack(record.errorId, result.errorNodeId);
      promoted += 1;
    } catch {
      // App.tsx logs and continues; record stays staged/submitted or rejected.
    }
  }
  return promoted;
};

describe('DVE app promote (T-820)', () => {
  let staging: ReturnType<typeof createDveStaging>;
  const dveId = 'dve-7';

  beforeEach(() => {
    // One shared storage per test: createDveStaging calls the factory on every access.
    const store = memoryStorage();
    staging = createDveStaging(() => store);
  });

  it('stage -> promote -> writes networkErrorNodeId back for each staged error', async () => {
    const plan = decideErrorSubmission(parseDveSession('?dve=dve-7&lease=3'));
    expect(plan).toEqual({ action: 'stage', dveId });
    staging.stage(dveId, 'nrv-1', buildStagePayload({ errorType: 'render', description: 'boom', severity: 3 }));

    const registrar = okRegistrar('en-42');
    const written: Record<string, string> = {};
    const promoted = await runPromoteLoop(staging, registrar, dveId, (id, node) => {
      written[id] = node;
    });

    expect(promoted).toBe(1);
    expect(written).toEqual({ 'nrv-1': 'en-42' });
    expect(staging.get(dveId, 'nrv-1')?.state).toBe('promoted');
    expect(registrar.registerNetworkErrorNodeOutcome).toHaveBeenCalledTimes(1);
    const body = registrar.calls[0] as Record<string, unknown>;
    expect(body).toMatchObject({ error_type: 'render', description: 'boom', severity: 3 });
    expect(body).not.toHaveProperty('dveId');
  });

  it('skips records that are already promoted', async () => {
    staging.stage(dveId, 'nrv-1', buildStagePayload({ errorType: 'render', description: 'boom', severity: 1 }));
    await promoteStagedError({ staging, registrar: okRegistrar('en-1'), digest }, dveId, 'nrv-1');

    const registrar = okRegistrar('en-2');
    const promoted = await runPromoteLoop(staging, registrar, dveId, () => undefined);
    expect(promoted).toBe(0);
    expect(registrar.registerNetworkErrorNodeOutcome).not.toHaveBeenCalled();
  });

  it('transient failure keeps the record submitted and not promoted', async () => {
    staging.stage(dveId, 'nrv-1', buildStagePayload({ errorType: 'render', description: 'boom', severity: 1 }));
    const registrar: PromotionRegistrar = {
      registerNetworkErrorNodeOutcome: jest.fn(async () => {
        throw new Error('offline');
      })
    };
    const written: string[] = [];
    const promoted = await runPromoteLoop(staging, registrar, dveId, id => written.push(id));

    expect(promoted).toBe(0);
    expect(written).toEqual([]);
    expect(staging.get(dveId, 'nrv-1')?.state).toBe('submitted');
  });

  it('definitive refusal (HTTP 409) marks the record rejected and writes nothing back', async () => {
    staging.stage(dveId, 'nrv-1', buildStagePayload({ errorType: 'render', description: 'boom', severity: 1 }));
    const registrar: PromotionRegistrar = {
      registerNetworkErrorNodeOutcome: jest.fn(async () => {
        throw Object.assign(new Error('conflict'), { response: { status: 409 } });
      })
    };
    const written: string[] = [];
    const promoted = await runPromoteLoop(staging, registrar, dveId, id => written.push(id));

    expect(promoted).toBe(0);
    expect(written).toEqual([]);
    expect(staging.get(dveId, 'nrv-1')?.state).toBe('rejected');
  });

  it('known-error status: originator and witness labels, witness names the originator DVE', () => {
    expect(knownErrorStatusLabel('originator', 'dve-7')).toBe('Known error: you are the originator');
    expect(knownErrorStatusLabel('witness', 'dve-7')).toBe('Known error: you are a witness (originator dve-7)');
    expect(knownErrorStatusLabel('witness', null)).toBe('Known error: you are a witness');
  });

  it('witness promotion returns role and originator, and the status label reaches the UI write-back', async () => {
    staging.stage(dveId, 'nrv-1', buildStagePayload({ errorType: 'render', description: 'boom', severity: 1 }));
    const registrar: PromotionRegistrar = {
      registerNetworkErrorNodeOutcome: jest.fn(async () => ({
        errorNodeId: 'en-9',
        role: 'witness' as const,
        originatorDveId: 'dve-3',
        announcementRef: null
      }))
    };
    const labels: Record<string, string> = {};
    const result = await promoteStagedError({ staging, registrar, digest }, dveId, 'nrv-1');
    labels['nrv-1'] = knownErrorStatusLabel(result.role, result.originatorDveId);

    expect(result).toEqual({ errorNodeId: 'en-9', role: 'witness', originatorDveId: 'dve-3' });
    expect(labels['nrv-1']).toBe('Known error: you are a witness (originator dve-3)');
    expect(staging.get(dveId, 'nrv-1')?.state).toBe('promoted');
  });

  it('rejected dve session stages nothing and registers nothing', () => {
    const plan = decideErrorSubmission(parseDveSession('?dve=bad.id'));
    expect(plan).toEqual({ action: 'blocked', reason: 'INVALID_DVE_ID' });
    expect(staging.list(dveId)).toEqual([]);
  });

  it('main session keeps the main registration path', () => {
    expect(decideErrorSubmission(parseDveSession(''))).toEqual({ action: 'register-main' });
  });
});
