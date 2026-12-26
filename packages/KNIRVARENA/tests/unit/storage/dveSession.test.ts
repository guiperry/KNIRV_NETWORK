import { createDveStaging, type DveStagingStorage } from '../../../src/storage/dveStaging';
import {
  canonicalJson,
  DveSessionError,
  parseDveSession,
  promoteStagedError,
  type PromotionRegistrar
} from '../../../src/storage/dveSession';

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

const digest = async (text: string) => `d:${text.length}`;

const report = {
  error_type: 'build_failure',
  description: 'tsc fails on DVE link',
  source_ref: { repo: 'KNIRVARENA', path: 'src/App.tsx' }
};

const setup = (registrar: Partial<PromotionRegistrar>) => {
  const storage = memoryStorage();
  const staging = createDveStaging(() => storage);
  const reg: PromotionRegistrar = {
    registerNetworkErrorNodeOutcome: jest.fn(),
    ...registrar
  } as PromotionRegistrar;
  staging.stage('dve-a', 'err-1', report);
  return { staging, reg, deps: { staging, registrar: reg, digest } };
};

describe('parseDveSession', () => {
  it('no dve gives main', () => {
    expect(parseDveSession('?pair=p1')).toEqual({ mode: 'main' });
  });

  it('valid dve gives dve mode', () => {
    expect(parseDveSession('?dve=dve-a_1')).toEqual({ mode: 'dve', dveId: 'dve-a_1' });
  });

  it('lease numeric is kept, non-numeric dropped', () => {
    expect(parseDveSession('?dve=dve-a&lease=30')).toEqual({ mode: 'dve', dveId: 'dve-a', lease: 30 });
    expect(parseDveSession('?dve=dve-a&lease=abc')).toEqual({ mode: 'dve', dveId: 'dve-a' });
  });

  it.each(['?dve=', '?dve=../x', '?dve=a.b', '?dve=-lead', '?dve=a%20b', `?dve=${'a'.repeat(129)}`])(
    'invalid dve %s is rejected, never main',
    search => {
      expect(parseDveSession(search).mode).toBe('rejected');
    }
  );
});

describe('canonicalJson', () => {
  it('sorts keys recursively', () => {
    expect(canonicalJson({ b: 1, a: { d: 2, c: [{ z: 1, y: 2 }] } })).toBe('{"a":{"c":[{"y":2,"z":1}],"d":2},"b":1}');
  });
});

describe('promoteStagedError', () => {
  it('originator outcome: promoted with node id and role', async () => {
    const { staging, reg, deps } = setup({
      registerNetworkErrorNodeOutcome: jest.fn().mockResolvedValue({
        errorNodeId: 'en-1',
        role: 'originator',
        originatorDveId: 'dve-a',
        announcementRef: null
      })
    });
    const result = await promoteStagedError(deps, 'dve-a', 'err-1');
    expect(result).toEqual({ errorNodeId: 'en-1', role: 'originator', originatorDveId: 'dve-a' });
    expect(staging.get('dve-a', 'err-1')?.state).toBe('promoted');
    expect(staging.get('dve-a', 'err-1')?.networkErrorNodeId).toBe('en-1');
    expect(reg.registerNetworkErrorNodeOutcome).toHaveBeenCalledTimes(1);
  });

  it('witness outcome is also promoted', async () => {
    const { staging, deps } = setup({
      registerNetworkErrorNodeOutcome: jest.fn().mockResolvedValue({
        errorNodeId: 'en-2',
        role: 'witness',
        originatorDveId: 'dve-z',
        announcementRef: null
      })
    });
    const result = await promoteStagedError(deps, 'dve-a', 'err-1');
    expect(result.role).toBe('witness');
    expect(staging.get('dve-a', 'err-1')?.state).toBe('promoted');
  });

  it('body carries source_ref and digest, never a dveId', async () => {
    const fn = jest.fn().mockResolvedValue({ errorNodeId: 'en-1', role: 'originator', originatorDveId: null, announcementRef: null });
    const { deps } = setup({ registerNetworkErrorNodeOutcome: fn });
    await promoteStagedError(deps, 'dve-a', 'err-1');
    const body = fn.mock.calls[0][0];
    expect(body.source_ref).toEqual(report.source_ref);
    expect(body.announcement_ref).toBe(`d:${canonicalJson(report).length}`);
    expect(JSON.stringify(body)).not.toContain('dve-a');
  });

  it('missing and malformed dve id fail before any lookup or network call', async () => {
    const { reg, deps } = setup({});
    await expect(promoteStagedError(deps, '', 'err-1')).rejects.toMatchObject({ code: 'MISSING_DVE_ID' });
    await expect(promoteStagedError(deps, '../x', 'err-1')).rejects.toMatchObject({ code: 'INVALID_DVE_ID' });
    expect(reg.registerNetworkErrorNodeOutcome).not.toHaveBeenCalled();
  });

  it('unknown error gives NOT_FOUND', async () => {
    const { deps } = setup({});
    await expect(promoteStagedError(deps, 'dve-a', 'nope')).rejects.toMatchObject({ code: 'NOT_FOUND' });
  });

  it('already promoted or rejected gives NOT_PROMOTABLE', async () => {
    const { staging, deps } = setup({
      registerNetworkErrorNodeOutcome: jest.fn().mockResolvedValue({ errorNodeId: 'en-1', role: 'originator', originatorDveId: null, announcementRef: null })
    });
    await promoteStagedError(deps, 'dve-a', 'err-1');
    await expect(promoteStagedError(deps, 'dve-a', 'err-1')).rejects.toMatchObject({ code: 'NOT_PROMOTABLE' });
    staging.stage('dve-a', 'err-2', report);
    staging.submit('dve-a', 'err-2');
    staging.markRejected('dve-a', 'err-2', 'x');
    await expect(promoteStagedError(deps, 'dve-a', 'err-2')).rejects.toMatchObject({ code: 'NOT_PROMOTABLE' });
  });

  it('invalid report gives INVALID_REPORT and the record stays staged', async () => {
    const storage = memoryStorage();
    const staging = createDveStaging(() => storage);
    staging.stage('dve-a', 'bad', { error_type: '', description: 'x' });
    const reg = { registerNetworkErrorNodeOutcome: jest.fn() } as unknown as PromotionRegistrar;
    await expect(promoteStagedError({ staging, registrar: reg, digest }, 'dve-a', 'bad')).rejects.toMatchObject({
      code: 'INVALID_REPORT'
    });
    expect(staging.get('dve-a', 'bad')?.state).toBe('staged');
    expect(reg.registerNetworkErrorNodeOutcome).not.toHaveBeenCalled();
  });

  it('HTTP 422 marks rejected and throws REJECTED', async () => {
    const { staging, deps } = setup({
      registerNetworkErrorNodeOutcome: jest.fn().mockRejectedValue(Object.assign(new Error('bad'), { response: { status: 422 } }))
    });
    await expect(promoteStagedError(deps, 'dve-a', 'err-1')).rejects.toMatchObject({ code: 'REJECTED' });
    expect(staging.get('dve-a', 'err-1')?.state).toBe('rejected');
  });

  it('network failure leaves record submitted for retry', async () => {
    const fn = jest.fn().mockRejectedValueOnce(new Error('offline')).mockResolvedValueOnce({ errorNodeId: 'en-9', role: 'originator', originatorDveId: null, announcementRef: null });
    const { staging, deps } = setup({ registerNetworkErrorNodeOutcome: fn });
    await expect(promoteStagedError(deps, 'dve-a', 'err-1')).rejects.toThrow('offline');
    expect(staging.get('dve-a', 'err-1')?.state).toBe('submitted');
    await expect(promoteStagedError(deps, 'dve-a', 'err-1')).resolves.toMatchObject({ errorNodeId: 'en-9' });
    expect(staging.get('dve-a', 'err-1')?.state).toBe('promoted');
  });

  it('unknown role gives BAD_REGISTRATION and stays submitted', async () => {
    const { staging, deps } = setup({
      registerNetworkErrorNodeOutcome: jest.fn().mockResolvedValue({ errorNodeId: 'en-1', role: null, originatorDveId: null, announcementRef: null })
    });
    await expect(promoteStagedError(deps, 'dve-a', 'err-1')).rejects.toBeInstanceOf(DveSessionError);
    await expect(promoteStagedError(deps, 'dve-a', 'err-1')).rejects.toMatchObject({ code: 'BAD_REGISTRATION' });
    expect(staging.get('dve-a', 'err-1')?.state).toBe('submitted');
  });

  it('empty node id gives BAD_REGISTRATION', async () => {
    const { deps } = setup({
      registerNetworkErrorNodeOutcome: jest.fn().mockResolvedValue({ errorNodeId: ' ', role: 'originator', originatorDveId: null, announcementRef: null })
    });
    await expect(promoteStagedError(deps, 'dve-a', 'err-1')).rejects.toMatchObject({ code: 'BAD_REGISTRATION' });
  });

  it('DVE isolation: a staged error under another dve is not found', async () => {
    const { deps } = setup({});
    await expect(promoteStagedError(deps, 'dve-b', 'err-1')).rejects.toMatchObject({ code: 'NOT_FOUND' });
  });
});
