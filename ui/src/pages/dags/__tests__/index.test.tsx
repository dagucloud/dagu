// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import {
  act,
  cleanup,
  fireEvent,
  render,
  screen,
} from '@testing-library/react';
import * as React from 'react';
import { Link, MemoryRouter, useLocation } from 'react-router-dom';
import {
  afterEach,
  beforeEach,
  describe,
  expect,
  it,
  onTestFinished,
  vi,
} from 'vitest';
import { AppBarContext } from '@/contexts/AppBarContext';
import { ConfigContext, type Config } from '@/contexts/ConfigContext';
import {
  useWorkflowOverlay,
  WorkflowOverlayProvider,
} from '@/features/peek/WorkflowOverlay';
import { SearchStateProvider } from '@/contexts/SearchStateContext';
import {
  RestartPolicy,
  Status,
  ViewSortField,
  ViewSortOrder,
  ViewSpecType,
} from '@/api/v1/schema';
import { ACTIVITY_WINDOW_SECONDS } from '@/features/dags/components/dag-list/activityBarsModel';
import { useQuery } from '@/hooks/api';
import type { View, ViewSpec } from '@/hooks/useViews';
import DagsPage from '../index';

const {
  clientDeleteMock,
  clientGetMock,
  clientPostMock,
  clientPutMock,
  createViewMock,
  deleteResultsMock,
  deleteViewMock,
  feedState,
  listMutateMock,
  sharedWorkflowViewState,
  showErrorMock,
  updateViewMock,
  userPreferences,
  permissions,
} = vi.hoisted(() => ({
  clientDeleteMock: vi.fn(),
  clientGetMock: vi.fn(),
  clientPostMock: vi.fn(),
  clientPutMock: vi.fn(),
  createViewMock: vi.fn(),
  deleteResultsMock: vi.fn(),
  deleteViewMock: vi.fn(),
  feedState: { current: undefined as unknown },
  listMutateMock: vi.fn(),
  sharedWorkflowViewState: { views: [] as View[], isLoading: false },
  showErrorMock: vi.fn(),
  updateViewMock: vi.fn(),
  userPreferences: {
    pageLimit: 200,
  },
  permissions: { write: true, views: true },
}));

vi.mock('@/contexts/UserPreference', () => ({
  useUserPreferences: () => ({
    preferences: userPreferences,
    updatePreference: vi.fn(),
  }),
}));

vi.mock('@/contexts/AuthContext', () => ({
  useCanWrite: () => permissions.write,
  useCanManageViews: () => permissions.views,
}));

vi.mock('@/components/ui/error-modal', () => ({
  useErrorModal: () => ({ showError: showErrorMock }),
}));

vi.mock('@/hooks/useViews', () => ({
  useViews: () => ({
    views: sharedWorkflowViewState.views,
    isLoading: sharedWorkflowViewState.isLoading,
    error: undefined,
    createView: createViewMock,
    updateView: updateViewMock,
    deleteView: deleteViewMock,
    refresh: vi.fn(),
  }),
}));

vi.mock('@/features/dags/components/dag-editor', () => ({
  DAGErrors: () => null,
}));

vi.mock('@/features/dags/components/dag-list', () => ({
  DAGTable: ({
    dags,
    activity,
    searchText,
    handleSearchTextChange,
    activeOnly,
    handleActiveOnlyChange,
    isRequestFiltered,
    activeWorkflowViewId,
    workflowViewError,
    onSaveWorkflowView,
    onShowAllWorkflows,
    onUpdateWorkflowView,
    onResetWorkflowView,
    onSetDefaultWorkflowView,
    onSetPinnedWorkflowView,
    onDeleteWorkflowView,
    onDeleteDAGs,
    onSetDAGPinned,
    onSetDAGsPinned,
    canEditDAG,
    canPinDAG,
    canManageWorkflowViews,
    canDeleteDAGs,
  }: {
    dags: Array<{
      fileName: string;
      dag: { name: string; workspace?: string };
    }>;
    activity?: ReadonlyMap<string, { runs: unknown[] }>;
    searchText: string;
    handleSearchTextChange: (value: string) => void;
    activeOnly: boolean;
    handleActiveOnlyChange: (value: boolean) => void;
    isRequestFiltered: boolean;
    activeWorkflowViewId: string | null;
    workflowViewError?: string | null;
    onSaveWorkflowView: (
      name: string,
      makeDefault: boolean,
      pinned: boolean
    ) => Promise<void>;
    onShowAllWorkflows: () => void;
    onUpdateWorkflowView: () => Promise<void>;
    onResetWorkflowView: () => void;
    onSetDefaultWorkflowView: (viewId: string | undefined) => Promise<void>;
    onSetPinnedWorkflowView: (viewId: string, pinned: boolean) => Promise<void>;
    onDeleteWorkflowView: (viewId: string) => Promise<void>;
    onDeleteDAGs: (
      fileNames: string[]
    ) => Promise<Array<{ fileName: string; error?: string }>>;
    onSetDAGPinned: (fileName: string, pinned: boolean) => Promise<void>;
    onSetDAGsPinned: (fileNames: string[], pinned: boolean) => Promise<void>;
    canEditDAG?: (dag: {
      fileName: string;
      dag: { name: string; workspace?: string };
    }) => boolean;
    canPinDAG?: (dag: {
      fileName: string;
      dag: { name: string; workspace?: string };
    }) => boolean;
    canManageWorkflowViews: boolean;
    canDeleteDAGs: boolean;
  }) => (
    <div>
      {canManageWorkflowViews && <span>Can manage views</span>}
      {canDeleteDAGs && <span>Can delete workflows</span>}
      <input
        aria-label="Search DAGs"
        value={searchText}
        onChange={(event) => handleSearchTextChange(event.target.value)}
      />
      <button
        type="button"
        aria-pressed={activeOnly}
        onClick={() => handleActiveOnlyChange(!activeOnly)}
      >
        Active only
      </button>
      <span data-testid="active-workflow-view">
        {activeWorkflowViewId ?? 'none'}
      </span>
      <span data-testid="request-filtered">{String(isRequestFiltered)}</span>
      {workflowViewError && <div role="alert">{workflowViewError}</div>}
      <button
        type="button"
        onClick={() =>
          void onSaveWorkflowView('Production operations', true, false).catch(
            () => undefined
          )
        }
      >
        Save production view
      </button>
      <button type="button" onClick={onShowAllWorkflows}>
        Show all workflows
      </button>
      <button type="button" onClick={() => void onUpdateWorkflowView()}>
        Update workflow view
      </button>
      <button type="button" onClick={onResetWorkflowView}>
        Reset workflow view
      </button>
      <button
        type="button"
        onClick={() => void onSetDefaultWorkflowView('production')}
      >
        Set production view as default
      </button>
      <button
        type="button"
        onClick={() => void onSetPinnedWorkflowView('production', true)}
      >
        Star production view
      </button>
      <button
        type="button"
        onClick={() => void onDeleteWorkflowView('production')}
      >
        Delete production view
      </button>
      <button
        type="button"
        onClick={() => void onDeleteDAGs(['demo.yaml']).then(deleteResultsMock)}
      >
        Delete demo workflow
      </button>
      <button
        type="button"
        onClick={() =>
          void onDeleteDAGs([
            'one.yaml',
            'two.yaml',
            'three.yaml',
            'four.yaml',
            'five.yaml',
            'six.yaml',
          ]).then(deleteResultsMock)
        }
      >
        Delete workflow batch
      </button>
      <button
        type="button"
        onClick={() => void onSetDAGPinned('demo.yaml', true)}
      >
        Pin demo workflow
      </button>
      <button
        type="button"
        onClick={() => void onSetDAGPinned('demo.yaml', false)}
      >
        Unpin demo workflow
      </button>
      <button
        type="button"
        onClick={() =>
          void onSetDAGsPinned(
            [
              'one.yaml',
              'two.yaml',
              'three.yaml',
              'four.yaml',
              'five.yaml',
              'six.yaml',
            ],
            true
          )
        }
      >
        Pin workflow batch
      </button>
      <ul>
        {dags.map((dag) => (
          <li
            key={dag.fileName}
            data-can-edit={String(canEditDAG?.(dag))}
            data-can-pin={String(canPinDAG?.(dag))}
            data-activity-runs={String(
              activity?.get(dag.fileName)?.runs.length ?? 'none'
            )}
          >
            {dag.fileName}
          </li>
        ))}
      </ul>
    </div>
  ),
}));

vi.mock('@/features/dags/components/dag-list/DAGListHeader', () => ({
  default: () => null,
}));

// The app's client is one object for the whole session; so is this one.
vi.mock('@/hooks/api', () => {
  const client = {
    DELETE: clientDeleteMock,
    GET: clientGetMock,
    POST: clientPostMock,
    PUT: clientPutMock,
  };
  return { useQuery: vi.fn(), useClient: () => client };
});

vi.mock('@/hooks/useDAGsListSSE', () => ({
  useDAGsListSSE: () => ({
    isConnected: true,
    shouldUseFallback: false,
  }),
}));

vi.mock('@/hooks/useDAGRunChangesSSE', () => ({
  useDAGRunChangesSSE: () => ({
    isConnected: true,
    shouldUseFallback: false,
  }),
}));

vi.mock('@/hooks/useSSECacheSync', () => ({
  sseFallbackOptions: () => ({}),
  useSSECacheSync: () => undefined,
}));

type QueryCall = {
  path: string;
  init: unknown;
  config: unknown;
};

type DagsPageResponse = {
  dags: Array<{
    fileName: string;
    dag: {
      name: string;
      restartPolicy?: RestartPolicy;
    };
    latestDAGRun: Record<string, unknown>;
  }>;
  errors: string[];
  pagination: {
    totalRecords: number;
    currentPage: number;
    totalPages: number;
    nextPage: number;
    prevPage: number;
  };
};

const useQueryMock = useQuery as unknown as {
  mockImplementation: (
    fn: (path: string, init?: unknown, config?: unknown) => unknown
  ) => void;
};

function makeConfig(overrides: Partial<Config> = {}): Config {
  return {
    apiURL: '/api/v1',
    basePath: '/',
    title: 'Dagu',
    navbarColor: '',
    tz: 'UTC',
    tzOffsetInSec: 0,
    version: 'test',
    maxDashboardPageLimit: 100,
    remoteNodes: 'local,remote-a',
    authMode: 'none',
    setupRequired: false,
    oidcEnabled: false,
    oidcButtonLabel: '',
    proxyEnabled: false,
    proxyButtonLabel: '',
    terminalEnabled: false,
    gitSyncEnabled: false,
    updateAvailable: false,
    latestVersion: '',
    upgradeCommand: '',
    installMethod: 'binary',
    restartRequired: false,
    restartCommand: '',
    restartStopsRuns: false,
    restartCanKeepRuns: false,
    webUpgradeAvailable: false,
    permissions: {
      writeDags: true,
      runDags: true,
    },
    license: {
      valid: true,
      plan: 'community',
      expiry: '',
      features: [],
      gracePeriod: false,
      community: true,
      source: 'test',
      warningCode: '',
    },
    paths: {
      dagsDir: '',
      logDir: '',
      suspendFlagsDir: '',
      adminLogsDir: '',
      baseConfig: '',
      dagRunsDir: '',
      queueDir: '',
      procDir: '',
      serviceRegistryDir: '',
      configFileUsed: '',
      gitSyncDir: '',
      auditLogsDir: '',
    },
    ...overrides,
  };
}

function LocationProbe() {
  const location = useLocation();
  return (
    <>
      <output data-testid="location-path">{location.pathname}</output>
      <output data-testid="location-search">{location.search}</output>
      <Link to="/dags">Workflows in the sidebar</Link>
    </>
  );
}

function DagsPageHarness({ setTitle }: { setTitle: (title: string) => void }) {
  return (
    <ConfigContext.Provider value={makeConfig()}>
      <SearchStateProvider>
        <AppBarContext.Provider
          value={{
            title: '',
            setTitle,
            remoteNodes: ['local', 'remote-a'],
            setRemoteNodes: () => undefined,
            selectedRemoteNode: 'remote-a',
            selectRemoteNode: () => undefined,
          }}
        >
          <DagsPage />
        </AppBarContext.Provider>
      </SearchStateProvider>
    </ConfigContext.Provider>
  );
}

function renderPage(setTitle = vi.fn(), initialEntry = '/dags') {
  return render(
    <MemoryRouter initialEntries={[initialEntry]}>
      <LocationProbe />
      <DagsPageHarness setTitle={setTitle} />
    </MemoryRouter>
  );
}

function workflowViewScopeKey() {
  return JSON.stringify({ remoteNode: 'remote-a' });
}

function makeWorkflowView(overrides: Partial<View> = {}): View {
  return {
    id: 'production',
    name: 'Production operations',
    type: ViewSpecType.workflow,
    labels: ['env=prod'],
    dagName: 'deploy',
    activeOnly: false,
    intervalDays: 1,
    sortField: ViewSortField.name,
    sortOrder: ViewSortOrder.asc,
    isDefault: false,
    pinned: false,
    createdAt: '2026-08-05T00:00:00Z',
    updatedAt: '2026-08-05T00:00:00Z',
    ...overrides,
  };
}

describe('DagsPage', () => {
  const calls: QueryCall[] = [];
  let dagsPageResponse: DagsPageResponse;

  beforeEach(() => {
    vi.useFakeTimers();
    localStorage.clear();
    sessionStorage.clear();
    calls.length = 0;
    clientDeleteMock.mockReset();
    clientDeleteMock.mockResolvedValue({});
    deleteResultsMock.mockReset();
    clientGetMock.mockReset();
    // The activity of the rows is empty unless a test answers it.
    clientGetMock.mockImplementation(async (path: string) =>
      path === '/dag-list-activity'
        ? {
            data: { dags: [], errors: [], readAt: '2026-11-25T00:00:00.000Z' },
            response: { status: 200 },
          }
        : undefined
    );
    feedState.current = undefined;
    clientPostMock.mockReset();
    clientPostMock.mockResolvedValue({});
    clientPutMock.mockReset();
    clientPutMock.mockResolvedValue({});
    listMutateMock.mockReset();
    showErrorMock.mockReset();
    sharedWorkflowViewState.views = [];
    sharedWorkflowViewState.isLoading = false;
    createViewMock.mockReset();
    updateViewMock.mockReset();
    deleteViewMock.mockReset();
    createViewMock.mockImplementation(async (spec: ViewSpec) => {
      const created = makeWorkflowView({
        id: 'created-view',
        name: spec.name,
        labels: spec.labels,
        dagName: spec.dagName,
        activeOnly: spec.activeOnly,
        sortField: spec.sortField,
        sortOrder: spec.sortOrder,
        isDefault: spec.isDefault,
        pinned: spec.pinned,
      });
      sharedWorkflowViewState.views = [
        ...sharedWorkflowViewState.views,
        created,
      ];
      return created;
    });
    updateViewMock.mockImplementation(async (id: string, spec: ViewSpec) => {
      const index = sharedWorkflowViewState.views.findIndex(
        (view) => view.id === id
      );
      const updated = makeWorkflowView({
        ...(index >= 0 ? sharedWorkflowViewState.views[index] : {}),
        id,
        name: spec.name,
        labels: spec.labels,
        dagName: spec.dagName,
        activeOnly: spec.activeOnly,
        sortField: spec.sortField,
        sortOrder: spec.sortOrder,
        isDefault: spec.isDefault,
        pinned: spec.pinned,
      });
      if (index >= 0) {
        sharedWorkflowViewState.views = sharedWorkflowViewState.views.map(
          (view) => (view.id === id ? updated : view)
        );
      }
      return updated;
    });
    deleteViewMock.mockImplementation(async (id: string) => {
      sharedWorkflowViewState.views = sharedWorkflowViewState.views.filter(
        (view) => view.id !== id
      );
    });
    dagsPageResponse = {
      dags: [
        {
          fileName: 'demo.yaml',
          dag: {
            name: 'demo',
          },
          latestDAGRun: {},
        },
      ],
      errors: [],
      pagination: {
        totalRecords: 1,
        currentPage: 1,
        totalPages: 1,
        nextPage: 0,
        prevPage: 0,
      },
    };

    useQueryMock.mockImplementation((path, init, config) => {
      calls.push({ path, init, config });

      if (path === '/dags/labels') {
        return {
          data: { labels: [] },
          isLoading: false,
          mutate: vi.fn(),
        };
      }

      if (path === '/dag-run-changes') {
        return { data: feedState.current, isLoading: false, mutate: vi.fn() };
      }

      if (path === '/dags') {
        const query = (
          init as {
            params?: { query?: { name?: string } };
          }
        )?.params?.query;
        const name = query?.name ?? '';
        const keepPreviousData = Boolean(
          (config as { keepPreviousData?: boolean } | undefined)
            ?.keepPreviousData
        );

        return {
          data: dagsPageResponse,
          isLoading: name.length > 0,
          mutate: listMutateMock,
          ...(name.length > 0 && !keepPreviousData ? { data: undefined } : {}),
        };
      }

      return {
        data: undefined,
        isLoading: false,
        mutate: vi.fn(),
      };
    });
  });

  afterEach(() => {
    cleanup();
    vi.useRealTimers();
    vi.clearAllMocks();
  });

  it('keeps the search input focused while incremental search refreshes results', async () => {
    renderPage();

    const input = screen.getByRole('textbox', { name: 'Search DAGs' });
    input.focus();
    expect(input).toHaveFocus();

    await act(async () => {
      fireEvent.change(input, { target: { value: 'demo' } });
      vi.advanceTimersByTime(500);
    });

    const latestDagsCall = [...calls]
      .reverse()
      .find((call) => call.path === '/dags');
    expect(latestDagsCall).toBeDefined();
    expect(latestDagsCall?.init).toEqual(
      expect.objectContaining({
        params: {
          query: expect.objectContaining({
            name: 'demo',
          }),
        },
      })
    );

    expect(screen.getByRole('textbox', { name: 'Search DAGs' })).toHaveFocus();
  });

  // The table judges the rows on screen by the filter of their request,
  // which follows the typed filter after a delay.
  it('tells the table the filter of the request, not the typed one', async () => {
    renderPage();
    const filtered = () => screen.getByTestId('request-filtered').textContent;

    await act(async () => {
      fireEvent.change(screen.getByRole('textbox', { name: 'Search DAGs' }), {
        target: { value: 'demo' },
      });
    });
    expect(filtered()).toBe('false');

    await act(async () => {
      vi.advanceTimersByTime(500);
    });
    expect(filtered()).toBe('true');
  });

  it('uses the Workflows app bar title', () => {
    const setTitle = vi.fn();

    renderPage(setTitle);

    expect(setTitle).toHaveBeenCalledWith('Workflows');
  });

  it('opens the default workflow view when the URL has no filters', () => {
    sharedWorkflowViewState.views.push(makeWorkflowView({ isDefault: true }));

    renderPage();

    expect(screen.getByRole('textbox', { name: 'Search DAGs' })).toHaveValue(
      'deploy'
    );
    expect(screen.getByTestId('active-workflow-view')).toHaveTextContent(
      'production'
    );

    const firstWorkflowRequest = calls.find(
      (call) => call.path === '/dags' && call.init !== null
    );
    expect(firstWorkflowRequest?.init).toEqual(
      expect.objectContaining({
        params: {
          query: expect.objectContaining({
            name: 'deploy',
            labels: 'env=prod',
          }),
        },
      })
    );
  });

  it('uses bookmarked workflow filters for the first workflow request', () => {
    sharedWorkflowViewState.views.push(makeWorkflowView({ activeOnly: true }));

    renderPage(vi.fn(), '/dags?view=production');

    const firstWorkflowRequest = calls.find(
      (call) => call.path === '/dags' && call.init !== null
    );
    expect(firstWorkflowRequest?.init).toEqual(
      expect.objectContaining({
        params: {
          query: expect.objectContaining({
            name: 'deploy',
            labels: 'env=prod',
            active: true,
          }),
        },
      })
    );
    expect(screen.getByTestId('active-workflow-view')).toHaveTextContent(
      'production'
    );
  });

  it('applies the active workflow filter immediately', () => {
    renderPage();

    fireEvent.click(screen.getByRole('button', { name: 'Active only' }));

    const latestWorkflowRequest = [...calls]
      .reverse()
      .find((call) => call.path === '/dags' && call.init !== null);
    expect(latestWorkflowRequest?.init).toEqual(
      expect.objectContaining({
        params: {
          query: expect.objectContaining({
            active: true,
          }),
        },
      })
    );
    expect(screen.getByTestId('location-search')).toHaveTextContent(
      '?active=true&sort=name&order=asc'
    );
  });

  it('gives explicit URL filters precedence over the default view', () => {
    sharedWorkflowViewState.views.push(makeWorkflowView({ isDefault: true }));

    renderPage(
      vi.fn(),
      '/dags?search=adhoc&labels=env%3Dstage&sort=name&order=desc'
    );

    expect(screen.getByRole('textbox', { name: 'Search DAGs' })).toHaveValue(
      'adhoc'
    );
    expect(screen.getByTestId('active-workflow-view')).toHaveTextContent(
      'none'
    );
  });

  it('restores the existing session filters when no default view is set', () => {
    sessionStorage.setItem(
      'dagu.searchState',
      JSON.stringify({
        [`dagDefinitions:${workflowViewScopeKey()}`]: {
          searchText: 'remembered',
          searchLabels: ['team=ops'],
          sortField: 'name',
          sortOrder: 'desc',
        },
      })
    );

    renderPage();

    expect(screen.getByRole('textbox', { name: 'Search DAGs' })).toHaveValue(
      'remembered'
    );
    expect(screen.getByTestId('active-workflow-view')).toHaveTextContent(
      'none'
    );
  });

  it('restores the session filters after the views have loaded', () => {
    sharedWorkflowViewState.isLoading = true;
    sessionStorage.setItem(
      'dagu.searchState',
      JSON.stringify({
        [`dagDefinitions:${workflowViewScopeKey()}`]: {
          searchText: 'remembered',
          searchLabels: [],
          sortField: 'name',
          sortOrder: 'asc',
        },
      })
    );
    const view = renderPage();

    sharedWorkflowViewState.isLoading = false;
    view.rerender(
      <MemoryRouter initialEntries={['/dags']}>
        <LocationProbe />
        <DagsPageHarness setTitle={vi.fn()} />
      </MemoryRouter>
    );

    expect(screen.getByRole('textbox', { name: 'Search DAGs' })).toHaveValue(
      'remembered'
    );
  });

  // A view has filters of its own; the page without a view keeps the ones it
  // had before.
  it('keeps the filters of a view out of the page without a view', () => {
    sharedWorkflowViewState.views.push(makeWorkflowView());
    sessionStorage.setItem(
      'dagu.searchState',
      JSON.stringify({
        [`dagDefinitions:${workflowViewScopeKey()}`]: {
          searchText: 'remembered',
          searchLabels: [],
          sortField: 'name',
          sortOrder: 'asc',
        },
      })
    );

    renderPage(vi.fn(), '/dags?view=production');
    const search = screen.getByRole('textbox', { name: 'Search DAGs' });
    expect(search).toHaveValue('deploy');

    fireEvent.click(
      screen.getByRole('link', { name: 'Workflows in the sidebar' })
    );

    expect(search).toHaveValue('remembered');
    expect(screen.getByTestId('active-workflow-view')).toHaveTextContent(
      'none'
    );
  });

  it('lets users leave the default view and show all workflows', () => {
    sharedWorkflowViewState.views.push(makeWorkflowView({ isDefault: true }));
    renderPage();

    fireEvent.click(screen.getByRole('button', { name: 'Show all workflows' }));

    expect(screen.getByRole('textbox', { name: 'Search DAGs' })).toHaveValue(
      ''
    );
    expect(screen.getByTestId('active-workflow-view')).toHaveTextContent(
      'none'
    );
  });

  it('saves the current filters as a shared default view', async () => {
    createViewMock.mockImplementationOnce(async () => {
      const created = makeWorkflowView({
        id: 'created-view',
        dagName: 'deploy',
        labels: [],
        activeOnly: true,
        isDefault: true,
      });
      sharedWorkflowViewState.views = [created];
      return created;
    });
    renderPage();

    fireEvent.click(screen.getByRole('button', { name: 'Active only' }));

    fireEvent.change(screen.getByRole('textbox', { name: 'Search DAGs' }), {
      target: { value: ' deploy ' },
    });
    await act(async () => {
      fireEvent.click(
        screen.getByRole('button', { name: 'Save production view' })
      );
    });

    expect(createViewMock).toHaveBeenCalledWith({
      name: 'Production operations',
      type: ViewSpecType.workflow,
      labels: [],
      dagName: ' deploy ',
      activeOnly: true,
      intervalDays: 1,
      pinned: false,
      sortField: ViewSortField.name,
      sortOrder: ViewSortOrder.asc,
      isDefault: true,
    });
    expect(screen.getByTestId('active-workflow-view')).toHaveTextContent(
      'created-view'
    );
    expect(screen.getByRole('textbox', { name: 'Search DAGs' })).toHaveValue(
      'deploy'
    );
  });

  it('shows a failed workflow-view mutation', async () => {
    createViewMock.mockRejectedValueOnce(new Error('Unable to save view'));
    renderPage();

    await act(async () => {
      fireEvent.click(
        screen.getByRole('button', { name: 'Save production view' })
      );
    });

    expect(screen.getByRole('alert')).toHaveTextContent('Unable to save view');
  });

  it('updates and resets an active workflow view', async () => {
    sharedWorkflowViewState.views.push(makeWorkflowView());
    renderPage(
      vi.fn(),
      '/dags?view=production&search=changed&labels=env%3Dprod&sort=name&order=desc'
    );

    fireEvent.click(
      screen.getByRole('button', { name: 'Reset workflow view' })
    );
    expect(screen.getByRole('textbox', { name: 'Search DAGs' })).toHaveValue(
      'deploy'
    );
    expect(screen.getByTestId('active-workflow-view')).toHaveTextContent(
      'production'
    );
    expect(screen.getByTestId('location-search')).toHaveTextContent(
      '?view=production&search=deploy&labels=env%3Dprod&sort=name&order=asc'
    );

    fireEvent.change(screen.getByRole('textbox', { name: 'Search DAGs' }), {
      target: { value: ' changed ' },
    });
    updateViewMock.mockResolvedValueOnce(
      makeWorkflowView({ dagName: 'changed' })
    );
    await act(async () => {
      fireEvent.click(
        screen.getByRole('button', { name: 'Update workflow view' })
      );
    });

    expect(updateViewMock).toHaveBeenCalledWith(
      'production',
      expect.objectContaining({
        dagName: ' changed ',
        labels: ['env=prod'],
        sortField: ViewSortField.name,
        sortOrder: ViewSortOrder.asc,
        isDefault: false,
      })
    );
    expect(screen.getByRole('textbox', { name: 'Search DAGs' })).toHaveValue(
      'changed'
    );
  });

  it('omits empty workflow filters from saved-view URLs', () => {
    sharedWorkflowViewState.views.push(
      makeWorkflowView({ dagName: '', labels: [] })
    );
    renderPage(
      vi.fn(),
      '/dags?view=production&search=temporary&sort=name&order=asc'
    );

    fireEvent.click(
      screen.getByRole('button', { name: 'Reset workflow view' })
    );

    expect(screen.getByTestId('location-search')).toHaveTextContent(
      '?view=production&sort=name&order=asc'
    );
  });

  it('keeps a saved workflow filter cleared when its URL parameter is omitted', () => {
    sharedWorkflowViewState.views.push(makeWorkflowView({ labels: [] }));
    renderPage(vi.fn(), '/dags?view=production');

    fireEvent.change(screen.getByRole('textbox', { name: 'Search DAGs' }), {
      target: { value: '' },
    });

    expect(screen.getByRole('textbox', { name: 'Search DAGs' })).toHaveValue(
      ''
    );
    expect(screen.getByTestId('location-search')).toHaveTextContent(
      '?view=production&sort=name&order=asc'
    );
  });

  it('normalizes invalid URL sort values before saving a workflow view', async () => {
    renderPage(vi.fn(), '/dags?sort=created&order=descending');

    await act(async () => {
      fireEvent.click(
        screen.getByRole('button', { name: 'Save production view' })
      );
    });

    expect(createViewMock).toHaveBeenCalledWith(
      expect.objectContaining({
        sortField: ViewSortField.name,
        sortOrder: ViewSortOrder.asc,
      })
    );
  });

  it('sets a shared workflow view as the default', async () => {
    sharedWorkflowViewState.views.push(makeWorkflowView({ labels: [] }));
    renderPage(vi.fn(), '/dags?view=production');

    await act(async () => {
      fireEvent.click(
        screen.getByRole('button', {
          name: 'Set production view as default',
        })
      );
    });

    expect(updateViewMock).toHaveBeenCalledWith(
      'production',
      expect.objectContaining({ isDefault: true, pinned: false })
    );
  });

  it('stars a shared workflow view without making it the default', async () => {
    sharedWorkflowViewState.views.push(makeWorkflowView({ labels: [] }));
    renderPage(vi.fn(), '/dags?view=production');

    await act(async () => {
      fireEvent.click(
        screen.getByRole('button', { name: 'Star production view' })
      );
    });

    expect(updateViewMock).toHaveBeenCalledWith(
      'production',
      expect.objectContaining({ isDefault: false, pinned: true })
    );
  });

  it('deletes the active shared workflow view and shows all workflows', async () => {
    sharedWorkflowViewState.views.push(makeWorkflowView({ isDefault: true }));
    renderPage();

    await act(async () => {
      fireEvent.click(
        screen.getByRole('button', { name: 'Delete production view' })
      );
    });

    expect(deleteViewMock).toHaveBeenCalledWith('production');
    expect(screen.getByRole('textbox', { name: 'Search DAGs' })).toHaveValue(
      ''
    );
    expect(screen.getByTestId('active-workflow-view')).toHaveTextContent(
      'none'
    );
  });

  it('deletes selected workflows through the existing DAG endpoint', async () => {
    renderPage();

    await act(async () => {
      fireEvent.click(
        screen.getByRole('button', { name: 'Delete demo workflow' })
      );
    });

    expect(clientDeleteMock).toHaveBeenCalledWith('/dags/{fileName}', {
      params: {
        path: { fileName: 'demo.yaml' },
        query: { remoteNode: 'remote-a' },
      },
    });
    expect(deleteResultsMock).toHaveBeenCalledWith([
      { fileName: 'demo.yaml', error: undefined },
    ]);
  });

  // Saved views and workflows are authorized by different roles, so a user
  // may delete workflows without managing views.
  it('allows deletion and view changes by their own roles', () => {
    permissions.write = true;
    permissions.views = false;
    onTestFinished(() => {
      permissions.views = true;
    });
    renderPage();

    expect(screen.getByText('Can delete workflows')).toBeInTheDocument();
    expect(screen.queryByText('Can manage views')).not.toBeInTheDocument();
  });

  it('returns the individual delete error', async () => {
    clientDeleteMock.mockResolvedValueOnce({
      error: { message: 'workflow is read-only' },
    });
    renderPage();
    await act(async () => {
      fireEvent.click(
        screen.getByRole('button', { name: 'Delete demo workflow' })
      );
    });

    expect(deleteResultsMock).toHaveBeenCalledWith([
      { fileName: 'demo.yaml', error: 'workflow is read-only' },
    ]);
  });

  it('limits concurrent workflow deletion requests', async () => {
    const pendingDeletes: Array<(value: object) => void> = [];
    clientDeleteMock.mockImplementation(
      () =>
        new Promise((resolve) => {
          pendingDeletes.push(resolve);
        })
    );
    renderPage();

    fireEvent.click(
      screen.getByRole('button', { name: 'Delete workflow batch' })
    );
    expect(clientDeleteMock).toHaveBeenCalledTimes(5);

    await act(async () => {
      pendingDeletes.splice(0).forEach((resolve) => resolve({}));
      await Promise.resolve();
    });
    expect(clientDeleteMock).toHaveBeenCalledTimes(6);

    await act(async () => {
      pendingDeletes.splice(0).forEach((resolve) => resolve({}));
      await Promise.resolve();
      await Promise.resolve();
    });
    expect(deleteResultsMock).toHaveBeenCalledOnce();
  });

  it('pins and unpins workflows through the pin endpoint', async () => {
    renderPage();
    const request = {
      params: {
        path: { fileName: 'demo.yaml' },
        query: { remoteNode: 'remote-a' },
      },
    };

    await act(async () => {
      fireEvent.click(
        screen.getByRole('button', { name: 'Pin demo workflow' })
      );
    });
    expect(clientPutMock).toHaveBeenCalledWith('/dags/{fileName}/pin', request);
    expect(listMutateMock).toHaveBeenCalled();

    await act(async () => {
      fireEvent.click(
        screen.getByRole('button', { name: 'Unpin demo workflow' })
      );
    });
    expect(clientDeleteMock).toHaveBeenCalledWith(
      '/dags/{fileName}/pin',
      request
    );
  });

  it('limits concurrent group pin requests', async () => {
    const pendingPins: Array<(value: object) => void> = [];
    clientPutMock.mockImplementation(
      () =>
        new Promise((resolve) => {
          pendingPins.push(resolve);
        })
    );
    renderPage();
    const reloadsBefore = listMutateMock.mock.calls.length;

    fireEvent.click(screen.getByRole('button', { name: 'Pin workflow batch' }));
    expect(clientPutMock).toHaveBeenCalledTimes(5);

    await act(async () => {
      pendingPins.splice(0).forEach((resolve) => resolve({}));
      await Promise.resolve();
    });
    expect(clientPutMock).toHaveBeenCalledTimes(6);

    await act(async () => {
      pendingPins.splice(0).forEach((resolve) => resolve({}));
      await Promise.resolve();
      await Promise.resolve();
    });
    expect(listMutateMock).toHaveBeenCalledTimes(reloadsBefore + 1);
  });

  // The role in the namespace decides edits and pins of every workflow.
  it('checks edit and pin permission against the write role', () => {
    permissions.write = false;
    onTestFinished(() => {
      permissions.write = true;
    });
    renderPage();

    for (const permission of ['data-can-edit', 'data-can-pin']) {
      expect(screen.getByText('demo.yaml')).toHaveAttribute(
        permission,
        'false'
      );
    }
  });

  it('surfaces workflow pin errors without reloading the list', async () => {
    clientPutMock.mockResolvedValueOnce({
      error: { message: 'insufficient permissions' },
    });
    renderPage();
    const reloadsBefore = listMutateMock.mock.calls.length;

    await act(async () => {
      fireEvent.click(
        screen.getByRole('button', { name: 'Pin demo workflow' })
      );
    });

    expect(showErrorMock).toHaveBeenCalledWith(
      'insufficient permissions',
      expect.any(String)
    );
    expect(listMutateMock).toHaveBeenCalledTimes(reloadsBefore);
  });

  // The preview of an older version had a ?peek link.
  it('opens the workflow page of a ?peek link', () => {
    renderPage(vi.fn(), '/dags?view=all&peek=demo.yaml');

    expect(screen.getByTestId('location-path')).toHaveTextContent(
      '/dags/demo.yaml'
    );
  });

  // Links from before the workflow page replaced the side panel.
  it('opens the workflow of a legacy ?selectedDAG link on its page', () => {
    renderPage(vi.fn(), '/dags?selectedDAG=demo.yaml');

    expect(screen.getByTestId('location-path')).toHaveTextContent(
      '/dags/demo.yaml'
    );
    expect(screen.getByTestId('location-search')).toHaveTextContent(
      '?remoteNode=remote-a'
    );
  });

  it('loads and appends the next workflow page from the footer control', async () => {
    dagsPageResponse = {
      dags: [
        {
          fileName: 'demo.yaml',
          dag: {
            name: 'demo',
          },
          latestDAGRun: {},
        },
      ],
      errors: [],
      pagination: {
        totalRecords: 2,
        currentPage: 1,
        totalPages: 2,
        nextPage: 2,
        prevPage: 0,
      },
    };
    const nextPage = {
      data: {
        dags: [
          {
            fileName: 'next.yaml',
            dag: {
              name: 'next',
            },
            latestDAGRun: {},
          },
        ],
        errors: [],
        pagination: {
          totalRecords: 2,
          currentPage: 2,
          totalPages: 2,
          nextPage: 0,
          prevPage: 1,
        },
      },
    };
    // The activity of the rows reads through the same client.
    const answerActivity = clientGetMock.getMockImplementation();
    clientGetMock.mockImplementation(async (path: string, init: unknown) =>
      path === '/dags' ? nextPage : answerActivity?.(path, init)
    );

    renderPage();

    expect(screen.getByText('demo.yaml')).toBeVisible();

    await act(async () => {
      fireEvent.click(
        screen.getByRole('button', { name: 'Load more workflows' })
      );
      await Promise.resolve();
      await Promise.resolve();
    });

    expect(screen.getByText('next.yaml')).toBeVisible();
    expect(screen.getByText('demo.yaml')).toBeVisible();
    expect(clientGetMock).toHaveBeenCalledWith(
      '/dags',
      expect.objectContaining({
        params: {
          query: expect.objectContaining({
            remoteNode: 'remote-a',
            page: 2,
            perPage: 200,
          }),
        },
      })
    );
  });

  it('reads the missed slots of the listed workflows on the selected node', async () => {
    renderPage();
    await act(async () => {
      await Promise.resolve();
    });

    expect(clientGetMock).toHaveBeenCalledWith(
      '/dag-list-missed-slots',
      expect.objectContaining({
        params: {
          query: { fileName: ['demo.yaml'], remoteNode: 'remote-a' },
        },
      })
    );
  });

  // The rows draw their activity. The list reads it in requests that name the
  // rows, and reads again the rows that the change feed names.
  describe('activity of the rows', () => {
    const READ_AT = '2026-11-25T00:00:10.000Z';
    const dagFile = (name: string, restartPolicy?: RestartPolicy) => ({
      fileName: `${name}.yaml`,
      dag: { name, restartPolicy },
      latestDAGRun: {},
    });
    const activityOf = (fileName: string, runs: number) => ({
      fileName,
      activity: {
        runs: Array.from({ length: runs }, (_, index) => ({
          dagRunId: `${fileName}-${index}`,
          status: Status.Success,
          startedAt: '2026-11-25T00:00:00Z',
        })),
        truncated: false,
      },
    });
    const runsOf = (fileName: string) =>
      screen.getByText(fileName).getAttribute('data-activity-runs');
    const settle = async () => {
      for (let tick = 0; tick < 10; tick++) await Promise.resolve();
    };
    type ActivityInit = {
      params: { query: { fileName: string[]; window: number } };
    };
    // The runs of each workflow that the activity requests answer with.
    let runs: Record<string, number> = {};
    const answerActivity = (init: ActivityInit) => ({
      data: {
        dags: init.params.query.fileName.map((fileName) =>
          activityOf(fileName, runs[fileName] ?? 0)
        ),
        errors: [],
        readAt: READ_AT,
      },
      response: { status: 200 },
    });
    const activityReads = () =>
      clientGetMock.mock.calls
        .filter(([path]) => path === '/dag-list-activity')
        .map(([, init]) => (init as ActivityInit).params.query);
    const renderSettled = async () => {
      const view = renderPage();
      await act(settle);
      return view;
    };
    // The list has a second page, next.yaml.
    const answerNextPage = () => {
      dagsPageResponse.pagination = {
        totalRecords: 2,
        currentPage: 1,
        totalPages: 2,
        nextPage: 2,
        prevPage: 0,
      };
      clientGetMock.mockImplementation(async (path: string, init: unknown) =>
        path === '/dags'
          ? {
              data: {
                dags: [dagFile('next')],
                errors: [],
                pagination: {
                  totalRecords: 2,
                  currentPage: 2,
                  totalPages: 2,
                  nextPage: 0,
                  prevPage: 1,
                },
              },
            }
          : answerActivity(init as ActivityInit)
      );
    };
    const loadMore = async () => {
      await act(async () => {
        fireEvent.click(
          screen.getByRole('button', { name: 'Load more workflows' })
        );
        await settle();
      });
      await act(settle);
    };

    beforeEach(() => {
      runs = {};
      clientGetMock.mockImplementation(async (path: string, init: unknown) =>
        path === '/dag-list-activity'
          ? answerActivity(init as ActivityInit)
          : undefined
      );
    });

    it('asks the activity of the listed workflows', async () => {
      await renderSettled();

      expect(activityReads()).toEqual([
        {
          fileName: ['demo.yaml'],
          window: ACTIVITY_WINDOW_SECONDS,
          remoteNode: 'remote-a',
        },
      ]);
    });

    it('joins the activity to the rows by file name', async () => {
      dagsPageResponse.dags = [dagFile('demo'), dagFile('other')];
      runs = { 'demo.yaml': 2, 'other.yaml': 1 };

      await renderSettled();

      expect(runsOf('demo.yaml')).toBe('2');
      expect(runsOf('other.yaml')).toBe('1');
    });

    it('shows the rows without activity when its request fails', async () => {
      clientGetMock.mockImplementation(async () => ({
        error: { code: 'internal_error', message: 'activity failed' },
        response: { status: 500 },
      }));

      await renderSettled();

      expect(screen.getByText('demo.yaml')).toBeVisible();
      expect(runsOf('demo.yaml')).toBe('none');
    });

    // A service workflow draws its run history from the same activity read.
    it('asks the activity of service workflows too', async () => {
      dagsPageResponse.dags = [
        dagFile('demo'),
        dagFile('keeper', RestartPolicy.always),
      ];

      await renderSettled();

      expect(activityReads().map((query) => query.fileName)).toEqual([
        ['demo.yaml', 'keeper.yaml'],
      ]);
    });

    it('reads the rows of a later page once', async () => {
      runs = { 'next.yaml': 3 };
      answerNextPage();
      await renderSettled();

      await loadMore();

      expect(runsOf('next.yaml')).toBe('3');
      expect(activityReads().map((query) => query.fileName)).toEqual([
        ['demo.yaml'],
        ['next.yaml'],
      ]);
    });

    // The first page is the same after such a rename.
    it('reads a later page again after a rename in the overlay', async () => {
      const Rename = () => {
        const overlay = useWorkflowOverlay();
        return (
          <button type="button" onClick={() => overlay?.rename('renamed')}>
            rename
          </button>
        );
      };
      answerNextPage();
      render(
        <MemoryRouter initialEntries={['/dags']}>
          <WorkflowOverlayProvider>
            <DagsPageHarness setTitle={vi.fn()} />
            <Rename />
          </WorkflowOverlayProvider>
        </MemoryRouter>
      );
      await act(settle);
      await loadMore();
      const pageReads = () =>
        clientGetMock.mock.calls.filter(([path]) => path === '/dags').length;
      expect(pageReads()).toBe(1);

      fireEvent.click(screen.getByRole('button', { name: 'rename' }));
      await act(settle);

      expect(pageReads()).toBe(2);
    });

    // All loaded pages are live: the feed names a row of a later page, and
    // only that row is read again.
    it('reads again a row of a later page that the feed names', async () => {
      runs = { 'next.yaml': 3 };
      answerNextPage();
      const view = await renderSettled();
      await loadMore();

      runs = { 'next.yaml': 4 };
      feedState.current = {
        since: '2026-11-25T00:00:00.000Z',
        readAt: '2026-11-25T00:00:30.000Z',
        changes: [
          { fileName: 'next.yaml', changedAt: '2026-11-25T00:00:20.000Z' },
        ],
      };
      view.rerender(
        <MemoryRouter initialEntries={['/dags']}>
          <LocationProbe />
          <DagsPageHarness setTitle={vi.fn()} />
        </MemoryRouter>
      );
      await act(settle);

      expect(activityReads().map((query) => query.fileName)).toEqual([
        ['demo.yaml'],
        ['next.yaml'],
        ['next.yaml'],
      ]);
      expect(runsOf('next.yaml')).toBe('4');
    });
  });

  // The first page is live and the next pages are read once. A workflow that
  // starts a run moves to the first page under a last run sort and pushes the
  // last workflow of that page onto the next one, which must then show it.
  describe('pages after the first', () => {
    const dagFile = (name: string) => ({
      fileName: `${name}.yaml`,
      dag: { name },
      latestDAGRun: {},
    });
    const pagination = (currentPage: number) => ({
      totalRecords: 4,
      currentPage,
      totalPages: 2,
      nextPage: currentPage === 1 ? 2 : 0,
      prevPage: currentPage - 1,
    });
    const firstPage = (names: string[]) => ({
      dags: names.map(dagFile),
      errors: [],
      pagination: pagination(1),
    });
    const pageTwo = (names: string[]) => ({
      data: { dags: names.map(dagFile), errors: [], pagination: pagination(2) },
    });
    const tree = () => (
      <MemoryRouter initialEntries={['/dags?sort=lastRun&order=desc']}>
        <DagsPageHarness setTitle={vi.fn()} />
      </MemoryRouter>
    );
    const settle = async () => {
      await Promise.resolve();
      await Promise.resolve();
    };
    // Answers the reads of the next page in turn, and the activity of the
    // rows with no run.
    const nextPageReads = (...responses: unknown[]) =>
      clientGetMock.mockImplementation((path: string) =>
        path === '/dags'
          ? responses.shift()
          : Promise.resolve({
              data: {
                dags: [],
                errors: [],
                readAt: '2026-11-25T00:00:00.000Z',
              },
              response: { status: 200 },
            })
      );
    const expectEveryWorkflow = () => {
      for (const name of ['a', 'b', 'c', 'd']) {
        expect(screen.getByText(`${name}.yaml`)).toBeVisible();
      }
    };

    it('keeps every workflow when one crosses into the first page', async () => {
      dagsPageResponse = firstPage(['a', 'b']);
      nextPageReads(pageTwo(['c', 'd']), pageTwo(['b', 'c']));
      const view = render(tree());

      await act(async () => {
        fireEvent.click(
          screen.getByRole('button', { name: 'Load more workflows' })
        );
        await settle();
      });
      expect(screen.getByText('d.yaml')).toBeVisible();

      // d starts a run: it leads the first page, and b falls to the second.
      dagsPageResponse = firstPage(['d', 'a']);
      await act(async () => {
        view.rerender(tree());
        await settle();
      });

      expectEveryWorkflow();
    });

    // A next page that was read while the first page changed holds the old
    // order: it is read again once it arrives.
    it('reads a page again that arrived after the first page changed', async () => {
      dagsPageResponse = firstPage(['a', 'b']);
      let deliver: (response: unknown) => void = () => undefined;
      nextPageReads(
        new Promise((resolve) => {
          deliver = resolve;
        }),
        pageTwo(['b', 'c'])
      );
      const view = render(tree());

      await act(async () => {
        fireEvent.click(
          screen.getByRole('button', { name: 'Load more workflows' })
        );
        await settle();
      });
      dagsPageResponse = firstPage(['d', 'a']);
      await act(async () => {
        view.rerender(tree());
        await settle();
      });
      await act(async () => {
        deliver(pageTwo(['c', 'd']));
        await settle();
      });

      expectEveryWorkflow();
    });
  });
});
