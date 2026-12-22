// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { render, screen } from '@testing-library/react';
import userEvent from '@/test/userEvent';
import { expect, it, vi } from 'vitest';
import { components, NodeStatus, Status } from '@/api/v1/schema';
import { RemoteNodeProvider } from '@/contexts/RemoteNodeContext';
import { StepExecutions } from '../StepExecutions';

const post = vi.hoisted(() => vi.fn());
const get = vi.hoisted(() => vi.fn());
vi.mock('@/hooks/api', () => ({ useClient: () => ({ POST: post, GET: get }) }));

function controls(status: Status, stepStatus = NodeStatus.Success) {
  const run = {
    name: 'demo',
    dagRunId: 'run',
    attemptId: 'attempt',
    status,
  } as components['schemas']['DAGRunDetails'];
  const node = {
    step: { name: 'publish' },
    status: stepStatus,
    executionId: 'first',
  } as components['schemas']['Node'];
  return (
    <RemoteNodeProvider remoteNode="local">
      <StepExecutions run={run} node={node} canRun refresh={vi.fn()} />
    </RemoteNodeProvider>
  );
}

it.each([true, false])(
  'loads older executions by name for a blocked step (history=%s)',
  async (hasHistory) => {
    const user = userEvent.setup();
    get.mockResolvedValueOnce({
      data: {
        executions: hasHistory
          ? [
              {
                executionId: 'previous',
                attemptId: 'old',
                startedAt: '2026-01-01T00:00:00Z',
                exitCode: 0,
              },
            ]
          : [],
      },
    });
    render(controls(Status.Failed, NodeStatus.Aborted));
    expect(screen.queryByRole('button', { name: 'Clear' })).toBeNull();
    await user.click(screen.getByRole('button', { name: 'Executions' }));
    await user.click(screen.getByRole('button', { name: 'Load executions' }));
    expect(get.mock.lastCall?.[1].params.path.stepName).toBe('publish');
    expect(
      await screen.findByText(
        hasHistory ? /previous/ : 'No recorded executions'
      )
    ).toBeVisible();
    if (hasHistory) {
      get.mockResolvedValueOnce({ data: { content: 'first', nextOffset: 5 } });
      await user.click(screen.getByRole('button', { name: 'stdout' }));
      get.mockResolvedValueOnce({ data: { content: 'last', nextOffset: 0 } });
      await user.click(await screen.findByRole('button', { name: 'Next page' }));
      const last = await screen.findByText('last');
      expect(last.nextSibling).toBeNull();
      expect(screen.queryByRole('button', { name: 'Next page' })).toBeNull();
    }
  }
);

it('never offers Clear on a running command', () => {
  render(controls(Status.Running, NodeStatus.Running));
  expect(screen.queryByRole('button', { name: 'Clear' })).toBeNull();
});

it('discards a live preview when the run settles', async () => {
  const user = userEvent.setup();
  post.mockResolvedValueOnce({
    data: {
      clear: ['publish'],
      recheck: [],
      keep: ['notify'],
      confirmation: 'live',
    },
  });
  const { rerender } = render(controls(Status.Running));
  await user.click(screen.getByRole('button', { name: 'Clear' }));
  await user.click(screen.getByRole('button', { name: 'Preview scope' }));
  expect(await screen.findByText(/notify/)).toBeVisible();
  expect(screen.getByRole('button', { name: 'Confirm clear' })).toBeEnabled();
  rerender(controls(Status.Success));
  expect(screen.getByText(/new attempt/)).toBeVisible();
  expect(screen.queryByRole('button', { name: 'Confirm clear' })).toBeNull();
  post.mockRejectedValueOnce({
    data: { message: 'Select Include downstream.' },
  });
  await user.click(screen.getByRole('button', { name: 'Preview scope' }));
  expect(await screen.findByRole('alert')).toHaveTextContent(
    'Select Include downstream.'
  );
  post.mockResolvedValueOnce({
    data: {
      clear: ['publish', 'notify'],
      keep: [],
      recheck: [],
      lifecycle: ['onExit'],
      confirmation: 'terminal',
    },
  });
  await user.click(
    screen.getByRole('checkbox', { name: 'Include downstream' })
  );
  expect(await screen.findByText(/onExit/)).toBeVisible();
  post.mockResolvedValueOnce({ data: { attemptId: 'next' } });
  await user.click(screen.getByRole('button', { name: 'Confirm clear' }));
  expect(post.mock.lastCall?.[1].body).toEqual({
    stepName: 'publish',
    executionId: 'first',
    includeDownstream: true,
    confirmation: 'terminal',
  });
});
