// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { act, fireEvent, render, screen, within } from '@testing-library/react';
import { MemoryRouter } from 'react-router-dom';
import { afterEach, describe, expect, it, vi } from 'vitest';
import {
  ConnectionProviderName,
  NodeConnectionFailure,
  NodeStatus,
  NodeStatusLabel,
  ReusedInputVia,
  Status,
  WaitKind,
} from '@/api/v1/schema';
import { ConfigContext, type Config } from '@/contexts/ConfigContext';
import { SubRunOpenProvider } from '@/features/dags/components/common/SubRunStackModal';
import type { ApiDAGRunDetails, ApiNode } from '../../contracts';
import { node, run } from '../../data/__tests__/fixtures';
import { StepFacts } from '../StepFacts';

vi.mock('@/hooks/api', () => ({
  useQuery: () => ({ data: undefined, error: undefined }),
}));
// The runs of the history, for the tests that set them.
const past = vi.hoisted(() => ({ runs: [] as ApiDAGRunDetails[] }));
vi.mock('../../data/useRunHistory', async (importOriginal) => ({
  ...(await importOriginal<object>()),
  useRunHistory: () => past,
}));
vi.mock('@/contexts/RemoteNodeContext', () => ({
  useRemoteNode: () => 'local',
}));
const { useStepOutputsMock } = vi.hoisted(() => ({
  useStepOutputsMock: vi.fn(() => ({ data: undefined, error: undefined })),
}));

vi.mock('@/features/visual-editor/api/useStepOutputs', () => ({
  useStepOutputs: useStepOutputsMock,
}));
vi.mock('../../data/context', async (importOriginal) => ({
  ...(await importOriginal<object>()),
  useWorkspaceData: () => ({ fileName: 'demo.yaml' }),
}));
const gates = vi.hoisted(() => ({ retry: false, setStatus: false }));
const settings = { connectionsEnabled: true };
// Whether the user manages the connections of the page's namespace.
const access = vi.hoisted(() => ({ manages: true }));
const openSubRun = vi.fn();
vi.mock('@/pages/connections/shared', async (importOriginal) => ({
  ...(await importOriginal<object>()),
  useConnectionAccess: () => ({ canTest: true, canManage: access.manages }),
}));
// The sub-run list reads the run of the workspace, which these tests leave out.
vi.mock('../StepSubRuns', () => ({ StepSubRuns: () => null }));
vi.mock('../useStepRunActions', async (importOriginal) => ({
  ...(await importOriginal<object>()),
  useStepRunActions: () => ({
    can: () => ({
      ...gates,
      runStep: false,
      subRuns: false,
    }),
    retryStep: vi.fn(),
    setStatus: vi.fn(),
    runStep: vi.fn(),
    runUpstream: vi.fn(),
    openSubRun: vi.fn(),
    openLogs: vi.fn(),
    dialogs: null,
  }),
}));

function renderFacts(
  step: ApiNode,
  status = Status.Success,
  extra: Partial<ApiDAGRunDetails> = {},
  onOpenNodes?: () => void
) {
  return render(
    <MemoryRouter>
      <ConfigContext.Provider
        value={{ connectionsEnabled: settings.connectionsEnabled } as Config}
      >
        <SubRunOpenProvider value={openSubRun}>
          <StepFacts
            target={{ step: step.step.name }}
            holder={run('run-1', [step], status, extra)}
            node={step}
            onOpenNodes={onOpenNodes}
          />
        </SubRunOpenProvider>
      </ConfigContext.Provider>
    </MemoryRouter>
  );
}

afterEach(() => {
  vi.useRealTimers();
  gates.retry = false;
  gates.setStatus = false;
  settings.connectionsEnabled = true;
  access.manages = true;
  openSubRun.mockReset();
  past.runs = [];
});

describe('StepFacts colours and durations', () => {
  // The chip takes its colour from lib/statusPalette.ts. parity:dup-23
  it('gives the chip of an aborted step the aborted colour', () => {
    renderFacts(
      node('a', NodeStatus.Aborted, { statusLabel: NodeStatusLabel.aborted }),
      Status.Aborted
    );

    const chip = screen.getByTestId('ww-step-status');
    expect(chip).toHaveTextContent('Aborted');
    expect(chip).toHaveClass(
      'text-[var(--status-aborted)]',
      'bg-[var(--status-aborted)]/10'
    );
    expect(chip.querySelector('[aria-hidden="true"]')).toHaveClass(
      'bg-[var(--status-aborted)]'
    );
  });

  it('colours the retries and the error of a failed step as warning and error', () => {
    renderFacts(
      node('a', NodeStatus.Failed, {
        statusLabel: NodeStatusLabel.failed,
        retryCount: 2,
        error: 'exit status 1',
      }),
      Status.Failed
    );

    expect(screen.getByTestId('ww-step-status')).toHaveClass(
      'text-[var(--status-error)]'
    );
    expect(screen.getByLabelText('Retried 2×')).toHaveClass('bg-warning/10');
    expect(screen.getByRole('alert')).toHaveClass(
      'text-[var(--status-error)]',
      'bg-[var(--status-error)]/10'
    );
  });

  // The status was set to Success by hand: the failure is history, not an alert.
  it('labels the error of a step set to Success as a previous error', () => {
    renderFacts(
      node('a', NodeStatus.Success, {
        statusLabel: NodeStatusLabel.succeeded,
        error: 'exit status 3',
      }),
      Status.Failed
    );

    expect(screen.queryByRole('alert')).toBeNull();
    const previous = screen.getByTestId('ww-step-previous-error');
    expect(previous).toHaveTextContent('Previous error');
    expect(previous).toHaveTextContent('exit status 3');
  });

  // The live time of a running step comes from formatElapsed.
  it('ticks the duration of a running step next to a running dot', () => {
    vi.useFakeTimers();
    vi.setSystemTime(new Date('2026-01-15T02:01:05Z'));
    renderFacts(
      node('a', NodeStatus.Running, {
        statusLabel: NodeStatusLabel.running,
        finishedAt: '-',
      }),
      Status.Running
    );

    const duration = screen.getByText('1m 5s');
    expect(
      duration.parentElement?.querySelector('[aria-hidden="true"]')
    ).toHaveClass('bg-[var(--status-running)]', 'motion-safe:animate-pulse');
    act(() => {
      vi.advanceTimersByTime(1000);
    });
    expect(screen.getByText('1m 6s')).toBeInTheDocument();
  });

  // The time of the wait counts from its since, with no new request.
  it('tells what a running step waits for, why, and for how long', () => {
    vi.useFakeTimers();
    vi.setSystemTime(new Date('2026-01-15T02:01:05Z'));
    renderFacts(
      node('a', NodeStatus.Running, {
        statusLabel: NodeStatusLabel.running,
        finishedAt: '-',
        waitingFor: {
          kind: WaitKind.file,
          target: '/data/in/ready',
          reason: 'no such file',
          since: '2026-01-15T02:00:35Z',
        },
      }),
      Status.Running
    );

    const status = 'Running · Waiting for /data/in/ready';
    expect(screen.getByTestId('ww-step-status')).toHaveTextContent(status);
    expect(screen.getByTitle(status)).toBeInTheDocument();
    expect(screen.getByTestId('ww-step-wait')).toHaveTextContent(
      'Last checkno such file'
    );
    expect(screen.getByTestId('ww-step-waited')).toHaveTextContent('30s');
    act(() => {
      vi.advanceTimersByTime(1000);
    });
    expect(screen.getByTestId('ww-step-waited')).toHaveTextContent('31s');
  });
});

describe('StepFacts outputs', () => {
  const skipped = (extra: Record<string, unknown> = {}) =>
    node('a', NodeStatus.Skipped, {
      statusLabel: NodeStatusLabel.skipped,
      ...extra,
    });

  // The runner gives a step whose precondition failed a finish time: only
  // the record of the run tells a reused step.
  it('reads no outputs of a skipped step that the run does not carry', () => {
    renderFacts(skipped({ doneCount: 0 }));
    expect(useStepOutputsMock).toHaveBeenLastCalledWith(
      expect.any(String),
      null,
      null
    );
  });

  it('reads the outputs of a skipped step that the run carries', () => {
    renderFacts(skipped(), Status.Success, {
      reusedInputs: [{ step: 'a', runId: 'run-0', via: ReusedInputVia.run }],
    });
    expect(useStepOutputsMock).toHaveBeenLastCalledWith(
      expect.any(String),
      'run-1',
      'a'
    );
  });

  // The outputs of a human task come when it completes, under the same key.
  it('reads no outputs of a waiting step', () => {
    renderFacts(
      node('a', NodeStatus.Waiting, { statusLabel: NodeStatusLabel.waiting }),
      Status.Waiting
    );
    expect(useStepOutputsMock).toHaveBeenLastCalledWith(
      expect.any(String),
      null,
      null
    );
  });
});

// The step panel shows the status, the run buttons, the logs, the outputs
// and the definition around its Details tab: the tab does not repeat them.
describe('StepFacts details variant', () => {
  function renderDetails(step: ApiNode, status = Status.Success) {
    return render(
      <MemoryRouter>
        <StepFacts
          target={{ step: step.step.name }}
          holder={run('run-1', [step], status)}
          node={step}
          variant="details"
        />
      </MemoryRouter>
    );
  }

  it('keeps the error, the times and the audit of the step', () => {
    renderDetails(
      node('a', NodeStatus.Failed, {
        statusLabel: NodeStatusLabel.failed,
        error: 'exit status 2',
        retryCount: 1,
        rejectedBy: 'alice',
        rejectionReason: 'wrong input',
      }),
      Status.Failed
    );

    expect(screen.getByRole('alert')).toHaveTextContent('exit status 2');
    for (const label of ['Started', 'Finished', 'Duration', 'Retries']) {
      expect(screen.getByText(label)).toBeInTheDocument();
    }
    expect(screen.getByText('Rejected by:')).toBeInTheDocument();
    expect(screen.getByText('wrong input')).toBeInTheDocument();
  });

  it('leaves out the status, the buttons, the commands and the outputs', () => {
    gates.retry = true;
    gates.setStatus = true;
    useStepOutputsMock.mockClear();
    renderDetails(
      node('a', NodeStatus.Failed, {
        statusLabel: NodeStatusLabel.failed,
        stdout: '/logs/a.out',
        stderr: '/logs/a.err',
        step: { commands: [{ command: 'make' }] },
      }),
      Status.Failed
    );

    expect(screen.queryByTestId('ww-step-status')).toBeNull();
    expect(screen.queryByText('View stdout')).toBeNull();
    expect(screen.queryByRole('button', { name: 'Retry step' })).toBeNull();
    expect(screen.queryByRole('button', { name: 'Change status' })).toBeNull();
    expect(screen.queryByRole('region', { name: 'Execution' })).toBeNull();
    expect(useStepOutputsMock).not.toHaveBeenCalled();
  });
});

describe('StepFacts of a step with nodes', () => {
  // Its child runs are read a page at a time in the Nodes tab, not listed
  // here, so the facts read none of them.
  it('counts the node runs and opens the Nodes tab in place of the sub-runs', () => {
    const onOpenNodes = vi.fn();
    const step = node('deploy', NodeStatus.Running, {
      subRuns: [{ dagRunId: 'child-1', dagName: 'deploy-one' }],
      nodeRuns: {
        total: 2,
        notStarted: 0,
        running: 1,
        waiting: 0,
        succeeded: 1,
        failed: 0,
        aborted: 0,
        disabled: 0,
        removed: 0,
      },
    });
    render(
      <MemoryRouter>
        <StepFacts
          target={{ step: 'deploy' }}
          holder={run('run-1', [step], Status.Running)}
          node={step}
          onOpenNodes={onOpenNodes}
        />
      </MemoryRouter>
    );

    expect(screen.queryByLabelText('Sub-runs')).toBeNull();
    expect(screen.getByTestId('ww-step-node-runs')).toHaveAttribute(
      'aria-label',
      '1 succeeded, 0 failed, 1 running of 2 nodes'
    );
    act(() => screen.getByRole('button', { name: 'Open Nodes' }).click());
    expect(onOpenNodes).toHaveBeenCalledTimes(1);
  });

  // The retry runs only the nodes that failed, were aborted, or never
  // started, so its button counts them.
  it('retries the nodes that did not succeed', () => {
    gates.retry = true;
    renderFacts(
      node('deploy', NodeStatus.Failed, {
        statusLabel: NodeStatusLabel.failed,
        nodeRuns: {
          total: 5,
          notStarted: 1,
          running: 0,
          waiting: 0,
          succeeded: 1,
          failed: 1,
          aborted: 1,
          disabled: 0,
          removed: 1,
        },
      }),
      Status.Failed
    );

    expect(
      screen.getByRole('button', { name: 'Retry failed nodes (3)' })
    ).toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Retry step' })).toBeNull();
  });
});

describe('StepFacts connection', () => {
  it('shows the connection and account a step used', () => {
    renderFacts(
      node('unread', NodeStatus.Success, {
        connection: { name: 'work-google', account: 'ops@example.com' },
      })
    );

    expect(screen.getByTestId('ww-step-connection')).toHaveTextContent(
      'work-google (ops@example.com)'
    );
    expect(screen.queryByRole('link', { name: 'Reconnect' })).toBeNull();
  });

  it('links to the connection page of the run namespace to reconnect', () => {
    renderFacts(
      node('unread', NodeStatus.Failed, {
        statusLabel: NodeStatusLabel.failed,
        connection: {
          name: 'work-google',
          failure: NodeConnectionFailure.needs_attention,
        },
      }),
      Status.Failed,
      { namespace: 'ops' }
    );

    expect(screen.getByText('Reconnect required')).toBeInTheDocument();
    expect(screen.getByRole('link', { name: 'Reconnect' })).toHaveAttribute(
      'href',
      '/connections/work-google?namespace=ops'
    );
  });

  // A run names its namespace only where a list mixes namespaces; the page
  // otherwise shows the current namespace's run.
  it('links to the connection page of the current namespace', () => {
    renderFacts(
      node('unread', NodeStatus.Failed, {
        statusLabel: NodeStatusLabel.failed,
        connection: {
          name: 'work-google',
          failure: NodeConnectionFailure.needs_attention,
        },
      }),
      Status.Failed
    );

    expect(screen.getByRole('link', { name: 'Reconnect' })).toHaveAttribute(
      'href',
      '/connections/work-google'
    );
  });

  it('offers no Reconnect link while connections are off', () => {
    settings.connectionsEnabled = false;
    renderFacts(
      node('unread', NodeStatus.Failed, {
        statusLabel: NodeStatusLabel.failed,
        connection: {
          name: 'work-google',
          failure: NodeConnectionFailure.needs_attention,
        },
      }),
      Status.Failed,
      { namespace: 'ops' }
    );

    expect(screen.getByTestId('ww-step-connection')).toHaveTextContent(
      'work-google'
    );
    expect(screen.queryByRole('link', { name: 'Reconnect' })).toBeNull();
  });

  it('offers Reconnect on a call step whose sub-run a connection failed', () => {
    renderFacts(
      node('fetch', NodeStatus.Failed, {
        step: { call: 'fetch-mail' },
        statusLabel: NodeStatusLabel.failed,
        subRuns: [{ dagRunId: 'child-1', dagName: 'fetch-mail' }],
        connectionCause: ['work-google'],
      }),
      Status.Failed,
      { namespace: 'ops' }
    );

    expect(screen.getByTestId('ww-step-connection-cause')).toHaveTextContent(
      'work-google'
    );
    expect(screen.getByRole('link', { name: 'Reconnect' })).toHaveAttribute(
      'href',
      '/connections/work-google?namespace=ops'
    );
    fireEvent.click(screen.getByRole('button', { name: 'Open sub-run' }));
    expect(openSubRun).toHaveBeenCalledWith({
      name: 'fetch-mail',
      dagRunId: 'child-1',
    });
  });

  // The cause of a parallel step names each connection once, however many
  // of its sub-runs that connection failed.
  it('offers one Reconnect per connection on a parallel step', () => {
    renderFacts(
      node('fan-out', NodeStatus.Failed, {
        step: { call: 'fetch-mail' },
        statusLabel: NodeStatusLabel.failed,
        subRuns: [
          { dagRunId: 'child-1' },
          { dagRunId: 'child-2' },
          { dagRunId: 'child-3' },
        ],
        connectionCause: ['work-google', 'work-slack'],
      }),
      Status.Failed,
      { namespace: 'ops' }
    );

    expect(
      screen
        .getAllByRole('link', { name: 'Reconnect' })
        .map((link) => link.getAttribute('href'))
    ).toEqual([
      '/connections/work-google?namespace=ops',
      '/connections/work-slack?namespace=ops',
    ]);
    expect(
      screen.getByRole('button', { name: 'Choose sub-run' })
    ).toBeInTheDocument();
  });

  // A step with nodes links to the Nodes tab, as its Nodes section does,
  // not to a picker over every node's sub-run.
  it('links a step with nodes to the Nodes tab', () => {
    const onOpenNodes = vi.fn();
    renderFacts(
      node('deploy', NodeStatus.Failed, {
        statusLabel: NodeStatusLabel.failed,
        subRuns: [{ dagRunId: 'child-1' }, { dagRunId: 'child-2' }],
        nodeRuns: {
          total: 2,
          notStarted: 0,
          running: 0,
          waiting: 0,
          succeeded: 0,
          failed: 2,
          aborted: 0,
          disabled: 0,
          removed: 0,
        },
        connectionCause: ['work-google'],
      }),
      Status.Failed,
      { namespace: 'ops' },
      onOpenNodes
    );

    const cause = screen.getByTestId('ww-step-connection-cause');
    expect(
      within(cause).queryByRole('button', { name: 'Choose sub-run' })
    ).toBeNull();
    fireEvent.click(within(cause).getByRole('button', { name: 'Open Nodes' }));
    expect(onOpenNodes).toHaveBeenCalledTimes(1);
  });

  it('offers no Reconnect to a user who may not reconnect', () => {
    access.manages = false;
    renderFacts(
      node('fetch', NodeStatus.Failed, {
        step: { call: 'fetch-mail' },
        statusLabel: NodeStatusLabel.failed,
        subRuns: [{ dagRunId: 'child-1', dagName: 'fetch-mail' }],
        connectionCause: ['work-google'],
      }),
      Status.Failed,
      { namespace: 'ops' }
    );

    expect(screen.getByText('Reconnect required')).toBeInTheDocument();
    expect(screen.queryByRole('link', { name: 'Reconnect' })).toBeNull();
  });

  it('offers no Reconnect on the connection a step used to a non-manager', () => {
    access.manages = false;
    renderFacts(
      node('unread', NodeStatus.Failed, {
        statusLabel: NodeStatusLabel.failed,
        connection: {
          name: 'work-google',
          failure: NodeConnectionFailure.needs_attention,
        },
      }),
      Status.Failed,
      { namespace: 'ops' }
    );

    expect(screen.getByText('Reconnect required')).toBeInTheDocument();
    expect(screen.queryByRole('link', { name: 'Reconnect' })).toBeNull();
  });
});

describe('StepFacts identities', () => {
  const role = 'arn:aws:iam::111122223333:role/dagu-etl';
  const subject = 'server:s1:namespace:default:dag:etl';

  it('shows whom a step acted as and opens to the subject and token ID', () => {
    renderFacts(
      node('load', NodeStatus.Success, {
        identities: [
          {
            provider: ConnectionProviderName.aws,
            target: role,
            subject,
            tokenId: 'jti-1',
            tokens: 3,
          },
          {
            provider: ConnectionProviderName.oidc,
            target: 'inventory',
            subject,
            tokenId: 'jti-2',
            tokens: 1,
          },
        ],
      })
    );

    const [aws, oidc] = within(
      screen.getByRole('region', { name: 'Identities' })
    ).getAllByRole('group');
    expect(within(aws!).getByText('jti-1')).not.toBeVisible();
    fireEvent.click(within(aws!).getByText(role));
    expect(within(aws!).getByText('jti-1')).toBeVisible();
    expect(within(aws!).getByText(subject)).toBeVisible();
    expect(
      within(aws!).getByRole('button', { name: 'Copy Token ID (jti)' })
    ).toBeVisible();
    expect(aws).toHaveTextContent(
      'The last attempt used 3 tokens. This is the ID of the first.'
    );

    expect(oidc).toHaveTextContent('OpenID Connect inventory');
    expect(oidc).toHaveTextContent('jti-2');
    expect(oidc).not.toHaveTextContent('tokens');
  });

  it('shows no identities for a step without one', () => {
    renderFacts(node('copy', NodeStatus.Success));

    expect(screen.queryByText('Identities')).toBeNull();
  });
});

describe('StepFacts model usage', () => {
  const agent = (inputTokens: number) =>
    node('agent', NodeStatus.Success, {
      modelUsage: {
        models: [
          {
            provider: 'anthropic',
            model: 'opus',
            calls: 12,
            inputTokens,
            cachedInputTokens: inputTokens / 2,
            outputTokens: 0,
          },
        ],
      },
    });
  const history = (count: number) =>
    Array.from({ length: count }, (_, i) => run(`past-${i}`, [agent(100_000)]));
  const usage = () => screen.getByRole('region', { name: 'Model usage' });

  it('shows the calls and the tokens of each model', () => {
    renderFacts(agent(360_000));
    expect(usage()).toHaveTextContent('360k tokens');
    expect(usage()).toHaveTextContent('opus');
    expect(usage()).toHaveTextContent(
      '12 calls · 360k in · 50% cached · 0 out'
    );
  });

  it('tells how far over its usual tokens the step is', () => {
    past.runs = history(3);
    renderFacts(agent(360_000));
    expect(usage()).toHaveTextContent('3.6× usual (100k)');
  });

  it('calls nothing usual after two runs, or for a step near its usual', () => {
    past.runs = history(2);
    const { unmount } = renderFacts(agent(360_000));
    expect(usage()).not.toHaveTextContent('usual');
    unmount();
    past.runs = history(3);
    renderFacts(agent(150_000));
    expect(usage()).not.toHaveTextContent('usual');
  });

  it('has no section for a step without a model', () => {
    renderFacts(node('shell'));
    expect(screen.queryByRole('region', { name: 'Model usage' })).toBeNull();
  });
});

describe('StepFacts sandbox', () => {
  it('shows the sandbox of a step that ran in one', () => {
    renderFacts(
      node('test', NodeStatus.Success, {
        sandbox: { name: 'dev', image: 'node:26' },
      })
    );

    expect(screen.getByTestId('ww-step-sandbox')).toHaveTextContent(
      'dev · node:26'
    );
  });
});
