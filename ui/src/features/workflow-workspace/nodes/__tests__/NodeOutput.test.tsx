// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { act, fireEvent, render, screen, within } from '@testing-library/react';
import { SWRConfig } from 'swr';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { NodeRunStatus, NodeStatus, Status } from '@/api/v1/schema';
import {
  connectedSSE,
  idleSSE,
  node,
  run,
} from '../../data/__tests__/fixtures';
import type { ApiDAGRunDetails } from '../../data/types';
import { NodeOutput } from '../NodeOutput';

type Query = {
  page: number;
  step: string;
  node?: string;
  q?: string;
  failedOnly?: boolean;
};
type Init = { params: { path: Record<string, string>; query: Query } };
type Target = { parentName: string; parentDAGRunId: string };

// The reads go through the hooks, which decide what stays shown and what is
// read again. Only the server is a fake.
const server = vi.hoisted(() => ({
  nodeRuns: vi.fn(),
  child: vi.fn(),
  stream: vi.fn(),
}));
vi.mock('@/hooks/api', async () => {
  const { createQueryHook } = await import('swr-openapi');
  const GET = async (_: string, { params }: Init) =>
    server.nodeRuns(params.query, params.path);
  return { useQuery: createQueryHook({ GET } as never, '/') };
});
vi.mock(
  '@/features/dag-runs/hooks/dagRunDetailsRequest',
  async (importOriginal) => ({
    ...(await importOriginal<object>()),
    fetchDAGRunDetails: ({
      subDAGRunId,
      ...target
    }: Target & { subDAGRunId: string }) => server.child(subDAGRunId, target),
  })
);
vi.mock('@/hooks/useSSE', async (importOriginal) => ({
  ...(await importOriginal<object>()),
  useSSE: () => server.stream(),
}));
vi.mock('@/contexts/RemoteNodeContext', () => ({
  useRemoteNode: () => 'local',
}));
vi.mock('@/hooks/usePrefersReducedMotion', () => ({
  usePrefersReducedMotion: () => true,
}));
vi.mock('@/features/dags/hooks/useStepLogTail', () => ({
  useStepLogTail: (
    { dagRunId, stepName }: { dagRunId: string; stepName: string },
    { stream, live }: { stream: string; live: boolean }
  ) => ({
    data: {
      content: `${dagRunId} ${stepName} ${stream}${live ? ' live' : ''}`,
    },
  }),
}));
vi.mock('@/features/dags/components/dag-execution/StepLog', () => ({
  default: ({ dagRunId }: { dagRunId: string }) => <span>full {dagRunId}</span>,
}));

const { failed, running, succeeded, not_started, disabled } = NodeRunStatus;

const log = (name: string) => ({
  stdout: `${name}.out`,
  stderr: `${name}.err`,
});

/** A page of hosts, in the order that the server gives them. */
function hosts(statuses: Record<string, NodeRunStatus>, totalPages = 1) {
  return {
    data: {
      steps: [],
      pagination: { totalPages },
      items: Object.entries(statuses).map(([name, status]) => ({
        node: name,
        runs: [{ step: 'rollout', status, dagRunId: `run-${name}` }],
      })),
    },
  };
}

function childRun(id: string, extra: Partial<ApiDAGRunDetails> = {}) {
  return run(id, [node('deploy', undefined, log('deploy'))], undefined, extra);
}

/** The parent run. Its counts change with each step of the run. */
function show(tick = 0, extra: Partial<ApiDAGRunDetails> = {}) {
  const step = node('rollout', NodeStatus.Running, {
    ...log('rollout'),
    nodeRuns: { total: 100, succeeded: tick, failed: 0, running: 1 },
  });
  return (
    <SWRConfig value={cache}>
      <NodeOutput
        details={run('root', [step], Status.Running, extra)}
        step={step}
      />
    </SWRConfig>
  );
}

const output = (host: string) => screen.findByRole('region', { name: host });
const row = (host: string) =>
  within(screen.getByRole('list', { name: 'Nodes' })).getByText(host);
const openHosts = () =>
  screen.getAllByRole('region').map((el) => el.getAttribute('aria-label'));

let cache: { provider: () => Map<string, never> };

beforeEach(() => {
  const entries = new Map<string, never>();
  cache = { provider: () => entries };
  server.nodeRuns.mockReset();
  server.child.mockReset().mockImplementation(async (id) => childRun(id));
  server.stream.mockReset().mockReturnValue(idleSSE);
});
afterEach(() => vi.useRealTimers());

describe('node output', () => {
  it('opens the first host and reads no other', async () => {
    server.nodeRuns.mockResolvedValue(
      hosts({ 'web-3': failed, 'web-1': running, 'web-2': running })
    );
    render(show(0, { rootDAGRunName: 'top', rootDAGRunId: 'top-id' }));
    expect(await screen.findByText('run-web-3 deploy stdout')).toBeVisible();
    expect(screen.getByText('run-web-3 deploy stderr')).toBeVisible();
    expect(openHosts()).toEqual(['web-3']);
    expect(server.child.mock.calls).toEqual([
      [
        'run-web-3',
        expect.objectContaining({
          parentName: 'top',
          parentDAGRunId: 'top-id',
        }),
      ],
    ]);
  });

  it('follows a live run to the next host until the reader uses it', async () => {
    server.nodeRuns.mockResolvedValue(
      hosts({ 'web-1': running, 'web-2': not_started })
    );
    const view = render(show(0));
    await output('web-1');

    server.nodeRuns.mockResolvedValue(
      hosts({ 'web-2': running, 'web-1': succeeded })
    );
    view.rerender(show(1));
    await output('web-2');
    expect(openHosts()).toEqual(['web-2']);

    fireEvent.wheel(await screen.findByText(/^run-web-2 deploy stdout/));
    server.nodeRuns.mockResolvedValue(
      hosts({ 'web-3': failed, 'web-1': succeeded, 'web-2': succeeded })
    );
    view.rerender(show(2));
    await vi.waitFor(() => expect(row('web-3')).toBeVisible());
    expect(openHosts()).toEqual(['web-2']);
  });

  // The server puts failed hosts first and running ones next: a host leaves
  // the page as it succeeds, or as others fail.
  it.each([
    ['it succeeds', succeeded],
    ['others fail', running],
  ])('keeps the open host when it leaves the page as %s', async (_, now) => {
    server.nodeRuns.mockResolvedValue(
      hosts({ 'web-1': running, 'web-2': running }, 2)
    );
    const view = render(show(0));
    await output('web-1');
    fireEvent.click(await screen.findByText('Full log'));
    expect(screen.getByText('full run-web-1')).toBeVisible();

    server.nodeRuns.mockImplementation(({ node }: Query) =>
      node === 'web-1'
        ? hosts({ 'web-1': now })
        : hosts({ 'web-3': failed, 'web-2': running }, 2)
    );
    view.rerender(show(1));
    await vi.waitFor(() => expect(row('web-3')).toBeVisible());
    expect(screen.getByText('full run-web-1')).toBeVisible();
    // Its own read tells how it goes on.
    const header = within(await output('web-1'));
    expect(
      await header.findByText(now === succeeded ? 'Succeeded' : /running/i)
    ).toBeVisible();
  });

  it('keeps the open host when the list shows other hosts', async () => {
    server.nodeRuns.mockImplementation(({ node, page, failedOnly }: Query) =>
      node === 'web-1' || (page === 1 && !failedOnly)
        ? hosts({ 'web-1': succeeded }, 2)
        : hosts(failedOnly ? { 'web-9': failed } : { 'web-2': succeeded }, 2)
    );
    render(show());
    expect(await screen.findByText('run-web-1 deploy stdout')).toBeVisible();

    fireEvent.click(screen.getByText('Next'));
    await vi.waitFor(() => expect(row('web-2')).toBeVisible());
    expect(openHosts()).toEqual(['web-1']);

    // A filter starts again at its first page.
    fireEvent.click(screen.getByLabelText('Failed only'));
    await vi.waitFor(() => expect(row('web-9')).toBeVisible());
    expect(server.nodeRuns).toHaveBeenCalledWith(
      expect.objectContaining({ step: 'rollout', failedOnly: true, page: 1 }),
      expect.anything()
    );
    expect(openHosts()).toEqual(['web-1']);

    fireEvent.click(row('web-9'));
    expect(openHosts()).toEqual(['web-9']);
  });

  it('searches the hosts by a part of their name', async () => {
    server.nodeRuns.mockImplementation(({ q }: Query) =>
      hosts(q === 'b-2' ? { 'web-2': succeeded } : { 'web-1': succeeded })
    );
    render(show());
    await output('web-1');

    fireEvent.change(screen.getByRole('searchbox'), {
      target: { value: ' b-2 ' },
    });
    await vi.waitFor(() => expect(row('web-2')).toBeVisible());
    expect(openHosts()).toEqual(['web-1']);
  });

  it('compares up to four hosts', async () => {
    server.nodeRuns.mockResolvedValue(
      hosts({
        'web-1': succeeded,
        'web-2': succeeded,
        'web-3': succeeded,
        'web-4': succeeded,
        'web-5': succeeded,
      })
    );
    render(show());
    await output('web-1');
    expect(screen.queryByRole('button', { name: /^Close/ })).toBeNull();

    for (const host of ['web-3', 'web-2', 'web-5']) {
      fireEvent.click(screen.getByRole('button', { name: `Compare ${host}` }));
    }
    expect(openHosts()).toEqual(['web-1', 'web-3', 'web-2', 'web-5']);
    expect(screen.queryByRole('button', { name: /^Compare/ })).toBeNull();

    fireEvent.click(screen.getByRole('button', { name: 'Close web-1' }));
    expect(openHosts()).toEqual(['web-3', 'web-2', 'web-5']);
  });

  it('reads no child run of a host that did not run', async () => {
    server.nodeRuns.mockResolvedValue(hosts({ 'web-1': disabled }));
    render(show());
    expect(
      within(await output('web-1')).getByText('No output recorded.')
    ).toBeVisible();
    expect(server.child).not.toHaveBeenCalled();
  });

  it('keeps the hosts when they cannot be read again, and retries', async () => {
    server.nodeRuns.mockResolvedValueOnce(hosts({ 'web-1': succeeded }));
    const view = render(show(0));
    expect(await screen.findByText('run-web-1 deploy stdout')).toBeVisible();

    server.nodeRuns.mockResolvedValueOnce({ error: { message: 'down' } });
    view.rerender(show(1));
    expect(
      await screen.findByText('Could not load the node runs.')
    ).toBeVisible();
    expect(screen.getByText('run-web-1 deploy stdout')).toBeVisible();

    server.nodeRuns.mockResolvedValueOnce(
      hosts({ 'web-1': succeeded, 'web-2': succeeded })
    );
    fireEvent.click(screen.getByText('Retry'));
    await vi.waitFor(() => expect(row('web-2')).toBeVisible());
    expect(screen.queryByText('Could not load the node runs.')).toBeNull();
  });

  describe('the child run of a running host', () => {
    beforeEach(() => {
      vi.useFakeTimers({ shouldAdvanceTime: true });
      server.nodeRuns.mockResolvedValue(hosts({ 'web-1': running }));
    });

    // A host is running for a moment before its child run is recorded.
    it.each([
      ['with a live stream', connectedSSE],
      ['without a live stream', idleSSE],
    ])('is waited for %s', async (_, stream) => {
      server.stream.mockReturnValue(stream);
      server.child.mockRejectedValueOnce(
        Object.assign(new Error('not found'), { response: { status: 404 } })
      );
      render(show());
      expect(await screen.findByText('Waiting for execution...')).toBeVisible();
      expect(screen.queryByText('Failed to load DAG run details')).toBeNull();

      await act(() => vi.advanceTimersByTimeAsync(1000));
      expect(await screen.findByText('run-web-1 deploy stdout')).toBeVisible();
    });

    it('is polled only without a live stream, until the host ends', async () => {
      const live = childRun('run-web-1', { status: Status.Running });
      server.child.mockResolvedValue(live);
      server.stream.mockReturnValue(connectedSSE);
      const view = render(show(0));
      await screen.findByText(/^run-web-1 deploy stdout/);
      await act(() => vi.advanceTimersByTimeAsync(10_000));
      expect(server.child).toHaveBeenCalledTimes(1);

      server.stream.mockReturnValue(idleSSE);
      view.rerender(show(0));
      await act(() => vi.advanceTimersByTimeAsync(4000));
      expect(server.child.mock.calls.length).toBeGreaterThan(1);

      // One more read has the final statuses, whatever the last poll had.
      server.nodeRuns.mockResolvedValue(hosts({ 'web-1': succeeded }));
      view.rerender(show(1));
      await screen.findByText('Succeeded');
      const reads = server.child.mock.calls.length;
      await act(() => vi.advanceTimersByTimeAsync(10_000));
      expect(server.child.mock.calls.length).toBeLessThanOrEqual(reads + 1);
    });

    it('keeps the step that the reader scrolled', async () => {
      server.child
        .mockResolvedValueOnce(
          childRun('run-web-1', {
            status: Status.Running,
            nodes: [
              node('build', NodeStatus.Running, log('build')),
              node('deploy', NodeStatus.NotStarted),
            ],
          })
        )
        .mockResolvedValue(
          childRun('run-web-1', {
            status: Status.Running,
            nodes: [
              node('build', NodeStatus.Success, log('build')),
              node('deploy', NodeStatus.Running, log('deploy')),
            ],
          })
        );
      render(show());
      fireEvent.wheel(await screen.findByText('run-web-1 build stdout live'));

      await act(() => vi.advanceTimersByTimeAsync(2000));
      // The picker shows once the second step has a log.
      expect(await screen.findByRole('combobox')).toHaveValue('build');
      expect(screen.getByText('run-web-1 build stdout')).toBeVisible();
    });
  });

  it('offers the handlers of a child run next to its steps', async () => {
    server.nodeRuns.mockResolvedValue(hosts({ 'web-1': succeeded }));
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
