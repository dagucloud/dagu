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
import { describe, expect, it, vi } from 'vitest';
import {
  NodeStatus,
  NodeStatusLabel,
  Status,
  StatusLabel,
  type components,
} from '@/api/v1/schema';
import { SubRunOpenProvider } from '@/features/dags/components/common/SubRunStackModal';
import type * as StepActions from '../../step/useStepRunActions';
import { SubRunView } from '../SubRunView';
import { loadLazy } from '@/test/loadLazy';

type DAGRunDetails = components['schemas']['DAGRunDetails'];
type Node = components['schemas']['Node'];

vi.mock('@/contexts/RemoteNodeContext', () => ({
  useRemoteNode: () => 'local',
}));
const copyText = vi.hoisted(() => vi.fn());
vi.mock('@/lib/clipboard', () => ({ copyText }));
vi.mock('@/contexts/ConfigContext', () => ({
  useConfig: () => ({ basePath: '/' }),
}));
vi.mock('@/features/dag-runs/components/common/RunMetaLine', () => ({
  RunMetaLine: () => null,
}));
vi.mock('@/features/dags/components/dag-execution/StepLog', () => ({
  default: ({
    stepName,
    stream,
    dagRunId,
  }: {
    stepName: string;
    stream?: string;
    dagRunId: string;
  }) => (
    <div data-testid="step-log" data-stream={stream} data-holder={dagRunId}>
      {stepName}
    </div>
  ),
}));
const command = vi.hoisted(() => vi.fn());
vi.mock('../../step/useStepRunActions', async (importOriginal) => {
  const original = await importOriginal<typeof StepActions>();
  return {
    ...original,
    useStepRunActions: ({ holder }: { holder: DAGRunDetails }) => {
      const subRuns = original.useStepSubRunsOpener();
      const node = (step: string) =>
        holder.nodes.find((n) => n.step.name === step);
      return {
        can: (step: string) => ({
          retry: true,
          setStatus: true,
          subRuns: !!node(step)?.subRuns?.length,
        }),
        retryStep: (step: string) => command('retry', holder.dagRunId, step),
        setStatus: (step: string) => command('status', holder.dagRunId, step),
        openSubRun: (step: string) => subRuns.open(node(step)!, holder),
        dialogs: subRuns.picker,
      };
    },
  };
});
// The facts and the actions of a step have their own tests: here they show
// what the view gives them.
vi.mock('../../step/StepFacts', () => ({
  StepFacts: ({
    target,
    holder,
    onOpenLogs,
  }: {
    target: { step: string; subRun?: { subDAGRunId: string } };
    holder: { dagRunId: string };
    onOpenLogs(t: { step: string; stream: string }): void;
  }) => (
    <div data-testid="step-facts" data-holder={holder.dagRunId}>
      {target.step} in {target.subRun?.subDAGRunId}
      <button
        type="button"
        onClick={() => onOpenLogs({ step: target.step, stream: 'stderr' })}
      >
        View stderr
      </button>
    </div>
  ),
}));
// The record of the run: each view shows the run that it gets.
vi.mock('@/features/dags/components/visualization/TimelineChart', () => ({
  default: ({ status }: { status: { dagRunId: string } }) => (
    <div data-testid="activity">timeline of {status.dagRunId}</div>
  ),
}));
vi.mock('@/features/dags/components/dag-execution/ExecutionLog', () => ({
  default: ({ dagRunId }: { dagRunId: string }) => (
    <div data-testid="activity">log of {dagRunId}</div>
  ),
}));
vi.mock('@/features/dags/components/artifacts/ArtifactsTab', () => ({
  default: ({ dagRun }: { dagRun: { dagRunId: string } }) => (
    <div data-testid="activity">artifacts of {dagRun.dagRunId}</div>
  ),
}));
vi.mock('@/features/dags/components/dag-editor/DAGSpecReadOnly', () => ({
  default: ({
    dagRunId,
    subDAGRunId,
  }: {
    dagRunId: string;
    subDAGRunId: string;
  }) => (
    <div data-testid="activity">
      definition of {subDAGRunId} under {dagRunId}
    </div>
  ),
}));
vi.mock('../../step/StepManualActions', () => ({
  StepManualActions: ({
    inSubRun,
    onOpenAgent,
  }: {
    inSubRun?: boolean;
    onOpenAgent?(): void;
  }) => (
    <div data-testid="step-manual-actions" data-sub-run={String(inSubRun)}>
      <button type="button" onClick={onOpenAgent}>
        answer the agent
      </button>
    </div>
  ),
}));
vi.mock('@/features/dags/components/agent-session/AgentSessionTab', () => ({
  AgentSessionTab: ({ dagRun }: { dagRun: { dagRunId: string } }) => (
    <div data-testid="agent-sessions">sessions of {dagRun.dagRunId}</div>
  ),
}));
// One button for each step: a click picks it, a double click opens it.
vi.mock('@/features/visual-editor/DetailsCanvas', () => ({
  default: ({
    dag,
    overlay,
    onSelectStep,
    onOpenStep,
  }: {
    dag: { steps?: Array<{ name: string }> };
    overlay?: Record<string, { status?: NodeStatus }>;
    onSelectStep?(step: string | null): void;
    onOpenStep?(step: string): void;
  }) => (
    <div>
      {dag.steps?.map((step) => (
        <button
          key={step.name}
          type="button"
          data-status={overlay?.[step.name]?.status}
          onClick={() => onSelectStep?.(step.name)}
          onDoubleClick={() => onOpenStep?.(step.name)}
        >
          {step.name}
        </button>
      ))}
    </div>
  ),
}));

function node(name: string, extra: Partial<Node> = {}): Node {
  return {
    step: { name },
    status: NodeStatus.Success,
    statusLabel: NodeStatusLabel.succeeded,
    startedAt: '2026-01-15T02:00:01Z',
    finishedAt: '2026-01-15T02:00:02Z',
    retryCount: 0,
    doneCount: 0,
    log: '',
    ...extra,
  } as Node;
}

const run = {
  name: 'child-dag',
  dagRunId: 'c-1',
  rootDAGRunName: 'demo',
  rootDAGRunId: 'run-1',
  status: Status.Success,
  statusLabel: StatusLabel.succeeded,
  log: '',
  nodes: [
    node('extract', {
      step: { name: 'extract', description: 'Child definition' },
    }),
    node('review', {
      status: NodeStatus.Waiting,
      statusLabel: NodeStatusLabel.waiting,
    }),
    node('call-grandchild', {
      step: { name: 'call-grandchild', call: 'grandchild' },
      subRuns: [{ dagRunId: 'g-1', dagName: 'grandchild', params: '' }],
    }),
  ],
} as unknown as DAGRunDetails;

function renderView() {
  const push = vi.fn();
  render(
    <MemoryRouter>
      <SubRunOpenProvider value={push}>
        <SubRunView run={run} />
      </SubRunOpenProvider>
    </MemoryRouter>
  );
  return push;
}

describe('SubRunView', () => {
  it('draws the steps of the run with their state', async () => {
    renderView();

    await loadLazy(() => import('@/features/visual-editor/DetailsCanvas'));
    expect(screen.getByRole('button', { name: 'extract' })).toHaveAttribute(
      'data-status',
      String(NodeStatus.Success)
    );
  });

  // The canvas draws the lifecycle handlers of the run, and a link can name
  // one with ?step: it opens like a step.
  it('opens a lifecycle handler of the run', async () => {
    render(
      <MemoryRouter>
        <SubRunOpenProvider value={vi.fn()}>
          <SubRunView
            run={{ ...run, onExit: node('cleanup') }}
            initialStep="cleanup"
          />
        </SubRunOpenProvider>
      </MemoryRouter>
    );

    expect(screen.queryByRole('button', { name: 'Retry step' })).toBeNull();
    expect(screen.queryByRole('button', { name: 'Change status' })).toBeNull();
    fireEvent.click(screen.getByRole('tab', { name: 'Log' }));
    expect(await screen.findByTestId('step-log')).toHaveTextContent('cleanup');
  });

  it('shows the log of a picked step, and closes it', async () => {
    renderView();

    fireEvent.click(await screen.findByRole('button', { name: 'extract' }));
    expect(screen.getByText('Child definition')).toBeVisible();
    fireEvent.click(screen.getByRole('tab', { name: 'Log' }));
    expect(screen.getByTestId('step-log')).toHaveTextContent('extract');

    fireEvent.click(screen.getByRole('button', { name: 'Close' }));
    expect(screen.queryByTestId('step-log')).not.toBeInTheDocument();
  });

  it('keeps the definition, commands and history selection on the child', async () => {
    renderView();
    fireEvent.click(await screen.findByRole('button', { name: 'extract' }));
    fireEvent.click(screen.getByRole('button', { name: 'Open step' }));
    expect(
      within(screen.getByRole('dialog')).getByText('Child definition')
    ).toBeVisible();
    fireEvent.keyDown(document, { key: 'Escape' });
    await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull());
    fireEvent.click(screen.getByRole('button', { name: 'Retry step' }));
    expect(command).toHaveBeenCalledWith('retry', 'c-1', 'extract');
    fireEvent.click(screen.getByRole('button', { name: 'Change status' }));
    expect(command).toHaveBeenCalledWith('status', 'c-1', 'extract');
    fireEvent.click(screen.getByRole('tab', { name: 'Output' }));
    expect(
      screen.getByText(
        'The outputs of a step of a sub-run are not available here.'
      )
    ).toBeVisible();
    fireEvent.click(screen.getByRole('tab', { name: 'History' }));
    const row = screen.getByTestId('ww-step-history-row-c-1');
    fireEvent.click(row.querySelector('[aria-current="true"]')!);
    expect(screen.getByTestId('step-log')).toHaveAttribute(
      'data-holder',
      'c-1'
    );
  });

  // A waiting step needs a person: it opens on its facts and actions, which
  // address the child run.
  it('opens a waiting step on its actions in the child run', async () => {
    renderView();

    fireEvent.click(await screen.findByRole('button', { name: 'review' }));

    expect(screen.getByRole('tab', { name: 'Details' })).toHaveAttribute(
      'aria-selected',
      'true'
    );
    expect(screen.getByTestId('step-facts')).toHaveTextContent('review in c-1');
    expect(screen.getByTestId('step-facts')).toHaveAttribute(
      'data-holder',
      'c-1'
    );
    expect(screen.getByTestId('step-manual-actions')).toHaveAttribute(
      'data-sub-run',
      'true'
    );
  });

  it('shows the stream that the facts ask for in the log', async () => {
    renderView();

    fireEvent.click(await screen.findByRole('button', { name: 'review' }));
    fireEvent.click(screen.getByRole('tab', { name: 'Log' }));
    // The log picks the stream itself.
    expect(screen.getByTestId('step-log')).not.toHaveAttribute('data-stream');
    fireEvent.click(screen.getByRole('tab', { name: 'Details' }));
    fireEvent.click(screen.getByRole('button', { name: 'View stderr' }));

    expect(screen.getByTestId('step-log')).toHaveAttribute(
      'data-stream',
      'stderr'
    );
  });

  it('shows the record of the run in its activity', async () => {
    renderView();

    expect(screen.getByTestId('activity')).toHaveTextContent('timeline of c-1');
    fireEvent.click(screen.getByRole('tab', { name: 'Run log' }));
    expect(screen.getByTestId('activity')).toHaveTextContent('log of c-1');
    fireEvent.click(screen.getByRole('tab', { name: 'Artifacts' }));
    expect(screen.getByTestId('activity')).toHaveTextContent(
      'artifacts of c-1'
    );
    // The definition of a sub-run is read through its root run.
    fireEvent.click(screen.getByRole('tab', { name: 'Definition' }));
    await loadLazy(
      () => import('@/features/dags/components/dag-editor/DAGSpecReadOnly')
    );
    expect(screen.getByTestId('activity')).toHaveTextContent(
      'definition of c-1 under run-1'
    );

    fireEvent.click(screen.getByRole('button', { name: 'Hide activity' }));
    expect(screen.queryByTestId('activity')).not.toBeInTheDocument();
  });

  // A child run of the child run opens on the same stack.
  // An agent that waits in a child run is answered in the Agent tab of that
  // run: the dock shows the root run only.
  it('answers a waiting agent of the run in its Agent tab', async () => {
    const withAgent = {
      ...run,
      nodes: [
        ...run.nodes,
        node('coder', {
          status: NodeStatus.Running,
          statusLabel: NodeStatusLabel.running,
          agentSession: { provider: 'opencode', state: 'waiting' },
        } as Partial<Node>),
      ],
    } as DAGRunDetails;
    render(
      <MemoryRouter>
        <SubRunOpenProvider value={vi.fn()}>
          <SubRunView run={withAgent} initialStep="coder" />
        </SubRunOpenProvider>
      </MemoryRouter>
    );

    fireEvent.click(await screen.findByRole('tab', { name: 'Details' }));
    fireEvent.click(screen.getByRole('button', { name: 'answer the agent' }));

    expect(screen.getByRole('tab', { name: 'Agent' })).toHaveAttribute(
      'aria-selected',
      'true'
    );
    expect(screen.getByTestId('agent-sessions')).toHaveTextContent(
      'sessions of c-1'
    );
  });

  // The link opens the root run with this run on its sub-run stack.
  it('copies a link to the run on the stack of its root run', async () => {
    copyText.mockResolvedValue(true);
    renderView();

    fireEvent.click(
      await screen.findByRole('button', { name: 'Copy link to this run' })
    );

    await waitFor(() => expect(copyText).toHaveBeenCalled());
    const link = new URL(copyText.mock.calls[0]![0] as string);
    expect(link.pathname).toBe('/dags/demo');
    expect(link.searchParams.get('run')).toBe('run-1');
    expect(link.searchParams.get('subRun')).toBe('c-1');
  });

  it('opens the child run of a step on the stack', async () => {
    const push = renderView();

    fireEvent.doubleClick(
      await screen.findByRole('button', { name: 'call-grandchild' })
    );

    expect(push).toHaveBeenCalledWith({
      name: 'grandchild',
      dagRunId: 'g-1',
    });
  });

  // The log of a step that ran sub-runs holds their summary (#3488).
  it('opens the sub-run of a step from its log', async () => {
    const push = renderView();

    fireEvent.click(
      await screen.findByRole('button', { name: 'call-grandchild' })
    );
    fireEvent.click(screen.getByRole('tab', { name: 'Log' }));
    const strip = screen.getByTestId('ww-step-sub-runs');
    expect(strip).toHaveTextContent('This step ran grandchild as a sub-run.');
    fireEvent.click(
      within(strip).getByRole('button', { name: 'Open sub-run' })
    );

    expect(push).toHaveBeenCalledWith({
      name: 'grandchild',
      dagRunId: 'g-1',
    });
  });
});
