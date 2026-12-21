// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import {
  act,
  fireEvent,
  render,
  screen,
  waitFor,
} from '@testing-library/react';
import React from 'react';
import { MemoryRouter, Route, Routes, useLocation } from 'react-router-dom';
import { beforeEach, describe, expect, it, vi } from 'vitest';
import { NodeStatus, NamespaceState, Status, UserRole } from '@/api/v1/schema';
import { AppBarContext } from '@/contexts/AppBarContext';
import { LayoutChromeProvider } from '@/contexts/LayoutChromeContext';
import { NamespaceContext } from '@/contexts/NamespaceContext';
import { WorkflowWorkspace } from '@/features/workflow-workspace';
import { LogPopoutPage } from '@/features/workflow-workspace/popout/LogPopoutPage';
import { useQuery } from '@/hooks/api';
import type { Namespace } from '@/lib/namespace';
import { WorkspaceKind } from '@/lib/workspace';
import LegacyRunRedirect from '@/pages/dag-runs/LegacyRunRedirect';
import DAGDetails from '..';

// The workspace moves the page in place, as a selection in it does.
const workspaceNav = vi.hoisted(() => ({
  to: (() => undefined) as (to: string) => void,
}));

vi.mock('@/features/workflow-workspace', async () => {
  const { useRemoteNode } = await import('@/contexts/RemoteNodeContext');
  const { useNavigate } = await import('react-router-dom');
  function Workspace() {
    workspaceNav.to = useNavigate();
    return <div data-testid="workflow-workspace">{useRemoteNode()}</div>;
  }
  const { standalonePageData } = await vi.importActual<
    typeof import('@/features/workflow-workspace/data/standalonePageData')
  >('@/features/workflow-workspace/data/standalonePageData');
  return { WorkflowWorkspace: vi.fn(() => <Workspace />), standalonePageData };
});

vi.mock('@/features/workflow-workspace/popout/LogPopoutPage', async () => {
  const { useRemoteNode } = await import('@/contexts/RemoteNodeContext');
  function Popout() {
    return <div data-testid="log-popout">{useRemoteNode()}</div>;
  }
  return { LogPopoutPage: vi.fn(() => <Popout />) };
});

vi.mock('@/hooks/api', () => ({
  useQuery: vi.fn(),
}));

vi.mock('@/hooks/useDAGSSE', () => ({
  useDAGSSE: vi.fn(() => ({})),
}));

vi.mock('@/hooks/useDAGRunSSE', () => ({
  useDAGRunSSE: vi.fn(() => ({})),
}));

vi.mock('@/hooks/useSubDAGRunSSE', () => ({
  useSubDAGRunSSE: vi.fn(() => ({})),
}));

vi.mock('@/hooks/useSSECacheSync', () => ({
  sseFallbackOptions: vi.fn(() => ({})),
  useSSECacheSync: vi.fn(),
}));

const useQueryMock = useQuery as unknown as {
  mockImplementation: (fn: (path: string) => unknown) => void;
};

/** The arguments of each call of the query hook: the path, then the init. */
const queryCalls = () =>
  (useQuery as unknown as { mock: { calls: unknown[][] } }).mock.calls;

const setTitle = vi.fn();
const appBarValue = {
  selectedRemoteNode: 'local',
  setTitle,
  workspaceSelection: { kind: WorkspaceKind.all },
} as never;

const dagData = {
  dag: {
    name: 'release-notes',
    artifacts: { enabled: true },
  },
  latestDAGRun: {
    name: 'release-notes',
    dagRunId: 'run-1',
    artifactsAvailable: true,
  },
  localDags: [],
};

function LocationProbe() {
  const location = useLocation();
  return (
    <span data-testid="location">{location.pathname + location.search}</span>
  );
}

const claimFullBleed = vi.fn(() => () => undefined);
const claimHideBreadcrumb = vi.fn(() => () => undefined);

function renderPage(
  initialEntry = '/dags/release-notes',
  appBar = appBarValue
) {
  render(
    <MemoryRouter initialEntries={[initialEntry]}>
      <LayoutChromeProvider value={{ claimFullBleed, claimHideBreadcrumb }}>
        <AppBarContext.Provider value={appBar}>
          <LocationProbe />
          <Routes>
            <Route path="/dags/:fileName" element={<DAGDetails />} />
            <Route path="/dags/:fileName/:tab" element={<DAGDetails />} />
            <Route
              path="/dag-runs/:name/:dagRunId"
              element={<LegacyRunRedirect />}
            />
            <Route path="*" element={null} />
          </Routes>
        </AppBarContext.Provider>
      </LayoutChromeProvider>
    </MemoryRouter>
  );
}

function namespace(name: string, displayName: string): Namespace {
  return {
    name,
    displayName,
    createdAt: '2026-01-01T00:00:00Z',
    state: NamespaceState.active,
    role: UserRole.viewer,
  };
}

// Renders the page with namespaces on and the default namespace selected.
function renderNamespacePage(initialEntry: string) {
  render(
    <NamespaceContext.Provider
      value={{
        enabled: true,
        namespaces: [
          namespace('default', 'Default'),
          namespace('weather', 'Forecasts'),
        ],
        loaded: true,
        error: null,
        namespace: 'default',
        selectNamespace: vi.fn(),
        refresh: vi.fn(),
      }}
    >
      <MemoryRouter initialEntries={[initialEntry]}>
        <LayoutChromeProvider value={{ claimFullBleed, claimHideBreadcrumb }}>
          <AppBarContext.Provider value={appBarValue}>
            <Routes>
              <Route path="/dags/:fileName" element={<DAGDetails />} />
            </Routes>
          </AppBarContext.Provider>
        </LayoutChromeProvider>
      </MemoryRouter>
    </NamespaceContext.Provider>
  );
}

// The 404 of a DAG that the namespace lacks names the namespaces the caller
// can see that have one.
const notInNamespace = {
  code: 'not_found',
  message: 'DAG forecast not found in namespace default',
  details: { namespaces: ['weather'] },
};

// parity:test-dag-page-index
// parity:shell-route-dag-page
describe('DAGDetails page', () => {
  beforeEach(() => {
    vi.clearAllMocks();
    localStorage.clear();
    useQueryMock.mockImplementation((path) => {
      if (path === '/dags/{fileName}') {
        return {
          data: dagData,
          mutate: vi.fn(),
        } as never;
      }

      return {
        data: undefined,
        mutate: vi.fn(),
      } as never;
    });
  });

  // The editor reads the spec of the file. The page asks for it with the
  // details, so that the two requests go out together.
  it('asks for the spec of the file with the details', () => {
    useQueryMock.mockImplementation(
      () => ({ data: undefined, mutate: vi.fn() }) as never
    );
    renderPage('/dags/release-notes?remoteNode=edge');
    const asked = (path: string) =>
      queryCalls().some(([called, init]) => called === path && init !== null);
    expect(asked('/dags/{fileName}')).toBe(true);
    expect(useQueryMock).toHaveBeenCalledWith(
      '/dags/{fileName}/spec',
      {
        params: {
          query: { remoteNode: 'edge' },
          path: { fileName: 'release-notes' },
        },
      },
      expect.anything()
    );
    expect(WorkflowWorkspace).not.toHaveBeenCalled();
  });

  // A log page shows no editor: it has no use for the spec.
  it('does not ask for the spec on a log page', () => {
    useQueryMock.mockImplementation(
      () => ({ data: undefined, mutate: vi.fn() }) as never
    );
    renderPage('/dags/release-notes/log');
    expect(
      queryCalls().some(
        ([path, init]) => path === '/dags/{fileName}/spec' && init !== null
      )
    ).toBe(false);
  });

  // The workspace is the only body of the page, with the states, scope and
  // providers around it. Redirects run before it mounts.
  // parity:page-workspace-mismatch
  // parity:shell-workspace-scope
  // parity:shell-not-found
  // parity:shell-load-error
  // parity:shell-page-loading
  // parity:shell-remote-node
  // parity:shell-page-title
  describe('workspace', () => {
    const workspaceMock = vi.mocked(WorkflowWorkspace);

    function lastWorkspaceProps() {
      return workspaceMock.mock.lastCall?.[0];
    }

    it('renders the workspace with full bleed', () => {
      const mutateDag = vi.fn();
      useQueryMock.mockImplementation(
        (path) =>
          ({
            data: path === '/dags/{fileName}' ? dagData : undefined,
            mutate: path === '/dags/{fileName}' ? mutateDag : vi.fn(),
          }) as never
      );

      renderPage('/dags/release-notes');

      expect(screen.getByTestId('workflow-workspace')).toBeVisible();
      const props = lastWorkspaceProps();
      expect(props).toMatchObject({
        fileName: 'release-notes',
        tab: undefined,
        dagData,
        workspaceName: null,
        legacyHistoryIdx: null,
      });
      expect(props?.refreshDag).toBe(mutateDag);
      expect(claimFullBleed).toHaveBeenCalledTimes(1);
      // The workspace bar is the first row: no breadcrumb strip above it.
      expect(claimHideBreadcrumb).toHaveBeenCalledTimes(1);
      expect(
        (appBarValue as unknown as { setTitle: () => void }).setTitle
      ).toHaveBeenCalledWith('release-notes');
      expect(screen.getByTestId('location')).toHaveTextContent(
        /^\/dags\/release-notes$/
      );
    });

    // Old links and a stored choice of the classic page still load the
    // workspace, and the URL stays as it is.
    it.each(['classic', 'workspace', 'modern'])(
      'ignores ?ui=%s and a stored page choice',
      (ui) => {
        localStorage.setItem(
          'user_preferences',
          JSON.stringify({ workflowPage: 'classic' })
        );

        renderPage(`/dags/release-notes?ui=${ui}`);

        expect(screen.getByTestId('workflow-workspace')).toBeVisible();
        expect(screen.getByTestId('location')).toHaveTextContent(
          `/dags/release-notes?ui=${ui}`
        );
      }
    );

    it('gives the workspace its name from the labels', () => {
      useQueryMock.mockImplementation(
        (path) =>
          ({
            data:
              path === '/dags/{fileName}'
                ? {
                    ...dagData,
                    dag: { ...dagData.dag, labels: ['workspace=w'] },
                  }
                : undefined,
            mutate: vi.fn(),
          }) as never
      );

      renderPage('/dags/release-notes?workspace=w');

      expect(lastWorkspaceProps()?.workspaceName).toBe('w');
    });

    it('explains when the workflow does not exist', () => {
      useQueryMock.mockImplementation(
        () =>
          ({
            data: undefined,
            error: { code: 'not_found', message: 'DAG is not found' },
            mutate: vi.fn(),
          }) as never
      );

      renderPage('/dags/missing-flow');

      expect(
        screen.getByRole('heading', { name: 'Workflow not found' })
      ).toBeVisible();
      expect(screen.getByText('missing-flow')).toBeVisible();
      expect(
        screen.getByRole('link', { name: 'Back to Workflows' })
      ).toHaveAttribute('href', '/dags');
      expect(workspaceMock).not.toHaveBeenCalled();
      expect(claimFullBleed).not.toHaveBeenCalled();
      expect(claimHideBreadcrumb).not.toHaveBeenCalled();
    });

    // A link may open in another namespace than the one it was copied in.
    it('names the namespace shown and links to the namespace that has the workflow', () => {
      useQueryMock.mockImplementation(
        () =>
          ({ data: undefined, error: notInNamespace, mutate: vi.fn() }) as never
      );

      renderNamespacePage('/dags/forecast?namespace=default');

      expect(
        screen.getByRole('heading', { name: 'Workflow not found' })
      ).toBeVisible();
      expect(screen.getByText(/has no workflow named/).textContent).toBe(
        'Default has no workflow named forecast.'
      );
      expect(
        screen.getByRole('link', { name: 'Open it in Forecasts' })
      ).toHaveAttribute('href', '/dags/forecast?namespace=weather');
    });

    it('links a run to the namespace that has its workflow', () => {
      useQueryMock.mockImplementation(
        () =>
          ({ data: undefined, error: notInNamespace, mutate: vi.fn() }) as never
      );

      renderNamespacePage('/dags/forecast?run=r1&namespace=default');

      expect(
        screen.getByRole('heading', { name: 'Run not found' })
      ).toBeVisible();
      expect(
        screen.getByRole('link', { name: 'Open it in Forecasts' })
      ).toHaveAttribute('href', '/dags/forecast?run=r1&namespace=weather');
    });

    it('offers a retry when the run of a link cannot be read', () => {
      useQueryMock.mockImplementation(
        (path) =>
          ({
            data: undefined,
            error:
              path === '/dag-runs/{name}/{dagRunId}'
                ? { code: 'internal_error', message: 'timeout' }
                : { code: 'not_found', message: 'not found' },
            mutate: vi.fn(),
          }) as never
      );

      renderPage('/dags/missing-flow?run=r1');

      expect(
        screen.getByRole('heading', { name: "Couldn't load this run" })
      ).toBeVisible();
      expect(screen.getByRole('button', { name: 'Try again' })).toBeVisible();
      expect(screen.queryByText('Run not found')).toBeNull();
    });

    it('explains when neither the workflow nor the run of a link exists', () => {
      useQueryMock.mockImplementation(
        () =>
          ({
            data: undefined,
            error: { code: 'not_found', message: 'not found' },
            mutate: vi.fn(),
          }) as never
      );

      renderPage('/dags/missing-flow?run=r1');

      expect(
        screen.getByRole('heading', { name: 'Run not found' })
      ).toBeVisible();
      expect(
        screen.getByRole('link', { name: 'Open Executions' })
      ).toHaveAttribute('href', '/dag-runs?name=missing-flow');
      expect(workspaceMock).not.toHaveBeenCalled();
    });

    // A run link names the workflow by the DAG name of the run. A DAG whose
    // name is not the name of its file is found through the run.
    it('opens a run link of a DAG named apart from its file on that file', async () => {
      useQueryMock.mockImplementation((path) =>
        path === '/dag-runs/{name}/{dagRunId}'
          ? ({
              data: { dagRunDetails: { sourceFileName: 'etl_file' } },
              mutate: vi.fn(),
            } as never)
          : ({
              data: undefined,
              error: { code: 'not_found', message: 'DAG is not found' },
              mutate: vi.fn(),
            } as never)
      );

      renderPage('/dags/etl?remoteNode=local&run=r1');

      await waitFor(() => {
        expect(screen.getByTestId('location')).toHaveTextContent(
          '/dags/etl_file?remoteNode=local&run=r1'
        );
      });
    });

    // A file named like another DAG holds that DAG: the run link of the DAG
    // of that name goes to the file of the run.
    it('opens a run link on the file of its run when the file holds another DAG', async () => {
      useQueryMock.mockImplementation(
        (path) =>
          ({
            data:
              path === '/dags/{fileName}'
                ? { ...dagData, dag: { ...dagData.dag, name: 'etl-legacy' } }
                : path === '/dag-runs/{name}/{dagRunId}'
                  ? { dagRunDetails: { sourceFileName: 'etl-v2' } }
                  : undefined,
            mutate: vi.fn(),
          }) as never
      );

      renderPage('/dags/etl?run=r1');

      await waitFor(() => {
        expect(screen.getByTestId('location')).toHaveTextContent(
          /^\/dags\/etl-v2\?run=r1$/
        );
      });
      expect(vi.mocked(useQuery)).toHaveBeenCalledWith(
        '/dag-runs/{name}/{dagRunId}',
        {
          params: {
            path: { name: 'etl', dagRunId: 'r1' },
            query: { remoteNode: 'local' },
          },
        }
      );
      // The other DAG never shows: only the file of the run does.
      expect(
        workspaceMock.mock.calls.every(([props]) => props.fileName === 'etl-v2')
      ).toBe(true);
    });

    // The API names no source file once the file is gone: deleted, or
    // renamed while the DAG name stayed.
    it('shows a run whose workflow file is gone', async () => {
      const fileLess = { name: 'etl', dagRunId: 'r1' };
      useQueryMock.mockImplementation((path) =>
        path === '/dag-runs/{name}/{dagRunId}'
          ? ({
              data: { dagRunDetails: fileLess },
              mutate: vi.fn(),
            } as never)
          : ({
              data: undefined,
              error: { code: 'not_found', message: 'DAG is not found' },
              mutate: vi.fn(),
            } as never)
      );

      renderPage('/dags/etl?run=r1');

      // The workspace shows the run from the definition that it stored.
      expect(
        await screen.findByTestId('workflow-workspace')
      ).toBeInTheDocument();
      expect(lastWorkspaceProps()).toMatchObject({
        fileName: 'etl',
        standaloneRun: fileLess,
        dagData: { dag: { name: 'etl' }, latestDAGRun: fileLess },
      });
      expect(claimFullBleed).toHaveBeenCalled();
      expect(
        screen.queryByRole('heading', { name: 'Workflow not found' })
      ).not.toBeInTheDocument();
    });

    // The old run page read the run alone; its links still reach the run.
    it('shows the run of an old run page link whose workflow file is gone', async () => {
      useQueryMock.mockImplementation((path) =>
        path === '/dag-runs/{name}/{dagRunId}'
          ? ({
              data: { dagRunDetails: { name: 'etl', dagRunId: 'r1' } },
              mutate: vi.fn(),
            } as never)
          : ({
              data: undefined,
              error: { code: 'not_found', message: 'DAG is not found' },
              mutate: vi.fn(),
            } as never)
      );

      renderPage('/dag-runs/etl/r1');

      expect(
        await screen.findByTestId('workflow-workspace')
      ).toBeInTheDocument();
      expect(lastWorkspaceProps()?.standaloneRun).toMatchObject({
        dagRunId: 'r1',
      });
      expect(screen.getByTestId('location')).toHaveTextContent(
        '/dags/etl?remoteNode=local&run=r1'
      );
    });

    it('reports a failed load with the server message and a retry', () => {
      const mutate = vi.fn();
      useQueryMock.mockImplementation(
        () =>
          ({
            data: undefined,
            error: { code: 'internal_error', message: 'disk is full' },
            mutate,
          }) as never
      );

      renderPage('/dags/release-notes');

      expect(screen.getByRole('alert')).toHaveTextContent(
        "Couldn't load this workflow"
      );
      expect(screen.getByText('disk is full')).toBeVisible();
      fireEvent.click(screen.getByRole('button', { name: 'Try again' }));
      expect(mutate).toHaveBeenCalled();
      expect(workspaceMock).not.toHaveBeenCalled();
    });

    it('shows a loading state while the workflow loads', () => {
      useQueryMock.mockImplementation(
        () => ({ data: undefined, mutate: vi.fn() }) as never
      );

      renderPage('/dags/release-notes');

      expect(screen.getByRole('status', { name: 'Loading...' })).toBeVisible();
      expect(workspaceMock).not.toHaveBeenCalled();
    });

    it('explains a workflow outside the selected workspace', () => {
      renderPage('/dags/release-notes?workspace=other&remoteNode=edge');

      expect(
        screen.getByText('This workflow is not in the selected workspace.')
      ).toBeVisible();
      // Both ways out keep the remote node; only one of them leaves the scope.
      const back = screen.getByRole('link', { name: 'Back to Workflows' });
      expect(back.getAttribute('href')).toContain('/dags?');
      expect(back.getAttribute('href')).toContain('remoteNode=edge');
      const all = screen.getByRole('link', { name: 'Show in all workspaces' });
      expect(all.getAttribute('href')).toContain('/dags/release-notes?');
      expect(all.getAttribute('href')).toContain('remoteNode=edge');
      expect(all.getAttribute('href')).not.toContain('workspace=');
      expect(workspaceMock).not.toHaveBeenCalled();
      expect(claimFullBleed).not.toHaveBeenCalled();
      expect(claimHideBreadcrumb).not.toHaveBeenCalled();
    });

    it('offers the workspace of a workflow outside the selected one', () => {
      useQueryMock.mockImplementation(
        (path) =>
          ({
            data:
              path === '/dags/{fileName}'
                ? {
                    ...dagData,
                    dag: { ...dagData.dag, labels: ['workspace=team-b'] },
                  }
                : undefined,
            mutate: vi.fn(),
          }) as never
      );

      renderPage('/dags/release-notes?remoteNode=local', {
        ...(appBarValue as object),
        workspaceSelection: {
          kind: WorkspaceKind.workspace,
          workspace: 'team-a',
        },
      } as never);

      expect(
        screen.getByText('This workflow is not in the selected workspace.')
      ).toBeVisible();
      const own = screen.getByRole('link', {
        name: 'Show in workspace team-b',
      });
      const href = new URL(own.getAttribute('href') ?? '', 'http://x');
      expect(href.pathname).toBe('/dags/release-notes');
      expect(Object.fromEntries(href.searchParams)).toEqual({
        remoteNode: 'local',
        workspace: 'team-b',
      });
    });

    // The links of notifications and incidents name a run and no workspace;
    // the run opens whatever workspace the app bar selects.
    it('opens a run link of a workflow outside the selected workspace', () => {
      useQueryMock.mockImplementation(
        (path) =>
          ({
            data:
              path === '/dags/{fileName}'
                ? {
                    ...dagData,
                    dag: { ...dagData.dag, labels: ['workspace=team-b'] },
                  }
                : undefined,
            mutate: vi.fn(),
          }) as never
      );

      renderPage('/dags/release-notes?remoteNode=local&run=r1', {
        ...(appBarValue as object),
        workspaceSelection: {
          kind: WorkspaceKind.workspace,
          workspace: 'team-a',
        },
      } as never);

      expect(
        screen.queryByText('This workflow is not in the selected workspace.')
      ).not.toBeInTheDocument();
      expect(workspaceMock).toHaveBeenCalled();
    });

    // ?workspace names the workspace over the selection of the app bar. The
    // way out of it selects all workspaces, or the selection of the app bar
    // hides the workflow again.
    it('selects all workspaces from Show in all workspaces', () => {
      const selectWorkspace = vi.fn();
      renderPage('/dags/release-notes?workspace=other', {
        ...(appBarValue as object),
        workspaceSelection: {
          kind: WorkspaceKind.workspace,
          workspace: 'other',
        },
        selectWorkspace,
      } as never);

      fireEvent.click(
        screen.getByRole('link', { name: 'Show in all workspaces' })
      );

      expect(selectWorkspace).toHaveBeenCalledWith({
        kind: WorkspaceKind.all,
      });
    });

    it('scopes the workspace to the remote node of the URL', () => {
      renderPage('/dags/release-notes?remoteNode=edge');

      expect(screen.getByTestId('workflow-workspace')).toHaveTextContent(
        'edge'
      );
      expect(vi.mocked(useQuery)).toHaveBeenCalledWith(
        '/dags/{fileName}',
        {
          params: {
            query: { remoteNode: 'edge' },
            path: { fileName: 'release-notes' },
          },
        },
        expect.anything()
      );
    });

    // parity:actions-retry
    it('hands a history index to the workspace and keeps the URL', () => {
      renderPage('/dags/release-notes/history?idx=1');

      expect(lastWorkspaceProps()).toMatchObject({
        tab: 'executions',
        legacyHistoryIdx: 1,
      });
      expect(screen.getByTestId('location')).toHaveTextContent(
        /^\/dags\/release-notes\/history\?idx=1$/
      );
    });

    it('opens the run of a history link on the workflow page', async () => {
      renderPage('/dags/release-notes/history?dagRunId=run-7');

      await waitFor(() => {
        expect(screen.getByTestId('location')).toHaveTextContent(
          /^\/dags\/release-notes\?run=run-7&dock=history$/
        );
      });
      expect(lastWorkspaceProps()?.tab).toBeUndefined();
      expect(
        workspaceMock.mock.calls.every(([props]) => props.tab !== 'history')
      ).toBe(true);
    });

    // The Executions route is the workflow page: it redirects with every key.
    it('redirects an executions link to the workflow page', async () => {
      renderPage('/dags/release-notes/executions?run=run-7&step=merge');

      await waitFor(() => {
        expect(screen.getByTestId('location')).toHaveTextContent(
          /^\/dags\/release-notes\?run=run-7&step=merge$/
        );
      });
      expect(lastWorkspaceProps()?.tab).toBeUndefined();
    });

    it('hands an executions index to the workspace and keeps the URL', () => {
      renderPage('/dags/release-notes/executions?idx=1');

      expect(lastWorkspaceProps()).toMatchObject({
        tab: 'executions',
        legacyHistoryIdx: 1,
      });
    });

    // A sub-run link keeps its sub-run, which the workspace opens, when the
    // file of the root is gone.
    it('shows the sub-run of a run whose workflow file is gone', async () => {
      const root = { name: 'root', dagRunId: 'r1' };
      useQueryMock.mockImplementation((path) =>
        path === '/dag-runs/{name}/{dagRunId}'
          ? ({ data: { dagRunDetails: root }, mutate: vi.fn() } as never)
          : ({
              data: undefined,
              error: { code: 'not_found', message: 'DAG is not found' },
              mutate: vi.fn(),
            } as never)
      );

      renderPage('/dags/root?run=r1&subRun=c1');

      expect(
        await screen.findByTestId('workflow-workspace')
      ).toBeInTheDocument();
      expect(lastWorkspaceProps()?.standaloneRun).toBe(root);
      expect(screen.getByTestId('location')).toHaveTextContent('subRun=c1');
    });

    // The file now holds the DAG under another name: the workspace of the
    // file cannot read the run of the old name, which shows without it.
    it('shows a run of an older name of the DAG of the file on its own', async () => {
      const old = { name: 'etl', dagRunId: 'r1', sourceFileName: 'etl' };
      useQueryMock.mockImplementation(
        (path) =>
          ({
            data:
              path === '/dags/{fileName}'
                ? { ...dagData, dag: { ...dagData.dag, name: 'nightly' } }
                : path === '/dag-runs/{name}/{dagRunId}'
                  ? { dagRunDetails: old }
                  : undefined,
            mutate: vi.fn(),
          }) as never
      );

      renderPage('/dags/etl?run=r1');

      expect(
        await screen.findByTestId('workflow-workspace')
      ).toBeInTheDocument();
      // Never the workspace of the file, which holds another DAG.
      expect(
        workspaceMock.mock.calls.every(([props]) => props.standaloneRun === old)
      ).toBe(true);
      expect(lastWorkspaceProps()?.dagData.dag?.name).toBe('etl');
    });

    // `dagu start --name` stores the run under a name that no file has: the
    // run link reaches the file of the run, whose workspace reads the runs of
    // the DAG name of the file only, so the run shows on its own.
    it('shows a run started under another name of its workflow on its own', async () => {
      const named = {
        name: 'nightly-eu',
        dagRunId: 'r1',
        sourceFileName: 'nightly',
      };
      useQueryMock.mockImplementation(((
        path: string,
        init: { params: { path: Record<string, string> } } | null
      ) => {
        const name = init?.params.path.fileName ?? init?.params.path.name;
        if (path === '/dags/{fileName}') {
          return name === 'nightly'
            ? { data: { ...dagData, dag: { ...dagData.dag, name: 'nightly' } } }
            : { error: { code: 'not_found', message: 'DAG is not found' } };
        }
        if (path === '/dag-runs/{name}/{dagRunId}' && name === 'nightly-eu') {
          return { data: { dagRunDetails: named } };
        }
        return { data: undefined };
      }) as never);

      renderPage('/dags/nightly-eu?run=r1');

      expect(
        await screen.findByTestId('workflow-workspace')
      ).toBeInTheDocument();
      expect(screen.getByTestId('location')).toHaveTextContent(
        /^\/dags\/nightly\?run=r1&dagRunName=nightly-eu$/
      );
      expect(lastWorkspaceProps()).toMatchObject({
        standaloneRun: named,
        dagData: { dag: { name: 'nightly-eu' } },
      });
      expect(setTitle).toHaveBeenLastCalledWith('nightly-eu');
      expect(
        workspaceMock.mock.calls.every(
          ([props]) => props.standaloneRun === named
        )
      ).toBe(true);
    });

    // An edited retry stores its own definition and names no file: ?dagRunName
    // is all that tells its run from a run of the file.
    it('shows a run without a file on its own when the link names it', async () => {
      const edited = { name: 'nightly-eu', dagRunId: 'r2' };
      useQueryMock.mockImplementation(((
        path: string,
        init: { params: { path: Record<string, string> } } | null
      ) => {
        const name = init?.params.path.fileName ?? init?.params.path.name;
        if (path === '/dags/{fileName}') {
          return name === 'nightly'
            ? { data: { ...dagData, dag: { ...dagData.dag, name: 'nightly' } } }
            : { error: { code: 'not_found', message: 'DAG is not found' } };
        }
        if (path === '/dag-runs/{name}/{dagRunId}' && name === 'nightly-eu') {
          return { data: { dagRunDetails: edited } };
        }
        return { data: undefined };
      }) as never);

      renderPage('/dags/nightly?run=r2&dagRunName=nightly-eu');

      await waitFor(() =>
        expect(workspaceMock.mock.lastCall?.[0].standaloneRun).toBe(edited)
      );
    });

    // A DAG name may end like a file name: the run link keeps it whole.
    it('opens a run link of a DAG named with a YAML suffix on its file', async () => {
      useQueryMock.mockImplementation(((
        path: string,
        init: { params: { path: Record<string, string> } } | null
      ) => {
        const name = init?.params.path.fileName ?? init?.params.path.name;
        if (path === '/dags/{fileName}') {
          return name === 'reports'
            ? {
                data: {
                  ...dagData,
                  dag: { ...dagData.dag, name: 'report.yaml' },
                },
              }
            : { error: { code: 'not_found', message: 'DAG is not found' } };
        }
        if (path === '/dag-runs/{name}/{dagRunId}' && name === 'report.yaml') {
          return {
            data: {
              dagRunDetails: {
                name: 'report.yaml',
                dagRunId: 'r1',
                sourceFileName: 'reports',
              },
            },
          };
        }
        return { data: undefined };
      }) as never);

      renderPage('/dags/report.yaml?run=r1');

      expect(
        await screen.findByTestId('workflow-workspace')
      ).toBeInTheDocument();
      expect(screen.getByTestId('location')).toHaveTextContent(
        /^\/dags\/reports\?run=r1&dagRunName=report\.yaml$/
      );
    });

    // The old run page read the run alone: a run link still reaches the run
    // when its workflow fails to load for another reason than a missing file.
    it('shows the run of a link whose workflow cannot be read', async () => {
      const readable = { name: 'etl', dagRunId: 'r1', sourceFileName: 'etl' };
      useQueryMock.mockImplementation((path) =>
        path === '/dag-runs/{name}/{dagRunId}'
          ? ({ data: { dagRunDetails: readable }, mutate: vi.fn() } as never)
          : ({
              data: undefined,
              error: { code: 'internal_error', message: 'permission denied' },
              mutate: vi.fn(),
            } as never)
      );

      renderPage('/dags/etl?run=r1');

      expect(
        await screen.findByTestId('workflow-workspace')
      ).toBeInTheDocument();
      expect(lastWorkspaceProps()?.standaloneRun).toBe(readable);
    });

    // An old run page bookmark names its tab in ?tab, which the redirect
    // turns into ?dock.
    it('opens the tab of an old run page link on a run shown on its own', async () => {
      useQueryMock.mockImplementation((path) =>
        path === '/dag-runs/{name}/{dagRunId}'
          ? ({
              data: { dagRunDetails: { name: 'etl', dagRunId: 'r1' } },
              mutate: vi.fn(),
            } as never)
          : ({
              data: undefined,
              error: { code: 'not_found', message: 'DAG is not found' },
              mutate: vi.fn(),
            } as never)
      );

      renderPage('/dag-runs/etl/r1?tab=artifacts');

      expect(
        await screen.findByTestId('workflow-workspace')
      ).toBeInTheDocument();
      expect(screen.getByTestId('location')).toHaveTextContent(
        'dock=artifacts'
      );
    });

    // An Actions link with a step keeps both for the workspace, which opens
    // the action that waits.
    it('opens the action that waits for an Actions link with a step', async () => {
      const gated = {
        name: 'etl',
        dagRunId: 'r1',
        status: Status.Waiting,
        nodes: [
          {
            step: { name: 'gate', approval: {} },
            status: NodeStatus.Waiting,
          },
        ],
      };
      useQueryMock.mockImplementation((path) =>
        path === '/dag-runs/{name}/{dagRunId}'
          ? ({ data: { dagRunDetails: gated }, mutate: vi.fn() } as never)
          : ({
              data: undefined,
              error: { code: 'not_found', message: 'DAG is not found' },
              mutate: vi.fn(),
            } as never)
      );

      renderPage('/dags/etl?run=r1&dock=actions&step=gate');

      expect(
        await screen.findByTestId('workflow-workspace')
      ).toBeInTheDocument();
      expect(lastWorkspaceProps()?.standaloneRun).toBe(gated);
      expect(screen.getByTestId('location')).toHaveTextContent(
        'dock=actions&step=gate'
      );
    });

    // The run of the link is read again with the workflow: a lookup that
    // failed with it would otherwise never be tried again.
    it('reads the run of a link again when the workflow is retried', async () => {
      const mutateDag = vi.fn();
      const mutateRun = vi.fn();
      useQueryMock.mockImplementation(
        (path) =>
          ({
            data: undefined,
            error: { code: 'internal_error', message: 'disk is full' },
            mutate:
              path === '/dag-runs/{name}/{dagRunId}' ? mutateRun : mutateDag,
          }) as never
      );

      renderPage('/dags/etl?run=r1');
      fireEvent.click(screen.getByRole('button', { name: 'Try again' }));

      expect(mutateDag).toHaveBeenCalled();
      expect(mutateRun).toHaveBeenCalled();
    });

    // A link can name a step of the run, as the log page does.
    it('opens the step of the link on a run shown on its own', async () => {
      useQueryMock.mockImplementation((path) =>
        path === '/dag-runs/{name}/{dagRunId}'
          ? ({
              data: { dagRunDetails: { name: 'etl', dagRunId: 'r1' } },
              mutate: vi.fn(),
            } as never)
          : ({
              data: undefined,
              error: { code: 'not_found', message: 'DAG is not found' },
              mutate: vi.fn(),
            } as never)
      );

      renderPage('/dags/etl?run=r1&step=load');

      expect(
        await screen.findByTestId('workflow-workspace')
      ).toBeInTheDocument();
      expect(screen.getByTestId('location')).toHaveTextContent('step=load');
    });

    // A run that the workspace selects is a run of its workflow: the lookup
    // of the run file must not remount the workspace, which resets the editor.
    it('keeps the workspace while a selected run is looked up', async () => {
      useQueryMock.mockImplementation(((
        path: string,
        init: { params: { path: { dagRunId: string } } } | null
      ) =>
        path === '/dags/{fileName}'
          ? { data: { ...dagData, dag: { ...dagData.dag, name: 'etl' } } }
          : init?.params.path.dagRunId === 'r1'
            ? {
                data: undefined,
                error: { code: 'not_found', message: 'not found' },
              }
            : { data: undefined }) as never);

      renderPage('/dags/etl_file?run=r1');
      const workspace = await screen.findByTestId('workflow-workspace');

      act(() => workspaceNav.to('/dags/etl_file?run=r2'));

      expect(screen.getByTestId('location')).toHaveTextContent('run=r2');
      expect(screen.getByTestId('workflow-workspace')).toBe(workspace);
    });
  });

  // A run is selected with ?run on the workflow page; older links that name
  // a run with ?dagRunId land there instead.
  // parity:test-e2e-run-page-links
  // parity:run-page-route
  // parity:shell-run-redirect
  // parity:overview-legacy-run-redirect
  it('sends a run named on the workflow page to the run of its root', async () => {
    renderPage(
      '/dags/release-notes?dagRunId=run-7&subDAGRunId=child-2&dagRunName=release-notes&step=deploy'
    );

    // The step is of the sub-run, which opens on top of the root run.
    await waitFor(() => {
      expect(screen.getByTestId('location')).toHaveTextContent(
        /^\/dags\/release-notes\?remoteNode=local&run=run-7&subRun=child-2&step=deploy$/
      );
    });
    // The redirect target is this page: the body mounts once it is there.
    await waitFor(() => {
      expect(vi.mocked(WorkflowWorkspace)).toHaveBeenCalled();
    });
  });

  // parity:shell-docs-redirect
  // parity:page-legacy-docs-redirect
  it('redirects the legacy docs tab without a body first', async () => {
    renderPage('/dags/release-notes/docs?remoteNode=edge');

    await waitFor(() => {
      expect(screen.getByTestId('location')).toHaveTextContent(
        /^\/dags\/release-notes\?remoteNode=edge&panel=workflow&wtab=wiki$/
      );
    });
    expect(
      vi
        .mocked(WorkflowWorkspace)
        .mock.calls.every(([props]) => props.tab !== 'docs')
    ).toBe(true);
  });

  // The log tabs are full-page logs, not the workspace.
  describe('workspace pop-out logs', () => {
    const popoutMock = vi.mocked(LogPopoutPage);
    const pinnedRun = { name: 'release-notes', dagRunId: 'run-7' };
    const subRun = { name: 'child', dagRunId: 'sub-3', rootDAGRunId: 'run-7' };

    function lastPopoutProps() {
      return popoutMock.mock.lastCall?.[0];
    }

    function mockRuns() {
      useQueryMock.mockImplementation(
        (path) =>
          ({
            data:
              path === '/dags/{fileName}'
                ? {
                    ...dagData,
                    dag: { ...dagData.dag, labels: ['workspace=w'] },
                  }
                : path === '/dag-runs/{name}/{dagRunId}'
                  ? { dagRunDetails: pinnedRun }
                  : path ===
                      '/dag-runs/{name}/{dagRunId}/sub-dag-runs/{subDAGRunId}'
                    ? { dagRunDetails: subRun }
                    : undefined,
            mutate: vi.fn(),
          }) as never
      );
    }

    beforeEach(() => {
      localStorage.clear();
      mockRuns();
    });

    it.each(['log', 'dagRun-log'])(
      'renders the pop-out on /%s and keeps the URL',
      (tab) => {
        const url = `/dags/release-notes/${tab}?dagRunId=run-7&step=build&remoteNode=edge&workspace=w`;
        renderPage(url);

        expect(screen.getByTestId('log-popout')).toHaveTextContent('edge');
        expect(vi.mocked(WorkflowWorkspace)).not.toHaveBeenCalled();
        expect(lastPopoutProps()).toMatchObject({
          fileName: 'release-notes',
          tab,
          dagRun: pinnedRun,
          runLoading: false,
        });
        expect(screen.getByTestId('location')).toHaveTextContent(url);
        expect(vi.mocked(useQuery)).toHaveBeenCalledWith(
          '/dag-runs/{name}/{dagRunId}',
          {
            params: {
              path: { name: 'release-notes', dagRunId: 'run-7' },
              query: { remoteNode: 'edge' },
            },
          },
          expect.anything()
        );
      }
    );

    it('passes the sub-run of the URL', () => {
      renderPage(
        '/dags/release-notes/log?dagRunId=run-7&dagRunName=root-flow&subDAGRunId=sub-3&step=compile'
      );

      expect(lastPopoutProps()?.dagRun).toEqual(subRun);
      expect(vi.mocked(useQuery)).toHaveBeenCalledWith(
        '/dag-runs/{name}/{dagRunId}/sub-dag-runs/{subDAGRunId}',
        {
          params: {
            path: {
              name: 'root-flow',
              dagRunId: 'run-7',
              subDAGRunId: 'sub-3',
            },
            query: { remoteNode: 'local' },
          },
        },
        expect.anything()
      );
    });

    it('passes the latest run without a dagRunId', () => {
      renderPage('/dags/release-notes/log?step=build');

      expect(lastPopoutProps()).toMatchObject({
        dagRun: dagData.latestDAGRun,
        runLoading: false,
      });
    });

    it('waits for the named run while it loads', () => {
      useQueryMock.mockImplementation(
        (path) =>
          ({
            data: path === '/dags/{fileName}' ? dagData : undefined,
            mutate: vi.fn(),
          }) as never
      );

      renderPage('/dags/release-notes/log?dagRunId=run-7&step=b');

      expect(lastPopoutProps()).toMatchObject({
        dagRun: undefined,
        runLoading: true,
      });
    });

    it('falls back to the latest run when the named run fails to load', () => {
      useQueryMock.mockImplementation(
        (path) =>
          ({
            data: path === '/dags/{fileName}' ? dagData : undefined,
            error:
              path === '/dag-runs/{name}/{dagRunId}'
                ? { code: 'not_found', message: 'gone' }
                : undefined,
            mutate: vi.fn(),
          }) as never
      );

      renderPage('/dags/release-notes/log?dagRunId=gone&step=b');

      expect(lastPopoutProps()).toMatchObject({
        dagRun: undefined,
        runLoading: false,
      });
    });

    it('does not read a run for the workspace body', () => {
      renderPage('/dags/release-notes?step=build');

      expect(screen.getByTestId('workflow-workspace')).toBeVisible();
      const { calls } = (
        useQuery as unknown as { mock: { calls: [string, unknown][] } }
      ).mock;
      const runReads = calls.filter(
        ([path]) => path === '/dag-runs/{name}/{dagRunId}'
      );
      expect(runReads.length).toBeGreaterThan(0);
      expect(runReads.every(([, init]) => init === null)).toBe(true);
    });
  });
});
