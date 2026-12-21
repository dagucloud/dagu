// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { fireEvent, render, screen, waitFor } from '@testing-library/react';
import { afterEach, describe, expect, it, vi } from 'vitest';

import {
  ChatMessageRole,
  components,
  NodeStatus,
  NodeStatusLabel,
  Status,
  StatusLabel,
} from '@/api/v1/schema';
import { ChatStepConversation } from '../ChatStepConversation';

type Details = components['schemas']['DAGRunDetails'];
type Node = components['schemas']['Node'];

const api = vi.hoisted(() => ({
  POST: vi.fn(),
  mutate: vi.fn(),
  queries: [] as Array<{ path: string; config: unknown }>,
}));

vi.mock('@/hooks/api', () => ({
  useClient: () => ({ POST: api.POST }),
  useQuery: (path: string, init: unknown, config: unknown) => {
    if (init) api.queries.push({ path, config });
    return {
      data: init
        ? {
            messages: [
              { role: ChatMessageRole.user, content: 'Propose a plan.' },
              { role: ChatMessageRole.assistant, content: 'reply 1' },
            ],
            toolDefinitions: [],
          }
        : undefined,
      isLoading: false,
      mutate: api.mutate,
    };
  },
}));

vi.mock('@/contexts/RemoteNodeContext', () => ({
  useRemoteNode: () => 'local',
}));

vi.mock('@/contexts/AuthContext', () => ({
  useCanExecuteForWorkspace: () => true,
}));

vi.mock('../../common/InlineLogViewer', () => ({
  InlineLogViewer: ({ stepName }: { stepName: string }) => (
    <div data-testid="turn-log">{stepName}</div>
  ),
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

    fireEvent.click(screen.getByRole('button', { name: 'End chat' }));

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

  it('shows the log and disables the field while a turn runs', () => {
    renderConversation(chatRun(chatNode(NodeStatus.Running)));

    expect(screen.getByTestId('turn-log')).toHaveTextContent('plan');
    expect(
      screen.getByRole('textbox', { name: 'Message to plan' })
    ).toBeDisabled();
    expect(screen.getByRole('button', { name: 'End chat' })).toBeDisabled();
  });

  it('disables the field while a sent message waits for its turn', () => {
    renderConversation(
      chatRun(
        chatNode(NodeStatus.NotStarted, { chat: { messagePending: true } }),
        { status: Status.Queued, statusLabel: StatusLabel.queued }
      )
    );

    expect(
      screen.getByRole('textbox', { name: 'Message to plan' })
    ).toBeDisabled();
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
    expect(screen.queryByRole('button', { name: 'End chat' })).toBeNull();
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
