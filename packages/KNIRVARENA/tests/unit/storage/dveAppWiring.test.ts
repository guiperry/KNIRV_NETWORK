import { decideErrorSubmission, buildStagePayload } from '../../../src/storage/dveAppWiring';
import { parseDveSession } from '../../../src/storage/dveSession';

describe('decideErrorSubmission', () => {
  it('registers on the main Arena when there is no dve param', () => {
    expect(decideErrorSubmission(parseDveSession(''))).toEqual({ action: 'register-main' });
  });

  it('stages for the DVE when dve is valid', () => {
    expect(decideErrorSubmission(parseDveSession('?dve=dve-7&lease=3'))).toEqual({ action: 'stage', dveId: 'dve-7' });
  });

  it('blocks an invalid dve id and never falls back to main', () => {
    const plan = decideErrorSubmission(parseDveSession('?dve=bad.id'));
    expect(plan).toEqual({ action: 'blocked', reason: 'INVALID_DVE_ID' });
  });
});

describe('buildStagePayload', () => {
  it('carries the registration fields and no dveId', () => {
    const payload = buildStagePayload({ errorType: 'render', description: 'd', severity: 3 });
    expect(payload).toEqual({
      error_type: 'render',
      description: 'd',
      severity: 3,
      context: { source: 'KNIRV-CONTROLLER-user', submissionType: 'manual' },
    });
    expect(payload).not.toHaveProperty('dveId');
  });
});
