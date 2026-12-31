// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import {
  act,
  cleanup,
  fireEvent,
  render,
  screen,
  waitFor,
  within,
} from '@testing-library/react';
import React from 'react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { Dialog, DialogContent, DialogTitle } from '@/components/ui/dialog';
import { AppBarContext } from '@/contexts/AppBarContext';
import { NamespaceContext } from '@/contexts/NamespaceContext';
import { UserPreferencesProvider } from '@/contexts/UserPreference';
import type { SSEState } from '@/hooks/useSSE';
import { DAGContext } from '../../../contexts/DAGContext';
import { PanelPlacementProvider } from '../../step-details/PanelShell';
import { NO_ID_MESSAGE } from '@/features/visual-editor/doc/issueMessages';
import type { VisualEditorValidation } from '@/features/visual-editor';
import { ConnectionProviderName, ConnectionStatus } from '@/api/v1/schema';
import { NO_CONNECTIONS, type EditorConnections } from '../connectionSchema';
import DAGSpec from '../DAGSpec';
import { connectionHint } from './connectionHint';

const mocks = vi.hoisted(() => {
  const get = vi.fn();
  const post = vi.fn();
  const put = vi.fn();
  return {
    get,
    post,
    put,
    // The client must be render-stable like the real useClient singleton.
    client: { GET: get, POST: post, PUT: put },
    showError: vi.fn(),
    showToast: vi.fn(),
    useQuery: vi.fn(),
    // The save that the editor offers to the readers of the unsaved context.
    contextSave: { current: null as (() => Promise<boolean>) | null },
    editorProps: {
      current: {} as {
        markers?: unknown[];
        referenceState?: () => { scope?: unknown; model?: { text: string } };
      },
    },
    editorMounts: 0,
    canWrite: true,
    connections: null as EditorConnections | null,
  };
});

vi.mock('@/hooks/api', () => ({
  useClient: () => mocks.client,
  useQuery: mocks.useQuery,
}));

// useEditorConnections has its own suite; here each test sets the
// connections that the hook returns.
vi.mock('../useEditorConnections', () => ({
  useEditorConnections: () => mocks.connections,
}));
vi.mock('@/contexts/AuthContext', () => ({
  useCanWrite: () => mocks.canWrite,
}));

vi.mock('@/components/ui/error-modal', () => ({
  useErrorModal: () => ({ showError: mocks.showError }),
}));

vi.mock('@/components/ui/simple-toast', () => ({
  useSimpleToast: () => ({ showToast: mocks.showToast }),
}));

vi.mock('../../../../../contexts/RemoteNodeContext', () => ({
  useRemoteNode: () => 'local',
}));

// Null: the editor has no schema. A test sets one to see the builds.
const schemaMock = vi.hoisted(() => ({
  schema: null as Record<string, unknown> | null,
  builds: [] as unknown[][],
}));
vi.mock('../../../../../contexts/SchemaContext', () => ({
  useSchema: () => ({ schema: schemaMock.schema }),
}));
vi.mock('../customActionSchema', async (importOriginal) => {
  const actual = await importOriginal<typeof import('../customActionSchema')>();
  return {
    ...actual,
    buildAugmentedDAGSchema: (
      ...args: Parameters<typeof actual.buildAugmentedDAGSchema>
    ) => {
      schemaMock.builds.push(args);
      return actual.buildAugmentedDAGSchema(...args);
    },
  };
});

vi.mock('../../../../../contexts/UnsavedChangesContext', () => ({
  useUnsavedChanges: () => ({
    setHasUnsavedChanges: vi.fn(),
    registerSave: (handler: () => Promise<boolean>) => {
      mocks.contextSave.current = handler;
      return () => {
        mocks.contextSave.current = null;
      };
    },
  }),
}));

// The DAG event stream of the test; useSSECacheSync and sseFallbackOptions
// stay real.
const sse = vi.hoisted(() => ({
  args: [] as unknown[],
  state: null as unknown as SSEState<unknown>,
}));

vi.mock('../../../../../hooks/useDAGSSE', () => ({
  useDAGSSE: (...args: unknown[]) => {
    sse.args = args;
    return sse.state;
  },
}));

vi.mock('@/features/dags/components/step-details', () => ({
  StepDetailsDrawer: ({
    isOpen,
    step,
  }: {
    isOpen: boolean;
    step?: { name: string };
  }) =>
    isOpen && step ? <div data-testid="step-drawer">{step.name}</div> : null,
}));

// A native select, so that a test can pick a document without a popover.
vi.mock('@/components/ui/select', () => ({
  Select: ({
    value,
    onValueChange,
    children,
  }: {
    value: string;
    onValueChange(value: string): void;
    children: React.ReactNode;
  }) => (
    <select
      aria-label="Document"
      value={value}
      onChange={(event) => onValueChange(event.target.value)}
    >
      {children}
    </select>
  ),
  SelectTrigger: () => null,
  SelectValue: () => null,
  SelectContent: ({ children }: { children: React.ReactNode }) => (
    <>{children}</>
  ),
  SelectItem: ({
    value,
    children,
  }: {
    value: string;
    children: React.ReactNode;
  }) => <option value={value}>{children}</option>,
}));

vi.mock('../DAGAttributes', () => ({ default: () => null }));
vi.mock('../AgentSpecOverview', () => ({
  AgentSpecOverview: () => <div>Agent overview</div>,
}));
vi.mock('../ExternalChangeDialog', () => ({
  default: ({
    visible,
    onDiscard,
    onIgnore,
  }: {
    visible: boolean;
    onDiscard(): void;
    onIgnore(): void;
  }) =>
    visible ? (
      <div role="dialog">
        External Changes Detected
        <button type="button" onClick={onDiscard}>
          Discard & Reload
        </button>
        <button type="button" onClick={onIgnore}>
          Ignore
        </button>
      </div>
    ) : null,
}));
vi.mock('../../dag-details', () => ({ DAGStepTable: () => null }));
vi.mock('../../value-reference-notices', () => ({
  ValueReferenceNoticesButton: () => null,
}));

vi.mock('../WorkflowPanel', () => ({
  WorkflowPanel: ({
    dag,
  }: {
    dag: { steps?: { name: string }[]; description?: string };
  }) => (
    <div data-testid="preview-graph">
      {dag.steps?.map((step) => step.name).join(',')}
      {dag.description}
    </div>
  ),
}));

vi.mock('@/features/visual-editor/DetailsCanvas', () => ({
  default: (props: {
    dag: { name: string; steps?: { name: string }[] };
    toolbarEnd?: React.ReactNode;
    toolbarStart?: React.ReactNode;
    toolbarTrail?: React.ReactNode;
    onSelectStep(name: string | null): void;
  }) => (
    <div data-testid="details-canvas">
      {props.toolbarStart}
      {props.toolbarEnd}
      {props.toolbarTrail}
      <span>{props.dag.steps?.map((step) => step.name).join(',')}</span>
      <button type="button" onClick={() => props.onSelectStep('load')}>
        Pick load
      </button>
    </div>
  ),
}));

vi.mock('../DAGEditorWithDocs', () => ({
  default: function MockEditor(props: {
    value: string;
    onChange?: (value?: string) => void;
    readOnly?: boolean;
    markers?: unknown[];
    referenceState?: () => { scope?: unknown; model?: { text: string } };
  }) {
    mocks.editorProps.current = props;
    React.useEffect(() => {
      mocks.editorMounts += 1;
    }, []);
    return (
      <textarea
        aria-label="DAG spec"
        readOnly={props.readOnly}
        value={props.value}
        onChange={(event) => props.onChange?.(event.target.value)}
      />
    );
  },
}));

type VisualProps = {
  text: string;
  onTextChange(text: string): void;
  validation: VisualEditorValidation | null;
  editable: boolean;
  isDirty: boolean;
  onRevertToSave?(): void;
  revertable?: boolean;
  yamlVisible?: boolean;
  onYamlVisibleChange?(visible: boolean): void;
  onFormVisibleChange?(visible: boolean): void;
  toolbarStart?: React.ReactNode;
  toolbarTrail?: React.ReactNode;
  workflowPanel?: React.ReactNode;
  canvasOverlay?: React.ReactNode;
  harnesses?: string[];
  connections?: EditorConnections;
};
const visual = vi.hoisted(() => ({ props: null as VisualProps | null }));

vi.mock('@/features/visual-editor', () => ({
  default: function MockVisualEditor(props: VisualProps) {
    visual.props = props;
    return (
      <div data-testid="visual-editor-mock">
        {props.toolbarStart}
        {props.toolbarTrail}
        {props.canvasOverlay}
        {props.workflowPanel}
        <button
          type="button"
          onClick={() => props.onTextChange(props.text + '# visual\n')}
        >
          Visual edit
        </button>
        <button
          type="button"
          onClick={() => props.onYamlVisibleChange?.(!props.yamlVisible)}
        >
          Toggle YAML
        </button>
        <button type="button" onClick={() => props.onFormVisibleChange?.(true)}>
          Open form
        </button>
        {/* Sends its text on blur, as the fields of the step form do. */}
        <input
          aria-label="Form field"
          onBlur={(event) => {
            if (event.target.value) {
              props.onTextChange(`${props.text}# ${event.target.value}\n`);
            }
          }}
        />
      </div>
    );
  },
}));

vi.mock('@/features/visual-editor/run/SaveDiffDialog', () => ({
  SaveDiffDialog: (props: {
    original: string;
    edited: string;
    onConfirm(): void;
    onCancel(): void;
  }) => (
    // The real Dialog, so that the layer of the host applies to it. Not modal:
    // the page behind it stays reachable for the other tests.
    <Dialog open modal={false}>
      <DialogContent aria-label="Review changes" aria-describedby={undefined}>
        <DialogTitle>Review changes</DialogTitle>
        <pre data-testid="diff-edited">{props.edited}</pre>
        <button type="button" onClick={props.onConfirm}>
          Confirm save
        </button>
        <button type="button" onClick={props.onCancel}>
          Cancel review
        </button>
      </DialogContent>
    </Dialog>
  ),
}));

const appBarValue = {
  title: 'DAGs',
  setTitle: vi.fn(),
  remoteNodes: ['local'],
  setRemoteNodes: vi.fn(),
  selectedRemoteNode: 'local',
  selectRemoteNode: vi.fn(),
};

const savedSpec = 'steps:\n  - name: extract\n    run: echo hello\n';

function specData(overrides: Record<string, unknown> = {}) {
  return {
    data: {
      dag: { name: 'example', steps: [{ name: 'extract' }] },
      spec: savedSpec,
      errors: [],
      valueReferenceNotices: [],
      ...overrides,
    },
    isLoading: false,
    mutate: vi.fn(),
  };
}

const dagContextValue = {
  refresh: vi.fn(),
  name: 'example',
  fileName: 'example.yaml',
};

function specTree(props: Partial<React.ComponentProps<typeof DAGSpec>> = {}) {
  return (
    <UserPreferencesProvider>
      <AppBarContext.Provider value={appBarValue}>
        <DAGContext.Provider value={dagContextValue}>
          <DAGSpec fileName="example.yaml" {...props} />
        </DAGContext.Provider>
      </AppBarContext.Provider>
    </UserPreferencesProvider>
  );
}

/** Renders the tab and waits for the lazy visual editor to load. */
async function renderSpec(
  props: Partial<React.ComponentProps<typeof DAGSpec>> = {}
) {
  const view = render(specTree(props));
  await settle();
  return view;
}

/** A DAG event stream that is connected, with its last event. */
function connected(data: unknown): SSEState<unknown> {
  return {
    data,
    error: null,
    isConnected: true,
    isConnecting: false,
    shouldUseFallback: false,
  };
}

/**
 * Lets the lazy chunks resolve and the two animation frames of a Save click
 * pass, with real or fake timers.
 */
async function settle() {
  await act(async () => {
    for (let i = 0; i < 8; i++) {
      await Promise.resolve();
    }
    if (vi.isFakeTimers()) {
      await vi.advanceTimersByTimeAsync(40);
    } else {
      await new Promise((resolve) =>
        requestAnimationFrame(() => requestAnimationFrame(resolve))
      );
    }
  });
}

/** Clicks Save, then confirms the diff that the editor shows first. */
async function clickSave(
  button: HTMLElement = screen.getByRole('button', { name: /^save$/i })
) {
  await act(async () => {
    fireEvent.click(button);
  });
  await settle();
  await act(async () => {
    fireEvent.click(screen.getByText('Confirm save'));
  });
}

beforeEach(() => {
  // jsdom runs animation frames every 16 ms, and a Save click waits for
  // two of them. Here a frame runs on the next task.
  vi.stubGlobal('requestAnimationFrame', (cb: FrameRequestCallback) =>
    setTimeout(() => cb(performance.now()), 0)
  );
  vi.stubGlobal('cancelAnimationFrame', clearTimeout);
  localStorage.clear();
  mocks.editorMounts = 0;
  mocks.canWrite = true;
  mocks.connections = NO_CONNECTIONS;
  sse.args = [];
  sse.state = {
    data: null,
    error: null,
    isConnected: false,
    isConnecting: true,
    shouldUseFallback: false,
  };
  mocks.useQuery.mockReturnValue(specData());
  mocks.post.mockResolvedValue({
    data: { valid: true, errors: [], dag: undefined },
  });
  mocks.put.mockResolvedValue({ data: { errors: [] } });
});

afterEach(() => {
  schemaMock.schema = null;
  schemaMock.builds = [];
  vi.useRealTimers();
  vi.clearAllMocks();
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
});

describe('DAGSpec live validation', () => {
  it('shows saved warnings separately from errors', async () => {
    mocks.useQuery.mockReturnValue(
      specData({
        warnings: ['Harness step review has no explicit working_dir'],
      })
    );
    await renderSpec();

    expect(screen.getByRole('status')).toHaveTextContent('Warnings');
    expect(screen.getByRole('status')).toHaveTextContent('working_dir');
    expect(screen.getByTestId('preview-graph')).toHaveTextContent('extract');
  });

  it('allows saving a warning-only spec and clears corrected warnings', async () => {
    vi.useFakeTimers();
    mocks.post.mockResolvedValueOnce({ data: { valid: true, errors: [] } }); // saved spec
    mocks.post.mockResolvedValueOnce({
      data: {
        valid: true,
        errors: [],
        warnings: ['Harness step review has no explicit working_dir'],
      },
    });
    await renderSpec();
    const editor = screen.getByLabelText('DAG spec');
    fireEvent.change(editor, { target: { value: savedSpec + '# edited' } });
    await act(async () => {
      await vi.advanceTimersByTimeAsync(600);
    });

    expect(screen.getByText('Valid with warnings')).toBeInTheDocument();
    expect(screen.getByRole('status')).toHaveTextContent('working_dir');
    expect(mocks.editorProps.current.markers).toEqual([]);
    await clickSave();
    expect(mocks.put).toHaveBeenCalledOnce();
    expect(mocks.showError).not.toHaveBeenCalled();
    // The save slot shows the result: no success toast.
    expect(mocks.showToast).not.toHaveBeenCalled();

    mocks.post.mockResolvedValue({
      data: { valid: true, errors: [], warnings: [] },
    });
    fireEvent.change(editor, {
      target: { value: 'working_dir: ./repo\n' + savedSpec },
    });
    await act(async () => {
      await vi.advanceTimersByTimeAsync(600);
    });
    expect(screen.queryByText('Valid with warnings')).not.toBeInTheDocument();
    expect(screen.queryByRole('status')).not.toBeInTheDocument();
  });

  // Swapping the preview back to the saved spec between keystrokes makes the
  // preview flicker while typing.
  it('keeps the last validation result while revalidating', async () => {
    vi.useFakeTimers();
    const warning = 'Harness step review has no explicit working_dir';
    const error = 'step "load" depends on missing step "transform"';
    mocks.useQuery.mockReturnValue(specData({ warnings: [warning] }));
    mocks.post.mockResolvedValueOnce({ data: { valid: true, errors: [] } }); // saved spec
    mocks.post.mockResolvedValueOnce({
      data: {
        valid: false,
        errors: [error],
        warnings: [warning],
        dag: {
          name: 'example',
          steps: [{ name: 'extract' }, { name: 'load' }],
        },
      },
    });
    await renderSpec();
    const editor = screen.getByLabelText('DAG spec');
    expect(screen.getByRole('status')).toHaveTextContent(warning);

    fireEvent.change(editor, { target: { value: savedSpec + '# edited' } });
    await act(async () => {
      await vi.advanceTimersByTimeAsync(600);
    });
    expect(screen.getByRole('status')).toHaveTextContent(warning);
    expect(screen.getByText(error)).toBeInTheDocument();
    expect(screen.getByTestId('preview-graph')).toHaveTextContent(
      'extract,load'
    );

    fireEvent.change(editor, {
      target: { value: savedSpec + '# edited again' },
    });
    expect(screen.getByText('Validating...')).toBeInTheDocument();
    expect(screen.getByRole('status')).toHaveTextContent(warning);
    expect(screen.getByText(error)).toBeInTheDocument();
    expect(screen.getByTestId('preview-graph')).toHaveTextContent(
      'extract,load'
    );

    mocks.post.mockResolvedValueOnce({ error: { message: 'unavailable' } });
    fireEvent.change(editor, {
      target: { value: 'working_dir: ./repo\n' + savedSpec },
    });
    await act(async () => {
      await vi.advanceTimersByTimeAsync(600);
    });
    expect(screen.queryByRole('status')).not.toBeInTheDocument();
    expect(screen.queryByText(error)).not.toBeInTheDocument();

    fireEvent.change(editor, { target: { value: savedSpec } });
    expect(screen.getByRole('status')).toHaveTextContent(warning);
  });

  // The diff dialog renders in one long task: the button shows its pending
  // state before that task starts, and returns to normal when it ends.
  it('shows the Save button as busy until the diff dialog opens', async () => {
    vi.useFakeTimers();
    await renderSpec();
    fireEvent.change(screen.getByLabelText('DAG spec'), {
      target: { value: savedSpec + '# edited' },
    });
    const button = screen.getByRole('button', { name: /^save$/i });
    expect(button).not.toHaveAttribute('aria-busy');

    await act(async () => {
      fireEvent.click(button);
    });
    expect(button).toHaveAttribute('aria-busy', 'true');
    expect(button.querySelector('.animate-spin')).not.toBeNull();
    expect(screen.queryByText('Confirm save')).not.toBeInTheDocument();

    await settle();
    expect(button).not.toHaveAttribute('aria-busy');
    expect(screen.getByText('Confirm save')).toBeInTheDocument();
  });

  it('prevents overlapping saves without losing newer edits', async () => {
    vi.useFakeTimers();
    let finishSave!: (value: { data: { errors: string[] } }) => void;
    mocks.put.mockReturnValueOnce(
      new Promise((resolve) => {
        finishSave = resolve;
      })
    );
    await renderSpec();
    const editor = screen.getByLabelText('DAG spec');
    const submitted = savedSpec + '# saved';
    const newerEdit = submitted + '\n# still editing';
    fireEvent.change(editor, { target: { value: submitted } });
    fireEvent.click(screen.getByRole('button', { name: /^save$/i }));
    await settle();
    await act(async () => {
      fireEvent.click(screen.getByText('Confirm save'));
    });
    fireEvent.change(editor, { target: { value: submitted + '\n# next' } });
    const saveButton = screen.getByRole('button', { name: /^save$/i });
    expect(saveButton).toBeDisabled();
    fireEvent.click(saveButton);
    fireEvent.keyDown(document, { key: 's', ctrlKey: true });
    expect(mocks.put).toHaveBeenCalledOnce();

    mocks.useQuery.mockReturnValue(specData({ spec: submitted }));
    fireEvent.change(editor, { target: { value: newerEdit } });
    expect(
      screen.queryByText('External Changes Detected')
    ).not.toBeInTheDocument();

    await act(async () => {
      finishSave({ data: { errors: [] } });
    });
    expect(editor).toHaveValue(newerEdit);
    expect(screen.getByRole('button', { name: /^save$/i })).toBeEnabled();
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument();
  });

  it.each([
    ['request failure', { error: { message: 'unavailable' } }],
    ['validation rejection', { data: { errors: ['invalid spec'] } }],
  ])('detects external changes after a save %s', async (_name, response) => {
    vi.useFakeTimers();
    mocks.put.mockResolvedValueOnce(response);
    await renderSpec();
    const editor = screen.getByLabelText('DAG spec');
    const submitted = savedSpec + '# submitted';
    fireEvent.change(editor, { target: { value: submitted } });
    await clickSave();
    expect(mocks.showError).toHaveBeenCalled();
    expect(screen.getByRole('button', { name: /^save$/i })).toBeEnabled();

    mocks.useQuery.mockReturnValue(specData({ spec: submitted }));
    fireEvent.change(editor, {
      target: { value: submitted + '\n# still editing' },
    });
    expect(screen.getByRole('dialog')).toHaveTextContent('External Changes');
  });

  it('shows the validation errors of a refused save without Go formatting', async () => {
    vi.useFakeTimers();
    mocks.put.mockResolvedValueOnce({
      data: {
        errors: [
          'field steps: field with: with.url must be a non-empty string (value: map[method:GET url:])',
        ],
      },
    });
    await renderSpec();
    fireEvent.change(screen.getByLabelText('DAG spec'), {
      target: { value: savedSpec + '# submitted' },
    });

    await clickSave();

    expect(mocks.showError).toHaveBeenCalledWith(
      'The spec was not saved',
      undefined,
      'Validation errors',
      ['with.url must be a non-empty string']
    );
  });

  it('sends the hash of the saved spec with a save', async () => {
    const sha = 'a'.repeat(64);
    const next = 'b'.repeat(64);
    mocks.useQuery.mockReturnValue(specData({ sha256: sha }));
    mocks.put.mockResolvedValue({ data: { errors: [], sha256: next } });
    await renderSpec();
    const editor = screen.getByLabelText('DAG spec');

    fireEvent.change(editor, { target: { value: savedSpec + '# one' } });
    await clickSave();
    fireEvent.change(editor, { target: { value: savedSpec + '# two' } });
    await clickSave();

    expect(mocks.put.mock.calls.map((call) => call[1].body)).toEqual([
      { spec: savedSpec + '# one', expectedSha256: sha },
      { spec: savedSpec + '# two', expectedSha256: next },
    ]);
  });

  // parity:test-ve-save-draft (conflict)
  it('refuses to overwrite a spec that changed on disk', async () => {
    const mutate = vi.fn();
    mocks.useQuery.mockReturnValue({
      ...specData({ sha256: 'a'.repeat(64) }),
      mutate,
    });
    mocks.put.mockResolvedValueOnce({
      error: { code: 'conflict', message: 'changed' },
      response: { status: 409 },
    });
    await renderSpec();
    const editor = screen.getByLabelText('DAG spec');
    fireEvent.change(editor, { target: { value: savedSpec + '# mine' } });

    await clickSave();

    expect(mocks.showError).toHaveBeenCalledWith(
      'The file changed on disk',
      'A newer version was saved. Review it before you save again.'
    );
    expect(mocks.showToast).not.toHaveBeenCalled();
    expect(mutate).toHaveBeenCalled();

    // The newer version arrives as an external change of the edited buffer.
    mocks.useQuery.mockReturnValue({
      ...specData({ spec: savedSpec + '# theirs', sha256: 'c'.repeat(64) }),
      mutate,
    });
    fireEvent.change(editor, { target: { value: savedSpec + '# mine!' } });
    expect(screen.getByRole('dialog')).toHaveTextContent('External Changes');
  });

  // A live event brings a text without its hash. Until the fresh read
  // returns, a save still names a hash, so the server can refuse it.
  it('keeps the last hash until the text of a live event is read again', async () => {
    const sha = 'a'.repeat(64);
    const mutate = vi.fn();
    mocks.useQuery.mockReturnValue({ ...specData({ sha256: sha }), mutate });
    const view = await renderSpec();
    const next = savedSpec + '# from disk\n';
    mocks.useQuery.mockReturnValue({
      ...specData({ spec: next, sha256: undefined }),
      mutate,
    });
    view.rerender(specTree({ keyboardActive: true }));
    expect(mutate).toHaveBeenCalled();

    fireEvent.change(screen.getByLabelText('DAG spec'), {
      target: { value: next + '# mine\n' },
    });
    await clickSave();

    expect(mocks.put.mock.lastCall?.[1].body).toEqual({
      spec: next + '# mine\n',
      expectedSha256: sha,
    });
  });

  it('allows retrying a save after a network exception', async () => {
    vi.useFakeTimers();
    mocks.put.mockRejectedValueOnce(new Error('network unavailable'));
    await renderSpec();
    fireEvent.change(screen.getByLabelText('DAG spec'), {
      target: { value: savedSpec + '# edited' },
    });
    const saveButton = screen.getByRole('button', { name: /^save$/i });
    await clickSave(saveButton);
    expect(mocks.showError).toHaveBeenCalledWith(
      'Failed to save spec',
      'Please try again.'
    );
    expect(saveButton).toBeEnabled();
    await clickSave(saveButton);
    // The save slot shows the result: no success toast.
    expect(mocks.showToast).not.toHaveBeenCalled();
    expect(saveButton).toBeDisabled();
  });

  // parity:spec-live-validation
  it('validates the edited buffer once per idle window', async () => {
    vi.useFakeTimers();
    await renderSpec();

    const editor = screen.getByLabelText('DAG spec');
    fireEvent.change(editor, { target: { value: 'steps: [' } });
    fireEvent.change(editor, { target: { value: 'steps: [broken' } });

    await act(async () => {
      await vi.advanceTimersByTimeAsync(600);
    });

    // One call for the saved spec, one for the edited buffer.
    expect(mocks.post).toHaveBeenCalledTimes(2);
    expect(mocks.post).toHaveBeenLastCalledWith('/dags/validate', {
      params: { query: { remoteNode: 'local' } },
      body: { spec: 'steps: [broken', name: 'example.yaml' },
    });
  });

  it('renders markers, errors, and the live graph from the validate response', async () => {
    vi.useFakeTimers();
    mocks.post.mockResolvedValue({
      data: {
        valid: false,
        errors: [
          '[3:1] mapping values are not allowed in this context',
          "field 'steps': has invalid keys: nosuchfield",
        ],
        dag: {
          name: 'example',
          steps: [{ name: 'extract' }, { name: 'load' }],
        },
      },
    });

    await renderSpec();
    fireEvent.change(screen.getByLabelText('DAG spec'), {
      target: { value: 'steps: [broken' },
    });

    await act(async () => {
      await vi.advanceTimersByTimeAsync(600);
    });

    expect(
      screen.getByText(/mapping values are not allowed/)
    ).toBeInTheDocument();
    expect(
      screen.getByText(/has invalid keys: nosuchfield/)
    ).toBeInTheDocument();
    expect(screen.getByTestId('preview-graph')).toHaveTextContent(
      'extract,load'
    );
    expect(screen.getByText('2 issues')).toBeInTheDocument();

    const markers = mocks.editorProps.current.markers as Array<{
      startLineNumber: number;
    }>;
    expect(markers).toHaveLength(1);
    expect(markers[0]?.startLineNumber).toBe(3);
  });

  it('marks structured issues on the line of their field', async () => {
    vi.useFakeTimers();
    const edited = savedSpec + '    timeout_sec: soon\n';
    mocks.post.mockResolvedValue({
      data: {
        valid: false,
        errors: ['timeout_sec must be a number'],
        issues: [
          {
            severity: 'error',
            source: 'build',
            message: 'timeout_sec must be a number',
            stepPath: 'steps[0]',
            fieldPath: 'steps[0].timeout_sec',
          },
        ],
        dag: { name: 'example', steps: [{ name: 'extract' }] },
      },
    });
    await renderSpec();
    fireEvent.change(screen.getByLabelText('DAG spec'), {
      target: { value: edited },
    });
    await act(async () => {
      await vi.advanceTimersByTimeAsync(600);
    });

    expect(mocks.editorProps.current.markers).toEqual([
      expect.objectContaining({
        startLineNumber: 4,
        message: 'timeout_sec must be a number',
      }),
    ]);
  });

  it('clears previous validation results when a validate request fails', async () => {
    vi.useFakeTimers();
    mocks.post.mockResolvedValueOnce({ data: { valid: true, errors: [] } }); // saved spec
    mocks.post.mockResolvedValueOnce({
      data: {
        valid: false,
        errors: ['[3:1] mapping values are not allowed in this context'],
        dag: undefined,
      },
    });

    await renderSpec();
    const editor = screen.getByLabelText('DAG spec');
    fireEvent.change(editor, { target: { value: 'steps: [broken' } });
    await act(async () => {
      await vi.advanceTimersByTimeAsync(600);
    });
    expect(
      screen.getByText(/mapping values are not allowed/)
    ).toBeInTheDocument();

    // The next validation request fails; the old result no longer describes
    // the buffer and must not linger.
    mocks.post.mockResolvedValueOnce({ error: { message: 'boom' } });
    fireEvent.change(editor, { target: { value: 'steps: [more broken' } });
    await act(async () => {
      await vi.advanceTimersByTimeAsync(600);
    });

    expect(
      screen.queryByText(/mapping values are not allowed/)
    ).not.toBeInTheDocument();
    expect(screen.queryByText(/issue/)).not.toBeInTheDocument();
  });

  it('renders the saved graph alongside saved errors', async () => {
    mocks.useQuery.mockReturnValue(
      specData({ errors: ['something is misconfigured'] })
    );

    await renderSpec();

    expect(screen.getByText('something is misconfigured')).toBeInTheDocument();
    expect(screen.getByTestId('preview-graph')).toHaveTextContent('extract');
  });
});

describe('DAGSpec visual view', () => {
  it('opens the visual editor and has no view switcher', async () => {
    await renderSpec();

    expect(screen.getByTestId('visual-editor-mock')).toBeInTheDocument();
    expect(
      screen.queryByRole('group', { name: 'View mode' })
    ).not.toBeInTheDocument();
    expect(screen.getByLabelText('DAG spec')).not.toBeVisible();
    expect(visual.props?.text).toBe(savedSpec);
  });

  // Remounting the editor would drop its undo history and cursor.
  it('opens the YAML drawer on request and keeps the same editor', async () => {
    await renderSpec();
    const edited = savedSpec + '# edited';
    fireEvent.change(screen.getByLabelText('DAG spec'), {
      target: { value: edited },
    });

    fireEvent.click(screen.getByText('Toggle YAML'));
    expect(screen.getByLabelText('DAG spec')).toBeVisible();
    expect(visual.props?.yamlVisible).toBe(true);
    fireEvent.click(screen.getByRole('button', { name: 'Close' }));

    expect(screen.getByLabelText('DAG spec')).not.toBeVisible();
    expect(screen.getByLabelText('DAG spec')).toHaveValue(edited);
    expect(mocks.editorMounts).toBe(1);
  });

  it('gives the toolbar the validation status and save, and the YAML panel copy', async () => {
    await renderSpec();

    // Copy is an icon over the YAML editor, not a button of the toolbar.
    const copy = screen.getByRole('button', {
      name: 'Copy YAML',
      hidden: true,
    });
    expect(copy).toHaveTextContent('');
    expect(
      screen.getByLabelText('DAG spec').closest('.relative')
    ).toContainElement(copy);
    expect(
      screen.queryByRole('button', { name: 'Discard' })
    ).not.toBeInTheDocument();
    expect(screen.getByRole('button', { name: /^save$/i })).toBeDisabled();
  });

  // The validation state is in the Save button, which keeps one size.
  // parity:spec-save-button-state
  it('shows the validation state in the Save button and keeps its size', async () => {
    vi.useFakeTimers();
    mocks.post.mockResolvedValueOnce({ data: { valid: true, errors: [] } }); // saved spec
    await renderSpec();
    const save = () => screen.getByRole('button', { name: /^save$/i });
    // Icon only: one fixed size, and the name is for the tooltip and readers.
    const width = save().className.match(/(?:^|\s)(w-7)(?:\s|$)/)?.[1];
    expect(width).toBeDefined();
    expect(save()).toHaveAccessibleName('Save');
    expect(save()).toHaveAttribute('title', expect.stringContaining('Save'));
    expect(save().textContent).toBe('');

    mocks.post.mockResolvedValueOnce({
      data: { valid: true, errors: [], warnings: ['Check working_dir'] },
    });
    fireEvent.change(screen.getByLabelText('DAG spec'), {
      target: { value: savedSpec + '# one' },
    });
    expect(save()).toHaveTextContent('Validating...');
    // The state is not written in the button, which only says Save: its text
    // is for screen readers, and a spinner shows the validation.
    expect(screen.getByText('Validating...')).toHaveClass('sr-only');
    expect(save().querySelector('svg.animate-spin')).not.toBeNull();
    expect(save().className).toContain(width);
    await act(async () => {
      await vi.advanceTimersByTimeAsync(600);
    });
    expect(save()).toHaveTextContent('Valid with warnings');
    expect(save().querySelector('svg.animate-spin')).toBeNull();
    // The floppy disk stays: the state never swaps the icon.
    expect(save().querySelector('svg.lucide-save')).not.toBeNull();
    expect(save().querySelectorAll('svg')).toHaveLength(1);
    expect(save().className).toContain(width);

    mocks.post.mockResolvedValueOnce({ data: { valid: true, errors: [] } });
    fireEvent.change(screen.getByLabelText('DAG spec'), {
      target: { value: savedSpec + '# two' },
    });
    await act(async () => {
      await vi.advanceTimersByTimeAsync(600);
    });
    expect(save()).toHaveTextContent('Valid');
    expect(save()).not.toHaveTextContent('warnings');
    expect(save().querySelector('svg.lucide-save')).not.toBeNull();
    expect(save().querySelector('svg.lucide-check')).toBeNull();

    mocks.post.mockResolvedValueOnce({
      data: { valid: false, errors: ['a', 'b'] },
    });
    fireEvent.change(screen.getByLabelText('DAG spec'), {
      target: { value: savedSpec + '# three' },
    });
    await act(async () => {
      await vi.advanceTimersByTimeAsync(600);
    });
    expect(save()).toHaveTextContent('2 issues');
    expect(save().querySelector('svg.lucide-save')).not.toBeNull();
    expect(save().className).toContain(width);
    // No text of the state sits elsewhere in the toolbar.
    expect(screen.getAllByText('2 issues')).toHaveLength(1);

    fireEvent.change(screen.getByLabelText('DAG spec'), {
      target: { value: savedSpec },
    });
    expect(save()).toHaveAccessibleName('Save');
    expect(save().className).toContain(width);
  });

  // The server cannot read a text with a YAML syntax error.
  it('blocks Save while the YAML has a syntax error', async () => {
    await renderSpec();
    const save = () => screen.getByRole('button', { name: /^save$/i });

    fireEvent.change(screen.getByLabelText('DAG spec'), {
      target: {
        value: 'steps:\n  - name: b\n   command: [unclosed',
      },
    });
    expect(save()).toBeDisabled();
    expect(save()).toHaveAttribute(
      'title',
      expect.stringContaining('Fix the YAML syntax error')
    );

    fireEvent.change(screen.getByLabelText('DAG spec'), {
      target: { value: savedSpec + '# fixed' },
    });
    expect(save()).toBeEnabled();
  });

  // A draft of more than one changed line is not discarded at once.
  it('asks before it reverts more than one changed line', async () => {
    await renderSpec();
    const editor = () => screen.getByLabelText('DAG spec');
    // The visual editor owns the 'Revert to the last save' button.
    const discard = () => act(() => visual.props?.onRevertToSave?.());

    fireEvent.change(editor(), { target: { value: savedSpec + '# one\n' } });
    discard();
    expect(editor()).toHaveValue(savedSpec);

    const edited = savedSpec + '# one\n# two\n';
    fireEvent.change(editor(), { target: { value: edited } });
    discard();
    expect(editor()).toHaveValue(edited);
    const dialog = await screen.findByRole('dialog');
    expect(dialog).toHaveTextContent('Discard 2 changed lines?');

    fireEvent.click(within(dialog).getByRole('button', { name: /cancel/i }));
    expect(editor()).toHaveValue(edited);

    discard();
    fireEvent.click(
      within(await screen.findByRole('dialog')).getByRole('button', {
        name: 'Discard',
      })
    );
    expect(editor()).toHaveValue(savedSpec);
  });

  it('keeps visual edits in the shared buffer', async () => {
    await renderSpec();

    fireEvent.click(screen.getByText('Visual edit'));

    expect(visual.props?.isDirty).toBe(true);
    expect(screen.getByLabelText('DAG spec')).toHaveValue(
      savedSpec + '# visual\n'
    );
    expect(screen.getByRole('button', { name: /^save$/i })).toBeEnabled();
  });

  it('passes the issues and reference scope of the edited text', async () => {
    vi.useFakeTimers();
    const issue = {
      severity: 'error',
      source: 'build',
      message: 'step "extract" has no command',
      stepPath: 'steps[0]',
    };
    const referenceScope = {
      params: [],
      consts: [],
      env: [],
      secrets: [],
      steps: [],
    };
    mocks.post.mockResolvedValue({
      data: {
        valid: false,
        errors: [issue.message],
        issues: [issue],
        referenceScope,
        dag: { name: 'example', steps: [{ name: 'extract' }] },
      },
    });
    await renderSpec();
    await act(async () => {
      await vi.advanceTimersByTimeAsync(0);
    });

    fireEvent.click(screen.getByText('Visual edit'));
    await act(async () => {
      await vi.advanceTimersByTimeAsync(600);
    });

    expect(visual.props?.validation).toEqual({
      dag: { name: 'example', steps: [{ name: 'extract' }] },
      issues: [issue],
      referenceScope,
      inheritedType: 'graph',
    });
  });

  // Spec 117: a new step of the visual editor starts in the sandbox that the
  // validation of the text gives, and in none while the draft has errors,
  // though the saved spec gave one.
  it('passes the sandbox of a new step of the validated text', async () => {
    vi.useFakeTimers();
    const newStepSandboxes = { 'harness.run': { name: 'example' } };
    mocks.post.mockResolvedValueOnce({
      data: { valid: true, errors: [], issues: [], newStepSandboxes },
    });
    await renderSpec();
    await act(async () => {
      await vi.advanceTimersByTimeAsync(0);
    });
    expect(visual.props?.validation?.newStepSandboxes).toEqual(
      newStepSandboxes
    );

    mocks.post.mockResolvedValueOnce({
      data: { valid: false, errors: ['bad'], issues: [] },
    });
    fireEvent.click(screen.getByText('Visual edit'));
    await act(async () => {
      await vi.advanceTimersByTimeAsync(600);
    });
    expect(mocks.post).toHaveBeenCalledTimes(2);
    expect(visual.props?.validation?.newStepSandboxes).toBeUndefined();
  });

  // The type of a built DAG is the type of the base config only when its
  // text has no `type` key. Right after a user removes the key, the last
  // result still has the type that the key set.
  it.each([
    ['a text without a type key', savedSpec, 'chain'],
    ['a text that sets the type', `type: chain\n${savedSpec}`, 'graph'],
  ])('gives the inherited type of %s', async (_name, spec, inherited) => {
    const dag = {
      name: 'example',
      type: 'chain',
      steps: [{ name: 'extract' }],
    };
    mocks.useQuery.mockReturnValue(specData({ spec, dag }));
    mocks.post.mockResolvedValue({
      data: { valid: true, errors: [], issues: [], dag },
    });
    await renderSpec();
    await settle();

    expect(visual.props?.validation).toMatchObject({
      inheritedType: inherited,
    });
  });

  // parity:spec-saved-validation
  it('validates the saved spec once for the visual editor', async () => {
    const issue = {
      severity: 'warning',
      source: 'warning',
      message: 'step "extract" has no working_dir',
      stepPath: 'steps[0]',
    };
    mocks.post.mockResolvedValue({
      data: {
        valid: true,
        errors: [],
        issues: [issue],
        dag: { name: 'example', steps: [{ name: 'extract' }] },
      },
    });
    await renderSpec();
    await settle();

    expect(mocks.post).toHaveBeenCalledTimes(1);
    expect(mocks.post).toHaveBeenCalledWith('/dags/validate', {
      params: { query: { remoteNode: 'local' } },
      body: { spec: savedSpec, name: 'example.yaml' },
    });
    expect(visual.props?.validation).toMatchObject({ issues: [issue] });
  });

  // A base configuration that the file inherits changes the result, and
  // the definition of the file, without a change of its text.
  it('validates the saved spec again when its definition changes', async () => {
    const result = (env: string) => ({
      data: {
        valid: true,
        errors: [],
        issues: [],
        referenceScope: { params: [], consts: [], env: [env], secrets: [] },
      },
    });
    mocks.post.mockResolvedValueOnce(result('OLD'));
    const view = await renderSpec();
    await settle();

    mocks.post.mockResolvedValueOnce(result('NEW'));
    mocks.useQuery.mockReturnValue(
      specData({
        dag: { name: 'example', steps: [{ name: 'extract' }], env: ['NEW=1'] },
      })
    );
    view.rerender(specTree({ keyboardActive: true }));
    await settle();

    expect(mocks.post).toHaveBeenCalledTimes(2);
    expect(visual.props?.validation).toMatchObject({
      referenceScope: { env: ['NEW'] },
    });
  });

  it('gives the reference scope to the YAML completion', async () => {
    const referenceScope = {
      params: [{ name: 'region', reference: '${params.region}' }],
      consts: [],
      env: [],
      secrets: [],
      steps: [],
    };
    mocks.post.mockResolvedValue({
      data: { valid: true, errors: [], issues: [], referenceScope },
    });
    await renderSpec();
    await settle();

    const state = mocks.editorProps.current.referenceState?.();
    expect(state?.scope).toEqual(referenceScope);
    expect(state?.model?.text).toBe(savedSpec);
  });

  // Validation loads the text it is sent, which takes the right to write, so
  // a reader takes the scope that comes with the saved spec.
  it('gives a reader the reference scope of the saved spec', async () => {
    const referenceScope = {
      params: [{ name: 'region', reference: '${params.region}' }],
      consts: [],
      env: [],
      secrets: [],
      steps: [],
    };
    mocks.canWrite = false;
    mocks.useQuery.mockReturnValue(specData({ referenceScope }));
    await renderSpec();
    await settle();

    expect(mocks.post).not.toHaveBeenCalled();
    expect(visual.props?.validation).toMatchObject({ referenceScope });
  });

  it('gives a read-only editor to readers', async () => {
    mocks.canWrite = false;
    await renderSpec();

    expect(visual.props?.editable).toBe(false);
    expect(screen.getByLabelText('DAG spec')).toHaveAttribute('readonly');
    expect(
      screen.queryByRole('button', { name: /^save$/i })
    ).not.toBeInTheDocument();
  });

  // The YAML drawer marks a read-only file with the lock of the YAML panel.
  it('marks the YAML drawer of a reader with a lock, and not a writer', async () => {
    await renderSpec();
    expect(screen.queryByTestId('readonly-marker')).toBeNull();
    cleanup();

    mocks.canWrite = false;
    await renderSpec();
    expect(screen.getByTestId('readonly-marker')).toHaveAccessibleName(
      'Read-only'
    );
  });

  // parity:test-ve-save-draft (save diff)
  it('shows the YAML diff before it saves', async () => {
    await renderSpec();
    fireEvent.click(screen.getByText('Visual edit'));

    fireEvent.click(screen.getByRole('button', { name: /^save$/i }));
    await settle();
    const review = screen.getByRole('dialog', { name: 'Review changes' });
    expect(within(review).getByTestId('diff-edited')).toHaveTextContent(
      '# visual'
    );
    expect(mocks.put).not.toHaveBeenCalled();

    await act(async () => {
      fireEvent.click(within(review).getByText('Confirm save'));
    });
    expect(mocks.put).toHaveBeenCalledOnce();
    expect(mocks.put.mock.calls[0]?.[1].body.spec).toBe(
      savedSpec + '# visual\n'
    );
    expect(
      screen.queryByRole('dialog', { name: 'Review changes' })
    ).not.toBeInTheDocument();
  });

  // A reader of the unsaved context saves in order to run: no diff is shown.
  it('saves for the unsaved context without the diff', async () => {
    await renderSpec();
    fireEvent.click(screen.getByText('Visual edit'));

    let saved = false;
    await act(async () => {
      saved = await mocks.contextSave.current!();
    });

    expect(saved).toBe(true);
    expect(
      screen.queryByRole('dialog', { name: 'Review changes' })
    ).not.toBeInTheDocument();
    expect(mocks.put.mock.calls[0]?.[1].body.spec).toBe(
      savedSpec + '# visual\n'
    );
    expect(dagContextValue.refresh).toHaveBeenCalledOnce();
  });

  it('tells the unsaved context that a refused save saved nothing', async () => {
    mocks.put.mockResolvedValueOnce({ data: { errors: ['steps: bad'] } });
    await renderSpec();
    fireEvent.click(screen.getByText('Visual edit'));

    let saved = true;
    await act(async () => {
      saved = await mocks.contextSave.current!();
    });

    expect(saved).toBe(false);
    expect(mocks.showError).toHaveBeenCalledWith(
      'The spec was not saved',
      undefined,
      'Validation errors',
      ['steps: bad']
    );
    expect(dagContextValue.refresh).not.toHaveBeenCalled();
  });

  it('sends no text with a syntax error for the unsaved context', async () => {
    await renderSpec();
    fireEvent.change(screen.getByLabelText('DAG spec'), {
      target: { value: 'steps:\n  - name: b\n   command: [unclosed' },
    });

    let saved = true;
    await act(async () => {
      saved = await mocks.contextSave.current!();
    });

    expect(saved).toBe(false);
    expect(mocks.put).not.toHaveBeenCalled();
    expect(mocks.showToast).toHaveBeenCalledWith(
      'Fix the YAML syntax error before you save',
      { variant: 'error' }
    );
  });

  it('offers no save to the unsaved context for a reader', async () => {
    mocks.canWrite = false;
    await renderSpec();

    expect(mocks.contextSave.current).toBeNull();
  });

  // In the graph zone the node view (z-60) is over the page: the diff goes above it.
  it('raises the diff above the node view in the graph zone', async () => {
    render(
      <PanelPlacementProvider value="zone">
        {specTree({})}
      </PanelPlacementProvider>
    );
    await settle();
    fireEvent.click(screen.getByText('Visual edit'));
    fireEvent.click(screen.getByRole('button', { name: /^save$/i }));
    await settle();
    expect(screen.getByRole('dialog', { name: 'Review changes' })).toHaveClass(
      'z-[80]'
    );
  });

  it('keeps the diff on the default layer outside the graph zone', async () => {
    await renderSpec();
    fireEvent.click(screen.getByText('Visual edit'));
    fireEvent.click(screen.getByRole('button', { name: /^save$/i }));
    await settle();
    expect(screen.getByRole('dialog', { name: 'Review changes' })).toHaveClass(
      'z-50'
    );
  });

  it('opens the diff on Ctrl+S and saves nothing on cancel', async () => {
    await renderSpec();
    fireEvent.click(screen.getByText('Visual edit'));

    fireEvent.keyDown(document, { key: 's', ctrlKey: true });
    await settle();
    fireEvent.click(screen.getByText('Cancel review'));

    expect(mocks.put).not.toHaveBeenCalled();
    expect(
      screen.queryByRole('dialog', { name: 'Review changes' })
    ).not.toBeInTheDocument();
  });

  // A file opened beside the graph is such a modal: its Ctrl+S is its own.
  it('leaves Ctrl+S to a modal over the editor', async () => {
    await renderSpec();
    fireEvent.click(screen.getByText('Visual edit'));
    const modal = render(
      <Dialog open>
        <DialogContent aria-describedby={undefined}>
          <DialogTitle>Beside the graph</DialogTitle>
        </DialogContent>
      </Dialog>
    );

    fireEvent.keyDown(document, { key: 's', ctrlKey: true });
    await settle();
    // By text: the modal hides the page from the role queries.
    expect(screen.queryByText('Cancel review')).not.toBeInTheDocument();

    modal.unmount();
    fireEvent.keyDown(document, { key: 's', ctrlKey: true });
    await settle();
    expect(screen.getByText('Cancel review')).toBeInTheDocument();
  });

  // A maximized right column makes the graph inert, and the YAML editor in
  // the column still saves with the key.
  it('saves with Ctrl+S while the graph is inert under the column', async () => {
    const view = await renderSpec();
    fireEvent.click(screen.getByText('Visual edit'));
    view.container.setAttribute('inert', '');

    fireEvent.keyDown(document, { key: 's', ctrlKey: true });
    await settle();
    expect(screen.getByText('Cancel review')).toBeInTheDocument();
  });

  // Ctrl+S in a form field of a clean document saves what the field holds,
  // which reaches the text only on blur.
  it('takes the text of the focused form field on Ctrl+S', async () => {
    await renderSpec();
    const field = screen.getByLabelText('Form field');
    field.focus();
    fireEvent.change(field, { target: { value: 'typed' } });

    fireEvent.keyDown(field, { key: 's', ctrlKey: true });
    await settle();

    expect(screen.getByTestId('diff-edited')).toHaveTextContent('# typed');
  });

  it('gives the visual editor the harnesses of the document', async () => {
    mocks.useQuery.mockReturnValue(
      specData({
        spec: 'harnesses:\n  team-agent:\n    binary: team-agent\nsteps:\n  - action: harness.run\n    with:\n      prompt: Write tests\n',
      })
    );
    await renderSpec();

    expect(visual.props?.harnesses).toEqual(['team-agent']);
  });

  // The step form shows a connection picker only with the editor's list.
  it('gives the visual editor the connections of the document', async () => {
    const connections: EditorConnections = {
      state: 'ready',
      list: [
        connectionHint({
          name: 'github',
          provider: ConnectionProviderName.oauth2,
          status: ConnectionStatus.connected,
          tools: { state: 'none' },
        }),
      ],
      refresh: vi.fn(),
      readTools: vi.fn(),
    };
    mocks.connections = connections;
    mocks.useQuery.mockReturnValue(specData());
    await renderSpec();

    expect(visual.props?.connections).toBe(connections);
  });

  // An agent DAG is edited on the same canvas as every other DAG.
  it('shows an agent DAG in the visual editor, like any other', async () => {
    mocks.useQuery.mockReturnValue(
      specData({
        dag: { name: 'example', type: 'agent', steps: [{ name: 'plan' }] },
      })
    );
    await renderSpec();

    expect(screen.getByTestId('visual-editor-mock')).toBeInTheDocument();
    expect(visual.props?.editable).toBe(true);
    // Its tasks and actions are in the workflow panel.
    expect(screen.getByTestId('preview-graph')).toHaveTextContent('plan');
    fireEvent.click(screen.getByText('Toggle YAML'));
    expect(screen.getByLabelText('DAG spec')).toBeVisible();
  });

  it('validates the saved spec of an agent DAG for the canvas', async () => {
    mocks.useQuery.mockReturnValue(
      specData({ dag: { name: 'example', type: 'agent', steps: [] } })
    );
    await renderSpec();
    await settle();

    expect(mocks.post).toHaveBeenCalledWith('/dags/validate', {
      params: { query: { remoteNode: 'local' } },
      body: { spec: savedSpec, name: 'example.yaml' },
    });
  });

  // parity:spec-document-selector
  describe('files with several documents', () => {
    const localDags = [
      {
        name: 'child',
        dag: { name: 'child', steps: [{ name: 'load' }] },
        errors: [],
      },
    ];

    it('offers the parent and the sub-DAGs in the DAG list', async () => {
      await renderSpec({ localDags });

      fireEvent.keyDown(screen.getByRole('button', { name: /^DAG list:/ }), {
        key: 'Enter',
      });
      const tabs = screen.getAllByRole('menuitemradio');
      expect(tabs.map((tab) => tab.textContent)).toEqual([
        'examplemain',
        'child',
      ]);
      expect(tabs[0]).toHaveAttribute('aria-checked', 'true');
      expect(screen.getByTestId('visual-editor-mock')).toBeInTheDocument();
    });

    it('shows a sub-DAG as a read-only canvas, with its step details', async () => {
      await renderSpec({ localDags });

      fireEvent.keyDown(screen.getByRole('button', { name: /^DAG list:/ }), {
        key: 'Enter',
      });
      fireEvent.click(screen.getByRole('menuitemradio', { name: 'child' }));
      await settle();

      expect(
        screen.queryByTestId('visual-editor-mock')
      ).not.toBeInTheDocument();
      expect(screen.getByTestId('details-canvas')).toHaveTextContent('load');
      // The DAG list and the YAML button stay in the canvas toolbar.
      fireEvent.keyDown(screen.getByRole('button', { name: /^DAG list:/ }), {
        key: 'Enter',
      });
      expect(
        screen.getByRole('menuitemradio', { name: 'child' })
      ).toHaveAttribute('aria-checked', 'true');
      fireEvent.keyDown(screen.getByRole('menu'), { key: 'Escape' });
      fireEvent.click(screen.getByText('Pick load'));
      expect(screen.getByTestId('step-drawer')).toHaveTextContent('load');
    });

    // The controls do not jump when a sub-DAG is picked: the DAG list first,
    // the actions last, as for the parent.
    it('keeps the toolbar order of the parent in a sub-DAG', async () => {
      await renderSpec({ localDags });
      fireEvent.keyDown(screen.getByRole('button', { name: /^DAG list:/ }), {
        key: 'Enter',
      });
      fireEvent.click(screen.getByRole('menuitemradio', { name: 'child' }));
      await settle();

      const toolbar = within(screen.getByTestId('details-canvas'));
      const order = [
        toolbar.getByRole('button', { name: /^DAG list:/ }),
        toolbar.getByRole('button', { name: 'YAML' }),
        toolbar.getByRole('button', { name: 'Save' }),
      ];
      order.slice(1).forEach((control, index) => {
        expect(
          order[index]!.compareDocumentPosition(control) &
            Node.DOCUMENT_POSITION_FOLLOWING
        ).toBeTruthy();
      });
    });

    // The parent shows YAML as an icon that it presses while the panel is
    // open: a sub-DAG had a text button instead.
    it('gives a sub-DAG the YAML icon of the parent', async () => {
      await renderSpec({ localDags });
      fireEvent.keyDown(screen.getByRole('button', { name: /^DAG list:/ }), {
        key: 'Enter',
      });
      fireEvent.click(screen.getByRole('menuitemradio', { name: 'child' }));
      await settle();

      const yaml = within(screen.getByTestId('details-canvas')).getByRole(
        'button',
        { name: 'YAML' }
      );
      // An icon: the name is its label, not a text.
      expect(yaml.textContent?.trim()).toBe('');
      expect(yaml).toHaveAttribute('aria-pressed', 'false');
      fireEvent.click(yaml);
      expect(yaml).toHaveAttribute('aria-pressed', 'true');
    });

    // The YAML of the drawer is the whole file: its edits need Save here.
    it('keeps Save in the toolbar of a sub-DAG, and Copy in the YAML panel', async () => {
      await renderSpec({ localDags });
      fireEvent.keyDown(screen.getByRole('button', { name: /^DAG list:/ }), {
        key: 'Enter',
      });
      fireEvent.click(screen.getByRole('menuitemradio', { name: 'child' }));
      await settle();
      const toolbar = screen.getByTestId('details-canvas');

      const save = within(toolbar).getByRole('button', { name: 'Save' });
      expect(
        within(toolbar).queryByRole('button', { name: /Copy YAML|Discard/ })
      ).not.toBeInTheDocument();
      expect(
        screen.getByRole('button', { name: 'Copy YAML', hidden: true })
      ).toBeInTheDocument();
      expect(save).toBeDisabled();

      fireEvent.change(screen.getByLabelText('DAG spec'), {
        target: { value: savedSpec + '# edited' },
      });
      expect(save).toBeEnabled();
    });

    // The editor of the parent comes back when the picked sub-DAG is
    // renamed or removed in the file.
    it.each([
      ['renamed', [{ ...localDags[0]!, name: 'renamed' }]],
      ['removed', []],
    ])('falls back to the parent when the sub-DAG is %s', async (_, next) => {
      const view = await renderSpec({ localDags });
      fireEvent.keyDown(screen.getByRole('button', { name: /^DAG list:/ }), {
        key: 'Enter',
      });
      fireEvent.click(screen.getByRole('menuitemradio', { name: 'child' }));
      await settle();

      view.rerender(specTree({ localDags: next }));
      await settle();

      expect(screen.getByTestId('visual-editor-mock')).toBeInTheDocument();
      expect(screen.getByRole('button', { name: 'Save' })).toBeInTheDocument();
    });

    // The form of a step leaves with the visual editor of the parent.
    it('shows the YAML of the whole file after a switch from a step form', async () => {
      await renderSpec({ localDags });
      fireEvent.click(screen.getByText('Toggle YAML'));
      fireEvent.click(screen.getByText('Open form'));
      expect(screen.getByLabelText('DAG spec')).not.toBeVisible();

      fireEvent.keyDown(screen.getByRole('button', { name: /^DAG list:/ }), {
        key: 'Enter',
      });
      fireEvent.click(screen.getByRole('menuitemradio', { name: 'child' }));
      await settle();

      expect(screen.getByLabelText('DAG spec')).toBeVisible();
      expect(
        screen.getByRole('button', { name: 'Format YAML' })
      ).toBeInTheDocument();
    });

    // A sub-DAG tab shows one document of the file: its revert puts back
    // that document only, and leaves a change of the parent that the tab
    // does not show.
    it('reverts only the document of a sub-DAG', async () => {
      const child = 'name: child\nsteps:\n  - name: load\n    run: echo load\n';
      const twoDocs = `${savedSpec}---\n${child}`;
      mocks.useQuery.mockReturnValue(specData({ spec: twoDocs }));
      await renderSpec({ localDags });
      const editor = screen.getByLabelText('DAG spec');
      const parentEdit = twoDocs.replace('echo hello', 'echo bye');
      fireEvent.change(editor, { target: { value: parentEdit } });
      fireEvent.keyDown(screen.getByRole('button', { name: /^DAG list:/ }), {
        key: 'Enter',
      });
      fireEvent.click(screen.getByRole('menuitemradio', { name: 'child' }));
      await settle();

      // Only the parent changed: the sub-DAG has nothing to revert.
      expect(visual.props?.revertable).toBe(false);

      fireEvent.change(editor, {
        target: { value: parentEdit.replace('echo load', 'echo unload') },
      });
      expect(visual.props?.revertable).toBe(true);
      act(() => visual.props?.onRevertToSave?.());

      expect(screen.getByLabelText('DAG spec')).toHaveValue(parentEdit);
    });

    // A save marks its text as saved before the server sends it back: a
    // sub-DAG just saved has nothing to revert.
    it('has nothing to revert in a sub-DAG just saved', async () => {
      const child = 'name: child\nsteps:\n  - name: load\n    run: echo load\n';
      const twoDocs = `${savedSpec}---\n${child}`;
      mocks.useQuery.mockReturnValue(specData({ spec: twoDocs }));
      await renderSpec({ localDags });
      fireEvent.change(screen.getByLabelText('DAG spec'), {
        target: { value: twoDocs.replace('echo load', 'echo unload') },
      });
      fireEvent.keyDown(screen.getByRole('button', { name: /^DAG list:/ }), {
        key: 'Enter',
      });
      fireEvent.click(screen.getByRole('menuitemradio', { name: 'child' }));
      await settle();
      expect(visual.props?.revertable).toBe(true);

      await clickSave();
      await settle();

      expect(mocks.put).toHaveBeenCalledOnce();
      expect(visual.props?.revertable).toBe(false);
    });

    it('shows no DAG list for a file with one document', async () => {
      await renderSpec();

      expect(
        screen.queryByRole('button', { name: /^DAG list:/ })
      ).not.toBeInTheDocument();
    });
  });
});

// parity:test-ve-save-draft (with the save diff and conflict tests above)
describe('DAGSpec draft recovery', () => {
  const draftKey = 'dagu:draft:local:example.yaml';

  it('restores an unsaved draft on request', async () => {
    const draftText = savedSpec + '# draft\n';
    localStorage.setItem(
      draftKey,
      JSON.stringify({ text: draftText, savedAt: Date.UTC(2026, 0, 2) })
    );
    await renderSpec();

    const banner = screen.getByRole('status', { name: 'Unsaved draft' });
    expect(banner).toHaveTextContent('Restore unsaved draft from');
    fireEvent.click(within(banner).getByRole('button', { name: 'Restore' }));

    expect(screen.getByLabelText('DAG spec')).toHaveValue(draftText);
    expect(
      screen.queryByRole('status', { name: 'Unsaved draft' })
    ).not.toBeInTheDocument();
  });

  // Two namespaces may each have a workflow of the same file name.
  it('offers only the draft of the selected namespace', async () => {
    const draftText = savedSpec + '# infra draft\n';
    localStorage.setItem(
      draftKey,
      JSON.stringify({ text: savedSpec + '# default draft\n', savedAt: 1 })
    );
    localStorage.setItem(
      'dagu:draft:local:infra/example.yaml',
      JSON.stringify({ text: draftText, savedAt: 1 })
    );
    render(
      <NamespaceContext.Provider
        value={{
          namespaces: [],
          loaded: true,
          error: null,
          namespace: 'infra',
          selectNamespace: () => undefined,
          refresh: () => undefined,
        }}
      >
        {specTree()}
      </NamespaceContext.Provider>
    );
    await settle();

    const banner = screen.getByRole('status', { name: 'Unsaved draft' });
    fireEvent.click(within(banner).getByRole('button', { name: 'Restore' }));
    expect(screen.getByLabelText('DAG spec')).toHaveValue(draftText);
  });

  it('discards an unsaved draft', async () => {
    localStorage.setItem(
      draftKey,
      JSON.stringify({ text: savedSpec + '# draft\n', savedAt: 1 })
    );
    await renderSpec();

    const banner = screen.getByRole('status', { name: 'Unsaved draft' });
    fireEvent.click(within(banner).getByRole('button', { name: 'Discard' }));

    expect(screen.getByLabelText('DAG spec')).toHaveValue(savedSpec);
    expect(localStorage.getItem(draftKey)).toBeNull();
  });

  it('offers no draft that equals the saved spec', async () => {
    localStorage.setItem(
      draftKey,
      JSON.stringify({ text: savedSpec, savedAt: 1 })
    );
    await renderSpec();

    expect(
      screen.queryByRole('status', { name: 'Unsaved draft' })
    ).not.toBeInTheDocument();
  });

  it('stores the hash of the saved spec with the draft', async () => {
    const sha = 'a'.repeat(64);
    mocks.useQuery.mockReturnValue(specData({ sha256: sha }));
    const view = await renderSpec();
    fireEvent.change(screen.getByLabelText('DAG spec'), {
      target: { value: savedSpec + '# draft\n' },
    });
    view.unmount();

    expect(JSON.parse(localStorage.getItem(draftKey) ?? '{}')).toMatchObject({
      text: savedSpec + '# draft\n',
      baseSha256: sha,
    });
  });

  it('stores no hash while a newer version waits in the conflict dialog', async () => {
    mocks.useQuery.mockReturnValue(specData({ sha256: 'a'.repeat(64) }));
    const view = await renderSpec();
    const editor = screen.getByLabelText('DAG spec');
    fireEvent.change(editor, { target: { value: savedSpec + '# mine\n' } });

    mocks.useQuery.mockReturnValue(
      specData({ spec: savedSpec + '# theirs\n', sha256: 'b'.repeat(64) })
    );
    fireEvent.change(editor, { target: { value: savedSpec + '# mine!\n' } });
    expect(screen.getByRole('dialog')).toHaveTextContent('External Changes');
    view.unmount();

    const stored = JSON.parse(localStorage.getItem(draftKey) ?? '{}');
    expect(stored.text).toBe(savedSpec + '# mine!\n');
    expect(stored).not.toHaveProperty('baseSha256');
  });

  // A draft of an older version would replace the newer one on save: the
  // restore asks first, as for a change on disk during an edit.
  describe('of an older version', () => {
    const draftText = savedSpec + '# draft\n';

    beforeEach(() => {
      localStorage.setItem(
        draftKey,
        JSON.stringify({
          text: draftText,
          savedAt: 1,
          baseSha256: 'a'.repeat(64),
        })
      );
      mocks.useQuery.mockReturnValue(specData({ sha256: 'b'.repeat(64) }));
    });

    const restore = () =>
      fireEvent.click(
        within(screen.getByRole('status', { name: 'Unsaved draft' })).getByRole(
          'button',
          { name: 'Restore' }
        )
      );

    it('restores the draft only when the newer version is ignored', async () => {
      await renderSpec();
      restore();

      expect(screen.getByRole('dialog')).toHaveTextContent('External Changes');
      expect(screen.getByLabelText('DAG spec')).toHaveValue(savedSpec);

      fireEvent.click(screen.getByRole('button', { name: 'Ignore' }));
      expect(screen.getByLabelText('DAG spec')).toHaveValue(draftText);
      expect(screen.queryByRole('dialog')).not.toBeInTheDocument();
    });

    it('keeps the newer version and drops the draft on reload', async () => {
      await renderSpec();
      restore();
      fireEvent.click(screen.getByRole('button', { name: 'Discard & Reload' }));

      expect(screen.getByLabelText('DAG spec')).toHaveValue(savedSpec);
      expect(localStorage.getItem(draftKey)).toBeNull();
      expect(
        screen.queryByRole('status', { name: 'Unsaved draft' })
      ).not.toBeInTheDocument();
    });
  });
});

// A lazy editor renders nothing at first, and React holds the reveal of a
// boundary that showed its fallback for up to 300 ms.
describe('DAGSpec first render', () => {
  it('shows the visual editor in its first render', () => {
    render(specTree());
    expect(screen.getByTestId('visual-editor-mock')).toBeInTheDocument();
  });
});

// A schema that changes is compiled again by the checks of the steps, at
// about 90 ms: the editor builds its schema once, with the calendars.
describe('DAGSpec editor schema', () => {
  it('builds the schema once, when the calendars have come', async () => {
    schemaMock.schema = { type: 'object', definitions: {} };
    // The calendars come later, as a request that answers.
    const calendars = {
      value: undefined as unknown,
      listeners: new Set<() => void>(),
    };
    mocks.useQuery.mockImplementation((path: string) => {
      if (path !== '/calendars') return specData();
      // The mock runs as the hook that it stands for.
      const data = React.useSyncExternalStore(
        (listener) => {
          calendars.listeners.add(listener);
          return () => calendars.listeners.delete(listener);
        },
        () => calendars.value
      );
      return { data, error: undefined, isLoading: false };
    });
    await renderSpec();
    expect(schemaMock.builds).toEqual([]);

    act(() => {
      calendars.value = { calendars: [{ name: 'nightly' }] };
      calendars.listeners.forEach((listener) => listener());
    });
    await settle();

    expect(schemaMock.builds).toHaveLength(1);
    expect(schemaMock.builds[0]?.[4]).toEqual(['nightly']);
  });
});

// A blank line, a trailing space or a line end style is no change of the
// document: Save, Revert and the unsaved state follow the document.
describe('DAGSpec semantic dirty state', () => {
  const save = () => screen.getByRole('button', { name: /^save$/i });

  it('keeps Save off after a blank line, a trailing space or CRLF', async () => {
    await renderSpec();
    const editor = screen.getByLabelText('DAG spec');

    for (const value of [
      savedSpec + '\n',
      savedSpec + '\n\n\n',
      savedSpec.replace('extract', 'extract   '),
      savedSpec.replace('steps:', '\nsteps:'),
      savedSpec.replace(/\n/g, '\r\n'),
    ]) {
      fireEvent.change(editor, { target: { value } });
      expect(save()).toBeDisabled();
      expect(visual.props?.isDirty).toBe(false);
    }
  });

  it('turns Save on for a comment or a value, and off again when it is undone', async () => {
    await renderSpec();
    const editor = screen.getByLabelText('DAG spec');

    fireEvent.change(editor, { target: { value: savedSpec + '# note\n' } });
    expect(save()).toBeEnabled();
    expect(visual.props?.isDirty).toBe(true);

    fireEvent.change(editor, { target: { value: savedSpec + '\n' } });
    expect(save()).toBeDisabled();

    fireEvent.change(editor, {
      target: { value: savedSpec.replace('echo hello', 'echo bye') },
    });
    expect(save()).toBeEnabled();
  });

  it('does not tell the host that the file changed', async () => {
    const states: boolean[] = [];
    await renderSpec({
      onEditorStateChange: (state) => states.push(state.dirty),
    });
    fireEvent.change(screen.getByLabelText('DAG spec'), {
      target: { value: savedSpec + '\n\n' },
    });
    expect(states.every((dirty) => !dirty)).toBe(true);
  });

  it('does not offer a draft that only differs by blank lines', async () => {
    localStorage.setItem(
      'dagu:draft:local:example.yaml',
      JSON.stringify({ text: savedSpec + '\n\n', savedAt: 1 })
    );
    await renderSpec();
    expect(
      screen.queryByRole('status', { name: 'Unsaved draft' })
    ).not.toBeInTheDocument();
  });
});

describe('DAGSpec text tools', () => {
  const messy =
    'steps:\n  - run: echo hello\n    name: extract\nname: example\n';
  const tool = (name: string) =>
    screen.getByRole('button', { name, hidden: true });

  it('formats the file with the canonical order, and the Save button follows', async () => {
    mocks.useQuery.mockReturnValue(specData({ spec: messy }));
    await renderSpec();

    fireEvent.click(tool('Format YAML'));

    expect(screen.getByLabelText('DAG spec')).toHaveValue(
      'name: example\n\nsteps:\n  - name: extract\n    run: echo hello\n'
    );
    expect(screen.getByRole('button', { name: /^save$/i })).toBeEnabled();
  });

  // Formatting would change nothing: the button is off, with the reason in
  // its title, and formats again after an edit.
  it('turns the format button off when the file is already formatted', async () => {
    mocks.useQuery.mockReturnValue(
      specData({ spec: 'name: example\n\nsteps:\n  - name: a\n    run: x\n' })
    );
    await renderSpec();

    expect(tool('Format YAML')).toBeDisabled();
    expect(tool('Format YAML')).toHaveAttribute(
      'title',
      'The YAML is already formatted'
    );
    fireEvent.change(screen.getByLabelText('DAG spec'), {
      target: {
        value: 'name:   example\n\nsteps:\n  - name: a\n    run: x\n',
      },
    });
    await waitFor(() => expect(tool('Format YAML')).toBeEnabled());
  });

  it('does not format a text with a syntax error', async () => {
    await renderSpec();
    fireEvent.change(screen.getByLabelText('DAG spec'), {
      target: { value: 'steps:\n  - name: b\n   command: [unclosed' },
    });
    expect(tool('Format YAML')).toBeDisabled();
  });

  it('has the quick fixes of every step in one button', async () => {
    const issue = (index: number, name: string) => ({
      severity: 'error',
      source: 'build',
      message: NO_ID_MESSAGE,
      stepPath: `steps[${index}]`,
      stepName: name,
    });
    const spec =
      'steps:\n  - name: one\n    run: echo 1\n  - name: two\n    run: echo 2\n';
    mocks.useQuery.mockReturnValue(specData({ spec }));
    mocks.post.mockResolvedValue({
      data: {
        valid: false,
        errors: [NO_ID_MESSAGE],
        issues: [issue(0, 'one'), issue(1, 'two')],
        dag: { name: 'example', steps: [{ name: 'one' }, { name: 'two' }] },
      },
    });
    await renderSpec();
    await waitFor(() => expect(tool('Apply all quick fixes')).toBeEnabled());

    fireEvent.click(tool('Apply all quick fixes'));

    expect(screen.getByLabelText('DAG spec')).toHaveValue(
      'steps:\n  - name: one\n    id: one\n    run: echo 1\n  - name: two\n    id: two\n    run: echo 2\n'
    );
  });

  it('turns the wand off when no quick fix exists', async () => {
    await renderSpec();
    expect(tool('Apply all quick fixes')).toBeDisabled();
    expect(tool('Apply all quick fixes')).toHaveAttribute(
      'title',
      'No quick fix to apply'
    );
  });

  it('has no text tool for a reader', async () => {
    mocks.canWrite = false;
    await renderSpec();
    expect(
      screen.queryByRole('button', { name: 'Format YAML', hidden: true })
    ).not.toBeInTheDocument();
  });
});

describe('DAGSpec draft offer on the canvas', () => {
  it('gives the card to the visual editor, and puts nothing above it', async () => {
    localStorage.setItem(
      'dagu:draft:local:example.yaml',
      JSON.stringify({ text: savedSpec + '# draft\n', savedAt: 1 })
    );
    await renderSpec();

    expect(visual.props?.canvasOverlay).toBeTruthy();
    const card = screen.getByRole('status', { name: 'Unsaved draft' });
    expect(screen.getByTestId('visual-editor-mock')).toContainElement(card);
  });

  it('gives no card without a draft, or to a reader', async () => {
    await renderSpec();
    expect(visual.props?.canvasOverlay).toBeUndefined();
    cleanup();

    localStorage.setItem(
      'dagu:draft:local:example.yaml',
      JSON.stringify({ text: savedSpec + '# draft\n', savedAt: 1 })
    );
    mocks.canWrite = false;
    await renderSpec();
    expect(visual.props?.canvasOverlay).toBeUndefined();
  });
});

// parity:spec-live-sse
describe('DAGSpec live spec', () => {
  it('takes the spec from the DAG events and polls only without them', async () => {
    // DAGSpec is memoized and the stream state is a mock: a changed prop
    // renders it again, as an event of the real stream renders SpecLiveSync.
    let turn = 0;
    const eventTree = () => specTree({ keyboardActive: turn++ % 2 === 1 });
    const sha = 'a'.repeat(64);
    const mutate = vi.fn();
    mocks.useQuery.mockReturnValue({ ...specData({ sha256: sha }), mutate });
    sse.state = connected(null);
    const view = await renderSpec();
    // The spec query, among the other queries of the page.
    const lastQuery = () => {
      const calls = mocks.useQuery.mock.calls.filter(
        (call: unknown[]) => call[0] === '/dags/{fileName}/spec'
      );
      return calls[calls.length - 1] ?? [];
    };

    expect(sse.args).toEqual(['example.yaml', true, 'local']);
    expect(lastQuery()[0]).toBe('/dags/{fileName}/spec');
    expect(lastQuery()[2]).toMatchObject({
      refreshInterval: 0,
      revalidateIfStale: false,
      revalidateOnFocus: false,
    });

    // An event goes into the cache without a request. The hash stays only
    // while the text is the same.
    const dag = { name: 'example', steps: [{ name: 'extract' }] };
    sse.state = connected({ dag, errors: [], spec: savedSpec });
    view.rerender(eventTree());
    expect(mutate).toHaveBeenLastCalledWith(
      {
        dag,
        errors: [],
        warnings: [],
        valueReferenceNotices: [],
        spec: savedSpec,
        sha256: sha,
      },
      { revalidate: false }
    );
    const next = savedSpec + '# from disk\n';
    sse.state = connected({ dag, errors: ['e'], warnings: ['w'], spec: next });
    view.rerender(eventTree());
    expect(mutate).toHaveBeenLastCalledWith(
      {
        dag,
        errors: ['e'],
        warnings: ['w'],
        valueReferenceNotices: [],
        spec: next,
        sha256: undefined,
      },
      { revalidate: false }
    );

    // An event without the spec leaves the cache as it is.
    mutate.mockClear();
    sse.state = connected({ dag, errors: [] });
    view.rerender(eventTree());
    expect(mutate).not.toHaveBeenCalled();

    // Without the stream, the spec is polled every 2 s.
    sse.state = {
      ...connected(null),
      isConnected: false,
      shouldUseFallback: true,
    };
    view.rerender(eventTree());
    expect(lastQuery()[2]).toMatchObject({
      refreshInterval: 2000,
      revalidateIfStale: true,
      revalidateOnFocus: true,
    });
    sse.state = { ...connected(null), isConnected: false };
    view.rerender(eventTree());
    expect(lastQuery()[2]).toMatchObject({ refreshInterval: 2000 });
    expect(mutate).not.toHaveBeenCalled();
  });
});
