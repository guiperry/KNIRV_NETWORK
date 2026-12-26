/**
 * DVE app wiring helpers (T-820). Pure decisions so App.tsx stays thin and the
 * rules are unit-testable without React.
 *
 * - main session: error submissions register on the network as before.
 * - dve session: error submissions are staged for the DVE and promoted later.
 * - rejected session: nothing is staged or registered; never falls back to main.
 */

import type { DveSessionParse } from './dveSession';

export type ErrorSubmissionPlan =
  | { action: 'register-main' }
  | { action: 'stage'; dveId: string }
  | { action: 'blocked'; reason: string };

export const decideErrorSubmission = (session: DveSessionParse): ErrorSubmissionPlan => {
  switch (session.mode) {
    case 'main':
      return { action: 'register-main' };
    case 'dve':
      return { action: 'stage', dveId: session.dveId };
    case 'rejected':
      return { action: 'blocked', reason: session.reason };
  }
};

export interface ErrorSubmissionFields {
  errorType: string;
  description: string;
  severity: number;
}

/** Staged payload: same shape registerNetworkErrorNodeOutcome expects (no dveId, the server binds the DVE). */
export const buildStagePayload = (fields: ErrorSubmissionFields): Record<string, unknown> => ({
  error_type: fields.errorType,
  description: fields.description,
  severity: fields.severity,
  context: { source: 'KNIRV-CONTROLLER-user', submissionType: 'manual' },
});

/**
 * Known-error status shown after a DVE promotion (T-820 acceptance): the
 * registrar says whether this DVE created the network error node (originator)
 * or joined an existing one (witness). The originator DVE id is named for witnesses.
 */
export const knownErrorStatusLabel = (
  role: 'originator' | 'witness',
  originatorDveId: string | null
): string => {
  if (role === 'originator') {
    return 'Known error: you are the originator';
  }
  return originatorDveId
    ? `Known error: you are a witness (originator ${originatorDveId})`
    : 'Known error: you are a witness';
};
