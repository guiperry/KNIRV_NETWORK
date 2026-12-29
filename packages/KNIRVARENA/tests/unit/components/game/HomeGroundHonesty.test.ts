/**
 * T-877 (AT0.1) T4 honesty check, behaviour form (rev3, replaces the source-regex T4).
 * For each of the five simulated store actions: on Home ground the action changes no
 * state and calls no engine; on Public ground the same action still does its work
 * (so the guard is a real check, not a stub).
 * Limit: the store itself still imports engine modules at top level (split is AT2.1).
 */
import { useKnirvana } from '../../../../src/components/game/stores/useKnirvana';
import { SabotageEngine, SabotageType } from '../../../../src/engine/Sabotage';
import { TrainingManager } from '../../../../src/engine/TrainingManager';

const AGENT = { id: 'agent-1', name: 'Agent One' } as any;

function seed(ground: 'home' | 'public') {
  useKnirvana.setState({
    ground,
    gamePhase: 'playing',
    epochNumber: 3,
    nrnBalance: 100,
    agents: [AGENT],
    errorNodes: [],
    pushToast: jest.fn(),
  } as any);
}

describe('T4: simulated actions, behaviour on each ground', () => {
  let applySpy: jest.SpyInstance;
  let hardenSpy: jest.SpyInstance;
  let logSpy: jest.SpyInstance;

  beforeEach(() => {
    applySpy = jest.spyOn(SabotageEngine, 'applyEffect').mockImplementation(() => undefined as any);
    hardenSpy = jest.spyOn(TrainingManager.prototype, 'harden').mockImplementation(() => undefined as any);
    logSpy = jest.spyOn(console, 'log').mockImplementation(() => undefined);
  });

  afterEach(() => {
    useKnirvana.setState({ ground: 'public' });
    jest.restoreAllMocks();
  });

  it('Home: runEpoch, applySabotage, startTraining, distillTrajectory, hardenAgent change nothing and call no engine', async () => {
    seed('home');
    const before = useKnirvana.getState();
    const agentsBefore = before.agents;

    await useKnirvana.getState().runEpoch();
    useKnirvana.getState().applySabotage('agent-1', SabotageType.NOISE_INJECTION, 2);
    useKnirvana.getState().startTraining('agent-1');
    useKnirvana.getState().distillTrajectory('agent-1');
    useKnirvana.getState().hardenAgent('agent-1');

    const after = useKnirvana.getState();
    expect(after.epochNumber).toBe(3);
    expect(after.nrnBalance).toBe(100);
    expect(after.gamePhase).toBe('playing');
    expect(after.agents).toBe(agentsBefore);
    expect(applySpy).not.toHaveBeenCalled();
    expect(hardenSpy).not.toHaveBeenCalled();
    const trainingLogs = logSpy.mock.calls.filter(c => String(c[0]).includes('[Training]'));
    expect(trainingLogs).toEqual([]);
  });

  it('Public: runEpoch advances the epoch (guard is not a stub)', async () => {
    seed('public');
    await useKnirvana.getState().runEpoch();
    expect(useKnirvana.getState().epochNumber).toBe(4);
  });

  it('Public: applySabotage calls the engine', () => {
    seed('public');
    useKnirvana.getState().applySabotage('agent-1', SabotageType.NOISE_INJECTION, 2);
    expect(applySpy).toHaveBeenCalledTimes(1);
  });

  it('Public: startTraining moves to training phase', () => {
    seed('public');
    useKnirvana.getState().startTraining('agent-1');
    expect(useKnirvana.getState().gamePhase).toBe('training');
  });

  it('Public: distillTrajectory logs the distillation', () => {
    seed('public');
    useKnirvana.getState().distillTrajectory('agent-1');
    expect(logSpy.mock.calls.some(c => String(c[0]).includes('Distilling trajectory'))).toBe(true);
  });

  it('Public: hardenAgent calls the trainer', () => {
    seed('public');
    useKnirvana.getState().hardenAgent('agent-1');
    expect(hardenSpy).toHaveBeenCalledTimes(1);
  });
});
