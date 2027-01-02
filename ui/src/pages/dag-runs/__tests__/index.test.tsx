// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import {
  act,
  fireEvent,
  render,
  screen,
  waitFor,
  within,
} from '@testing-library/react';
import dayjs from 'dayjs';
import userEvent from '@/test/userEvent';
import React from 'react';
import { Link, MemoryRouter, useLocation } from 'react-router-dom';
import { beforeEach, describe, expect, it, vi } from 'vitest';
import {
  RunBackfillFilter,
  RunDateMode,
  RunDatePreset,
  RunSpecificPeriod,
  ViewSpecType,
} from '@/api/v1/schema';
import type { View } from '@/hooks/useViews';
import { AppBarContext } from '@/contexts/AppBarContext';
import { ConfigContext, type Config } from '@/contexts/ConfigContext';
import DAGRuns from '..';

const {
  createRunViewMock,
  dagsListState,
  deleteRunViewMock,
  readSearchStateMock,
  searchStateMock,
  serviceDAGsState,
  sharedRunViewState,
  runViewMode,
  updateRunViewMock,
  viewsLoadingState,
  writeSearchStateMock,
} = vi.hoisted(() => {
  const readState = vi.fn((): unknown => null);
  const writeState = vi.fn();
  return {
    createRunViewMock: vi.fn(),
    dagsListState: {
      dags: [] as { fileName: string; dag: { name: string } }[],
    },
    deleteRunViewMock: vi.fn(),
    updateRunViewMock: vi.fn(),
    readSearchStateMock: readState,
    searchStateMock: { readState, writeState },
    serviceDAGsState: { count: 0 },
    sharedRunViewState: { views: [] as View[] },
    runViewMode: { current: 'list' },
    viewsLoadingState: { current: false },
    writeSearchStateMock: writeState,
  };
});

vi.mock('@/contexts/SearchStateContext', () => ({
  useSearchState: () => searchStateMock,
}));

vi.mock('@/contexts/AuthContext', () => ({
  useCanWrite: () => true,
  useCanManageViews: () => true,
}));

vi.mock('@/hooks/useViews', () => ({
  useViews: () => ({
    views: sharedRunViewState.views,
    isLoading: viewsLoadingState.current,
    error: undefined,
    createView: createRunViewMock,
    updateView: updateRunViewMock,
    deleteView: deleteRunViewMock,
    refresh: vi.fn(),
  }),
}));

vi.mock('@/contexts/UserPreference', () => ({
  useUserPreferences: () => ({
    preferences: {
      dagRunsViewMode: runViewMode.current,
    },
    updatePreference: vi.fn(),
  }),
}));

vi.mock('@/hooks/api', () => ({
  useQuery: (path: string, init?: unknown) => ({
    data:
      init === null
        ? undefined
        : path === '/dags/labels'
          ? { labels: [] }
          : path === '/dags'
            ? { dags: dagsListState.dags }
            : undefined,
  }),
}));

vi.mock('@/features/service-dags/hooks/useServiceDAGs', () => ({
  useServiceDAGs: () => ({
    serviceDAGs: Array.from({ length: serviceDAGsState.count }, (_, index) => ({
      fileName: `dag-${index}`,
      name: `dag-${index}`,
      restartPolicy: 'always',
      restartWaitSec: 5,
      queue: `dag-${index}`,
      state: 'running',
      suspended: false,
      consecutiveFailures: 0,
    })),
    error: null,
  }),
}));

const usePaginatedDAGRunsMock = vi.hoisted(() => vi.fn());
const useDAGListActivityMock = vi.hoisted(() => vi.fn());

vi.mock('@/features/dags/hooks/useDAGListActivity', () => ({
  useDAGListActivity: useDAGListActivityMock,
}));

vi.mock('@/features/dag-runs/hooks/dagRunPagination', () => ({
  usePaginatedDAGRuns: usePaginatedDAGRunsMock,
}));

vi.mock('@/features/dag-runs/hooks/useBulkDAGRunSelection', () => ({
  useBulkDAGRunSelection: () => ({
    clearSelection: vi.fn(),
    replaceSelection: vi.fn(),
    selectAllLoaded: vi.fn(),
    selectedKeys: new Set(),
    selectedRuns: [],
    toggleSelection: vi.fn(),
  }),
}));

vi.mock('@/features/dag-runs/components/common/DAGRunBatchActions', () => ({
  default: () => null,
}));

vi.mock(
  '@/features/dag-runs/components/dag-run-list/DAGRunGroupedView',
  () => ({
    default: () => <div>Grouped Runs</div>,
  })
);

const dagRunTableProps = vi.hoisted(() => ({
  current: {} as { isLoading?: boolean },
}));

vi.mock('@/features/dag-runs/components/dag-run-list/DAGRunTable', async () => {
  const { usePeekOrOpen } = await import('@/features/peek/usePeekOrOpen');
  return {
    default: function RunTable(props: { isLoading?: boolean }) {
      dagRunTableProps.current = props;
      const peekOrOpen = usePeekOrOpen();
      return (
        <>
          <div>Run Table</div>
          <button
            type="button"
            onClick={() => peekOrOpen({ dag: 'alpha', run: 'run-1' })}
          >
            Peek alpha
          </button>
        </>
      );
    },
  };
});

const session = vi.hoisted(() => ({ desktop: false }));

vi.mock('@/lib/desktopSession', async (importOriginal) => ({
  ...(await importOriginal<object>()),
  isDesktopSession: () => session.desktop,
}));

const config = {
  tzOffsetInSec: undefined,
} as Config;

beforeEach(() => {
  session.desktop = false;
  runViewMode.current = 'list';
  readSearchStateMock.mockReset();
  readSearchStateMock.mockReturnValue(null);
  writeSearchStateMock.mockReset();
  createRunViewMock.mockReset();
  viewsLoadingState.current = false;
  updateRunViewMock.mockReset();
  deleteRunViewMock.mockReset();
  sharedRunViewState.views = [];
  dagsListState.dags = [];
  serviceDAGsState.count = 0;
  useDAGListActivityMock.mockReset();
  usePaginatedDAGRunsMock.mockReset();
  usePaginatedDAGRunsMock.mockReturnValue({
    dagRuns: [],
    isInitialLoading: false,
    isLoadingMore: false,
    loadMoreError: null,
    hasMore: false,
    refresh: vi.fn(),
    loadMore: vi.fn(),
  });
  vi.stubGlobal(
    'matchMedia',
    vi.fn().mockImplementation((query: string) => ({
      matches: false,
      media: query,
      onchange: null,
      addEventListener: vi.fn(),
      removeEventListener: vi.fn(),
      dispatchEvent: vi.fn(),
    }))
  );
});

function makeRunView(overrides: Partial<View> = {}): View {
  return {
    id: 'failed-runs',
    name: 'Failed runs',
    type: ViewSpecType.run,
    intervalDays: 1,
    dagName: '',
    labels: [],
    runStatus: '5',
    dateMode: RunDateMode.preset,
    datePreset: RunDatePreset.today,
    specificPeriod: RunSpecificPeriod.date,
    specificValue: '',
    pinned: false,
    createdAt: '2026-09-15T00:00:00Z',
    updatedAt: '2026-09-15T00:00:00Z',
    ...overrides,
  };
}

function lastRunQuery(): Record<string, unknown> {
  const calls = usePaginatedDAGRunsMock.mock.calls;
  return calls[calls.length - 1]?.[0]?.query ?? {};
}

function LocationProbe(): React.JSX.Element {
  const location = useLocation();
  return (
    <>
      <output data-testid="location-path">{location.pathname}</output>
      <output data-testid="location-search">{location.search}</output>
      <Link to="/dag-runs">Executions in the sidebar</Link>
    </>
  );
}

function locationSearchParams(): URLSearchParams {
  return new URLSearchParams(
    screen.getByTestId('location-search').textContent ?? ''
  );
}

function renderPage(
  setTitle = vi.fn(),
  initialEntry = '/dag-runs',
  configOverrides: Partial<Config> = {}
): void {
  render(
    <MemoryRouter initialEntries={[initialEntry]}>
      <LocationProbe />
      <ConfigContext.Provider
        value={
          {
            ...config,
            ...configOverrides,
          } as Config
        }
      >
        <AppBarContext.Provider
          value={
            {
              setTitle,
              selectedRemoteNode: 'local',
            } as never
          }
        >
          <DAGRuns />
        </AppBarContext.Provider>
      </ConfigContext.Provider>
    </MemoryRouter>
  );
}

describe('DAGRuns page', () => {
  // A service DAG restarts without end; its runs would fill the unfiltered list.
  // A card for each service DAG stands in for them.
  it('leaves the runs of service DAGs out of the unfiltered list', () => {
    serviceDAGsState.count = 2;

    renderPage();

    expect(lastRunQuery()['excludeServiceDAGRuns']).toBe(true);
    const serviceDAGs = screen.getByRole('region', { name: 'Service DAGs' });
    expect(within(serviceDAGs).getByText('dag-0')).toBeInTheDocument();
    expect(within(serviceDAGs).getByText('dag-1')).toBeInTheDocument();
  });

  // One read gives the run history of all the service cards, as in the
  // Workflows list, not a read for each card.
  it('reads the run history of all the service cards at once', () => {
    serviceDAGsState.count = 2;
    useDAGListActivityMock.mockReturnValue(new Map());

    renderPage();

    expect(useDAGListActivityMock).toHaveBeenLastCalledWith(
      ['dag-0', 'dag-1'],
      'local',
      true
    );
    const serviceDAGs = screen.getByRole('region', { name: 'Service DAGs' });
    expect(
      within(serviceDAGs).getAllByTestId('dag-activity-pending')
    ).toHaveLength(2);
  });

  // A backfill links to its runs: the list asks for them from the backfill's
  // start on, without the page's filters and views, until the scope is
  // cleared.
  it('lists the runs of a backfill that the URL names', async () => {
    renderPage(vi.fn(), '/dag-runs?backfillId=bf123456');

    expect(lastRunQuery()).toEqual({
      remoteNode: 'local',
      backfillId: 'bf123456',
      limit: 100,
    });
    expect(
      screen.queryByPlaceholderText('Filter by workflow name...')
    ).toBeNull();
    expect(screen.getByRole('link', { name: 'bf123456' })).toHaveAttribute(
      'href',
      '/backfills/bf123456'
    );

    fireEvent.click(screen.getByRole('button', { name: 'Show all runs' }));
    await waitFor(() =>
      expect(locationSearchParams().has('backfillId')).toBe(false)
    );
    expect(lastRunQuery()['backfillId']).toBeUndefined();
  });

  // A backfill page links to its runs on the backfill's node, whatever
  // node the app bar selects.
  it('lists the runs of a backfill on the node that the link names', () => {
    renderPage(vi.fn(), '/dag-runs?backfillId=bf123456&remoteNode=edge');

    expect(lastRunQuery()).toMatchObject({
      remoteNode: 'edge',
      backfillId: 'bf123456',
    });
  });

  it('shows no service DAG section when no DAG is one', () => {
    renderPage();

    expect(lastRunQuery()['excludeServiceDAGRuns']).toBe(true);
    expect(screen.queryByRole('region', { name: 'Service DAGs' })).toBeNull();
  });

  it.each(['name=worker', 'dagRunId=run-1', 'status=2', 'labels=team%3Ddata'])(
    'shows the runs of service DAGs when the list is filtered by %s',
    (filter) => {
      serviceDAGsState.count = 2;

      renderPage(vi.fn(), `/dag-runs?${filter}`);

      expect(lastRunQuery()['excludeServiceDAGRuns']).toBeUndefined();
      expect(screen.queryByRole('region', { name: 'Service DAGs' })).toBeNull();
      expect(useDAGListActivityMock).toHaveBeenLastCalledWith(
        ['dag-0', 'dag-1'],
        'local',
        false
      );
    }
  );

  it('uses the Executions page title', () => {
    const setTitle = vi.fn();

    renderPage(setTitle);

    expect(
      screen.getByRole('heading', { name: /^executions$/i })
    ).toBeVisible();
    expect(screen.queryByRole('heading', { name: /dag runs/i })).toBeNull();
    expect(setTitle).toHaveBeenCalledWith('Executions');
  });

  // A preset range means "relative to now", so a session left open across a
  // date boundary must not keep querying the range it computed back then.
  it('recomputes a preset range restored from session state', async () => {
    const stale = dayjs().subtract(3, 'day').startOf('day');
    readSearchStateMock.mockReturnValue({
      searchText: '',
      dagRunId: '',
      status: 'all',
      labels: [],
      fromDate: stale.format('YYYY-MM-DDTHH:mm'),
      toDate: undefined,
      dateRangeMode: 'preset',
      datePreset: 'today',
      specificPeriod: 'date',
      specificValue: '',
    });

    renderPage();

    await waitFor(() => {
      expect(usePaginatedDAGRunsMock.mock.calls.length).toBeGreaterThan(0);
    });
    expect(lastRunQuery()['fromDate']).toBe(dayjs().startOf('day').unix());
  });

  it('keeps stored session filters while the shared views load', async () => {
    // The page reads and writes the same storage; model that so persistence
    // of the initial defaults while views load is visible to restoration.
    let stored: unknown = {
      searchText: 'adhoc',
      dagRunId: '',
      status: 'all',
      labels: [],
      fromDate: '2026-09-01T00:00',
      toDate: undefined,
      dateRangeMode: 'preset',
      datePreset: 'today',
      specificPeriod: 'date',
      specificValue: '2026-09-15',
    };
    readSearchStateMock.mockImplementation(() => stored);
    writeSearchStateMock.mockImplementation(
      (_key: string, _scope: string, value: unknown) => {
        stored = value;
      }
    );
    viewsLoadingState.current = true;

    renderPage();

    // Once the views finish loading, the restore must apply the stored
    // session filters and persist them, not the initial defaults that were
    // active while loading.
    viewsLoadingState.current = false;
    fireEvent.click(screen.getByRole('button', { name: 'Search' }));

    await waitFor(() => {
      expect(lastRunQuery()['name']).toBe('adhoc');
    });
    await waitFor(() => {
      expect((stored as { searchText?: string }).searchText).toBe('adhoc');
    });
  });

  it('passes the initial-load state to the runs table', () => {
    usePaginatedDAGRunsMock.mockReturnValue({
      dagRuns: [],
      isInitialLoading: true,
      isLoadingMore: false,
      loadMoreError: null,
      hasMore: false,
      refresh: vi.fn(),
      loadMore: vi.fn(),
    });

    renderPage();

    expect(dagRunTableProps.current.isLoading).toBe(true);
  });

  // An empty list between two filters would show as a flicker.
  it('keeps the runs until those of a new filter are read', () => {
    const page = (name: string | null) => ({
      dagRuns: name ? [{ name, dagRunId: name }] : [],
      isInitialLoading: name === null,
      isLoadingMore: false,
      loadMoreError: null,
      hasMore: name === 'alpha',
      refresh: vi.fn(),
      loadMore: vi.fn(),
    });
    const show = (next: ReturnType<typeof page>, filter: string) => {
      usePaginatedDAGRunsMock.mockReturnValue(next);
      fireEvent.change(screen.getByPlaceholderText('Filter by Run ID...'), {
        target: { value: filter },
      });
    };
    usePaginatedDAGRunsMock.mockReturnValue(page('alpha'));
    renderPage();
    const held = () => screen.getByText('Run Table').closest('[inert]');
    expect(held()).toBeNull();
    // The layout scrolls the page.
    const scroller = screen.getByText('Run Table').closest('body > div')!;
    (scroller as HTMLElement).style.overflowY = 'auto';
    scroller.scrollTop = 200;

    show(page(null), 'b');
    expect(scroller.scrollTop).toBe(200);
    expect(dagRunTableProps.current).toMatchObject({
      dagRuns: [{ name: 'alpha' }],
      isLoading: false,
    });
    expect(held()).not.toBeNull();
    expect(screen.getByText('Load more')).toBeInTheDocument();

    show(page('beta'), 'be');
    expect(dagRunTableProps.current).toMatchObject({
      dagRuns: [{ name: 'beta' }],
    });
    expect(held()).toBeNull();
    expect(screen.queryByText('Load more')).toBeNull();
    expect(scroller.scrollTop).toBe(0);
  });

  it('does not keep the runs of the node of a backfill for another node', async () => {
    const page = (names: string[], isInitialLoading: boolean) => ({
      dagRuns: names.map((name) => ({ name, dagRunId: name })),
      isInitialLoading,
      isLoadingMore: false,
      loadMoreError: null,
      hasMore: false,
      refresh: vi.fn(),
      loadMore: vi.fn(),
    });
    usePaginatedDAGRunsMock.mockImplementation(
      ({ query }: { query: { remoteNode: string } }) =>
        query.remoteNode === 'edge' ? page(['alpha'], false) : page([], true)
    );
    renderPage(vi.fn(), '/dag-runs?backfillId=bf123456&remoteNode=edge');
    expect(dagRunTableProps.current).toMatchObject({
      dagRuns: [{ name: 'alpha' }],
    });

    fireEvent.click(screen.getByRole('button', { name: 'Show all runs' }));
    await waitFor(() =>
      expect(dagRunTableProps.current).toMatchObject({
        dagRuns: [],
        isLoading: true,
      })
    );
  });

  it('uses consistent filter control sizing', () => {
    renderPage();

    expect(
      screen.getByPlaceholderText('Filter by workflow name...').className
    ).toContain('h-9');
    expect(
      screen.getByPlaceholderText('Filter by Run ID...').className
    ).toContain('h-9');
    expect(
      screen.getByRole('combobox', { name: 'Status' }).className
    ).toContain('h-9');
    expect(
      screen.getByRole('combobox', { name: 'Date preset' }).className
    ).toContain('h-9');
    expect(screen.getByRole('button', { name: 'Search' }).className).toContain(
      'h-9'
    );

    const labelInput = screen.getByRole('combobox', {
      name: 'Filter by labels...',
    });
    expect(labelInput.parentElement?.className).toContain('min-h-9');
    expect(labelInput.parentElement?.className).toContain('bg-card');

    expect(screen.getByRole('combobox', { name: 'Status' })).toHaveTextContent(
      'All Statuses'
    );
  });

  // Without the overlay of the app around it, a run opens on its page.
  it('opens the further filters under the toolbar of the desktop window', async () => {
    const user = userEvent.setup();
    session.desktop = true;
    renderPage();
    expect(
      screen.getByPlaceholderText('Filter by workflow name...')
    ).toBeVisible();
    expect(screen.queryByPlaceholderText('Filter by Run ID...')).toBeNull();

    await user.click(screen.getByRole('button', { name: 'Filters' }));
    await user.type(
      screen.getByPlaceholderText('Filter by Run ID...'),
      'run-1{Enter}'
    );

    await waitFor(() => expect(lastRunQuery()['dagRunId']).toBe('run-1'));
  });

  // One menu has the presets and the other ranges.
  it('leaves a specific range for a preset in the desktop window', async () => {
    const user = userEvent.setup();
    session.desktop = true;
    renderPage(
      vi.fn(),
      '/dag-runs?dateMode=specific&specificPeriod=month&specificValue=2026-09'
    );
    expect(
      await screen.findByRole('combobox', { name: 'Specific period' })
    ).toBeVisible();

    await user.click(screen.getByRole('combobox', { name: 'Date range' }));
    await user.click(screen.getByRole('option', { name: 'Today' }));

    await waitFor(() =>
      expect(lastRunQuery()['fromDate']).toBe(dayjs().startOf('day').unix())
    );
    expect(
      screen.queryByRole('combobox', { name: 'Specific period' })
    ).toBeNull();
    expect(locationSearchParams().get('dateMode')).toBe('preset');
    // A later change of the range would read the old month from these.
    expect(locationSearchParams().get('specificPeriod')).toBeNull();
    expect(locationSearchParams().get('specificValue')).toBeNull();
  });

  it('opens a run of the list on its workflow page', () => {
    renderPage();

    fireEvent.click(screen.getByRole('button', { name: 'Peek alpha' }));

    expect(screen.getByTestId('location-path')).toHaveTextContent(
      '/dags/alpha'
    );
    expect(locationSearchParams().get('run')).toBe('run-1');
  });

  it('opens the run of a legacy ?selectedRunName link on its workflow page', () => {
    renderPage(
      vi.fn(),
      '/dag-runs?selectedRunName=demo&selectedRunId=run-1&selectedRunTab=artifacts'
    );

    expect(screen.getByTestId('location-path')).toHaveTextContent('/dags/demo');
    expect(locationSearchParams().get('run')).toBe('run-1');
    expect(locationSearchParams().get('dock')).toBe('artifacts');
    expect(locationSearchParams().get('remoteNode')).toBe('local');
    expect(locationSearchParams().has('selectedRunName')).toBe(false);
  });

  it('suggests DAG names and applies the selected suggestion as the filter', async () => {
    // File names differ from DAG names; runs are filtered by DAG name, so
    // only DAG names may be suggested.
    dagsListState.dags = [
      { fileName: 'deploy', dag: { name: 'deploy-api' } },
      { fileName: 'backup', dag: { name: 'nightly-backup' } },
    ];
    renderPage();

    const input = screen.getByPlaceholderText('Filter by workflow name...');
    fireEvent.focus(input);
    expect(screen.queryByRole('listbox')).not.toBeInTheDocument();

    // Suggestions arrive from /dags once the input rests for 300 ms.
    vi.useFakeTimers({ toFake: ['setTimeout', 'clearTimeout'] });
    fireEvent.change(input, { target: { value: 'a' } });
    act(() => vi.advanceTimersByTime(300));
    vi.useRealTimers();
    expect(screen.getByRole('option', { name: 'deploy-api' })).toBeVisible();
    expect(
      screen.getByRole('option', { name: 'nightly-backup' })
    ).toBeVisible();

    fireEvent.change(input, { target: { value: 'deploy' } });
    expect(
      screen.queryByRole('option', { name: 'nightly-backup' })
    ).not.toBeInTheDocument();
    expect(
      screen.queryByRole('option', { name: 'deploy' })
    ).not.toBeInTheDocument();

    fireEvent.click(screen.getByRole('option', { name: 'deploy-api' }));
    expect(input).toHaveValue('deploy-api');

    fireEvent.click(screen.getByRole('button', { name: 'Search' }));
    await waitFor(() => {
      expect(lastRunQuery()['name']).toBe('deploy-api');
    });
    expect(locationSearchParams().get('name')).toBe('deploy-api');
  });

  it('suggests run IDs from loaded runs and applies the selection', async () => {
    usePaginatedDAGRunsMock.mockReturnValue({
      dagRuns: [
        {
          name: 'demo',
          dagRunId: 'run-abc-1',
          scheduleTime: '2026-09-16T02:00:00Z',
        },
        {
          name: 'demo',
          dagRunId: 'run-abc-2',
          scheduleTime: '2026-09-16T01:00:00Z',
        },
        {
          name: 'other',
          dagRunId: 'run-xyz-9',
          scheduleTime: '2026-09-16T01:30:00Z',
        },
      ],
      isInitialLoading: false,
      isLoadingMore: false,
      loadMoreError: null,
      hasMore: false,
      refresh: vi.fn(),
      loadMore: vi.fn(),
    });
    renderPage();

    const input = screen.getByPlaceholderText('Filter by Run ID...');
    fireEvent.focus(input);
    fireEvent.change(input, { target: { value: 'abc' } });

    expect(screen.getByRole('option', { name: 'run-abc-1' })).toBeVisible();
    expect(screen.getByRole('option', { name: 'run-abc-2' })).toBeVisible();
    expect(
      screen.queryByRole('option', { name: 'run-xyz-9' })
    ).not.toBeInTheDocument();

    fireEvent.click(screen.getByRole('option', { name: 'run-abc-2' }));
    expect(input).toHaveValue('run-abc-2');

    fireEvent.click(screen.getByRole('button', { name: 'Search' }));
    await waitFor(() => {
      expect(lastRunQuery()['dagRunId']).toBe('run-abc-2');
    });
  });

  it('keeps only active date-mode parameters after Search', async () => {
    renderPage();

    fireEvent.click(screen.getByRole('button', { name: 'Search' }));
    await waitFor(() => {
      const params = locationSearchParams();
      expect(params.get('dateMode')).toBe('preset');
      expect(params.get('preset')).toBe('today');
      expect(params.has('specificValue')).toBe(false);
      expect(params.has('specificPeriod')).toBe(false);
    });

    fireEvent.click(
      screen.getByRole('button', { name: 'Specific date/month/year' })
    );
    await waitFor(() => {
      const params = locationSearchParams();
      expect(params.get('dateMode')).toBe('specific');
    });
    fireEvent.click(screen.getByRole('button', { name: 'Search' }));
    await waitFor(() => {
      const params = locationSearchParams();
      expect(params.has('preset')).toBe(false);
      expect(params.get('specificValue')).not.toBeNull();
      expect(params.get('specificPeriod')).toBe('date');
    });

    fireEvent.click(screen.getByRole('button', { name: 'Custom range' }));
    await waitFor(() => {
      const params = locationSearchParams();
      expect(params.get('dateMode')).toBe('custom');
    });
    fireEvent.click(screen.getByRole('button', { name: 'Search' }));
    await waitFor(() => {
      const params = locationSearchParams();
      expect(params.has('preset')).toBe(false);
      expect(params.has('specificValue')).toBe(false);
      expect(params.has('specificPeriod')).toBe(false);
    });
  });

  it('interprets custom dates in the configured timezone', async () => {
    const user = userEvent.setup();
    renderPage(vi.fn(), '/dag-runs', { tzOffsetInSec: -5 * 60 * 60 });

    fireEvent.click(screen.getByRole('button', { name: 'Custom range' }));
    const inputs = await screen.findAllByPlaceholderText('YYYY-MM-DD HH:mm:ss');
    const fromInput = inputs[0]!;
    const toInput = inputs[1]!;
    await user.clear(fromInput);
    await user.type(fromInput, '2026-09-15 00:00:00');
    await user.clear(toInput);
    await user.type(toInput, '2026-09-16 00:00:00');
    fireEvent.click(screen.getByRole('button', { name: 'Search' }));

    const query = lastRunQuery();
    expect(query['fromDate']).toBe(Date.UTC(2026, 8, 15, 5, 0, 0) / 1000);
    expect(query['toDate']).toBe(Date.UTC(2026, 8, 16, 5, 0, 0) / 1000);
  });

  it('applies the default run view to the first request', async () => {
    sharedRunViewState.views.push(
      makeRunView({
        isDefault: true,
        dagName: 'deploy',
      })
    );

    renderPage();

    await waitFor(() => {
      expect(lastRunQuery()['name']).toBe('deploy');
      expect(lastRunQuery()['status']).toEqual([5]);
      expect(lastRunQuery()['fromDate']).toBeTypeOf('number');
    });
    expect(
      screen.getByRole('button', { name: 'Run view: Failed runs' })
    ).toBeVisible();
  });

  it('uses the bookmarked run view from the URL', async () => {
    sharedRunViewState.views.push(
      makeRunView({
        id: 'url-view',
        name: 'Nightly runs',
        runStatus: '1',
        dagName: 'nightly',
      })
    );

    renderPage(vi.fn(), '/dag-runs?view=url-view');

    await waitFor(() => {
      expect(lastRunQuery()['name']).toBe('nightly');
      expect(lastRunQuery()['status']).toEqual([1]);
    });
    expect(
      screen.getByRole('button', { name: 'Run view: Nightly runs' })
    ).toBeVisible();
  });

  // A view has filters of its own; the page without a view keeps the ones it
  // had before.
  it.each(['/dag-runs', '/dag-runs?view=failed-runs'])(
    'keeps the filters of a run view out of the page opened at %s',
    async (entry) => {
      const user = userEvent.setup();
      sharedRunViewState.views.push(makeRunView());
      let stored: unknown = {
        searchText: 'adhoc',
        dagRunId: '',
        status: 'all',
        labels: [],
        dateRangeMode: 'preset',
        datePreset: 'today',
        specificPeriod: 'date',
        specificValue: '',
      };
      readSearchStateMock.mockImplementation(() => stored);
      writeSearchStateMock.mockImplementation(
        (_key: string, _scope: string, value: unknown) => {
          stored = value;
        }
      );

      renderPage(vi.fn(), entry);
      if (entry === '/dag-runs') {
        await user.click(screen.getByRole('button', { name: /^Run view:/ }));
        await user.click(
          screen.getByRole('menuitem', { name: /failed runs/i })
        );
      }
      await waitFor(() => expect(lastRunQuery()['status']).toEqual([5]));

      await user.click(
        screen.getByRole('link', { name: 'Executions in the sidebar' })
      );

      await waitFor(() => expect(lastRunQuery()['status']).toBeUndefined());
      expect(lastRunQuery()['name']).toBe('adhoc');
    }
  );

  it('narrows the list to backfill runs or leaves them out', async () => {
    const user = userEvent.setup();
    renderPage();
    expect(lastRunQuery()['backfill']).toBeUndefined();

    await user.click(screen.getByRole('combobox', { name: 'Backfill runs' }));
    await user.click(
      screen.getByRole('option', { name: 'Backfill runs only' })
    );
    await waitFor(() => expect(lastRunQuery()['backfill']).toBe('only'));
    expect(locationSearchParams().get('backfill')).toBe('only');

    await user.click(screen.getByRole('combobox', { name: 'Backfill runs' }));
    await user.click(screen.getByRole('option', { name: 'All runs' }));
    await waitFor(() => expect(lastRunQuery()['backfill']).toBeUndefined());
    expect(locationSearchParams().has('backfill')).toBe(false);
  });

  it('applies the backfill filter of a run view', async () => {
    sharedRunViewState.views.push(
      makeRunView({
        id: 'manual-view',
        name: 'Manual runs',
        backfill: RunBackfillFilter.exclude,
      })
    );

    renderPage(vi.fn(), '/dag-runs?view=manual-view');

    await waitFor(() => expect(lastRunQuery()['backfill']).toBe('exclude'));
    expect(
      screen.getByRole('combobox', { name: 'Backfill runs' })
    ).toHaveTextContent('Without backfills');
  });

  it('gives explicit URL filters precedence over the requested run view', async () => {
    sharedRunViewState.views.push(
      makeRunView({ id: 'view-a', name: 'View A', runStatus: '5' })
    );

    renderPage(vi.fn(), '/dag-runs?view=view-a&name=adhoc&status=1');

    await waitFor(() => {
      expect(lastRunQuery()['name']).toBe('adhoc');
      expect(lastRunQuery()['status']).toEqual([1]);
    });
    expect(
      screen.getByRole('button', { name: 'Run view: View A' })
    ).toBeVisible();
  });

  it('saves the current filters as a run view and applies it', async () => {
    const user = userEvent.setup();
    createRunViewMock.mockResolvedValue(
      makeRunView({ id: 'nightly-view', name: 'Nightly runs' })
    );

    renderPage();

    fireEvent.change(
      screen.getByPlaceholderText('Filter by workflow name...'),
      {
        target: { value: 'nightly' },
      }
    );
    fireEvent.click(screen.getByRole('button', { name: 'Search' }));
    await waitFor(() => {
      expect(locationSearchParams().get('name')).toBe('nightly');
    });

    expect(
      screen.getByRole('button', { name: 'Run view: Custom view' })
    ).toBeVisible();
    await user.click(
      screen.getByRole('button', { name: 'Save current filters as view…' })
    );
    await user.type(
      screen.getByRole('textbox', { name: 'Name' }),
      'Nightly runs'
    );
    await user.click(screen.getByRole('button', { name: 'Save view' }));

    await waitFor(() => {
      expect(createRunViewMock).toHaveBeenCalledWith(
        expect.objectContaining({
          type: ViewSpecType.run,
          name: 'Nightly runs',
          dagName: 'nightly',
          intervalDays: 1,
        })
      );
    });
    await waitFor(() => {
      expect(locationSearchParams().get('view')).toBe('nightly-view');
    });
    // Preset and specific views keep relative date params and derive the
    // concrete range when applied; only custom ranges persist dates.
    expect(locationSearchParams().has('fromDate')).toBe(false);
  });

  it('marks a run view as edited when its filters change and resets via the menu', async () => {
    const user = userEvent.setup();
    sharedRunViewState.views.push(makeRunView({ dagName: 'deploy' }));

    renderPage(vi.fn(), '/dag-runs?view=failed-runs');

    await waitFor(() => {
      expect(
        screen.getByRole('button', { name: 'Run view: Failed runs' })
      ).toBeVisible();
    });
    expect(screen.queryByText('Edited')).not.toBeInTheDocument();

    fireEvent.change(
      screen.getByPlaceholderText('Filter by workflow name...'),
      {
        target: { value: 'etl' },
      }
    );
    expect(screen.getByText('Edited')).toBeVisible();

    await user.click(
      screen.getByRole('button', { name: 'Run view: Failed runs' })
    );
    await user.click(screen.getByRole('menuitem', { name: 'Reset changes' }));

    await waitFor(() => {
      expect(
        screen.getByPlaceholderText('Filter by workflow name...')
      ).toHaveValue('deploy');
    });
  });

  it('resets edited filters when the view was selected from the dropdown', async () => {
    const user = userEvent.setup();
    sharedRunViewState.views.push(makeRunView({ dagName: 'deploy' }));

    renderPage();

    await waitFor(() => {
      expect(
        screen.getByRole('button', { name: 'Run view: All runs' })
      ).toBeVisible();
    });
    await user.click(
      screen.getByRole('button', { name: 'Run view: All runs' })
    );
    await user.click(screen.getByRole('menuitem', { name: /failed runs/i }));
    await waitFor(() => {
      expect(lastRunQuery()['name']).toBe('deploy');
      expect(
        screen.getByPlaceholderText('Filter by workflow name...')
      ).toHaveValue('deploy');
    });

    // Editing without searching leaves the URL, and therefore the reset
    // target URL, unchanged.
    fireEvent.change(
      screen.getByPlaceholderText('Filter by workflow name...'),
      {
        target: { value: 'etl' },
      }
    );
    expect(screen.getByText('Edited')).toBeVisible();

    await user.click(
      screen.getByRole('button', { name: 'Run view: Failed runs' })
    );
    await user.click(screen.getByRole('menuitem', { name: 'Reset changes' }));

    await waitFor(() => {
      expect(
        screen.getByPlaceholderText('Filter by workflow name...')
      ).toHaveValue('deploy');
    });
    expect(lastRunQuery()['name']).toBe('deploy');
  });

  it('restores concrete dates from a legacy URL without dateMode', async () => {
    renderPage(
      vi.fn(),
      '/dag-runs?fromDate=2026-09-01T00%3A00&toDate=2026-09-15T23%3A59'
    );

    await waitFor(() => {
      expect(lastRunQuery()['fromDate']).toBe(dayjs('2026-09-01T00:00').unix());
      expect(lastRunQuery()['toDate']).toBe(dayjs('2026-09-15T23:59').unix());
    });
  });

  it('derives a fresh range for a standalone preset URL', async () => {
    renderPage(
      vi.fn(),
      '/dag-runs?dateMode=preset&preset=yesterday&fromDate=2026-01-01T00%3A00&toDate=2026-01-01T23%3A59'
    );

    await waitFor(() => {
      const todayStart = dayjs().startOf('day');
      expect(lastRunQuery()['fromDate']).toBe(
        todayStart.subtract(1, 'day').unix()
      );
      expect(lastRunQuery()['toDate']).toBe(todayStart.unix());
    });
  });

  it('derives a fresh range for a standalone specific URL', async () => {
    renderPage(
      vi.fn(),
      '/dag-runs?dateMode=specific&specificPeriod=date&specificValue=2026-09-15'
    );

    await waitFor(() => {
      expect(lastRunQuery()['fromDate']).toBe(dayjs('2026-09-15T00:00').unix());
      expect(lastRunQuery()['toDate']).toBe(dayjs('2026-09-16T00:00').unix());
    });
  });

  it('keeps a legacy concrete range when searching after a legacy restore', async () => {
    renderPage(
      vi.fn(),
      '/dag-runs?fromDate=2026-09-01T00%3A00&toDate=2026-09-15T23%3A59'
    );

    await waitFor(() => {
      expect(lastRunQuery()['fromDate']).toBe(dayjs('2026-09-01T00:00').unix());
    });

    fireEvent.change(
      screen.getByPlaceholderText('Filter by workflow name...'),
      {
        target: { value: 'etl' },
      }
    );
    fireEvent.click(screen.getByRole('button', { name: 'Search' }));

    await waitFor(() => {
      expect(lastRunQuery()['name']).toBe('etl');
      expect(lastRunQuery()['fromDate']).toBe(dayjs('2026-09-01T00:00').unix());
      expect(lastRunQuery()['toDate']).toBe(dayjs('2026-09-15T23:59').unix());
    });
  });

  it('honors cleared filters when a saved view is active', async () => {
    sharedRunViewState.views.push(
      makeRunView({ dagName: 'deploy', dagRunId: 'run-9' })
    );

    renderPage(vi.fn(), '/dag-runs?view=failed-runs');

    await waitFor(() => {
      expect(lastRunQuery()['name']).toBe('deploy');
      expect(lastRunQuery()['dagRunId']).toBe('run-9');
    });

    fireEvent.change(
      screen.getByPlaceholderText('Filter by workflow name...'),
      {
        target: { value: '' },
      }
    );
    fireEvent.click(screen.getByRole('button', { name: 'Search' }));
    await waitFor(() => {
      expect(lastRunQuery()['name']).toBeUndefined();
    });

    fireEvent.change(screen.getByPlaceholderText('Filter by Run ID...'), {
      target: { value: '' },
    });
    fireEvent.click(screen.getByRole('button', { name: 'Search' }));
    await waitFor(() => {
      expect(lastRunQuery()['dagRunId']).toBeUndefined();
    });
  });

  it('ignores stale concrete dates for preset views and derives them fresh', async () => {
    sharedRunViewState.views.push(
      makeRunView({
        dagName: 'deploy',
        dateMode: RunDateMode.preset,
        datePreset: RunDatePreset.today,
      })
    );

    renderPage(
      vi.fn(),
      '/dag-runs?view=failed-runs&dateMode=preset&preset=today&fromDate=2026-01-01T00%3A00'
    );

    await waitFor(() => {
      expect(lastRunQuery()['fromDate']).toBe(dayjs().startOf('day').unix());
      expect(lastRunQuery()['name']).toBe('deploy');
    });
  });

  it('deletes the active run view and falls back to All runs', async () => {
    const user = userEvent.setup();
    sharedRunViewState.views.push(makeRunView({ dagName: 'deploy' }));
    deleteRunViewMock.mockResolvedValue(undefined);

    renderPage(vi.fn(), '/dag-runs?view=failed-runs');

    await waitFor(() => {
      expect(
        screen.getByRole('button', { name: 'Run view: Failed runs' })
      ).toBeVisible();
    });

    await user.click(screen.getByRole('button', { name: 'Delete view' }));
    await user.click(
      await screen.findByRole('button', { name: 'Delete view' })
    );

    await waitFor(() => {
      expect(deleteRunViewMock).toHaveBeenCalledWith('failed-runs');
    });
    await waitFor(() => {
      expect(locationSearchParams().get('view')).toBe('all');
    });
  });
});
