/**
 * Per-DVE session link and promotion (plan D7.1 / D7.5, DVE-U25).
 *
 * - parseDveSession: reads `?dve=` (and optional `lease=`) from a query string.
 *   No `dve` means the main Arena. A present but invalid `dve` is `rejected`;
 *   it never falls back to main.
 * - promoteStagedError: promotes one staged error through
 *   registerNetworkErrorNodeOutcome. The body never carries a dveId; the
 *   server binds the DVE.
 *
 * No UI here. App wiring is a separate card.
 */

import type { DveStaging, DveStagedRecord } from './dveStaging';

export type DveSessionParse =
  | { mode: 'main' }
  | { mode: 'dve'; dveId: string; lease?: number }
  | { mode: 'rejected'; reason: string };

// Same id rule as dveStaging: no '.', no whitespace, no leading '-', max 128.
const DVE_ID_PATTERN = /^[A-Za-z0-9][A-Za-z0-9_-]{0,127}$/;

export const parseDveSession = (search: string): DveSessionParse => {
  const params = new URLSearchParams(search);
  if (!params.has('dve')) {
    return { mode: 'main' };
  }
  const dveId = params.get('dve') ?? '';
  if (!DVE_ID_PATTERN.test(dveId)) {
    return { mode: 'rejected', reason: 'INVALID_DVE_ID' };
  }
  const leaseRaw = params.get('lease');
  const lease = leaseRaw !== null && /^\d+$/.test(leaseRaw) ? Number(leaseRaw) : undefined;
  return lease === undefined ? { mode: 'dve', dveId } : { mode: 'dve', dveId, lease };
};

export type DveSessionErrorCode =
  | 'MISSING_DVE_ID'
  | 'INVALID_DVE_ID'
  | 'NOT_FOUND'
  | 'NOT_PROMOTABLE'
  | 'INVALID_REPORT'
  | 'REJECTED'
  | 'BAD_REGISTRATION';

export class DveSessionError extends Error {
  readonly code: DveSessionErrorCode;

  constructor(code: DveSessionErrorCode, message: string) {
    super(message);
    this.name = 'DveSessionError';
    this.code = code;
  }
}

export interface PromotionRegistrar {
  registerNetworkErrorNodeOutcome(body: {
    error_type: string;
    description: string;
    context?: Record<string, unknown>;
    severity?: number;
    source_ref?: Record<string, unknown>;
    announcement_ref?: string;
  }): Promise<{
    errorNodeId: string;
    role: 'originator' | 'witness' | null;
    originatorDveId: string | null;
    announcementRef: string | null;
  }>;
}

export interface PromotionDeps {
  staging: DveStaging;
  registrar: PromotionRegistrar;
  /** SHA-256 hex of a UTF-8 string. Injected; production passes crypto.subtle based digest. */
  digest: (text: string) => Promise<string>;
}

export interface PromotionResult {
  errorNodeId: string;
  role: 'originator' | 'witness';
  originatorDveId: string | null;
}

/** Deterministic JSON: object keys sorted recursively. */
export const canonicalJson = (value: unknown): string => {
  if (Array.isArray(value)) {
    return `[${value.map(canonicalJson).join(',')}]`;
  }
  if (value !== null && typeof value === 'object') {
    const obj = value as Record<string, unknown>;
    const keys = Object.keys(obj).sort();
    return `{${keys.map(k => `${JSON.stringify(k)}:${canonicalJson(obj[k])}`).join(',')}}`;
  }
  return JSON.stringify(value);
};



const assertReport = (payload: Record<string, unknown>): void => {
  const ok = (v: unknown): boolean => typeof v === 'string' && v.trim() !== '';
  if (!ok(payload.error_type) || !ok(payload.description)) {
    throw new DveSessionError('INVALID_REPORT', 'error_type and description are required');
  }
};

const isDefinitiveRefusal = (err: unknown): boolean => {
  const status = (err as { response?: { status?: number } })?.response?.status;
  return status === 400 || status === 409 || status === 422;
};

export const promoteStagedError = async (
  deps: PromotionDeps,
  dveId: string,
  errorId: string
): Promise<PromotionResult> => {
  if (!dveId) {
    throw new DveSessionError('MISSING_DVE_ID', 'a DVE session id is required to promote');
  }
  if (!DVE_ID_PATTERN.test(dveId)) {
    throw new DveSessionError('INVALID_DVE_ID', 'dve id is malformed');
  }

  const { staging, registrar, digest } = deps;
  const record: DveStagedRecord | null = staging.get(dveId, errorId);
  if (!record) {
    throw new DveSessionError('NOT_FOUND', `no staged error ${errorId} for dve ${dveId}`);
  }
  if (record.state !== 'staged' && record.state !== 'submitted') {
    throw new DveSessionError('NOT_PROMOTABLE', `error ${errorId} is ${record.state}`);
  }

  // Validate before any state change, so an invalid report stays `staged`.
  assertReport(record.payload);

  if (record.state === 'staged') {
    staging.submit(dveId, errorId);
  }

  const body: Parameters<PromotionRegistrar['registerNetworkErrorNodeOutcome']>[0] = {
    error_type: String(record.payload.error_type),
    description: String(record.payload.description),
    announcement_ref: await digest(canonicalJson(record.payload))
  };
  if (record.payload.context && typeof record.payload.context === 'object') {
    body.context = record.payload.context as Record<string, unknown>;
  }
  if (typeof record.payload.severity === 'number') {
    body.severity = record.payload.severity;
  }
  if (record.payload.source_ref && typeof record.payload.source_ref === 'object') {
    body.source_ref = record.payload.source_ref as Record<string, unknown>;
  }

  let outcome: Awaited<ReturnType<PromotionRegistrar['registerNetworkErrorNodeOutcome']>>;
  try {
    outcome = await registrar.registerNetworkErrorNodeOutcome(body);
  } catch (err) {
    if (isDefinitiveRefusal(err)) {
      const reason = `HTTP ${(err as { response?: { status?: number } }).response?.status}`;
      staging.markRejected(dveId, errorId, reason);
      throw new DveSessionError('REJECTED', `server refused error ${errorId}: ${reason}`);
    }
    // Any other failure: record stays `submitted` for retry.
    throw err;
  }

  if (typeof outcome.errorNodeId !== 'string' || outcome.errorNodeId.trim() === '') {
    throw new DveSessionError('BAD_REGISTRATION', 'registration returned no error node id');
  }
  if (outcome.role !== 'originator' && outcome.role !== 'witness') {
    throw new DveSessionError('BAD_REGISTRATION', 'registration returned no known role');
  }

  staging.markPromoted(dveId, errorId, outcome.errorNodeId);
  return {
    errorNodeId: outcome.errorNodeId,
    role: outcome.role,
    originatorDveId: outcome.originatorDveId
  };
};

/** Production digest helper (browser crypto.subtle). */
export const sha256Hex = async (text: string): Promise<string> => {
  const bytes = new TextEncoder().encode(text);
  const buf = await crypto.subtle.digest('SHA-256', bytes);
  return Array.from(new Uint8Array(buf))
    .map(b => b.toString(16).padStart(2, '0'))
    .join('');
};
