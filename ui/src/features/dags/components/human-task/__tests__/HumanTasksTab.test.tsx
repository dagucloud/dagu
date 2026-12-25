// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import {
  fireEvent,
  render,
  screen,
  waitFor,
  within,
} from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import {
  components,
  NodeStatus,
  NodeStatusLabel,
  Status,
  StatusLabel,
} from '@/api/v1/schema';
import { useCanExecuteForWorkspace } from '@/contexts/AuthContext';
import { useClient } from '@/hooks/api';
import { HumanTasksTab } from '../HumanTasksTab';

const runExecutingNotice =
  'This DAG-run is queued or running. Open tasks become editable once it is waiting.';
const postMock = vi.hoisted(() => vi.fn());
const artifactPreviewMock = vi.hoisted(() => vi.fn());

vi.mock('@/hooks/api', () => ({
  useClient: vi.fn(),
}));

vi.mock('@/contexts/AuthContext', () => ({
  useCanExecuteForWorkspace: vi.fn(),
}));

vi.mock('@/contexts/RemoteNodeContext', () => ({
  useRemoteNode: () => 'worker-a',
}));

vi.mock('../../artifacts/ArtifactFilePreview', () => ({
  ArtifactFilePreview: ({
    dagRunName,
    dagRunId,
    path,
    remoteNode,
  }: {
    dagRunName: string;
    dagRunId: string;
    path: string | null;
    remoteNode: string;
  }) => {
    artifactPreviewMock({ dagRunName, dagRunId, path, remoteNode });
    return (
      <div data-testid="artifact-preview">
        {`${dagRunName}:${dagRunId}:${remoteNode}:${path}`}
      </div>
    );
  },
}));

function humanTaskRun(
  form?: Record<string, unknown>,
  artifacts?: string[],
  artifactsAvailable = true
): components['schemas']['DAGRunDetails'] {
  return {
    name: 'deploy',
    dagRunId: 'run-1',
    rootDAGRunName: '',
    rootDAGRunId: '',
    workspace: 'production',
    status: Status.Waiting,
    statusLabel: StatusLabel.waiting,
    autoRetryCount: 0,
    startedAt: '',
    finishedAt: '',
    artifactsAvailable,
    log: '',
    nodes: [
      {
        step: {
          id: 'review',
          name: 'Release review',
          humanTask: {
            prompt: 'Confirm the production release.',
            form,
            artifacts,
          },
        },
        stdout: '',
        stderr: '',
        startedAt: '',
        finishedAt: '',
        status: NodeStatus.Waiting,
        statusLabel: NodeStatusLabel.waiting,
        retryCount: 0,
        doneCount: 1,
      },
    ],
  };
}

const feedbackForm = {
  type: 'object',
  properties: {
    feedback: { type: 'string', title: 'Feedback' },
  },
  required: ['feedback'],
  additionalProperties: false,
};

// A null form builds a push-back that accepts no feedback.
function pushBackRun(
  form: Record<string, unknown> | null = feedbackForm,
  iteration?: number
): components['schemas']['DAGRunDetails'] {
  const dagRun = humanTaskRun();
  const node = dagRun.nodes[0];
  if (!node?.step.humanTask) throw new Error('expected a human task fixture');
  node.step.humanTask.pushBack = {
    rewindTo: 'implement',
    form: form ?? undefined,
  };
  node.approvalIteration = iteration;
  return dagRun;
}

beforeEach(() => {
  vi.mocked(useCanExecuteForWorkspace).mockReturnValue(true);
  vi.mocked(useClient).mockReturnValue({
    POST: postMock.mockResolvedValue({ error: undefined }),
  } as unknown as ReturnType<typeof useClient>);
});

afterEach(() => {
  vi.clearAllMocks();
});

describe('HumanTasksTab', () => {
  it('previews a referenced artifact with the current DAG-run context', () => {
    render(
      <HumanTasksTab
        dagRun={humanTaskRun(undefined, ['changes.diff'])}
        onChanged={vi.fn()}
      />
    );

    expect(screen.getByTestId('artifact-preview')).toHaveTextContent(
      'deploy:run-1:worker-a:changes.diff'
    );
    expect(screen.getByRole('button', { name: 'Complete task' })).toBeEnabled();
  });

  it('switches between referenced artifacts', () => {
    render(
      <HumanTasksTab
        dagRun={humanTaskRun(undefined, ['changes.diff', 'report.html'])}
        onChanged={vi.fn()}
      />
    );

    expect(screen.getByRole('tab', { name: 'changes.diff' })).toBeVisible();
    fireEvent.click(screen.getByRole('tab', { name: 'report.html' }));

    expect(screen.getByTestId('artifact-preview')).toHaveTextContent(
      'deploy:run-1:worker-a:report.html'
    );
    expect(screen.getByRole('tab', { name: 'report.html' })).toHaveAttribute(
      'aria-selected',
      'true'
    );
  });

  it('keeps the selected artifact when refreshed run data has the same paths', () => {
    const { rerender } = render(
      <HumanTasksTab
        dagRun={humanTaskRun(undefined, ['changes.diff', 'report.html'])}
        onChanged={vi.fn()}
      />
    );

    fireEvent.click(screen.getByRole('tab', { name: 'report.html' }));
    rerender(
      <HumanTasksTab
        dagRun={humanTaskRun(undefined, ['changes.diff', 'report.html'])}
        onChanged={vi.fn()}
      />
    );

    expect(screen.getByTestId('artifact-preview')).toHaveTextContent(
      'deploy:run-1:worker-a:report.html'
    );
  });

  it('does not pass a removed artifact to the preview during a refresh', () => {
    const { rerender } = render(
      <HumanTasksTab
        dagRun={humanTaskRun(undefined, ['changes.diff', 'report.html'])}
        onChanged={vi.fn()}
      />
    );

    fireEvent.click(screen.getByRole('tab', { name: 'report.html' }));
    artifactPreviewMock.mockClear();
    rerender(
      <HumanTasksTab
        dagRun={humanTaskRun(undefined, ['changes.diff'])}
        onChanged={vi.fn()}
      />
    );

    expect(artifactPreviewMock).not.toHaveBeenCalledWith(
      expect.objectContaining({ path: 'report.html' })
    );
    expect(screen.getByTestId('artifact-preview')).toHaveTextContent(
      'deploy:run-1:worker-a:changes.diff'
    );
  });

  it('explains that referenced artifacts are unavailable instead of erroring', () => {
    render(
      <HumanTasksTab
        dagRun={humanTaskRun(undefined, ['changes.diff'], false)}
        onChanged={vi.fn()}
      />
    );

    expect(screen.queryByTestId('artifact-preview')).toBeNull();
    expect(
      screen.getByText(
        'Referenced artifacts are not available for this DAG run yet.'
      )
    ).toBeVisible();
  });

  // The dock pads its tabs: the host drops the frame of the card.
  it('drops the frame of the card for a padded host', () => {
    const { container } = render(
      <HumanTasksTab dagRun={humanTaskRun()} onChanged={vi.fn()} bare />
    );

    expect(screen.getByRole('button', { name: 'Complete task' })).toBeVisible();
    expect(container.querySelector('.bg-surface')).toBeNull();
    expect(container.querySelector('.rounded-lg')).toBeNull();
  });

  it('keeps the frame of the card by default', () => {
    const { container } = render(
      <HumanTasksTab dagRun={humanTaskRun()} onChanged={vi.fn()} />
    );

    expect(container.querySelector('.bg-surface.rounded-lg')).not.toBeNull();
  });

  it('completes a task without a form using an empty object', async () => {
    const onChanged = vi.fn();
    render(<HumanTasksTab dagRun={humanTaskRun()} onChanged={onChanged} />);

    fireEvent.click(screen.getByRole('button', { name: 'Complete task' }));

    await waitFor(() =>
      expect(postMock).toHaveBeenCalledWith(
        '/dag-runs/{name}/{dagRunId}/human-tasks/{stepId}/complete',
        {
          params: {
            path: {
              name: 'deploy',
              dagRunId: 'run-1',
              stepId: 'review',
            },
            query: { remoteNode: 'worker-a' },
          },
          body: {},
        }
      )
    );
    expect(onChanged).toHaveBeenCalledTimes(1);
  });

  it('submits typed form data directly to the completion endpoint', async () => {
    const onChanged = vi.fn();
    render(
      <HumanTasksTab
        dagRun={humanTaskRun({
          type: 'object',
          properties: {
            count: { type: 'integer', title: 'Replica count' },
          },
          required: ['count'],
          additionalProperties: false,
        })}
        onChanged={onChanged}
      />
    );

    fireEvent.change(screen.getByLabelText(/Replica count/), {
      target: { value: '3' },
    });
    fireEvent.click(screen.getByRole('button', { name: 'Complete task' }));

    await waitFor(() =>
      expect(postMock).toHaveBeenCalledWith(
        '/dag-runs/{name}/{dagRunId}/human-tasks/{stepId}/complete',
        expect.objectContaining({ body: { count: 3 } })
      )
    );
    expect(onChanged).toHaveBeenCalledTimes(1);
  });

  it('blocks unsafe integers before submission', async () => {
    render(
      <HumanTasksTab
        dagRun={humanTaskRun({
          type: 'object',
          properties: {
            count: { type: 'integer', title: 'Exact count' },
          },
          required: ['count'],
          additionalProperties: false,
        })}
        onChanged={vi.fn()}
      />
    );

    fireEvent.change(screen.getByLabelText(/Exact count/), {
      target: { value: '9007199254740993' },
    });
    fireEvent.click(screen.getByRole('button', { name: 'Complete task' }));

    expect(
      await screen.findByText(/outside the safe integer range/)
    ).toBeVisible();
    expect(postMock).not.toHaveBeenCalled();
  });

  it('associates labels with the correct task when forms share field names', () => {
    const form = {
      type: 'object',
      properties: {
        comment: { type: 'string', title: 'Comment' },
      },
      additionalProperties: false,
    };
    const dagRun = humanTaskRun(form);
    const firstNode = dagRun.nodes[0];
    if (!firstNode) throw new Error('expected a human task fixture');
    dagRun.nodes.push({
      ...firstNode,
      step: {
        ...firstNode.step,
        id: 'security-review',
        name: 'Security review',
      },
    });

    render(<HumanTasksTab dagRun={dagRun} onChanged={vi.fn()} />);

    const inputs = screen.getAllByRole('textbox', { name: 'Comment' });
    expect(inputs).toHaveLength(2);
    expect(inputs[0]).not.toHaveAttribute('id', inputs[1]?.id);
    const labels = screen.getAllByText('Comment');
    expect(labels[0]).toHaveAttribute('for', inputs[0]?.id);
    expect(labels[1]).toHaveAttribute('for', inputs[1]?.id);
  });

  it('retries a pending resume without resubmitting task input', async () => {
    const onChanged = vi.fn();
    const dagRun = humanTaskRun();
    dagRun.nodes = [];
    dagRun.humanTaskResumePending = true;
    render(<HumanTasksTab dagRun={dagRun} onChanged={onChanged} />);

    fireEvent.click(screen.getByRole('button', { name: 'Retry queue' }));

    await waitFor(() =>
      expect(postMock).toHaveBeenCalledWith(
        '/dag-runs/{name}/{dagRunId}/human-tasks/resume',
        {
          params: {
            path: { name: 'deploy', dagRunId: 'run-1' },
            query: { remoteNode: 'worker-a' },
          },
        }
      )
    );
    expect(onChanged).toHaveBeenCalledTimes(1);
  });

  it('refreshes the run after a completion transport failure', async () => {
    postMock.mockRejectedValueOnce(new Error('Network unavailable'));
    const onChanged = vi.fn();
    render(<HumanTasksTab dagRun={humanTaskRun()} onChanged={onChanged} />);

    fireEvent.click(screen.getByRole('button', { name: 'Complete task' }));

    expect(await screen.findByText('Network unavailable')).toBeVisible();
    expect(onChanged).toHaveBeenCalledTimes(1);
  });

  it('refreshes the run after a resume transport failure', async () => {
    postMock.mockRejectedValueOnce(new Error('Network unavailable'));
    const onChanged = vi.fn();
    const dagRun = humanTaskRun();
    dagRun.nodes = [];
    dagRun.humanTaskResumePending = true;
    render(<HumanTasksTab dagRun={dagRun} onChanged={onChanged} />);

    fireEvent.click(screen.getByRole('button', { name: 'Retry queue' }));

    expect(await screen.findByText('Network unavailable')).toBeVisible();
    expect(onChanged).toHaveBeenCalledTimes(1);
  });

  // Completing another task can resume the run while this one stays open. The
  // draft stays on screen, read-only, until the run takes a completion again.
  it.each([
    { name: 'queued', run: { status: Status.Queued } },
    {
      name: 'running on a worker',
      run: { status: Status.Running, workerId: 'worker-1' },
    },
  ])('keeps a read-only draft while the run is $name', async ({ run }) => {
    const waitingRun = humanTaskRun({
      type: 'object',
      properties: {
        count: { type: 'integer', title: 'Replica count' },
      },
      required: ['count'],
      additionalProperties: false,
    });
    const { rerender } = render(
      <HumanTasksTab dagRun={waitingRun} onChanged={vi.fn()} />
    );
    fireEvent.change(screen.getByLabelText(/Replica count/), {
      target: { value: '3' },
    });

    rerender(
      <HumanTasksTab dagRun={{ ...waitingRun, ...run }} onChanged={vi.fn()} />
    );
    expect(screen.getByLabelText(/Replica count/)).toBeDisabled();
    expect(
      screen.getByRole('button', { name: 'Complete task' })
    ).toBeDisabled();
    expect(screen.getByText(runExecutingNotice)).toBeVisible();

    rerender(<HumanTasksTab dagRun={waitingRun} onChanged={vi.fn()} />);
    expect(screen.queryByText(runExecutingNotice)).not.toBeInTheDocument();
    fireEvent.click(screen.getByRole('button', { name: 'Complete task' }));

    await waitFor(() =>
      expect(postMock).toHaveBeenCalledWith(
        '/dag-runs/{name}/{dagRunId}/human-tasks/{stepId}/complete',
        expect.objectContaining({ body: { count: 3 } })
      )
    );
  });

  it('completes a task while the run is running', () => {
    render(
      <HumanTasksTab
        dagRun={{ ...humanTaskRun(), status: Status.Running }}
        onChanged={vi.fn()}
      />
    );

    expect(screen.queryByText(runExecutingNotice)).not.toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Complete task' })).toBeEnabled();
  });

  // A completion that raced another task's resume is rejected; the stale
  // error must not linger once the task is editable again.
  it('clears a rejected completion once the run is waiting again', async () => {
    postMock.mockResolvedValueOnce({
      error: { message: 'DAG-run deploy is not waiting (status: queued)' },
    });
    const waitingRun = humanTaskRun();
    const { rerender } = render(
      <HumanTasksTab dagRun={waitingRun} onChanged={vi.fn()} />
    );
    fireEvent.click(screen.getByRole('button', { name: 'Complete task' }));
    expect(await screen.findByText(/is not waiting/)).toBeVisible();

    rerender(
      <HumanTasksTab
        dagRun={{ ...waitingRun, status: Status.Queued }}
        onChanged={vi.fn()}
      />
    );
    rerender(<HumanTasksTab dagRun={waitingRun} onChanged={vi.fn()} />);

    expect(screen.queryByText(/is not waiting/)).not.toBeInTheDocument();
  });

  it('disables mutations without workspace execute permission', () => {
    vi.mocked(useCanExecuteForWorkspace).mockReturnValue(false);
    render(<HumanTasksTab dagRun={humanTaskRun()} onChanged={vi.fn()} />);

    expect(
      screen.getByRole('button', { name: 'Complete task' })
    ).toBeDisabled();
    expect(
      screen.getByText('Execute permission is required to complete this task.')
    ).toBeVisible();
  });
});

describe('HumanTasksTab prompt', () => {
  it('renders the prompt as Markdown', () => {
    const dagRun = humanTaskRun();
    const task = dagRun.nodes[0]?.step.humanTask;
    if (!task) throw new Error('expected a human task fixture');
    task.prompt = 'Ship **v2** after:\n\n- the migration\n- the backfill';

    render(<HumanTasksTab dagRun={dagRun} onChanged={vi.fn()} />);

    expect(screen.getByText('v2').tagName).toBe('STRONG');
    expect(
      screen.getAllByRole('listitem').map((item) => item.textContent)
    ).toEqual(['the migration', 'the backfill']);
  });
});

describe('HumanTasksTab choice form', () => {
  const decisionForm = {
    type: 'object',
    properties: {
      decision: {
        type: 'string',
        title: 'Merge it?',
        enum: ['Merge', 'Skip'],
      },
    },
    required: ['decision'],
  };

  it('completes the task with the choice that was clicked', async () => {
    const onChanged = vi.fn();
    render(
      <HumanTasksTab
        dagRun={humanTaskRun(decisionForm)}
        onChanged={onChanged}
      />
    );

    const choices = screen.getByRole('group', { name: 'Merge it?' });
    expect(
      within(choices)
        .getAllByRole('button')
        .map((button) => button.textContent)
    ).toEqual(['Merge', 'Skip']);
    expect(screen.queryByRole('button', { name: 'Complete task' })).toBeNull();

    fireEvent.click(screen.getByRole('button', { name: 'Skip' }));

    await waitFor(() =>
      expect(postMock).toHaveBeenCalledWith(
        '/dag-runs/{name}/{dagRunId}/human-tasks/{stepId}/complete',
        expect.objectContaining({ body: { decision: 'Skip' } })
      )
    );
    expect(onChanged).toHaveBeenCalledTimes(1);
  });

  it('labels oneOf choices with their titles and submits their values', async () => {
    render(
      <HumanTasksTab
        dagRun={humanTaskRun({
          type: 'object',
          properties: {
            replicas: {
              type: 'integer',
              oneOf: [
                { const: 1, title: 'One replica' },
                { const: 3, title: 'Three replicas' },
              ],
            },
          },
          required: ['replicas'],
        })}
        onChanged={vi.fn()}
      />
    );

    fireEvent.click(screen.getByRole('button', { name: 'Three replicas' }));

    await waitFor(() =>
      expect(postMock).toHaveBeenCalledWith(
        '/dag-runs/{name}/{dagRunId}/human-tasks/{stepId}/complete',
        expect.objectContaining({ body: { replicas: 3 } })
      )
    );
  });

  it('offers push-back beside the choices', () => {
    const dagRun = pushBackRun();
    const task = dagRun.nodes[0]?.step.humanTask;
    if (!task) throw new Error('expected a human task fixture');
    task.form = decisionForm;

    render(<HumanTasksTab dagRun={dagRun} onChanged={vi.fn()} />);

    expect(
      screen.getByRole('button', { name: 'Request changes' })
    ).toBeVisible();
    const choices = screen.getByRole('group', { name: 'Merge it?' });
    expect(
      within(choices)
        .getAllByRole('button')
        .map((button) => button.textContent)
    ).toEqual(['Merge', 'Skip']);
  });

  it('disables the choices without workspace execute permission', () => {
    vi.mocked(useCanExecuteForWorkspace).mockReturnValue(false);
    render(
      <HumanTasksTab dagRun={humanTaskRun(decisionForm)} onChanged={vi.fn()} />
    );

    expect(screen.getByRole('button', { name: 'Merge' })).toBeDisabled();
    expect(screen.getByRole('button', { name: 'Skip' })).toBeDisabled();
  });

  // An optional choice can be left empty, and a second field needs the form,
  // so neither completes on a single click.
  it.each([
    {
      name: 'an optional choice',
      form: { ...decisionForm, required: [] },
    },
    {
      name: 'a choice beside another field',
      form: {
        ...decisionForm,
        properties: {
          ...decisionForm.properties,
          note: { type: 'string', title: 'Note' },
        },
      },
    },
  ])('keeps the form for $name', ({ form }) => {
    render(<HumanTasksTab dagRun={humanTaskRun(form)} onChanged={vi.fn()} />);

    expect(screen.getByRole('radio', { name: 'Merge' })).toBeVisible();
    expect(screen.getByRole('button', { name: 'Complete task' })).toBeVisible();
  });
});

describe('HumanTasksTab push-back', () => {
  it('offers push-back only when the task declares it', () => {
    render(<HumanTasksTab dagRun={humanTaskRun()} onChanged={vi.fn()} />);

    expect(
      screen.queryByRole('button', { name: 'Request changes' })
    ).not.toBeInTheDocument();
  });

  it('submits feedback with the reviewed iteration', async () => {
    const onChanged = vi.fn();
    render(<HumanTasksTab dagRun={pushBackRun()} onChanged={onChanged} />);

    fireEvent.click(screen.getByRole('button', { name: 'Request changes' }));
    expect(
      screen.getByText(
        'implement and the steps that depend on it run again with your feedback. This task reopens afterward.'
      )
    ).toBeVisible();
    expect(
      screen.queryByRole('button', { name: 'Complete task' })
    ).not.toBeInTheDocument();
    fireEvent.change(screen.getByLabelText(/Feedback/), {
      target: { value: 'Add tests' },
    });
    fireEvent.click(screen.getByRole('button', { name: 'Request changes' }));

    await waitFor(() =>
      expect(postMock).toHaveBeenCalledWith(
        '/dag-runs/{name}/{dagRunId}/human-tasks/{stepId}/push-back',
        {
          params: {
            path: { name: 'deploy', dagRunId: 'run-1', stepId: 'review' },
            query: { remoteNode: 'worker-a', expectedIteration: 0 },
          },
          body: { feedback: 'Add tests' },
        }
      )
    );
    expect(onChanged).toHaveBeenCalledTimes(1);
  });

  it('requires the feedback form before posting', async () => {
    render(<HumanTasksTab dagRun={pushBackRun()} onChanged={vi.fn()} />);

    fireEvent.click(screen.getByRole('button', { name: 'Request changes' }));
    fireEvent.click(screen.getByRole('button', { name: 'Request changes' }));

    expect(
      await screen.findByText(
        'Fix the highlighted form errors before requesting changes.'
      )
    ).toBeVisible();
    expect(postMock).not.toHaveBeenCalled();
  });

  it('pushes back without a feedback form using an empty object', async () => {
    render(<HumanTasksTab dagRun={pushBackRun(null, 2)} onChanged={vi.fn()} />);

    fireEvent.click(screen.getByRole('button', { name: 'Request changes' }));
    fireEvent.click(screen.getByRole('button', { name: 'Request changes' }));

    await waitFor(() =>
      expect(postMock).toHaveBeenCalledWith(
        '/dag-runs/{name}/{dagRunId}/human-tasks/{stepId}/push-back',
        expect.objectContaining({
          params: expect.objectContaining({
            query: { remoteNode: 'worker-a', expectedIteration: 2 },
          }),
          body: {},
        })
      )
    );
  });

  it('returns to completion without posting when cancelled', () => {
    render(<HumanTasksTab dagRun={pushBackRun()} onChanged={vi.fn()} />);

    fireEvent.click(screen.getByRole('button', { name: 'Request changes' }));
    fireEvent.click(screen.getByRole('button', { name: 'Cancel' }));

    expect(screen.getByRole('button', { name: 'Complete task' })).toBeEnabled();
    expect(screen.queryByLabelText(/Feedback/)).not.toBeInTheDocument();
    expect(postMock).not.toHaveBeenCalled();
  });

  it('shows a rejected push-back and keeps the feedback', async () => {
    postMock.mockResolvedValueOnce({
      error: {
        message: 'human task step "review" is at push-back iteration 1, not 0',
      },
    });
    render(<HumanTasksTab dagRun={pushBackRun()} onChanged={vi.fn()} />);

    fireEvent.click(screen.getByRole('button', { name: 'Request changes' }));
    fireEvent.change(screen.getByLabelText(/Feedback/), {
      target: { value: 'Add tests' },
    });
    fireEvent.click(screen.getByRole('button', { name: 'Request changes' }));

    expect(
      await screen.findByText(/is at push-back iteration 1, not 0/)
    ).toBeVisible();
    expect(screen.getByLabelText(/Feedback/)).toHaveValue('Add tests');
  });

  it('shows the iteration and previous push-backs of a reopened task', () => {
    const dagRun = pushBackRun(feedbackForm, 1);
    const node = dagRun.nodes[0];
    if (!node) throw new Error('expected a human task fixture');
    node.pushBackHistory = [
      {
        iteration: 1,
        by: 'alice',
        at: '2026-07-21T01:02:03Z',
        inputs: { feedback: 'Add tests' },
      },
    ];
    render(<HumanTasksTab dagRun={dagRun} onChanged={vi.fn()} />);

    expect(screen.getByText('Previous Push-backs')).toBeVisible();
    expect(screen.getByText('feedback="Add tests"')).toBeVisible();
    expect(screen.getAllByText(/Iteration/).length).toBeGreaterThan(0);
  });

  // A reopened task is a new review, so the previous mode and draft must not
  // carry over from the earlier iteration.
  it('starts a fresh review when the task reopens at a new iteration', () => {
    const { rerender } = render(
      <HumanTasksTab dagRun={pushBackRun()} onChanged={vi.fn()} />
    );
    fireEvent.click(screen.getByRole('button', { name: 'Request changes' }));
    fireEvent.change(screen.getByLabelText(/Feedback/), {
      target: { value: 'Add tests' },
    });

    rerender(
      <HumanTasksTab
        dagRun={pushBackRun(feedbackForm, 1)}
        onChanged={vi.fn()}
      />
    );

    expect(screen.getByRole('button', { name: 'Complete task' })).toBeEnabled();
    expect(screen.queryByLabelText(/Feedback/)).not.toBeInTheDocument();
  });

  it.each([
    {
      name: 'without execute permission',
      canExecute: false,
      status: Status.Waiting,
    },
    {
      name: 'while the run is queued',
      canExecute: true,
      status: Status.Queued,
    },
  ])('disables push-back $name', ({ canExecute, status }) => {
    vi.mocked(useCanExecuteForWorkspace).mockReturnValue(canExecute);
    render(
      <HumanTasksTab
        dagRun={{ ...pushBackRun(), status }}
        onChanged={vi.fn()}
      />
    );

    expect(
      screen.getByRole('button', { name: 'Request changes' })
    ).toBeDisabled();
  });
});

// parity:test-human-tasks-approval
function twoTaskRun(): components['schemas']['DAGRunDetails'] {
  const dagRun = pushBackRun(feedbackForm, 1);
  const first = dagRun.nodes[0];
  if (!first?.step.humanTask) throw new Error('expected a human task fixture');
  const second = {
    ...first,
    step: {
      id: 'signoff',
      name: 'Security sign-off',
      humanTask: { prompt: 'Confirm the security review.' },
    },
    approvalIteration: undefined,
  };
  return {
    ...dagRun,
    humanTaskResumePending: true,
    nodes: [first, second],
  };
}

describe('HumanTasksTab output without a step filter', () => {
  it('renders the resume alert and every waiting task', () => {
    render(<HumanTasksTab dagRun={twoTaskRun()} onChanged={vi.fn()} />);

    expect(
      screen.getByText(
        'Task input is safely stored, but the DAG-run still needs to be queued for resume.'
      )
    ).toBeVisible();
    expect(screen.getByRole('button', { name: 'Retry queue' })).toBeEnabled();
    expect(screen.getByText('Confirm the production release.')).toBeVisible();
    expect(screen.getByText('Confirm the security review.')).toBeVisible();
    expect(
      screen.getAllByRole('button', { name: 'Complete task' })
    ).toHaveLength(2);
  });

  it('renders the notice of a queued run', () => {
    render(
      <HumanTasksTab
        dagRun={{ ...humanTaskRun(), status: Status.Queued }}
        onChanged={vi.fn()}
      />
    );

    expect(screen.getByText(runExecutingNotice)).toBeVisible();
    expect(
      screen.getByRole('button', { name: 'Complete task' })
    ).toBeDisabled();
  });

  it('renders the empty state', () => {
    render(
      <HumanTasksTab
        dagRun={{ ...humanTaskRun(), nodes: [] }}
        onChanged={vi.fn()}
      />
    );

    expect(screen.getByText('No human tasks are waiting.')).toBeVisible();
    expect(screen.queryByRole('button')).toBeNull();
  });
});

describe('HumanTasksTab step filter', () => {
  it('shows only the task of the step, without the resume alert', () => {
    render(
      <HumanTasksTab
        dagRun={twoTaskRun()}
        onChanged={vi.fn()}
        stepName="Security sign-off"
      />
    );

    expect(screen.getByText('Confirm the security review.')).toBeVisible();
    expect(screen.queryByText('Confirm the production release.')).toBeNull();
    expect(screen.queryByRole('button', { name: 'Retry queue' })).toBeNull();
    expect(
      screen.getAllByRole('button', { name: 'Complete task' })
    ).toHaveLength(1);
  });

  it('completes the task of the step', async () => {
    const onChanged = vi.fn();
    render(
      <HumanTasksTab
        dagRun={twoTaskRun()}
        onChanged={onChanged}
        stepName="Security sign-off"
      />
    );

    fireEvent.click(screen.getByRole('button', { name: 'Complete task' }));

    await waitFor(() =>
      expect(postMock).toHaveBeenCalledWith(
        '/dag-runs/{name}/{dagRunId}/human-tasks/{stepId}/complete',
        {
          params: {
            path: { name: 'deploy', dagRunId: 'run-1', stepId: 'signoff' },
            query: { remoteNode: 'worker-a' },
          },
          body: {},
        }
      )
    );
    expect(onChanged).toHaveBeenCalledTimes(1);
  });

  it('keeps the workspace execute gate', () => {
    vi.mocked(useCanExecuteForWorkspace).mockReturnValue(false);
    render(
      <HumanTasksTab
        dagRun={twoTaskRun()}
        onChanged={vi.fn()}
        stepName="Release review"
      />
    );

    expect(useCanExecuteForWorkspace).toHaveBeenCalledWith('production');
    expect(
      screen.getByRole('button', { name: 'Complete task' })
    ).toBeDisabled();
    expect(
      screen.getByRole('button', { name: 'Request changes' })
    ).toBeDisabled();
  });

  it('shows the empty state for a step without a waiting task', () => {
    render(
      <HumanTasksTab
        dagRun={twoTaskRun()}
        onChanged={vi.fn()}
        stepName="build"
      />
    );

    expect(screen.getByText('No human tasks are waiting.')).toBeVisible();
  });
});
