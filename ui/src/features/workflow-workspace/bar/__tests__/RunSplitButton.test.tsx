// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

import {
  act,
  fireEvent,
  render,
  screen,
  waitFor,
  within,
} from '@testing-library/react';
import userEvent from '@/test/userEvent';
import { useEffect, type ReactNode } from 'react';
import { MemoryRouter, Route, Routes, useLocation } from 'react-router-dom';
import { beforeEach, describe, expect, it, vi } from 'vitest';
import {
  RestartPolicy,
  ServiceDAGRestartHold,
  ServiceDAGState,
  Status,
  StatusLabel,
} from '@/api/v1/schema';
import {
  UnsavedChangesProvider,
  useUnsavedChanges,
} from '@/contexts/UnsavedChangesContext';
import {
  WorkspaceEditorProvider,
  useWorkspaceEditorBinding,
} from '../../canvas/WorkspaceEditorContext';
import type {
  ApiDAGDetails,
  WorkspaceEditorHandle,
  WorkspaceEditorState,
} from '../../contracts';
import { barControlAvailable } from '../../commands/WorkflowCommands';
import { WorkspaceDataContext } from '../../data/context';
import type {
  ApiDAGRunDetails,
  DAGPageData,
  WorkspaceRunValue,
} from '../../data/types';
import { RunActionsCluster } from '../RunActionsCluster';
import { RunStartProvider } from '../RunStartContext';
import { RunSplitButton } from '../RunSplitButton';
import type { StartRequest } from '@/features/dags/components/dag-execution/startRequest';

const h = vi.hoisted(() => ({
  runDags: true,
  canExecute: true,
  client: { GET: vi.fn(), POST: vi.fn() },
  showToast: vi.fn(),
  showError: vi.fn(),
  pushRunProgress: vi.fn(),
  serviceDags: [] as {
    fileName: string;
    state: ServiceDAGState;
    restartHold?: ServiceDAGRestartHold;
    readError?: string;
  }[],
  serviceRead: vi.fn(),
}));

vi.mock('@/contexts/ConfigContext', () => ({
  useConfig: () => ({ permissions: { runDags: h.runDags } }),
}));
vi.mock('@/contexts/AuthContext', () => ({
  useCanExecute: () => h.canExecute,
  useCanManageProfiles: () => false,
}));
// One role gives both gates; they are set apart here to cover each branch
// of the button.
vi.mock('../../data/useWorkspacePermissions', () => ({
  useWorkspacePermissions: () => ({
    canWrite: true,
    canRunDags: h.runDags,
    canExecute: h.canExecute,
    isAdmin: false,
    canManageProfiles: false,
    canManageWebhooks: false,
    canManageNotifications: false,
  }),
}));
vi.mock('@/hooks/api', () => ({
  useClient: () => h.client,
  useQuery: () => ({ data: undefined, isLoading: false }),
}));
// The read of the Workflows list: one request for the list and the bar. It
// reads nothing while it is not enabled, as the hook does.
vi.mock('@/features/service-dags/hooks/useServiceDAGs', () => ({
  useServiceDAGs: (options: { enabled: boolean }) => {
    h.serviceRead(options);
    return {
      serviceDAGs: options.enabled ? h.serviceDags : [],
      error: null,
    };
  },
}));
vi.mock('@/components/ui/simple-toast', () => ({
  useSimpleToast: () => ({ showToast: h.showToast }),
}));
vi.mock('@/components/ui/error-modal', () => ({
  useErrorModal: () => ({ showError: h.showError }),
}));
vi.mock('@/features/dags/components/dag-execution/RunProgressStack', () => ({
  pushRunProgress: h.pushRunProgress,
}));
// The dialog itself is covered by RunStartContext.test.
vi.mock('@/features/dags/components/dag-execution/StartDAGModal', () => ({
  default: (p: {
    visible: boolean;
    onSubmit(request: StartRequest): Promise<void>;
  }) =>
    p.visible ? (
      <div data-testid="start-modal">
        <button
          type="button"
          onClick={() => void p.onSubmit({ params: '', immediate: true })}
        >
          Submit start
        </button>
        <button
          type="button"
          onClick={() => void p.onSubmit({ params: '', immediate: false })}
        >
          Submit enqueue
        </button>
      </div>
    ) : null,
}));

vi.mock('@/features/backfills/components/StartBackfillDialog', () => ({
  StartBackfillDialog: (p: { pickRange?: boolean }) => (
    <div data-testid="backfill-dialog" data-pick-range={String(p.pickRange)} />
  ),
}));

const FILE = 'etl.yaml';
const dag = { name: 'etl' } as ApiDAGDetails;

function runDetails(
  dagRunId: string,
  status: Status = Status.Success,
  extra: Partial<ApiDAGRunDetails> = {}
): ApiDAGRunDetails {
  return {
    name: 'etl',
    dagRunId,
    status,
    statusLabel: StatusLabel.succeeded,
    autoRetryCount: 0,
    startedAt: '',
    finishedAt: '',
    nodes: [],
    ...extra,
  } as unknown as ApiDAGRunDetails;
}

interface Setup {
  pinned?: string | null;
  details?: ApiDAGRunDetails | null;
  latest?: ApiDAGRunDetails;
  dirtyFlag?: boolean;
  /** An editor offers its save to the unsaved context. */
  canSave?: boolean;
  editor?: { dirty: boolean; buffer: string } | null;
  cluster?: boolean;
  url?: string;
  /** The DAG has a start schedule. */
  scheduled?: boolean;
  /** The definition of the workflow; a plain one by default. */
  dag?: ApiDAGDetails;
}

function EditorBinder({ dirty, buffer }: { dirty: boolean; buffer: string }) {
  const { editorHandleRef, onEditorStateChange } = useWorkspaceEditorBinding();
  useEffect(() => {
    editorHandleRef({
      getBuffer: () => buffer,
      isDirty: () => dirty,
    } as unknown as WorkspaceEditorHandle);
    onEditorStateChange({
      dirty,
      editable: true,
      loaded: true,
    } as WorkspaceEditorState);
  }, [buffer, dirty, editorHandleRef, onEditorStateChange]);
  return null;
}

function DirtyFlag({ on }: { on: boolean }) {
  const { setHasUnsavedChanges } = useUnsavedChanges();
  useEffect(() => setHasUnsavedChanges(on), [on, setHasUnsavedChanges]);
  return null;
}

/** Offers a save to the unsaved context, as an editor of a writer does. */
function Saver() {
  const { registerSave } = useUnsavedChanges();
  useEffect(() => registerSave(async () => true), [registerSave]);
  return null;
}

function Where() {
  const location = useLocation();
  return (
    <output data-testid="location">
      {location.pathname + location.search}
    </output>
  );
}

function setup({
  pinned = null,
  details,
  latest = runDetails('run-3'),
  dirtyFlag = false,
  canSave = false,
  editor = null,
  cluster = false,
  url = `/dags/${FILE}`,
  scheduled = false,
  dag: dagDef = dag,
}: Setup = {}) {
  const shown = scheduled
    ? ({ ...dagDef, schedule: [{ expression: '0 2 * * *' }] } as ApiDAGDetails)
    : dagDef;
  const selected = details === undefined ? latest : details;
  const run = {
    selection: pinned ? { runId: pinned } : 'latest',
    ref: selected ? { name: selected.name, runId: selected.dagRunId } : null,
    details: selected,
    hasRun: Boolean(selected),
    isLatest: !pinned,
    isActive: selected?.status === Status.Running,
    notFound: false,
    latestRef: null,
    overlay: {},
    nodeByStep: new Map(),
    handlers: [],
    waiting: {
      approvals: 0,
      humanTasks: 0,
      agent: 0,
      firstWaitingStep: null,
    },
    failedStep: null,
    select: vi.fn(),
    applyNodeStatus: vi.fn(),
    refresh: vi.fn(async () => undefined),
  } as unknown as WorkspaceRunValue;
  const refresh = vi.fn(async () => undefined);
  const dagData = {
    dag: shown,
    latestDAGRun: latest,
    localDags: [],
    suspended: false,
    pinned: false,
  } as unknown as DAGPageData;

  function Tree({ children }: { children: ReactNode }) {
    return (
      <UnsavedChangesProvider>
        <WorkspaceDataContext.Provider
          value={{
            fileName: FILE,
            dagData,
            workspaceName: null,
            remoteNode: 'local',
            run,
            refresh,
            registerHistory: () => () => {},
          }}
        >
          <WorkspaceEditorProvider>
            <RunStartProvider>
              <DirtyFlag on={dirtyFlag} />
              {canSave && <Saver />}
              {editor && <EditorBinder {...editor} />}
              {children}
            </RunStartProvider>
          </WorkspaceEditorProvider>
        </WorkspaceDataContext.Provider>
      </UnsavedChangesProvider>
    );
  }

  const page = (
    <Tree>
      {cluster && (
        <RunActionsCluster fileName={FILE} dag={shown} workspaceName={null} />
      )}
      <RunSplitButton fileName={FILE} dag={shown} workspaceName={null} />
    </Tree>
  );
  const view = render(
    <MemoryRouter initialEntries={[url]}>
      <Where />
      <Routes>
        <Route path="/dags/:fileName" element={page} />
        <Route path="/dags/:fileName/:tab" element={page} />
      </Routes>
    </MemoryRouter>
  );
  return { ...view, run, refresh };
}

async function openMenu() {
  await userEvent.click(
    screen.getByRole('button', { name: 'More run options' })
  );
  return screen.findByRole('menu');
}

beforeEach(() => {
  vi.clearAllMocks();
  h.runDags = true;
  h.canExecute = true;
  h.serviceDags = [];
  h.client.GET.mockResolvedValue({ data: { dag: { name: 'etl' } } });
  h.client.POST.mockResolvedValue({
    data: { dagRunId: 'new-run' },
    response: { status: 200 },
  });
});

describe('RunSplitButton', () => {
  // parity:actions-start
  // parity:actions-split-copies
  // parity:test-start-modal
  it("opens the Start dialog from 'Run…', the start-only DAGActions", async () => {
    setup({ latest: runDetails('run-3', Status.Failed) });

    // The only DAGActions copy is start only: no Stop, Retry or Reject. The
    // second button is the caret of the draft menu, an icon without text.
    const split = screen.getByTestId('ww-run-split');
    expect(
      within(split)
        .getAllByRole('button')
        .map((b) => b.textContent)
    ).toEqual(['Start', '']);
    expect(screen.queryByRole('button', { name: 'Retry' })).toBeNull();
    expect(screen.queryByRole('button', { name: 'Stop' })).toBeNull();

    fireEvent.click(screen.getByRole('button', { name: 'Start' }));
    expect(await screen.findByTestId('start-modal')).toBeInTheDocument();
    expect(screen.queryByText('Unsaved Changes')).toBeNull();
  });

  // The bar has no room for a word: Start is an icon, named for the reader.
  // Like Retry, Start says its name on a wide bar (container query) and is
  // an icon below.
  it('shows Start with its name, as text on a wide bar only', () => {
    setup({ latest: runDetails('run-3', Status.Failed) });

    const start = screen.getByRole('button', { name: 'Start' });
    expect(start).toHaveAttribute('aria-label', 'Start');
    expect(start.querySelector('svg')).not.toBeNull();
    expect(within(start).getByText('Start').closest('.sr-only')).toHaveClass(
      '@7xl:not-sr-only'
    );
  });

  // The palette commands Run…, Stop and Retry click the bar controls that
  // carry data-ww-action.
  it('marks Start, Stop and Retry for the command palette', async () => {
    const running = runDetails('run-3', Status.Running);
    const first = setup({ latest: running, cluster: true });
    const start = document.querySelector<HTMLElement>(
      '[data-ww-action="start"]'
    );
    expect(start).toHaveTextContent('Start');
    expect(barControlAvailable('start')).toBe(true);
    expect(barControlAvailable('stop')).toBe(true);
    expect(
      document.querySelector('[data-ww-action="stop"]')
    ).toHaveAccessibleName('Stop');
    expect(barControlAvailable('retry')).toBe(false);
    // The palette clicks the control as a script does.
    act(() => start!.click());
    expect(await screen.findByTestId('start-modal')).toBeInTheDocument();
    first.unmount();

    setup({ latest: runDetails('run-3', Status.Failed), cluster: true });
    expect(barControlAvailable('stop')).toBe(false);
    expect(barControlAvailable('retry')).toBe(true);
    expect(
      document.querySelector('[data-ww-action="retry"]')
    ).toHaveAccessibleName('Retry');
  });

  // parity:shell-unsaved-guard
  // parity:spec-unsaved-context
  it('asks before the Start dialog while the definition is unsaved', async () => {
    setup({ dirtyFlag: true });

    fireEvent.click(screen.getByRole('button', { name: 'Start' }));
    const guard = screen.getByRole('dialog');
    expect(
      within(guard).getByRole('heading', { name: 'Unsaved Changes' })
    ).toBeInTheDocument();
    expect(screen.queryByTestId('start-modal')).toBeNull();

    fireEvent.click(within(guard).getByRole('button', { name: 'Run anyway' }));
    expect(await screen.findByTestId('start-modal')).toBeInTheDocument();
  });

  // parity:run-progress-stack
  // parity:test-run-progress
  // parity:api-start-enqueue
  // parity:common-toasts-errors
  // parity:run-dag-button
  // parity:crit-canvas-run-vs-header-start
  it.each([
    ['start', '/dags/{fileName}/start', 'DAG run started'],
    ['enqueue', '/dags/{fileName}/enqueue', 'DAG run enqueued'],
  ])(
    'submits a %s from the dialog and shows its progress',
    async (action, path, toast) => {
      const { refresh } = setup();

      fireEvent.click(screen.getByRole('button', { name: 'Start' }));
      fireEvent.click(
        await screen.findByRole('button', { name: `Submit ${action}` })
      );

      await waitFor(() =>
        expect(h.pushRunProgress).toHaveBeenCalledWith({
          dagName: 'etl',
          fileName: 'etl.yaml',
          dagRunId: 'new-run',
          remoteNode: 'local',
          project: '',
        })
      );
      expect(h.client.POST).toHaveBeenCalledWith(path, {
        params: { path: { fileName: FILE }, query: { remoteNode: 'local' } },
        body: { params: '' },
      });
      expect(h.showToast).toHaveBeenCalledWith(toast);
      expect(refresh).toHaveBeenCalled();
    }
  );

  // 'Run now' did what Start does once its dialog is confirmed, so the menu
  // keeps only the choice that Start lacks: the unsaved draft. The caret keeps
  // its slot while there is no draft, so that Start does not move when the
  // draft becomes dirty; its menu says why the draft cannot run.
  // A backfill runs past slots, so only a scheduled DAG offers one, and the
  // panel lets the user pick the range.
  it('offers a backfill of a scheduled DAG', async () => {
    setup({ scheduled: true });

    const menu = await openMenu();
    await userEvent.click(
      within(menu).getByRole('menuitem', { name: /Backfill/ })
    );
    expect(await screen.findByTestId('backfill-dialog')).toHaveAttribute(
      'data-pick-range',
      'true'
    );
  });

  it('offers no backfill of a DAG without a schedule', async () => {
    setup({ editor: { dirty: false, buffer: 'steps: []\n' } });

    const menu = await openMenu();
    expect(
      within(menu).queryByRole('menuitem', { name: /Backfill/ })
    ).toBeNull();
  });

  it('says that a clean editor has no draft to run', async () => {
    setup({ editor: { dirty: false, buffer: 'steps: []\n' } });

    const menu = await openMenu();
    const item = within(menu).getByRole('menuitem', {
      name: /Run unsaved draft/,
    });
    expect(item).toHaveAttribute('aria-disabled', 'true');
    expect(item).toHaveTextContent('No unsaved changes');
    expect(
      within(menu).queryByRole('menuitem', { name: 'Run now' })
    ).toBeNull();
  });

  // Start is the first child and the caret the second, clean and dirty: the
  // right-aligned group never gains a button, so Start keeps its x position.
  it('has the same buttons, in the same order, clean and dirty', () => {
    const names = () =>
      within(screen.getByTestId('ww-run-split'))
        .getAllByRole('button')
        .map((b) => b.getAttribute('aria-label'));
    const clean = setup({ editor: { dirty: false, buffer: 'steps: []\n' } });
    const before = names();
    clean.unmount();

    setup({ editor: { dirty: true, buffer: 'steps: []\n' } });
    expect(names()).toEqual(before);
    expect(before).toEqual(['Start', 'More run options']);
    expect(
      screen.getByRole('button', { name: 'More run options' })
    ).toBeEnabled();
  });

  // parity:run-draft-button
  it('runs the editor buffer while the editor is dirty', async () => {
    setup({
      pinned: 'run-1',
      details: runDetails('run-1'),
      editor: { dirty: true, buffer: 'steps:\n  - echo draft\n' },
    });

    const menu = await openMenu();
    expect(
      within(menu)
        .getAllByRole('menuitem')
        .map((item) => item.textContent)
    ).toEqual(['Run unsaved draft']);

    await userEvent.click(
      within(menu).getByRole('menuitem', { name: 'Run unsaved draft' })
    );

    // The new run is selected, whatever run was selected.
    await waitFor(() =>
      expect(screen.getByTestId('location')).toHaveTextContent(
        `/dags/${FILE}?run=new-run`
      )
    );
    expect(h.client.POST).toHaveBeenCalledTimes(1);
    expect(h.client.POST).toHaveBeenCalledWith('/dag-runs', {
      params: { query: { remoteNode: 'local' } },
      body: {
        spec: 'steps:\n  - echo draft\n',
        name: 'etl',
        draftOf: FILE,
        labels: ['dagu.source=editor'],
      },
    });
  });

  // A run started from the bar stays on the step and its node view.
  it('keeps ?step and ?ndv when a draft run starts', async () => {
    setup({
      url: `/dags/${FILE}?run=old-run&step=merge&ndv=expanded`,
      pinned: 'old-run',
      details: runDetails('old-run'),
      editor: { dirty: true, buffer: 'steps:\n  - echo draft\n' },
    });

    const menu = await openMenu();
    await userEvent.click(
      within(menu).getByRole('menuitem', { name: 'Run unsaved draft' })
    );

    await waitFor(() =>
      expect(screen.getByTestId('location')).toHaveTextContent(
        `/dags/${FILE}?run=new-run&step=merge&ndv=expanded`
      )
    );
  });

  it('refreshes the workflow after a draft run', async () => {
    const { refresh } = setup({
      editor: { dirty: true, buffer: 'steps: []\n' },
    });

    const menu = await openMenu();
    await userEvent.click(
      within(menu).getByRole('menuitem', { name: 'Run unsaved draft' })
    );

    await waitFor(() => expect(refresh).toHaveBeenCalled());
  });

  it('offers no draft run without canExecute', () => {
    h.canExecute = false;
    setup({ editor: { dirty: true, buffer: 'steps: []\n' } });

    expect(
      screen.queryByRole('button', { name: 'More run options' })
    ).toBeNull();
  });

  it('keeps only the draft menu without runDags', async () => {
    h.runDags = false;
    setup({ editor: { dirty: true, buffer: 'steps: []\n' } });

    expect(screen.queryByRole('button', { name: 'Start' })).toBeNull();
    const menu = await openMenu();
    expect(
      within(menu).getByRole('menuitem', { name: 'Run unsaved draft' })
    ).not.toHaveAttribute('aria-disabled');
  });

  const menuItems = async () =>
    within(await openMenu())
      .getAllByRole('menuitem')
      .map((item) => item.textContent);

  it('offers to save and run to a user who can save and run', async () => {
    setup({
      canSave: true,
      dirtyFlag: true,
      editor: { dirty: true, buffer: 'steps: []\n' },
    });

    expect(await menuItems()).toEqual(['Save & Run', 'Run unsaved draft']);
  });

  it('offers no save and run while there is nothing to save', async () => {
    setup({ canSave: true });

    expect(await menuItems()).toEqual(['Run unsaved draftNo unsaved changes']);
  });

  it('offers no save and run without runDags', async () => {
    h.runDags = false;
    setup({
      canSave: true,
      dirtyFlag: true,
      editor: { dirty: true, buffer: 'steps: []\n' },
    });

    expect(await menuItems()).toEqual(['Run unsaved draft']);
  });

  it('offers only save and run without canExecute', async () => {
    h.canExecute = false;
    setup({
      canSave: true,
      dirtyFlag: true,
      editor: { dirty: true, buffer: 'steps: []\n' },
    });

    expect(await menuItems()).toEqual(['Save & Run']);
  });

  it('shows nothing without runDags and without a draft', () => {
    h.runDags = false;
    setup();

    expect(screen.queryByTestId('ww-run-split')).toBeNull();
  });

  it('is absent with neither runDags nor canExecute, like the cluster', () => {
    h.runDags = false;
    h.canExecute = false;
    setup({ cluster: true, latest: runDetails('run-3', Status.Running) });

    expect(screen.queryByTestId('ww-run-split')).toBeNull();
    expect(screen.queryByTestId('ww-run-actions')).toBeNull();
    expect(screen.queryAllByRole('button')).toHaveLength(0);
  });

  // parity:common-toasts-errors
  it('shows why the draft run could not start', async () => {
    h.client.POST.mockResolvedValue({
      error: { message: 'worker unavailable' },
      response: { status: 503 },
    });
    setup({ editor: { dirty: true, buffer: 'steps: []\n' } });

    const menu = await openMenu();
    await userEvent.click(
      within(menu).getByRole('menuitem', { name: 'Run unsaved draft' })
    );

    expect(await screen.findByRole('alert')).toHaveTextContent(
      'worker unavailable'
    );
    // No run started: the page stays on the editor.
    expect(screen.getByTestId('location')).toHaveTextContent(`/dags/${FILE}`);
    expect(screen.getByTestId('location')).not.toHaveTextContent('executions');
  });

  // The feedback of a start sits in the Start button: its size does not
  // change in idle, busy and error, and no text appears next to it.
  it('keeps the Start button size while a draft start is busy or failed', async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    try {
      let fail: (value: unknown) => void = () => undefined;
      h.client.POST.mockReturnValue(
        new Promise((resolve) => {
          fail = resolve;
        })
      );
      setup({ editor: { dirty: true, buffer: 'steps: []\n' } });
      const sizeClasses = () =>
        screen.getByRole('button', { name: 'Start' }).className;
      const idle = sizeClasses();
      const slot = screen.getByTestId('ww-run-split');
      expect(within(slot).queryByRole('status')).toBeNull();

      const user = userEvent.setup({ advanceTimers: vi.advanceTimersByTime });
      await user.click(
        screen.getByRole('button', { name: 'More run options' })
      );
      await user.click(
        await screen.findByRole('menuitem', { name: 'Run unsaved draft' })
      );

      // Busy: a spinner in the slot of the Play icon.
      const spinner = await within(slot).findByRole('status', {
        name: 'Starting run',
      });
      expect(spinner).toBeInTheDocument();
      expect(sizeClasses()).toBe(idle);
      expect(screen.getByTestId('ww-run-start-slot')).toContainElement(spinner);

      // Error: an alert icon in the same slot, the message as its tooltip.
      await act(async () => {
        fail({
          error: { message: 'worker unavailable' },
          response: { status: 503 },
        });
      });
      const alert = await within(slot).findByRole('alert');
      expect(alert).toHaveTextContent('worker unavailable');
      expect(screen.getByTestId('ww-run-start-slot')).toHaveAttribute(
        'title',
        'worker unavailable'
      );
      expect(within(slot).queryByRole('status')).toBeNull();
      expect(sizeClasses()).toBe(idle);
      // The message is not text of the bar: only the tooltip and a hidden label.
      expect(alert.querySelector('.sr-only')).not.toBeNull();

      // After 5 s the Play icon is back.
      act(() => {
        vi.advanceTimersByTime(5000);
      });
      await waitFor(() => expect(within(slot).queryByRole('alert')).toBeNull());
      expect(screen.getByTestId('ww-run-start-slot')).not.toHaveAttribute(
        'title'
      );
      expect(sizeClasses()).toBe(idle);
    } finally {
      vi.useRealTimers();
    }
  });

  // parity:dup-13
  // parity:common-run-state-helpers
  it('has one Stop with the cluster, and it stops the selected run', async () => {
    setup({
      cluster: true,
      pinned: 'run-1',
      details: runDetails('run-1', Status.Running, {
        statusLabel: StatusLabel.running,
      }),
      latest: runDetails('run-3', Status.Running, {
        statusLabel: StatusLabel.running,
      }),
    });

    const stops = screen.getAllByRole('button', { name: 'Stop' });
    expect(stops).toHaveLength(1);
    fireEvent.click(stops[0]!);
    const dialog = screen.getByRole('dialog');
    fireEvent.click(within(dialog).getByRole('button', { name: 'Stop' }));

    await waitFor(() =>
      expect(h.client.POST).toHaveBeenCalledWith(
        '/dag-runs/{name}/{dagRunId}/stop',
        {
          params: {
            query: { remoteNode: 'local' },
            path: { name: 'etl', dagRunId: 'run-1' },
          },
        }
      )
    );
  });

  // parity:retry-modal
  // parity:retry-modal-reschedule
  it('retries the selected run from the cluster, with Reschedule', async () => {
    setup({
      cluster: true,
      pinned: 'run-1',
      details: runDetails('run-1', Status.Failed, {
        statusLabel: StatusLabel.failed,
      }),
    });

    expect(screen.getAllByRole('button', { name: 'Retry' })).toHaveLength(1);
    fireEvent.click(screen.getByRole('button', { name: 'Retry' }));
    const dialog = screen.getByRole('dialog');
    expect(
      within(dialog).getByRole('heading', { name: 'Retry this run?' })
    ).toBeInTheDocument();
    expect(within(dialog).getByText('run-1')).toBeInTheDocument();

    fireEvent.click(
      within(dialog).getByRole('checkbox', { name: 'Reschedule as a new run' })
    );
    expect(
      within(dialog).getByRole('heading', { name: 'Reschedule as a new run?' })
    ).toBeInTheDocument();
    fireEvent.click(within(dialog).getByRole('button', { name: 'Reschedule' }));

    await waitFor(() =>
      expect(h.client.POST).toHaveBeenCalledWith(
        '/dag-runs/{name}/{dagRunId}/reschedule',
        expect.objectContaining({
          params: {
            path: { name: 'etl', dagRunId: 'run-1' },
            query: { remoteNode: 'local' },
          },
        })
      )
    );
  });

  // A service workflow has one run at a time, and the scheduler starts its
  // next run by itself: the bar offers no Retry and no draft run then.
  describe('service workflow', () => {
    const service = (restartPolicy: RestartPolicy) =>
      ({
        name: 'etl',
        restartPolicy,
        restartWaitSec: 5,
      }) as ApiDAGDetails;
    const running = runDetails('run-3', Status.Running, {
      statusLabel: StatusLabel.running,
    });
    const failedRun = (id = 'run-3') =>
      runDetails(id, Status.Failed, { statusLabel: StatusLabel.failed });
    const dirty = { dirty: true, buffer: 'steps: []\n' };

    it.each([RestartPolicy.always, RestartPolicy.unless_stopped])(
      'has no Retry of a past run and no draft menu while a run is active (%s)',
      (policy) => {
        setup({
          dag: service(policy),
          latest: running,
          pinned: 'run-1',
          details: failedRun('run-1'),
          cluster: true,
          canSave: true,
          dirtyFlag: true,
          editor: dirty,
        });

        expect(screen.queryByRole('button', { name: 'Retry' })).toBeNull();
        expect(screen.queryByRole('button', { name: 'Start' })).toBeNull();
        // The palette commands Run… and Retry find nothing to click.
        expect(barControlAvailable('retry')).toBe(false);
        expect(barControlAvailable('start')).toBe(false);
        expect(
          screen.queryByRole('button', { name: 'More run options' })
        ).toBeNull();
      }
    );

    it('keeps Retry and the draft menu without an active run', async () => {
      setup({
        dag: service(RestartPolicy.always),
        latest: failedRun(),
        cluster: true,
        editor: dirty,
      });

      expect(screen.getByRole('button', { name: 'Retry' })).toBeEnabled();
      expect(screen.getByRole('button', { name: 'Start' })).toBeEnabled();
      const menu = await openMenu();
      expect(
        within(menu).getByRole('menuitem', { name: 'Run unsaved draft' })
      ).not.toHaveAttribute('aria-disabled');
    });

    // The scheduler starts the next run of a service DAG that restarts or
    // fails.
    it.each([ServiceDAGState.restarting, ServiceDAGState.failing])(
      'has no Retry and no draft menu with no run alive in the state %s',
      (state) => {
        h.serviceDags = [{ fileName: FILE, state }];
        setup({
          dag: service(RestartPolicy.always),
          latest: failedRun(),
          cluster: true,
          canSave: true,
          dirtyFlag: true,
          editor: dirty,
        });

        expect(screen.queryByRole('button', { name: 'Retry' })).toBeNull();
        expect(screen.queryByRole('button', { name: 'Start' })).toBeNull();
        expect(
          screen.queryByRole('button', { name: 'More run options' })
        ).toBeNull();
        // The bar reads the list of the service DAGs.
        expect(h.serviceRead).toHaveBeenCalledWith({ enabled: true });
      }
    );

    // The scheduler starts no run: a manual start or retry applies.
    it.each<[string, (typeof h.serviceDags)[number]]>([
      ['pending', { fileName: FILE, state: ServiceDAGState.pending }],
      ['suspended', { fileName: FILE, state: ServiceDAGState.suspended }],
      ['stopped', { fileName: FILE, state: ServiceDAGState.stopped }],
      [
        'on hold',
        {
          fileName: FILE,
          state: ServiceDAGState.failing,
          restartHold: ServiceDAGRestartHold.paused,
        },
      ],
      [
        'unreadable',
        {
          fileName: FILE,
          state: ServiceDAGState.failing,
          readError: 'status file is corrupt',
        },
      ],
    ])(
      'keeps Retry and the draft menu when the DAG is %s',
      async (_, entry) => {
        h.serviceDags = [entry];
        setup({
          dag: service(RestartPolicy.always),
          latest: failedRun(),
          cluster: true,
          canSave: true,
          dirtyFlag: true,
          editor: dirty,
        });

        expect(screen.getByRole('button', { name: 'Retry' })).toBeEnabled();
        expect(screen.getByRole('button', { name: 'Start' })).toBeEnabled();
        expect(await menuItems()).toEqual(['Save & Run', 'Run unsaved draft']);
      }
    );

    it('keeps Retry when the list does not have the DAG', () => {
      h.serviceDags = [
        { fileName: 'other.yaml', state: ServiceDAGState.failing },
      ];
      setup({
        dag: service(RestartPolicy.always),
        latest: failedRun(),
        cluster: true,
      });

      expect(screen.getByRole('button', { name: 'Retry' })).toBeEnabled();
      expect(screen.getByRole('button', { name: 'Start' })).toBeEnabled();
    });

    it('keeps Retry for a plain workflow and does not read the list', () => {
      h.serviceDags = [{ fileName: FILE, state: ServiceDAGState.failing }];
      setup({ latest: failedRun(), cluster: true });

      expect(screen.getByRole('button', { name: 'Retry' })).toBeEnabled();
      expect(
        h.serviceRead.mock.calls.every((args) => args[0].enabled === false)
      ).toBe(true);
    });
  });
});
