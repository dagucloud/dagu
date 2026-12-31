// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { act, fireEvent, render, screen, within } from '@testing-library/react';
import { MemoryRouter } from 'react-router-dom';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import {
  RestartPolicy,
  ServiceDAGRestartHold,
  ServiceDAGState,
  Status,
  WaitKind,
  type components,
} from '@/api/v1/schema';
import { AppBarContext } from '@/contexts/AppBarContext';
import { UserPreferencesProvider } from '@/contexts/UserPreference';
import { I18nProvider } from '@/i18n/I18nProvider';
import { describeServiceDAG, ServiceDAGNextRun } from '../ServiceDAGState';
import { ServiceDAGStrip } from '../ServiceDAGStrip';

type ServiceDAG = components['schemas']['ServiceDAG'];

const hook = vi.hoisted(() => ({
  serviceDAGs: [] as ServiceDAG[],
  error: null as unknown,
  runs: [] as unknown[],
  useQuery: vi.fn(),
}));

vi.mock('@/hooks/api', () => ({
  useQuery: (...args: unknown[]) => {
    hook.useQuery(...args);
    return { data: { dagRuns: hook.runs }, error: undefined, isLoading: false };
  },
}));

vi.mock('../../hooks/useServiceDAGs', () => ({
  useServiceDAGs: () => ({ serviceDAGs: hook.serviceDAGs, error: hook.error }),
}));

const NOW = Date.parse('2026-10-20T12:00:00Z');

function dag(overrides: Partial<ServiceDAG> = {}): ServiceDAG {
  return {
    fileName: 'worker',
    name: 'worker',
    restartPolicy: RestartPolicy.always,
    restartWaitSec: 5,
    queue: 'worker',
    state: ServiceDAGState.running,
    suspended: false,
    consecutiveFailures: 0,
    ...overrides,
  };
}

describe('describeServiceDAG', () => {
  it('counts the time since a live run started', () => {
    const live = dag({
      latestRun: {
        dagRunId: 'r1',
        status: Status.Running,
        startedAt: '2026-10-20T11:58:46Z',
      },
    });

    expect(describeServiceDAG(live, NOW)).toEqual({
      text: 'Up for {duration}',
      values: { duration: '1m 14s' },
    });
  });

  it('counts down to the time the scheduler starts the next run', () => {
    const ended = dag({
      state: ServiceDAGState.restarting,
      nextRestartAt: '2026-10-20T12:00:02Z',
    });

    expect(describeServiceDAG(ended, NOW)).toEqual({
      text: 'Restart in {duration}',
      values: { duration: '2s' },
    });
    expect(describeServiceDAG(ended, NOW + 5000).text).toBe('Restarting…');
  });

  // The scheduler waits longer for a DAG that keeps failing soon after it
  // starts than restartWaitSec says.
  it('counts down the longer wait of a DAG that keeps failing', () => {
    const crashing = dag({
      state: ServiceDAGState.failing,
      consecutiveFailures: 8,
      nextRestartAt: '2026-10-20T12:04:47Z',
    });

    expect(describeServiceDAG(crashing, NOW)).toEqual({
      text: 'Restart in {duration}',
      values: { duration: '4m 47s' },
    });
  });

  // The countdown would pass with no run while the scheduler starts none.
  it('says why no restart comes', () => {
    expect(
      describeServiceDAG(
        dag({
          state: ServiceDAGState.failing,
          restartHold: ServiceDAGRestartHold.paused,
        }),
        NOW
      ).text
    ).toBe('Restart on hold: the scheduler is paused');
    expect(
      describeServiceDAG(
        dag({
          state: ServiceDAGState.restarting,
          restartHold: ServiceDAGRestartHold.noScheduler,
        }),
        NOW
      ).text
    ).toBe('Restart on hold: no scheduler is running');
  });

  // A list that cannot read the state of a DAG, or an older server, gives no
  // restart time, so the card cannot say that a restart is under way.
  it('says that the next restart is unknown without a restart time', () => {
    expect(
      describeServiceDAG(
        dag({
          state: ServiceDAGState.failing,
          readError: 'status file is corrupt',
        }),
        NOW
      ).text
    ).toBe('Next restart unknown');
    expect(
      describeServiceDAG(dag({ state: ServiceDAGState.restarting }), NOW).text
    ).toBe('Next restart unknown');
  });

  // The server gives no restart time for a run that waits in the queue.
  it('says that a DAG whose next run is queued restarts', () => {
    expect(
      describeServiceDAG(
        dag({
          state: ServiceDAGState.restarting,
          latestRun: { dagRunId: 'r2', status: Status.Queued },
        }),
        NOW
      ).text
    ).toBe('Restarting…');
  });

  it('says why no run follows', () => {
    expect(
      describeServiceDAG(dag({ state: ServiceDAGState.stopped }), NOW).text
    ).toBe('Stopped by an operator');
    expect(
      describeServiceDAG(dag({ state: ServiceDAGState.suspended }), NOW).text
    ).toBe('No new run');
    expect(
      describeServiceDAG(dag({ state: ServiceDAGState.pending }), NOW).text
    ).toBe('Waiting for a run');
  });
});

describe('ServiceDAGNextRun', () => {
  function renderNextRun(fields: Partial<ServiceDAG>) {
    return render(
      <UserPreferencesProvider>
        <I18nProvider>
          <ServiceDAGNextRun dag={dag(fields)} />
        </I18nProvider>
      </UserPreferencesProvider>
    );
  }
  const inMs = (ms: number) => new Date(Date.now() + ms).toISOString();

  // Words change slowly enough to read in a list.
  it.each([
    [4 * 60_000 + 10_000, 'Restart in 4 minutes'],
    [56 * 60_000, 'Restart in an hour'],
    [10_000, 'Restart in a few seconds'],
  ])('says when the next run starts, in words (%i ms)', (ms, want) => {
    const { container } = renderNextRun({
      state: ServiceDAGState.restarting,
      nextRestartAt: inMs(ms),
    });
    expect(container).toHaveTextContent(want);
  });

  it.each<[string, Partial<ServiceDAG>]>([
    ['running', { state: ServiceDAGState.running }],
    [
      'on hold',
      {
        state: ServiceDAGState.restarting,
        restartHold: ServiceDAGRestartHold.paused,
      },
    ],
    ['without a time', { state: ServiceDAGState.failing }],
  ])('shows nothing while no restart is due (%s)', (name, fields) => {
    const nextRestartAt = name === 'without a time' ? undefined : inMs(60_000);
    const { container } = renderNextRun({ nextRestartAt, ...fields });
    expect(container).toBeEmptyDOMElement();
  });
});

describe('ServiceDAGStrip', () => {
  beforeEach(() => {
    vi.useFakeTimers({ toFake: ['Date', 'setInterval', 'clearInterval'] });
    vi.setSystemTime(NOW);
    localStorage.clear();
  });

  afterEach(() => {
    vi.useRealTimers();
    hook.serviceDAGs = [];
  });

  function renderStrip() {
    return render(
      <UserPreferencesProvider>
        <I18nProvider>
          <MemoryRouter>
            <ServiceDAGStrip />
          </MemoryRouter>
        </I18nProvider>
      </UserPreferencesProvider>
    );
  }

  // The lists leave out the runs of service DAGs, so a list that cannot be
  // read must not look like one without a service DAG.
  it('says when the service DAGs cannot be read', () => {
    hook.error = { code: 'internal_error', message: 'store is down' };

    renderStrip();

    expect(screen.getByRole('region', { name: 'Service DAGs' })).toBeVisible();
    expect(screen.getByRole('alert')).toHaveTextContent('store is down');
    hook.error = null;
  });

  it('shows only the service DAGs whose name matches a filter', () => {
    hook.serviceDAGs = [
      dag({ fileName: 'ingest', name: 'ingest' }),
      dag({ fileName: 'web-api', name: 'web-api' }),
    ];

    render(
      <UserPreferencesProvider>
        <I18nProvider>
          <MemoryRouter>
            <ServiceDAGStrip nameFilter="Ingest" />
          </MemoryRouter>
        </I18nProvider>
      </UserPreferencesProvider>
    );

    expect(screen.getByRole('link', { name: /ingest/ })).toBeVisible();
    expect(screen.queryByRole('link', { name: /web-api/ })).toBeNull();
  });

  // The page reads the run history of all the cards at once and gives each
  // card its strip. The strip opens a detail of its own, so it stands outside
  // the link of the card.
  it('draws the run history that the page gives a card', () => {
    hook.serviceDAGs = [
      dag({ fileName: 'ingest', name: 'ingest' }),
      dag({ fileName: 'web-api', name: 'web-api' }),
    ];

    render(
      <UserPreferencesProvider>
        <I18nProvider>
          <MemoryRouter>
            <ServiceDAGStrip
              renderActivity={(service) =>
                service.fileName === 'ingest' ? (
                  <span data-testid="history">history of ingest</span>
                ) : null
              }
            />
          </MemoryRouter>
        </I18nProvider>
      </UserPreferencesProvider>
    );

    const history = screen.getByTestId('history');
    expect(history).toHaveTextContent('history of ingest');
    expect(screen.getByRole('link', { name: /ingest/ })).not.toContainElement(
      history
    );
  });

  it('shows nothing without a service DAG', () => {
    const { container } = renderStrip();

    expect(container).toBeEmptyDOMElement();
  });

  it('shows one card for each service DAG, linked to its DAG', () => {
    hook.serviceDAGs = [
      dag({
        fileName: 'ingest',
        name: 'ingest',
        state: ServiceDAGState.failing,
        latestRun: {
          dagRunId: 'r1',
          status: Status.Failed,
          startedAt: '2026-10-20T11:59:50Z',
          finishedAt: '2026-10-20T11:59:58Z',
        },
        nextRestartAt: '2026-10-20T12:00:03Z',
      }),
      dag({
        fileName: 'my dag',
        name: 'my dag',
        state: ServiceDAGState.suspended,
      }),
    ];

    renderStrip();

    expect(screen.getByRole('region', { name: 'Service DAGs' })).toBeVisible();
    const ingest = screen.getByRole('link', { name: /ingest/ });
    expect(ingest).toHaveAttribute('href', '/dags/ingest');
    expect(ingest).toHaveTextContent('Failing');
    expect(ingest).toHaveTextContent('Restart in 3s');
    expect(ingest).toHaveAttribute('title', 'Restarts 5s after a run ends');
    expect(screen.getByRole('link', { name: /my dag/ })).toHaveAttribute(
      'href',
      '/dags/my%20dag'
    );
  });
  it('says how many runs in a row failed and why the latest one did', () => {
    hook.serviceDAGs = [
      dag({
        fileName: 'ingest',
        name: 'ingest',
        state: ServiceDAGState.failing,
        consecutiveFailures: 3,
        latestRun: {
          dagRunId: 'r3',
          status: Status.Failed,
          finishedAt: '2026-10-20T11:59:58Z',
          error: 'serve: exit status 3',
        },
      }),
      dag({ fileName: 'flaky', name: 'flaky', consecutiveFailures: 10 }),
      dag({ fileName: 'once', name: 'once', consecutiveFailures: 1 }),
      dag({ fileName: 'healthy', name: 'healthy' }),
    ];

    renderStrip();

    expect(screen.getByRole('link', { name: /ingest/ })).toHaveTextContent(
      '3 failures in a row: serve: exit status 3'
    );
    expect(screen.getByRole('link', { name: /flaky/ })).toHaveTextContent(
      '10+ failures in a row'
    );
    expect(screen.getByRole('link', { name: /once/ })).toHaveTextContent(
      'Last run failed'
    );
    expect(screen.getByRole('link', { name: /healthy/ })).not.toHaveTextContent(
      /failed|failures/
    );
  });

  // A run that waits for a person does nothing until someone acts on it.
  it('says that a service DAG waits for input', () => {
    hook.serviceDAGs = [
      dag({
        state: ServiceDAGState.waiting,
        latestRun: {
          dagRunId: 'r1',
          status: Status.Waiting,
          startedAt: '2026-10-20T11:58:00Z',
        },
      }),
    ];

    renderStrip();

    const card = screen.getByRole('link', { name: /worker/ });
    expect(card).toHaveTextContent('Waiting for input');
    expect(card).toHaveTextContent('Waiting');
    expect(card).not.toHaveTextContent('Running');
  });

  // A run whose steps all wait does no work: it is not up.
  it('names what the run of a service DAG waits for', () => {
    hook.serviceDAGs = [
      dag({
        latestRun: {
          dagRunId: 'r1',
          status: Status.Running,
          startedAt: '2026-10-20T11:58:00Z',
          waitingFor: {
            kind: WaitKind.internet,
            reason: 'no answer within 10s',
            since: '2026-10-20T11:58:00Z',
          },
        },
      }),
    ];

    renderStrip();

    const card = screen.getByRole('link', { name: /worker/ });
    expect(card).toHaveTextContent('Waiting for the internet');
    expect(card).not.toHaveTextContent('Up for');
  });

  it('says why the state of a service DAG cannot be read', () => {
    hook.serviceDAGs = [
      dag({
        state: ServiceDAGState.failing,
        readError: 'status file is corrupt',
      }),
    ];

    renderStrip();

    expect(screen.getByRole('link', { name: /worker/ })).toHaveTextContent(
      'status file is corrupt'
    );
  });
});

describe('ServiceDAGStrip runs', () => {
  beforeEach(() => {
    vi.useFakeTimers({ toFake: ['Date', 'setInterval', 'clearInterval'] });
    vi.setSystemTime(NOW);
    localStorage.clear();
    hook.useQuery.mockClear();
    hook.serviceDAGs = [dag({ fileName: 'ingest', name: 'ingest' })];
    hook.runs = [
      {
        name: 'ingest',
        dagRunId: 'run-2',
        status: Status.Failed,
        statusLabel: 'failed',
        startedAt: '2026-10-20T11:59:40Z',
        finishedAt: '2026-10-20T11:59:45Z',
      },
      {
        name: 'ingest',
        dagRunId: 'run-1',
        status: Status.Success,
        statusLabel: 'succeeded',
        startedAt: '2026-10-20T11:59:30Z',
        finishedAt: '2026-10-20T11:59:35Z',
      },
    ];
  });

  afterEach(() => {
    vi.useRealTimers();
    hook.serviceDAGs = [];
    hook.runs = [];
  });

  function renderStrip(expandable: boolean) {
    render(
      <UserPreferencesProvider>
        <I18nProvider>
          <MemoryRouter>
            <AppBarContext.Provider
              value={{ selectedRemoteNode: 'local' } as never}
            >
              <ServiceDAGStrip expandable={expandable} />
            </AppBarContext.Provider>
          </MemoryRouter>
        </I18nProvider>
      </UserPreferencesProvider>
    );
  }

  // A service DAG restarts all the time, so its runs are read only on request.
  it('reads the runs of a service DAG only once its card is opened', () => {
    renderStrip(true);

    const toggle = screen.getByRole('button', { name: 'Show runs of ingest' });
    expect(toggle).toHaveAttribute('aria-expanded', 'false');
    expect(hook.useQuery).not.toHaveBeenCalled();

    fireEvent.click(toggle);

    expect(
      screen.getByRole('button', { name: 'Hide runs of ingest' })
    ).toHaveAttribute('aria-expanded', 'true');
    expect(hook.useQuery).toHaveBeenCalledWith(
      '/dag-runs/{name}',
      expect.objectContaining({
        params: expect.objectContaining({ path: { name: 'ingest' } }),
      }),
      expect.anything()
    );
    const list = screen.getByRole('list');
    expect(within(list).getAllByRole('link')).toHaveLength(2);
    expect(within(list).getByText('run-2')).toBeInTheDocument();
    expect(screen.getByText(/Last 2 runs/)).toHaveTextContent(
      'Last 2 runs · 1 succeeded · 1 failed'
    );

    fireEvent.click(
      screen.getByRole('button', { name: 'Hide runs of ingest' })
    );
    expect(screen.queryByRole('list')).toBeNull();
  });

  it('keeps the elapsed time of a live run current', () => {
    // The clock asks whether motion is reduced when it ticks.
    vi.stubGlobal(
      'matchMedia',
      vi.fn().mockImplementation((query: string) => ({
        matches: false,
        media: query,
        addEventListener: vi.fn(),
        removeEventListener: vi.fn(),
      }))
    );
    hook.runs = [
      {
        name: 'ingest',
        dagRunId: 'run-3',
        status: Status.Running,
        statusLabel: 'running',
        startedAt: '2026-10-20T11:59:40Z',
      },
    ];
    renderStrip(true);
    fireEvent.click(
      screen.getByRole('button', { name: 'Show runs of ingest' })
    );
    const row = within(screen.getByRole('list')).getByRole('link');
    expect(row).toHaveTextContent('20s');

    act(() => {
      vi.advanceTimersByTime(3000);
    });

    // The start time counts on its own, so the elapsed time must not lag it.
    expect(row).toHaveTextContent('23s');
    expect(row).not.toHaveTextContent('20s');
    vi.unstubAllGlobals();
  });

  // A run that ended with some failures has not succeeded.
  it('counts only the runs that succeeded', () => {
    hook.runs = [
      {
        name: 'ingest',
        dagRunId: 'run-3',
        status: Status.PartialSuccess,
        statusLabel: 'partially_succeeded',
        startedAt: '2026-10-20T11:59:50Z',
        finishedAt: '2026-10-20T11:59:55Z',
      },
      hook.runs[1],
    ];
    renderStrip(true);

    fireEvent.click(
      screen.getByRole('button', { name: 'Show runs of ingest' })
    );

    expect(screen.getByText(/Last 2 runs/)).toHaveTextContent(
      'Last 2 runs · 1 succeeded'
    );
  });

  it('has no toggle unless the strip is expandable', () => {
    renderStrip(false);

    expect(screen.queryByRole('button', { name: /runs of ingest/ })).toBeNull();
  });
});
