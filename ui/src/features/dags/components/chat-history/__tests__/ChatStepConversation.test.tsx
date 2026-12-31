// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import {
  act,
  fireEvent,
  render,
  screen,
  waitFor,
} from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import {
  ChatMessageRole,
  components,
  DAGRunConditionStatus,
  NodeStatus,
  NodeStatusLabel,
  Status,
  StatusLabel,
  Stream,
} from '@/api/v1/schema';
import { ChatStepConversation } from '../ChatStepConversation';

type Details = components['schemas']['DAGRunDetails'];
type Node = components['schemas']['Node'];

const api = vi.hoisted(() => ({
  POST: vi.fn(),
  mutate: vi.fn(),
  queries: [] as Array<{ path: string; config: unknown }>,
  messages: [] as unknown[],
  error: undefined as unknown,
  isValidating: false,
  logs: {} as Record<string, string>,
}));

vi.mock('@/hooks/api', () => ({
  useClient: () => ({ POST: api.POST }),
  useQuery: (path: string, init: unknown, config: unknown) => {
    if (init) api.queries.push({ path, config });
    return {
      data: init
        ? {
            messages: api.messages,
            toolDefinitions: [],
          }
        : undefined,
      error: init ? api.error : undefined,
      isLoading: false,
      isValidating: api.isValidating,
      mutate: api.mutate,
    };
  },
}));

vi.mock('@/contexts/RemoteNodeContext', () => ({
  useRemoteNode: () => 'local',
}));

vi.mock('@/contexts/AuthContext', () => ({
  useCanExecute: () => true,
}));

vi.mock('../../../hooks/useStepLogTail', () => ({
  useStepLogTail: (_source: unknown, { stream }: { stream: Stream }) => ({
    data: { content: api.logs[stream] },
    isLoading: false,
  }),
}));

function chatNode(status: NodeStatus, patch: Partial<Node> = {}): Node {
  return {
    step: { name: 'plan', chat: true, executorConfig: { type: 'chat' } },
    stdout: '',
    stderr: '',
    startedAt: '2026-12-20T00:00:00Z',
    finishedAt: '2026-12-20T00:00:05Z',
    status,
    statusLabel: NodeStatusLabel.waiting,
    retryCount: 0,
    doneCount: 1,
    ...patch,
  } as Node;
}

function chatRun(node: Node, patch: Partial<Details> = {}): Details {
  return {
    name: 'deploy',
    dagRunId: 'run-1',
    rootDAGRunName: 'deploy',
    rootDAGRunId: 'run-1',
    status:
      node.status === NodeStatus.Waiting ? Status.Waiting : Status.Running,
    statusLabel: StatusLabel.waiting,
    autoRetryCount: 0,
    startedAt: '',
    finishedAt: '',
    log: '',
    nodes: [node],
    ...patch,
  } as Details;
}

function renderConversation(dagRun: Details, onChanged = vi.fn()) {
  const node = dagRun.nodes[0]!;
  const view = render(
    <ChatStepConversation dagRun={dagRun} node={node} onChanged={onChanged} />
  );
  return { ...view, onChanged };
}

beforeEach(() => {
  api.isValidating = false;
  api.error = undefined;
  api.logs = { stdout: 'half of the **reply**', stderr: '' };
  api.messages = [
    { role: ChatMessageRole.user, content: 'Propose a plan.' },
    { role: ChatMessageRole.assistant, content: 'reply 1' },
  ];
});

afterEach(() => {
  api.POST.mockReset();
  api.mutate.mockReset();
  api.queries.length = 0;
});

describe('ChatStepConversation', () => {
  it('sends a message to a waiting chat step', async () => {
    api.POST.mockResolvedValue({ data: { resumed: true } });
    const { onChanged } = renderConversation(
      chatRun(chatNode(NodeStatus.Waiting))
    );

    expect(screen.getByText('reply 1')).toBeVisible();
    const field = screen.getByRole('textbox', { name: 'Message to plan' });
    fireEvent.change(field, { target: { value: 'Take plan B.' } });
    fireEvent.click(screen.getByRole('button', { name: 'Send' }));

    await waitFor(() => expect(onChanged).toHaveBeenCalled());
    expect(api.POST).toHaveBeenCalledWith(
      '/dag-runs/{name}/{dagRunId}/steps/{stepName}/messages',
      {
        params: {
          path: { name: 'deploy', dagRunId: 'run-1', stepName: 'plan' },
          query: { remoteNode: 'local' },
        },
        body: { message: 'Take plan B.' },
      }
    );
    expect(field).toHaveValue('');
    // The message shows before the kept conversation holds it.
    expect(screen.getByText('Take plan B.')).toBeVisible();
    fireEvent.change(field, { target: { value: 'One more.' } });
    expect(screen.getByRole('button', { name: 'Send' })).toBeDisabled();
  });

  it('takes a message while another branch of the run runs', async () => {
    api.POST.mockResolvedValue({ data: { resumed: true } });
    renderConversation(
      chatRun(chatNode(NodeStatus.Waiting), { status: Status.Running })
    );

    expect(screen.getByRole('button', { name: 'Finish chat' })).toBeEnabled();
    fireEvent.change(screen.getByRole('textbox', { name: 'Message to plan' }), {
      target: { value: 'Take plan B.' },
    });
    fireEvent.click(screen.getByRole('button', { name: 'Send' }));

    await waitFor(() => expect(api.POST).toHaveBeenCalledTimes(1));
  });

  it('keeps what is written while a message is sent', async () => {
    let deliver = (_: unknown) => {};
    api.POST.mockReturnValue(new Promise((resolve) => (deliver = resolve)));
    renderConversation(chatRun(chatNode(NodeStatus.Waiting)));
    const field = screen.getByRole('textbox', { name: 'Message to plan' });
    fireEvent.change(field, { target: { value: 'First' } });
    fireEvent.keyDown(field, { key: 'Enter' });
    fireEvent.change(field, { target: { value: 'Second' } });

    await act(async () => deliver({ data: { resumed: true } }));

    expect(screen.getByText('First')).toBeVisible();
    expect(field).toHaveValue('Second');
  });

  it('acts on a reply only after the conversation is read', () => {
    api.isValidating = true;
    renderConversation(chatRun(chatNode(NodeStatus.Waiting)));

    expect(screen.getByRole('button', { name: 'Finish chat' })).toBeDisabled();
  });

  // The kept messages can be older than the reply that could not be read.
  it('says that the read failed and acts on no reply until it succeeds', () => {
    api.error = { code: 'internal_error', message: 'permission denied' };
    renderConversation(chatRun(chatNode(NodeStatus.Waiting)));

    expect(screen.getByText('reply 1')).toBeVisible();
    expect(screen.getByRole('alert')).toHaveTextContent('permission denied');
    expect(screen.getByRole('button', { name: 'Finish chat' })).toBeDisabled();
    fireEvent.click(screen.getByRole('button', { name: 'Try again' }));
    expect(api.mutate).toHaveBeenCalledTimes(1);
  });

  it('shows an image of a reply as a link', () => {
    api.messages = [
      { role: 'assistant', content: '![chart](https://example.com/a.png)' },
    ];
    renderConversation(chatRun(chatNode(NodeStatus.Waiting)));

    expect(screen.queryByRole('img')).toBeNull();
    expect(screen.getByRole('link', { name: 'chart' })).toHaveAttribute(
      'href',
      'https://example.com/a.png'
    );
  });

  it('sends on Enter, but not on the Enter of an input method', async () => {
    api.POST.mockResolvedValue({ data: { resumed: true } });
    renderConversation(chatRun(chatNode(NodeStatus.Waiting)));
    const field = screen.getByRole('textbox', { name: 'Message to plan' });
    fireEvent.change(field, { target: { value: '計画B' } });

    fireEvent.keyDown(field, { key: 'Enter', isComposing: true });
    fireEvent.keyDown(field, { key: 'Enter', shiftKey: true });
    expect(api.POST).not.toHaveBeenCalled();

    fireEvent.keyDown(field, { key: 'Enter' });
    await waitFor(() => expect(api.POST).toHaveBeenCalledTimes(1));
  });

  it('names the step that the run continues to and the output', () => {
    const node = chatNode(NodeStatus.Waiting);
    node.step = { ...node.step, output: 'PLAN' };
    const next = chatNode(NodeStatus.NotStarted);
    next.step = { name: 'publish', depends: ['plan'] };
    renderConversation(chatRun(node, { nodes: [node, next] }));

    expect(
      screen.getByRole('button', { name: 'Continue to publish' })
    ).toBeEnabled();
    expect(screen.getByText(/The last reply becomes PLAN\./)).toBeVisible();
    expect(
      screen.getByText(/You cannot come back to the chat after this\./)
    ).toBeVisible();
  });

  it('shows every message in full, with who sent it and where a step joins', () => {
    const long = 'word '.repeat(60).trim();
    api.messages = [
      { role: 'user', content: 'Prompt of draft', metadata: { step: 'draft' } },
      { role: 'assistant', content: long, metadata: { step: 'draft' } },
      {
        role: 'user',
        content: 'Shorter.',
        metadata: { step: 'draft', sentBy: 'alice' },
      },
      { role: 'assistant', content: 'Done.', metadata: { step: 'draft' } },
      { role: 'user', content: 'Prompt of plan', metadata: { step: 'plan' } },
      { role: 'assistant', content: 'Planned.', metadata: { step: 'plan' } },
    ];
    renderConversation(chatRun(chatNode(NodeStatus.Waiting)));

    expect(screen.getByText(long)).toBeVisible();
    expect(screen.getByText('alice')).toBeVisible();
    expect(screen.getAllByText('Step prompt')).toHaveLength(2);
    expect(screen.getByText('plan continues the conversation')).toBeVisible();
  });

  it('ends the chat of a step of a sub run through its root run', async () => {
    api.POST.mockResolvedValue({ data: { resumed: false } });
    renderConversation(
      chatRun(chatNode(NodeStatus.Waiting), {
        dagRunId: 'child-1',
        rootDAGRunName: 'parent',
        rootDAGRunId: 'run-0',
      })
    );

    fireEvent.click(screen.getByRole('button', { name: 'Finish chat' }));

    await waitFor(() => expect(api.POST).toHaveBeenCalled());
    expect(api.POST).toHaveBeenCalledWith(
      '/dag-runs/{name}/{dagRunId}/sub-dag-runs/{subDAGRunId}/steps/{stepName}/end-chat',
      {
        params: {
          path: {
            name: 'parent',
            dagRunId: 'run-0',
            stepName: 'plan',
            subDAGRunId: 'child-1',
          },
          query: { remoteNode: 'local' },
        },
      }
    );
  });

  it('shows the error of a refused message and keeps it', async () => {
    api.POST.mockResolvedValue({
      error: { message: 'step is not waiting for a chat message' },
    });
    const { onChanged } = renderConversation(
      chatRun(chatNode(NodeStatus.Waiting))
    );

    const field = screen.getByRole('textbox', { name: 'Message to plan' });
    fireEvent.change(field, { target: { value: 'Take plan B.' } });
    fireEvent.click(screen.getByRole('button', { name: 'Send' }));

    expect(
      await screen.findByText('step is not waiting for a chat message')
    ).toBeVisible();
    expect(field).toHaveValue('Take plan B.');
    expect(onChanged).not.toHaveBeenCalled();
  });

  it('shows why the last turn failed while the step waits', () => {
    renderConversation(
      chatRun(chatNode(NodeStatus.Waiting, { error: 'the agent is gone' }))
    );

    expect(screen.getByText('the agent is gone')).toBeVisible();
    expect(
      screen.getByRole('textbox', { name: 'Message to plan' })
    ).toBeEnabled();
  });

  it('shows the reply of chat.completion while the model writes it', () => {
    renderConversation(chatRun(chatNode(NodeStatus.Running)));

    expect(screen.getByRole('status')).toHaveTextContent(
      'Working on the reply'
    );
    expect(screen.getByText('reply', { selector: 'strong' })).toBeVisible();
  });

  it('shows what an agent does until it replies', () => {
    api.logs = { stdout: '', stderr: '[Bash] make test' };
    renderConversation(
      chatRun(
        chatNode(NodeStatus.Running, {
          step: {
            name: 'plan',
            chat: true,
            executorConfig: { type: 'harness' },
          },
        } as Partial<Node>)
      )
    );

    expect(screen.getByText('[Bash] make test')).toBeVisible();
  });

  it('says that a saved message waits for a worker', () => {
    renderConversation(
      chatRun(
        chatNode(NodeStatus.Waiting, { chat: { messagePending: true } }),
        {
          conditions: [
            {
              type: 'WorkerReady',
              status: DAGRunConditionStatus.False,
              reason: 'NoMatchingWorker',
              message: 'No worker carries the labels.',
              checkedAt: '2026-12-20T00:01:00Z',
              workerSelector: { gpu: 'true' },
            },
          ],
        }
      )
    );

    expect(screen.getByRole('status')).toHaveTextContent(
      'Message saved. Waits for a worker with gpu=true'
    );
    expect(screen.getByRole('button', { name: 'Send' })).toBeDisabled();
  });

  it.each<[string, Node, Partial<Details>]>([
    ['a turn runs', chatNode(NodeStatus.Running), {}],
    [
      'a sent message waits for its turn',
      chatNode(NodeStatus.NotStarted, { chat: { messagePending: true } }),
      { status: Status.Queued, statusLabel: StatusLabel.queued },
    ],
  ])('takes a draft but sends nothing while %s', (_, node, run) => {
    renderConversation(chatRun(node, run));

    const field = screen.getByRole('textbox', { name: 'Message to plan' });
    fireEvent.change(field, { target: { value: 'Next' } });
    expect(field).toHaveValue('Next');
    fireEvent.keyDown(field, { key: 'Enter' });
    expect(api.POST).not.toHaveBeenCalled();
    expect(screen.getByRole('button', { name: 'Send' })).toBeDisabled();
    expect(screen.getByRole('button', { name: 'Finish chat' })).toBeDisabled();
  });

  it('goes back to an ended chat while its approval waits', async () => {
    api.POST.mockResolvedValue({ data: { resumed: true } });
    const node = chatNode(NodeStatus.Waiting, {
      chat: { endedAt: '2026-12-20T00:01:00Z', endedBy: 'alice' },
    });
    node.step = { ...node.step, approval: { prompt: 'Proceed?' } };
    const dagRun = chatRun(node);
    render(
      <ChatStepConversation
        dagRun={dagRun}
        node={node}
        afterChat={<p>Approval card</p>}
      />
    );
    expect(screen.queryByRole('textbox')).toBeNull();

    fireEvent.click(screen.getByRole('button', { name: 'Back to chat' }));
    expect(screen.queryByText('Approval card')).toBeNull();
    fireEvent.click(screen.getByRole('button', { name: 'Back to approval' }));
    expect(screen.getByText('Approval card')).toBeVisible();
    expect(api.POST).not.toHaveBeenCalled();

    fireEvent.click(screen.getByRole('button', { name: 'Back to chat' }));
    fireEvent.change(screen.getByRole('textbox', { name: 'Message to plan' }), {
      target: { value: 'One more change.' },
    });
    fireEvent.click(screen.getByRole('button', { name: 'Send' }));
    await waitFor(() =>
      expect(api.POST).toHaveBeenCalledWith(
        '/dag-runs/{name}/{dagRunId}/steps/{stepName}/messages',
        expect.objectContaining({ body: { message: 'One more change.' } })
      )
    );
  });

  it('says that an ended chat has ended, without a field', () => {
    renderConversation(
      chatRun(
        chatNode(NodeStatus.Waiting, {
          chat: { endedAt: '2026-12-20T00:01:00Z', endedBy: 'alice' },
        })
      )
    );

    expect(screen.getByText('The chat has ended.')).toBeVisible();
    expect(screen.queryByRole('textbox')).toBeNull();
  });

  it.each<[string, Node, Partial<Details>]>([
    [
      'a failed turn',
      chatNode(NodeStatus.Failed),
      { status: Status.Failed, statusLabel: StatusLabel.failed },
    ],
    [
      'a cancel while a sent message waits',
      chatNode(NodeStatus.NotStarted, { chat: { messagePending: true } }),
      { status: Status.Aborted, statusLabel: StatusLabel.aborted },
    ],
  ])('keeps only the conversation of a chat stopped by %s', (_, node, run) => {
    renderConversation(chatRun(node, run));

    expect(screen.getByText('reply 1')).toBeVisible();
    expect(screen.queryByRole('textbox')).toBeNull();
    expect(screen.queryByRole('button', { name: 'Finish chat' })).toBeNull();
  });

  it('starts another step without the draft of the previous one', () => {
    const { rerender } = renderConversation(
      chatRun(chatNode(NodeStatus.Waiting))
    );
    fireEvent.change(screen.getByRole('textbox', { name: 'Message to plan' }), {
      target: { value: 'Draft for plan' },
    });

    const other = chatRun(
      chatNode(NodeStatus.Waiting, {
        step: { name: 'review', chat: true, executorConfig: { type: 'chat' } },
      } as Partial<Node>)
    );
    rerender(<ChatStepConversation dagRun={other} node={other.nodes[0]!} />);

    expect(
      screen.getByRole('textbox', { name: 'Message to review' })
    ).toHaveValue('');
  });

  // The run's stream updates the run details; a change of the step's state
  // reads the conversation again. Nothing polls it.
  it('reads the messages again when the step state changes, without polling', () => {
    const running = chatRun(chatNode(NodeStatus.Running));
    const { rerender } = renderConversation(running);
    expect(api.mutate).not.toHaveBeenCalled();
    for (const query of api.queries) {
      expect(query.config).toMatchObject({ refreshInterval: 0 });
    }

    const waiting = chatRun(
      chatNode(NodeStatus.Waiting, { finishedAt: '2026-12-20T00:02:00Z' })
    );
    rerender(
      <ChatStepConversation dagRun={waiting} node={waiting.nodes[0]!} />
    );

    expect(api.mutate).toHaveBeenCalledTimes(1);
  });
});
