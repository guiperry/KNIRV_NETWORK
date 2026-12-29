/**
 * T-877 (AT0.1): Home Ground hides simulated game mechanics.
 * T1 Home render: no Tournament / Run Epoch / Results / Sabotage / Apply.
 * T2 Public render: Run Epoch present (regression guard).
 * T3 Store: simulated actions are no-ops on Home (state and engine calls unchanged).
 */
import React from 'react';
import { render, screen } from '@testing-library/react';
import { useKnirvana } from '../../../../src/components/game/stores/useKnirvana';
import { SabotageEngine, SabotageType } from '../../../../src/engine/Sabotage';
import { TrainingManager } from '../../../../src/engine/TrainingManager';
import GameUI from '../../../../src/components/game/GameUI';

jest.mock('../../../../src/components/game/VerifierOverlay', () => () => null);
jest.mock('../../../../src/components/game/DVEWorkspaceModal', () => () => null);
jest.mock('../../../../src/components/modals/AgentManagementModal', () => ({ AgentManagementModal: () => null }));
jest.mock('../../../../src/engine/TournamentControllerIntegration', () => ({
  initializeTournamentController: jest.fn(),
}));

const SIMULATED_LABELS = ['Tournament', 'Run Epoch', 'Results', 'Sabotage', 'Apply'];

describe('T1/T2: GameUI on each ground', () => {
  afterEach(() => useKnirvana.setState({ ground: 'public' }));

  it('T1: Home ground renders no simulated controls', () => {
    useKnirvana.setState({ ground: 'home', gamePhase: 'playing' });
    render(<GameUI />);
    for (const label of SIMULATED_LABELS) {
      expect(screen.queryByText(label, { exact: false })).toBeNull();
    }
  });

  it('T2: Public ground still renders Run Epoch', () => {
    useKnirvana.setState({ ground: 'public', gamePhase: 'playing' });
    render(<GameUI />);
    expect(screen.getByText('Run Epoch')).toBeTruthy();
  });
});

describe('T3: store guards on Home ground', () => {
  afterEach(() => {
    useKnirvana.setState({ ground: 'public' });
    jest.restoreAllMocks();
  });

  it('runEpoch, applySabotage, startTraining, hardenAgent do nothing and call no engine', async () => {
    const applySpy = jest.spyOn(SabotageEngine, 'applyEffect');
    const hardenSpy = jest.spyOn(TrainingManager.prototype, 'harden');
    useKnirvana.setState({ ground: 'home', gamePhase: 'playing', epochNumber: 3, nrnBalance: 100 });
    const before = useKnirvana.getState();

    await before.runEpoch();
    useKnirvana.getState().applySabotage('agent-1', SabotageType.NOISE_INJECTION, 2);
    useKnirvana.getState().startTraining('agent-1');
    useKnirvana.getState().hardenAgent('agent-1');

    const after = useKnirvana.getState();
    expect(after.epochNumber).toBe(3);
    expect(after.nrnBalance).toBe(100);
    expect(after.gamePhase).toBe('playing');
    expect(applySpy).not.toHaveBeenCalled();
    expect(hardenSpy).not.toHaveBeenCalled();
  });

  it('setGround switches the guard back on', () => {
    useKnirvana.getState().setGround('home');
    expect(useKnirvana.getState().ground).toBe('home');
    useKnirvana.getState().setGround('public');
    expect(useKnirvana.getState().ground).toBe('public');
  });
});
