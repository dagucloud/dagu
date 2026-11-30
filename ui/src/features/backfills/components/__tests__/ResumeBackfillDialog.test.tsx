// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

import {
  act,
  fireEvent,
  render,
  screen,
  waitFor,
} from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import {
  BackfillOnFailure,
  BackfillPlanSlotAction,
  BackfillRerun,
  BackfillStatus,
  type components,
} from '@/api/v1/schema';
import { UserPreferencesProvider } from '@/contexts/UserPreference';
import { I18nProvider } from '@/i18n/I18nProvider';
import { ResumeBackfillDialog } from '../ResumeBackfillDialog';
import { preloadStaticCatalogs } from '@/test/catalogs';

preloadStaticCatalogs();

type Backfill = components['schemas']['Backfill'];
type BackfillPlan = components['schemas']['BackfillPlan'];

const post = vi.hoisted(() => vi.fn());
vi.mock('@/hooks/api', () => ({ useClient: () => ({ POST: post }) }));

const BACKFILL: Backfill = {
  id: 'bf123456',
  dag: 'etl',
  status: BackfillStatus.failed,
  submittedAt: '2026-11-01T00:00:00Z',
  rerun: BackfillRerun.none,
  maxConcurrency: 1,
  onFailure: BackfillOnFailure.stop,
  slotCount: 3,
  counts: { succeeded: 1, failed: 1, 'not run': 1 },
};

function plan(revision: string, runs: number): BackfillPlan {
  return {
    dag: 'etl',
    rerun: BackfillRerun.failed,
    runCounts: { none: runs, failed: runs, all: runs },
    concurrency: 1,
    queueLimit: 1,
    revision,
    slots: Array.from({ length: runs }, (_, i) => ({
      slot: `2026-10-0${i + 1}T02:00:00Z`,
      windowEnd: `2026-10-0${i + 1}T02:00:00Z`,
      action: BackfillPlanSlotAction.run,
    })),
    warnings: ['Live runs may wait behind an executing backfill run.'],
  };
}

function renderDialog(onResumed = vi.fn()) {
  render(
    <ResumeBackfillDialog
      backfill={BACKFILL}
      remoteNode="local"
      open
      onOpenChange={vi.fn()}
      onResumed={onResumed}
    />
  );
  return onResumed;
}

describe('ResumeBackfillDialog', () => {
  beforeEach(() => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    post.mockReset();
  });
  afterEach(() => {
    vi.useRealTimers();
  });

  // The dialog asks for a plan 400 ms after the last change. A test moves the
  // clock past that instead of waiting for it.
  const replan = () => act(() => vi.advanceTimersByTimeAsync(400));

  it('shows the plan, then resumes with its revision', async () => {
    post
      .mockResolvedValueOnce({ data: { plan: plan('r1', 2) } })
      .mockResolvedValueOnce({
        data: {
          plan: plan('r1', 2),
          backfill: { ...BACKFILL, status: BackfillStatus.running },
        },
      });
    const onResumed = renderDialog();

    expect(screen.getByRole('button', { name: 'Resume' })).toBeDisabled();
    await replan();
    expect(await screen.findByText('Runs 2 slots')).toBeInTheDocument();
    expect(
      screen.getByText('Live runs may wait behind an executing backfill run.')
    ).toBeInTheDocument();
    expect(post).toHaveBeenLastCalledWith('/backfills/{backfillId}/resume', {
      params: {
        path: { backfillId: 'bf123456' },
        query: { remoteNode: 'local' },
      },
      body: {
        maxConcurrency: 1,
        onFailure: BackfillOnFailure.stop,
        dryRun: true,
      },
    });

    fireEvent.click(screen.getByRole('button', { name: 'Resume 2 runs' }));
    await waitFor(() => expect(onResumed).toHaveBeenCalled());
    expect(post).toHaveBeenLastCalledWith('/backfills/{backfillId}/resume', {
      params: {
        path: { backfillId: 'bf123456' },
        query: { remoteNode: 'local' },
      },
      body: {
        maxConcurrency: 1,
        onFailure: BackfillOnFailure.stop,
        revision: 'r1',
      },
    });
  });

  it('shows a plan that changed instead of resuming', async () => {
    post
      .mockResolvedValueOnce({ data: { plan: plan('r1', 2) } })
      .mockResolvedValueOnce({
        error: { plan: plan('r2', 3) },
        response: { status: 409 },
      });
    const onResumed = renderDialog();

    await replan();
    fireEvent.click(
      await screen.findByRole('button', { name: 'Resume 2 runs' })
    );
    expect(
      await screen.findByText('The plan changed. Review it and resume again.')
    ).toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Resume 3 runs' })).toBeEnabled();
    expect(onResumed).not.toHaveBeenCalled();
  });

  it('resumes only with the options its plan was made with', async () => {
    let answer: (value: unknown) => void = () => {};
    post
      .mockResolvedValueOnce({ data: { plan: plan('r1', 2) } })
      .mockImplementationOnce(
        () => new Promise((resolve) => (answer = resolve))
      );
    renderDialog();
    await replan();
    await screen.findByText('Runs 2 slots');

    fireEvent.change(screen.getByRole('spinbutton'), {
      target: { value: '2' },
    });
    expect(
      screen.getByRole('button', { name: 'Resume 2 runs' })
    ).toBeDisabled();
    expect(screen.getByText('Runs 2 slots')).toBeInTheDocument();

    await replan();
    await waitFor(() => expect(post).toHaveBeenCalledTimes(2));
    answer({ data: { plan: plan('r2', 2) } });
    await waitFor(() =>
      expect(
        screen.getByRole('button', { name: 'Resume 2 runs' })
      ).toBeEnabled()
    );
  });

  describe('in French', () => {
    afterEach(() => {
      localStorage.clear();
    });

    // With no run to resume, the disabled button still shows the count.
    // French writes 0 in the singular, so the label puts the count in
    // brackets, away from the noun.
    it('labels a plan with no run', async () => {
      localStorage.setItem(
        'user_preferences',
        JSON.stringify({ locale: 'fr' })
      );
      post.mockResolvedValueOnce({ data: { plan: plan('r1', 0) } });
      render(
        <UserPreferencesProvider>
          <I18nProvider>
            <ResumeBackfillDialog
              backfill={BACKFILL}
              remoteNode="local"
              open
              onOpenChange={vi.fn()}
              onResumed={vi.fn()}
            />
          </I18nProvider>
        </UserPreferencesProvider>
      );

      await replan();
      expect(await screen.findByText(/^Rien à reprendre/)).toBeInTheDocument();
      expect(
        screen.getByRole('button', { name: 'Reprendre les exécutions (0)' })
      ).toBeDisabled();
    });
  });
});
