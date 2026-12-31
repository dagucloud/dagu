// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { fireEvent, render, screen } from '@testing-library/react';
import { SWRConfig } from 'swr';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { NodeRunStatus, NodeStatus, Status } from '@/api/v1/schema';
import { deferred, node, run } from '../../data/__tests__/fixtures';
import type { ApiDAGRunDetails } from '../../data/types';
import { NodeOutput } from '../NodeOutput';

type Init = {
  params: { path: { subDAGRunId?: string }; query: { page?: number } };
};

// The reads go through SWR, which decides what stays shown and what is read
// again. Only the server is a fake.
const server = vi.hoisted(() => ({
  nodeRuns: vi.fn(),
  child: vi.fn(),
}));
vi.mock('@/hooks/api', async () => {
  const { createQueryHook } = await import('swr-openapi');
  const GET = (path: string, init: Init) =>
    path.endsWith('/node-runs')
      ? server.nodeRuns(init.params.query.page)
      : server.child(init.params.path.subDAGRunId);
  return { useQuery: createQueryHook({ GET } as never, '/') };
});
vi.mock('@/contexts/RemoteNodeContext', () => ({
  useRemoteNode: () => 'local',
}));
vi.mock('@/hooks/usePrefersReducedMotion', () => ({
  usePrefersReducedMotion: () => true,
}));
vi.mock('@/features/dags/hooks/useStepLogTail', () => ({
  useStepLogTail: (
    { dagRunId, stepName }: { dagRunId: string; stepName: string },
    { stream }: { stream: string }
  ) => ({ data: { content: `${dagRunId} ${stepName} ${stream}` } }),
}));
vi.mock('@/features/dags/components/dag-execution/StepLog', () => ({
  default: () => null,
}));

const log = (name: string) => ({
  stdout: `${name}.out`,
  stderr: `${name}.err`,
});

function hosts(
  names: string[],
  status = NodeRunStatus.succeeded,
  totalPages = 1
) {
  return {
    data: {
      steps: [],
      pagination: { totalPages },
      items: names.map((name) => ({
        node: name,
        runs: [{ step: 'rollout', status, dagRunId: `run-${name}` }],
      })),
    },
  };
}

function childRun(id: string, extra: Partial<ApiDAGRunDetails> = {}) {
  return {
    data: {
      dagRunDetails: run(
        id,
        [node('deploy', undefined, log('deploy'))],
        undefined,
        {
          rootDAGRunName: 'demo',
          rootDAGRunId: 'root',
          ...extra,
        }
      ),
    },
  };
}

function show(running = 0) {
  const step = node('rollout', NodeStatus.Running, {
    ...log('rollout'),
    nodeRuns: { total: 2, running },
  });
  return (
    <SWRConfig value={cache}>
      <NodeOutput details={run('root', [step], Status.Running)} step={step} />
    </SWRConfig>
  );
}

let cache: { provider: () => Map<string, never> };

beforeEach(() => {
  const entries = new Map<string, never>();
  cache = { provider: () => entries };
  server.nodeRuns.mockReset();
  server.child.mockReset().mockImplementation(async (id) => childRun(id));
});
afterEach(() => vi.useRealTimers());

describe('node output', () => {
  it('keeps the hosts of a page until the next page is read', async () => {
    const next = deferred();
    server.nodeRuns.mockImplementation((page) =>
      page === 1
        ? Promise.resolve(hosts(['web-1'], undefined, 2))
        : next.promise
    );
    render(show());
    expect(await screen.findByText('run-web-1 deploy stdout')).toBeVisible();

    fireEvent.click(screen.getByText('Next'));
    expect(screen.getByText('run-web-1 deploy stdout')).toBeVisible();

    next.resolve(hosts(['web-2'], undefined, 2));
    expect(await screen.findByText('run-web-2 deploy stdout')).toBeVisible();
    expect(screen.queryByText('run-web-1 deploy stdout')).toBeNull();
  });

  it('keeps the hosts when they cannot be read again, and retries', async () => {
    server.nodeRuns.mockResolvedValueOnce(hosts(['web-1']));
    const view = render(show(1));
    expect(await screen.findByText('run-web-1 deploy stdout')).toBeVisible();

    server.nodeRuns.mockResolvedValueOnce({ error: { message: 'down' } });
    view.rerender(show(0));
    expect(
      await screen.findByText('Could not load the node runs.')
    ).toBeVisible();
    expect(screen.getByText('run-web-1 deploy stdout')).toBeVisible();

    server.nodeRuns.mockResolvedValueOnce(hosts(['web-1', 'web-2']));
    fireEvent.click(screen.getByText('Retry'));
    expect(await screen.findByText('run-web-2 deploy stdout')).toBeVisible();
    expect(screen.queryByText('Could not load the node runs.')).toBeNull();
  });

  // A host is running for a moment before its child run is recorded.
  it('waits for the child run of a host that just started', async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    server.nodeRuns.mockResolvedValue(hosts(['web-1'], NodeRunStatus.running));
    server.child.mockResolvedValueOnce({ error: { code: 'not_found' } });
    render(show(1));
    expect(await screen.findByText('Waiting for execution...')).toBeVisible();
    expect(screen.queryByText('Failed to load DAG run details')).toBeNull();

    await vi.advanceTimersByTimeAsync(3000);
    expect(await screen.findByText('run-web-1 deploy stdout')).toBeVisible();
  });

  it('keeps the step of a host that the reader scrolled', async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    server.nodeRuns.mockResolvedValue(hosts(['web-1'], NodeRunStatus.running));
    server.child
      .mockImplementationOnce(async (id) =>
        childRun(id, {
          nodes: [
            node('build', NodeStatus.Running, log('build')),
            node('deploy', NodeStatus.NotStarted),
          ],
        })
      )
      .mockImplementation(async (id) =>
        childRun(id, {
          nodes: [
            node('build', NodeStatus.Success, log('build')),
            node('deploy', NodeStatus.Running, log('deploy')),
          ],
        })
      );
    render(show(1));
    fireEvent.wheel(await screen.findByText('run-web-1 build stdout'));

    await vi.advanceTimersByTimeAsync(3000);
    // The picker shows once the second step has a log.
    expect(await screen.findByRole('combobox')).toHaveValue('build');
    expect(screen.getByText('run-web-1 build stdout')).toBeVisible();
  });

  it('offers the handlers of a child run next to its steps', async () => {
    server.nodeRuns.mockResolvedValue(hosts(['web-1']));
    server.child.mockImplementation(async (id) =>
      childRun(id, { onExit: node('cleanup', undefined, log('cleanup')) })
    );
    render(show());
    fireEvent.change(await screen.findByRole('combobox'), {
      target: { value: 'cleanup' },
    });
    expect(screen.getByText('run-web-1 cleanup stdout')).toBeVisible();
  });
});
