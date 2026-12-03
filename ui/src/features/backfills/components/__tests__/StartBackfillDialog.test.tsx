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
import {
  type BackfillTarget,
  loadsRange,
  StartBackfillDialog,
} from '../StartBackfillDialog';
import { preloadStaticCatalogs } from '@/test/catalogs';

preloadStaticCatalogs();

type BackfillPlan = components['schemas']['BackfillPlan'];

const post = vi.hoisted(() => vi.fn());
/** The DAG's details, which a test may set. */
const details = vi.hoisted(() => ({ dag: undefined as unknown }));
vi.mock('@/hooks/api', () => ({
  useClient: () => ({ POST: post }),
  useQuery: () => ({ data: details.dag ? { dag: details.dag } : undefined }),
}));
/** Whether the user is an administrator, which a test may set. */
const auth = vi.hoisted(() => ({ admin: true }));
vi.mock('@/contexts/AuthContext', () => ({
  useCanManageProfiles: () => true,
  useIsAdmin: () => auth.admin,
}));
vi.mock('@/features/dags/hooks/useProfiles', () => ({
  useProfiles: () => ({
    activeProfiles: [{ name: 'night' }, { name: 'prod', protected: true }],
  }),
}));

function plan(revision: string, runs: number): BackfillPlan {
  return {
    dag: 'etl',
    rerun: BackfillRerun.none,
    runCounts: { none: 2, failed: 3, all: 5 },
    concurrency: 1,
    queueLimit: 1,
    revision,
    slots: Array.from({ length: runs }, (_, i) => ({
      slot: `2026-10-0${i + 1}T02:00:00Z`,
      windowEnd: `2026-10-0${i + 1}T02:00:00Z`,
      action: BackfillPlanSlotAction.run,
    })),
  };
}

function renderDialog(target: BackfillTarget, onStarted = vi.fn()) {
  render(
    <StartBackfillDialog
      fileName="etl"
      remoteNode="local"
      target={target}
      open
      onOpenChange={vi.fn()}
      onStarted={onStarted}
    />
  );
  return onStarted;
}

const lastBody = () =>
  (post.mock.calls[post.mock.calls.length - 1]?.[1] as { body: unknown }).body;

describe('StartBackfillDialog', () => {
  beforeEach(() => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    post.mockReset();
    details.dag = undefined;
    auth.admin = true;
  });
  afterEach(() => {
    vi.useRealTimers();
  });

  // The dialog asks for a plan 400 ms after the last change. A test moves the
  // clock past that instead of waiting for it.
  const replan = () => act(() => vi.advanceTimersByTimeAsync(400));

  // A missed span opens with its bounds as fire times, sent unchanged until
  // one is edited. An edited bound keeps the offset the span was recorded
  // in, which may differ from the schedule's zone.
  it('starts a picked range on a target with both bounds', async () => {
    post.mockResolvedValue({ data: { plan: plan('r1', 2) } });
    render(
      <StartBackfillDialog
        fileName="etl"
        remoteNode="local"
        target={{
          kind: 'range',
          from: '2026-11-01T09:00:00+09:00',
          to: '2026-11-01T21:00:00+09:00',
        }}
        pickRange
        open
        onOpenChange={vi.fn()}
        onStarted={vi.fn()}
      />
    );

    expect(screen.getByRole('radio', { name: 'Fire times' })).toBeChecked();
    expect(screen.getByLabelText('First fire time')).toHaveValue(
      '2026-11-01T09:00'
    );
    expect(screen.getByText('Times are in UTC+09:00.')).toBeInTheDocument();
    await replan();
    await waitFor(() =>
      expect(lastBody()).toMatchObject({
        from: '2026-11-01T09:00:00+09:00',
        to: '2026-11-01T21:00:00+09:00',
      })
    );

    fireEvent.change(screen.getByLabelText('Last fire time'), {
      target: { value: '2026-11-01T12:00' },
    });
    await replan();
    await waitFor(() =>
      expect(lastBody()).toMatchObject({
        from: '2026-11-01T09:00:00+09:00',
        to: '2026-11-01T12:00:00+09:00',
      })
    );
  });

  it('offers what to run with counts, and starts the plan shown', async () => {
    post.mockImplementation(
      async (_path: string, { body }: { body: { dryRun: boolean } }) =>
        body.dryRun
          ? { data: { plan: plan('r1', 2) } }
          : {
              data: {
                plan: plan('r1', 2),
                backfill: { id: 'bf123456', status: BackfillStatus.running },
              },
            }
    );
    const onStarted = renderDialog({
      kind: 'range',
      from: '2026-10-01T00:00:00Z',
    });

    await replan();
    expect(await screen.findByText('Runs 2 slots')).toBeInTheDocument();
    expect(
      screen.getByRole('radio', { name: /^Fill gaps\s*2$/ })
    ).toBeChecked();
    expect(lastBody()).toMatchObject({
      from: '2026-10-01T00:00:00Z',
      rerun: BackfillRerun.none,
      maxConcurrency: 1,
      onFailure: BackfillOnFailure.stop,
      dryRun: true,
    });

    fireEvent.click(screen.getByRole('button', { name: 'Start 2 runs' }));
    await waitFor(() =>
      expect(onStarted).toHaveBeenCalledWith(
        expect.objectContaining({ id: 'bf123456' }),
        false
      )
    );
    expect(lastBody()).toMatchObject({ revision: 'r1', dryRun: false });
    // Only a start from the notice of missed slots dismisses it.
    expect(post).not.toHaveBeenCalledWith(
      '/dags/{fileName}/missed-slots/dismissal',
      expect.anything()
    );
  });

  // The options rest folded under a summary until the user opens them.
  it('plans with the profile chosen under the options', async () => {
    post.mockResolvedValue({ data: { plan: plan('r1', 2) } });
    renderDialog({ kind: 'range', from: '2026-10-01T00:00:00Z' });

    const options = await screen.findByRole('button', { name: /^Options/ });
    expect(options).toHaveTextContent('1 at a time, stop after a failed slot');
    expect(screen.getByLabelText('Profile')).not.toBeVisible();
    fireEvent.click(options);
    fireEvent.change(screen.getByLabelText('Profile'), {
      target: { value: 'night' },
    });
    await replan();
    await waitFor(() =>
      expect(lastBody()).toMatchObject({ profile: 'night', dryRun: true })
    );
  });

  // The server refuses a protected profile to anyone but an administrator,
  // so the list shows it to others without letting them choose it.
  it('lets only an administrator choose a protected profile', async () => {
    post.mockResolvedValue({ data: { plan: plan('r1', 2) } });
    auth.admin = false;
    renderDialog({ kind: 'range', from: '2026-10-01T00:00:00Z' });
    fireEvent.click(await screen.findByRole('button', { name: /^Options/ }));

    expect(
      screen.getByRole('option', { name: 'prod (admin only)' })
    ).toBeDisabled();
    expect(screen.getByRole('option', { name: 'night' })).toBeEnabled();
  });

  it('plans with a protected profile for an administrator', async () => {
    post.mockResolvedValue({ data: { plan: plan('r1', 2) } });
    renderDialog({ kind: 'range', from: '2026-10-01T00:00:00Z' });
    fireEvent.click(await screen.findByRole('button', { name: /^Options/ }));

    expect(
      screen.getByRole('option', { name: 'prod (protected)' })
    ).toBeEnabled();
    fireEvent.change(screen.getByLabelText('Profile'), {
      target: { value: 'prod' },
    });
    await replan();
    await waitFor(() =>
      expect(lastBody()).toMatchObject({ profile: 'prod', dryRun: true })
    );
  });

  // Params sent with a backfill replace the schedule's params for every
  // slot, so the form sends none until a value is changed.
  it('sends params only once one is changed', async () => {
    details.dag = {
      name: 'etl',
      paramDefs: [{ name: 'region', type: 'string', default: 'us' }],
    };
    post.mockResolvedValue({ data: { plan: plan('r1', 2) } });
    renderDialog({ kind: 'range', from: '2026-10-01T00:00:00Z' });

    fireEvent.click(await screen.findByRole('button', { name: /^Options/ }));
    const region = screen.getByLabelText(/region/);
    expect(region).toHaveValue('us');
    await replan();
    await waitFor(() => expect(lastBody()).toMatchObject({ dryRun: true }));
    expect(lastBody()).not.toHaveProperty('params');

    fireEvent.change(region, { target: { value: 'eu' } });
    await replan();
    await waitFor(() =>
      expect(lastBody()).toMatchObject({
        params: '[{"region":"eu"}]',
        dryRun: true,
      })
    );
  });

  // Changed params are sent in place of each slot's schedule params, so
  // they must be complete.
  it('starts with changed params only once they are valid', async () => {
    details.dag = {
      name: 'etl',
      paramDefs: [
        { name: 'region', type: 'string', required: true },
        { name: 'size', type: 'string', default: 'small' },
      ],
    };
    post.mockResolvedValue({ data: { plan: plan('r1', 2) } });
    renderDialog({ kind: 'range', from: '2026-10-01T00:00:00Z' });

    fireEvent.click(await screen.findByRole('button', { name: /^Options/ }));
    fireEvent.change(screen.getByLabelText(/size/), {
      target: { value: 'large' },
    });
    await replan();
    await waitFor(() =>
      expect(lastBody()).toMatchObject({ params: '[{"size":"large"}]' })
    );
    fireEvent.click(
      await screen.findByRole('button', { name: 'Start 2 runs' })
    );
    expect(
      await screen.findByText('Fix the highlighted params before starting.')
    ).toBeInTheDocument();
    expect(screen.getByText('Required')).toBeInTheDocument();
    expect(lastBody()).toMatchObject({ dryRun: true });
  });

  // Unchanged params are not sent: each run takes its schedule's params,
  // which may give the required ones.
  it('starts without checking params left as they were', async () => {
    details.dag = {
      name: 'etl',
      paramDefs: [{ name: 'region', type: 'string', required: true }],
    };
    post.mockImplementation(
      async (_path: string, { body }: { body: { dryRun: boolean } }) =>
        body.dryRun
          ? { data: { plan: plan('r1', 2) } }
          : {
              data: {
                plan: plan('r1', 2),
                backfill: { id: 'bf123456', status: BackfillStatus.running },
              },
            }
    );
    const onStarted = renderDialog({
      kind: 'range',
      from: '2026-10-01T00:00:00Z',
    });

    await replan();
    fireEvent.click(
      await screen.findByRole('button', { name: 'Start 2 runs' })
    );
    await waitFor(() => expect(onStarted).toHaveBeenCalled());
    expect(lastBody()).not.toHaveProperty('params');
  });

  it('asks before running slots that succeeded again', async () => {
    post.mockResolvedValue({ data: { plan: plan('r1', 5) } });
    renderDialog({ kind: 'range', from: '2026-10-01T00:00:00Z' });

    await replan();
    fireEvent.click(
      await screen.findByRole('radio', { name: /Redo everything/ })
    );
    await replan();
    const confirm = await screen.findByRole('checkbox', {
      name: 'Run 2 slots that succeeded again',
    });
    expect(screen.getByRole('button', { name: 'Start 5 runs' })).toBeDisabled();
    fireEvent.click(confirm);
    expect(screen.getByRole('button', { name: 'Start 5 runs' })).toBeEnabled();
  });

  // A start can find that the plan changed: a plan that runs more slots that
  // succeeded asks again before it runs them.
  it('asks again when a newer plan runs more slots that succeeded', async () => {
    post.mockImplementation(
      async (_path: string, { body }: { body: { dryRun: boolean } }) =>
        body.dryRun
          ? { data: { plan: plan('r1', 5) } }
          : {
              error: {
                message: 'stale',
                plan: {
                  ...plan('r2', 6),
                  runCounts: { none: 2, failed: 3, all: 6 },
                },
              },
              response: { status: 409 },
            }
    );
    renderDialog({ kind: 'range', from: '2026-10-01T00:00:00Z' });

    await replan();
    fireEvent.click(
      await screen.findByRole('radio', { name: /Redo everything/ })
    );
    await replan();
    fireEvent.click(
      await screen.findByRole('checkbox', {
        name: 'Run 2 slots that succeeded again',
      })
    );
    fireEvent.click(screen.getByRole('button', { name: 'Start 5 runs' }));

    expect(
      await screen.findByRole('checkbox', {
        name: 'Run 3 slots that succeeded again',
      })
    ).not.toBeChecked();
    expect(screen.getByRole('button', { name: 'Start 6 runs' })).toBeDisabled();
  });

  it('runs picked slots as they are, without a choice of what to run', async () => {
    post.mockResolvedValue({ data: { plan: plan('r1', 2) } });
    renderDialog({
      kind: 'slots',
      slots: ['2026-10-01T02:00:00Z', '2026-10-02T02:00:00Z'],
    });

    await replan();
    expect(await screen.findByText('Runs 2 slots')).toBeInTheDocument();
    expect(screen.queryByRole('radio', { name: /Fill gaps/ })).toBeNull();
    expect(lastBody()).toMatchObject({
      slots: ['2026-10-01T02:00:00Z', '2026-10-02T02:00:00Z'],
    });
    expect(lastBody()).not.toHaveProperty('rerun');
  });

  it('starts only with the options its plan was made with', async () => {
    let answer: (value: unknown) => void = () => {};
    post
      .mockResolvedValueOnce({ data: { plan: plan('r1', 2) } })
      .mockImplementationOnce(
        () => new Promise((resolve) => (answer = resolve))
      );
    renderDialog({ kind: 'range', from: '2026-10-01T00:00:00Z' });
    await replan();
    await screen.findByText('Runs 2 slots');

    fireEvent.click(
      screen.getByRole('radio', { name: /Fill gaps and redo failed/ })
    );
    expect(screen.getByRole('button', { name: 'Start 2 runs' })).toBeDisabled();

    await replan();
    await waitFor(() => expect(post).toHaveBeenCalledTimes(2));
    answer({ data: { plan: plan('r2', 3) } });
    await waitFor(() =>
      expect(screen.getByRole('button', { name: 'Start 3 runs' })).toBeEnabled()
    );
  });

  describe('in French', () => {
    afterEach(() => {
      localStorage.clear();
    });

    // With no run to start, the disabled button still shows the count.
    // French writes 0 in the singular, so the label puts the count in
    // brackets, away from the noun.
    it('labels a plan with no run', async () => {
      localStorage.setItem(
        'user_preferences',
        JSON.stringify({ locale: 'fr' })
      );
      post.mockResolvedValue({
        data: {
          plan: { ...plan('r1', 0), runCounts: { none: 0, failed: 0, all: 0 } },
        },
      });
      render(
        <UserPreferencesProvider>
          <I18nProvider>
            <StartBackfillDialog
              fileName="etl"
              remoteNode="local"
              target={{ kind: 'range', from: '2026-10-01T00:00:00Z' }}
              open
              onOpenChange={vi.fn()}
              onStarted={vi.fn()}
            />
          </I18nProvider>
        </UserPreferencesProvider>
      );

      await replan();
      expect(await screen.findByText(/^Rien à exécuter/)).toBeInTheDocument();
      expect(
        screen.getByRole('button', { name: 'Démarrer les exécutions (0)' })
      ).toBeDisabled();
    });
  });
});

describe('loadsRange', () => {
  // A daily 02:00 slot loads the day before it.
  const slot = (
    day: number,
    action: BackfillPlanSlotAction,
    dates: NonNullable<BackfillPlan['slots'][number]['dates']>
  ) => ({
    slot: `2026-10-${String(day).padStart(2, '0')}T02:00:00Z`,
    windowEnd: `2026-10-${String(day).padStart(2, '0')}T02:00:00Z`,
    action,
    dates,
  });

  it('spans the first date of the runs to the last', () => {
    const value = plan('r1', 0);
    value.slots = [
      slot(2, BackfillPlanSlotAction.skip_succeeded, [
        { name: 'target_day', value: '2026-10-01' },
      ]),
      slot(3, BackfillPlanSlotAction.run, [
        { name: 'target_day', value: '2026-10-02' },
      ]),
      slot(4, BackfillPlanSlotAction.run, [
        { name: 'target_day', value: '2026-10-03' },
      ]),
    ];
    expect(loadsRange(value)).toEqual({
      entry: 'target_day',
      from: '2026-10-02',
      to: '2026-10-03',
    });
  });

  it('reads the entry a range selects by, and the values of a list', () => {
    const value = plan('r1', 0);
    value.by = 'days';
    value.slots = [
      slot(5, BackfillPlanSlotAction.run, [
        { name: 'target_day', value: '2026-10-04' },
        { name: 'days', list: true, values: ['2026-10-02', '2026-10-03'] },
      ]),
    ];
    expect(loadsRange(value)).toEqual({
      entry: 'days',
      from: '2026-10-02',
      to: '2026-10-03',
    });
  });

  it('is null for a DAG without dates', () => {
    expect(loadsRange(plan('r1', 2))).toBeNull();
  });
});
