// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import {
  fireEvent,
  render,
  screen,
  waitFor,
  within,
} from '@testing-library/react';
import { MemoryRouter } from 'react-router-dom';
import { beforeEach, describe, expect, it, vi } from 'vitest';
import { MissedSlotsReason } from '@/api/v1/schema';
import { UserPreferencesProvider } from '@/contexts/UserPreference';
import { I18nProvider, useI18n } from '@/i18n/I18nProvider';
import { preloadStaticCatalogs } from '@/test/catalogs';
import type { MissedDAG } from '../../hooks/useBackfillDAGs';
import { BackfillDAGsButton } from '../BackfillDAGsButton';

preloadStaticCatalogs();

const { client, post } = vi.hoisted(() => {
  const post = vi.fn();
  return { client: { POST: post }, post };
});
vi.mock('@/hooks/api', () => ({ useClient: () => client }));
vi.mock('@/contexts/RemoteNodeContext', () => ({
  useRemoteNode: () => 'local',
}));

const dag = (name: string, hour: number): MissedDAG => ({
  fileName: `${name}-file`,
  name,
  missed: {
    slots: 2,
    first: `2026-11-01T0${hour}:00:00Z`,
    last: `2026-11-01T0${hour + 1}:00:00Z`,
    reasons: [MissedSlotsReason.down],
    until: '2026-11-01T09:30:00Z',
  },
});

const plan = (runs: number, revision = 'r1', warnings: string[] = []) => ({
  plan: { runCounts: { none: runs, failed: runs, all: 9 }, revision, warnings },
});

type Request = {
  params: { path: { fileName: string }; query: { remoteNode: string } };
  body?: { dryRun: boolean };
};
type Answer = { data?: unknown; error?: unknown; response?: unknown };

/** Answers each DAG's plan and start by file name; a dismissal succeeds. */
function answer(
  plans: Record<string, Answer>,
  starts: Record<string, Answer> = {}
) {
  post.mockImplementation(async (path: string, { params, body }: Request) => {
    if (path !== '/dags/{fileName}/backfills') return {};
    const answers = body?.dryRun ? plans : starts;
    return { response: { status: 200 }, ...answers[params.path.fileName] };
  });
}

/** The file names and bodies of the requests that started a backfill. */
const starts = () =>
  post.mock.calls
    .filter(([, request]) => (request as Request).body?.dryRun === false)
    .map(([, { params, body }]) => [
      (params as Request['params']).path.fileName,
      body,
    ]);

const dismissed = () =>
  post.mock.calls
    .filter(([path]) => path === '/dags/{fileName}/missed-slots/dismissal')
    .map(([, { params }]) => (params as Request['params']).path.fileName);

const button = (name: string) => screen.getByRole('button', { name });
const row = (name: string) =>
  within(screen.getByRole('checkbox', { name }).closest('li')!);

/** Picks Japanese, as the menu of Dagu Desktop may while the panel is open. */
function JapaneseButton() {
  const { setLocale } = useI18n();
  return (
    <button type="button" onClick={() => setLocale('ja')}>
      Japanese
    </button>
  );
}

function open(dags: MissedDAG[], onStarted = vi.fn()) {
  const ui = (listed: MissedDAG[]) => (
    <UserPreferencesProvider>
      <I18nProvider>
        <MemoryRouter>
          <JapaneseButton />
          <BackfillDAGsButton dags={listed} onStarted={onStarted} />
        </MemoryRouter>
      </I18nProvider>
    </UserPreferencesProvider>
  );
  const { rerender, unmount } = render(ui(dags));
  fireEvent.click(button(`Backfill missed slots (${dags.length})`));
  return { onStarted, unmount, list: (d: MissedDAG[]) => rerender(ui(d)) };
}

describe('BackfillDAGsButton', () => {
  beforeEach(() => {
    post.mockReset();
    localStorage.clear();
  });

  it('is absent when no listed DAG missed slots', () => {
    render(<BackfillDAGsButton dags={[]} onStarted={vi.fn()} />);
    expect(screen.queryByRole('button')).not.toBeInTheDocument();
  });

  it('plans every DAG, then starts one backfill each and dismisses', async () => {
    answer(
      { 'a-file': { data: plan(2, 'ra') }, 'b-file': { data: plan(1, 'rb') } },
      {
        'a-file': { data: { ...plan(2), backfill: { id: 'bfa' } } },
        // A backfill with the same options opened since the plan.
        'b-file': {
          data: { ...plan(1), backfill: { id: 'bfb' }, existing: true },
        },
      }
    );
    const { onStarted, list } = open([dag('a', 1), dag('b', 4)]);

    await waitFor(() => expect(button('Start 3 runs')).toBeEnabled());
    expect(starts()).toEqual([]);
    expect(row('a').getByText('Runs 2 slots')).toBeVisible();
    fireEvent.click(button('Start 3 runs'));

    await waitFor(() => expect(onStarted).toHaveBeenCalledOnce());
    expect(starts()).toEqual([
      [
        'a-file',
        {
          from: '2026-11-01T01:00:00Z',
          to: '2026-11-01T02:00:00Z',
          dryRun: false,
          revision: 'ra',
        },
      ],
      [
        'b-file',
        {
          from: '2026-11-01T04:00:00Z',
          to: '2026-11-01T05:00:00Z',
          dryRun: false,
          revision: 'rb',
        },
      ],
    ]);
    expect(dismissed()).toEqual(['a-file', 'b-file']);

    // The dismissed DAGs leave the list; the panel still tells of them.
    list([]);
    expect(
      row('a').getByRole('link', { name: 'Backfill started' })
    ).toHaveAttribute('href', '/backfills/bfa?remoteNode=local');
    expect(
      row('b').getByRole('link', { name: 'Backfill already running' })
    ).toHaveAttribute('href', '/backfills/bfb?remoteNode=local');
    expect(button('Start')).toBeDisabled();
  });

  it('starts only the DAGs kept selected that have slots to run', async () => {
    answer(
      {
        'a-file': { data: plan(2) },
        'b-file': { data: plan(1) },
        'done-file': { data: plan(0) },
        'off-file': { error: { message: 'the DAG is disabled' } },
      },
      { 'b-file': { data: { ...plan(1), backfill: { id: 'bfb' } } } }
    );
    const { onStarted } = open([
      dag('a', 1),
      dag('b', 1),
      dag('done', 1),
      dag('off', 1),
    ]);

    await waitFor(() => expect(button('Start 3 runs')).toBeEnabled());
    expect(row('done').getByText('Nothing to run')).toBeVisible();
    expect(row('off').getByRole('alert')).toHaveTextContent(
      'the DAG is disabled'
    );
    fireEvent.click(screen.getByRole('checkbox', { name: 'a' }));
    fireEvent.click(button('Start 1 run'));

    await waitFor(() => expect(onStarted).toHaveBeenCalledOnce());
    expect(starts().map(([fileName]) => fileName)).toEqual(['b-file']);
    expect(dismissed()).toEqual(['b-file']);
  });

  it('selects and clears every DAG at once', async () => {
    answer({ 'a-file': { data: plan(2) }, 'b-file': { data: plan(1) } });
    open([dag('a', 1), dag('b', 1)]);
    await waitFor(() => expect(button('Start 3 runs')).toBeEnabled());

    const all = screen.getByRole('checkbox', { name: 'All workflows' });
    fireEvent.click(all);
    expect(button('Start')).toBeDisabled();
    fireEvent.click(all);
    expect(button('Start 3 runs')).toBeEnabled();
  });

  it('keeps the DAGs that started selected when clearing all', async () => {
    answer(
      { 'a-file': { data: plan(1) }, 'b-file': { data: plan(1) } },
      {
        'a-file': { data: { ...plan(1), backfill: { id: 'bfa' } } },
        'b-file': { error: { message: 'queues are disabled' } },
      }
    );
    const { onStarted } = open([dag('a', 1), dag('b', 1)]);
    await waitFor(() => expect(button('Start 2 runs')).toBeEnabled());
    fireEvent.click(button('Start 2 runs'));
    await waitFor(() => expect(onStarted).toHaveBeenCalledOnce());

    fireEvent.click(screen.getByRole('checkbox', { name: 'All workflows' }));
    expect(screen.getByRole('checkbox', { name: 'a' })).toBeChecked();
    expect(screen.getByRole('checkbox', { name: 'b' })).not.toBeChecked();
  });

  it('tells a warning that every DAG has once, and others by DAG', async () => {
    answer({
      'a-file': { data: plan(1, 'r1', ['No scheduler', 'Suspended']) },
      'b-file': { data: plan(1, 'r1', ['No scheduler']) },
    });
    open([dag('a', 1), dag('b', 1)]);

    await waitFor(() => expect(button('Start 2 runs')).toBeEnabled());
    expect(screen.getAllByText('No scheduler')).toHaveLength(1);
    expect(row('a').queryByText('No scheduler')).not.toBeInTheDocument();
    expect(row('a').getByText('Suspended')).toBeVisible();
  });

  // One DAG that cannot start leaves the others as they are, and can be
  // tried again.
  it('goes on past a DAG whose plan changed or whose start failed', async () => {
    const planned = { data: plan(2) };
    answer(
      { 'a-file': planned, 'b-file': planned, 'c-file': planned },
      {
        'a-file': { error: plan(1, 'r2'), response: { status: 409 } },
        'b-file': { error: { message: 'queues are disabled' } },
        'c-file': { data: { ...plan(2), backfill: { id: 'bfc' } } },
      }
    );
    const { onStarted } = open([dag('a', 1), dag('b', 1), dag('c', 1)]);
    await waitFor(() => expect(button('Start 6 runs')).toBeEnabled());
    fireEvent.click(button('Start 6 runs'));

    await waitFor(() => expect(onStarted).toHaveBeenCalledOnce());
    expect(row('a').getByRole('status')).toHaveTextContent(
      'The plan changed. Review it and start again.'
    );
    expect(row('b').getByRole('alert')).toHaveTextContent(
      'queues are disabled'
    );
    expect(row('c').getByText('Backfill started')).toBeVisible();
    expect(dismissed()).toEqual(['c-file']);

    fireEvent.click(button('Start 3 runs'));
    await waitFor(() => expect(onStarted).toHaveBeenCalledTimes(2));
    expect(starts()).toHaveLength(5);
    expect(starts()[3]).toEqual([
      'a-file',
      expect.objectContaining({ revision: 'r2' }),
    ]);
  });

  // Planning again would forget the backfills that started.
  it('keeps what became of each DAG when the language changes', async () => {
    answer(
      { 'a-file': { data: plan(1) }, 'b-file': {} },
      { 'a-file': { data: { ...plan(1), backfill: { id: 'bfa' } } } }
    );
    const { onStarted } = open([dag('a', 1), dag('b', 1)]);
    await waitFor(() => expect(button('Start 1 run')).toBeEnabled());
    expect(row('b').getByRole('alert')).toHaveTextContent(
      'Failed to plan the backfill'
    );
    fireEvent.click(button('Start 1 run'));
    await waitFor(() => expect(onStarted).toHaveBeenCalledOnce());
    const requests = post.mock.calls.length;

    // The modal dialog hides the rest of the page from its roles.
    fireEvent.click(screen.getByText('Japanese'));

    expect(
      await row('a').findByRole('link', { name: 'バックフィルを開始しました' })
    ).toBeVisible();
    expect(row('b').getByRole('alert')).toHaveTextContent(
      'バックフィルを計画できませんでした'
    );
    expect(post).toHaveBeenCalledTimes(requests);
  });

  it('stays open during a start, and stops once the page is left', async () => {
    let finish: (answer: Answer) => void = () => {};
    post.mockImplementation(async (_path: string, { body }: Request) =>
      body?.dryRun === false
        ? new Promise((resolve) => (finish = resolve))
        : { data: plan(1) }
    );
    const { onStarted, unmount } = open([dag('a', 1), dag('b', 1)]);
    await waitFor(() => expect(button('Start 2 runs')).toBeEnabled());
    fireEvent.click(button('Start 2 runs'));

    expect(await screen.findByText('Starting…')).toBeVisible();
    expect(button('Cancel')).toBeDisabled();
    fireEvent.keyDown(screen.getByRole('dialog'), { key: 'Escape' });
    expect(screen.getByRole('dialog')).toBeVisible();

    unmount();
    finish({ data: { ...plan(1), backfill: { id: 'bfa' } } });
    await waitFor(() => expect(dismissed()).toEqual(['a-file']));
    await new Promise((resolve) => setTimeout(resolve, 0));
    expect(starts().map(([fileName]) => fileName)).toEqual(['a-file']);
    expect(onStarted).not.toHaveBeenCalled();
  });
});
