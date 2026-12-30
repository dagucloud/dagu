// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { fireEvent, render, screen, within } from '@testing-library/react';
import { beforeEach, describe, expect, it, vi } from 'vitest';
import { NodeRunStatus, NodeStatus, Status } from '@/api/v1/schema';
import { node, run } from '../../data/__tests__/fixtures';
import { CommandOutput } from '../CommandOutput';

const mocks = vi.hoisted(() => ({
  query: vi.fn(),
  tail: vi.fn(),
  mutate: vi.fn(),
}));
vi.mock('@/hooks/usePrefersReducedMotion', () => ({
  usePrefersReducedMotion: () => true,
}));
vi.mock('@/contexts/RemoteNodeContext', () => ({
  useRemoteNode: () => 'server-a',
}));
vi.mock('@/hooks/api', () => ({
  useQuery: (...args: unknown[]) => mocks.query(...args),
}));
vi.mock('@/features/dags/hooks/useStepLogTail', () => ({
  useStepLogTail: (...args: unknown[]) => mocks.tail(...args),
}));
vi.mock('@/features/dags/components/dag-execution/StepLog', () => ({
  default: ({ dagRunId }: { dagRunId: string }) => (
    <span>expanded {dagRunId}</span>
  ),
}));

const parent = run(
  'parent',
  [node('rollout', NodeStatus.Failed, { nodeRuns: { total: 3, failed: 1 } })],
  Status.Failed,
  { rootDAGRunName: 'root', rootDAGRunId: 'root-id' }
);
beforeEach(() => {
  vi.clearAllMocks();
  mocks.tail.mockImplementation(({ dagRunId, stepName }, { stream }) => ({
    data: { content: dagRunId + ' ' + stepName + ' ' + stream },
  }));
  mocks.query.mockImplementation((path, init) => {
    if (!init) return {};
    const route = init.params.path;
    if (path.endsWith('/node-runs'))
      return {
        data: {
          steps: [{ name: 'rollout' }],
          pagination: { totalPages: 2 },
          items: [
            {
              node: 'web-1',
              runs: [
                {
                  step: 'rollout',
                  status: NodeRunStatus.failed,
                  failedStep: 'deploy',
                  dagRunId: 'one',
                },
              ],
            },
            {
              node: 'web-2',
              runs: [
                {
                  step: 'rollout',
                  status: NodeRunStatus.running,
                  dagRunId: 'two',
                },
              ],
            },
            {
              node: 'web-3',
              runs: [
                {
                  step: 'rollout',
                  status: NodeRunStatus.disabled,
                  dagRunId: 'old',
                },
              ],
            },
          ],
        },
        mutate: mocks.mutate,
      };
    return {
      data: {
        dagRunDetails: run(
          route.subDAGRunId,
          [node('prepare'), node('deploy')],
          Status.Success,
          { rootDAGRunName: 'root', rootDAGRunId: 'root-id' }
        ),
      },
      mutate: mocks.mutate,
    };
  });
});

describe('command output', () => {
  it('groups actual child streams under their hosts and skips disabled nodes', () => {
    render(<CommandOutput details={parent}>scheduler</CommandOutput>);
    const first = within(screen.getByRole('region', { name: 'web-1' }));
    expect(first.getByText('one deploy stdout')).toBeVisible();
    expect(first.getByText('one deploy stderr')).toBeVisible();
    expect(screen.getByText('two prepare stdout')).toBeVisible();
    expect(
      mocks.query.mock.calls.some(
        ([, init]) => init?.params.path.subDAGRunId === 'old'
      )
    ).toBe(false);
    expect(
      mocks.query.mock.calls.some(
        ([path, init]) =>
          path.endsWith('/node-runs') &&
          init?.params.path.subDAGRunId === 'parent' &&
          init.params.path.name === 'root' &&
          init.params.path.dagRunId === 'root-id' &&
          init.params.query.remoteNode === 'server-a'
      )
    ).toBe(true);
    fireEvent.change(first.getByRole('combobox'), {
      target: { value: 'prepare' },
    });
    expect(first.getByText('one prepare stdout')).toBeVisible();
    fireEvent.click(first.getByText('Full log'));
    expect(first.getByText('expanded one')).toBeVisible();
    fireEvent.click(screen.getByText('Scheduler log'));
    expect(screen.getByText('scheduler')).toBeVisible();
    expect(screen.queryByText('two prepare stdout')).toBeNull();
  });
  it('filters at the server and resets pagination', () => {
    render(<CommandOutput details={parent}>scheduler</CommandOutput>);
    fireEvent.click(screen.getByText('Next'));
    fireEvent.click(screen.getByLabelText('Failed only'));
    const calls = mocks.query.mock.calls.filter(
      ([path, init]) => path.endsWith('/node-runs') && !!init
    );
    expect(calls[calls.length - 1]?.[1].params.query).toMatchObject({
      failedOnly: true,
      step: 'rollout',
      page: 1,
      perPage: 4,
    });
  });
  it('refreshes child details once when an active node finishes', () => {
    const renderOutput = () => (
      <CommandOutput details={parent}>scheduler</CommandOutput>
    );
    const view = render(renderOutput());
    expect(mocks.mutate).not.toHaveBeenCalled();
    const query = mocks.query.getMockImplementation()!;
    mocks.query.mockImplementation((path, init) => {
      const result = query(path, init);
      if (init && path.endsWith('/node-runs')) {
        result.data.items[1].runs[0].status = NodeRunStatus.succeeded;
      }
      return result;
    });
    view.rerender(renderOutput());
    view.rerender(renderOutput());
    expect(mocks.mutate).toHaveBeenCalledTimes(1);
  });
  it('opens live command output without consulting node inventory for normal steps', () => {
    render(
      <CommandOutput
        details={run('plain', [
          node('start', NodeStatus.Running, { stdout: 'start.out' }),
        ])}
      >
        scheduler
      </CommandOutput>
    );
    expect(screen.getByText('plain start stdout')).toBeVisible();
    expect(mocks.tail).toHaveBeenCalledWith(
      expect.objectContaining({ dagRunId: 'plain' }),
      expect.objectContaining({ live: true })
    );
    expect(mocks.query).not.toHaveBeenCalled();
  });
});
