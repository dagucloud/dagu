// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { fireEvent, render, screen } from '@testing-library/react';
import { beforeEach, describe, expect, it, vi } from 'vitest';
import { NodeStatus, Status } from '@/api/v1/schema';
import { node, run } from '../../data/__tests__/fixtures';
import { RunCommandOutput } from '../CommandOutput';

const mocks = vi.hoisted(() => ({ tail: vi.fn() }));
vi.mock('@/hooks/usePrefersReducedMotion', () => ({
  usePrefersReducedMotion: () => true,
}));
vi.mock('../NodeOutput', () => ({
  NodeOutput: ({ step }: { step: { step: { name: string } } }) => (
    <span>hosts of {step.step.name}</span>
  ),
}));
vi.mock('@/features/dags/hooks/useStepLogTail', () => ({
  useStepLogTail: (...args: unknown[]) => mocks.tail(...args),
}));
vi.mock('@/features/dags/components/dag-execution/StepLog', () => ({
  default: ({ dagRunId }: { dagRunId: string }) => (
    <span>expanded {dagRunId}</span>
  ),
}));

/** A step that started: it has its log files. */
function started(
  name: string,
  status?: NodeStatus,
  extra: Record<string, unknown> = {}
) {
  return node(name, status, {
    stdout: `${name}.out`,
    stderr: `${name}.err`,
    ...extra,
  });
}

beforeEach(() => {
  vi.clearAllMocks();
  mocks.tail.mockImplementation(({ dagRunId, stepName }, { stream }) => ({
    data: { content: dagRunId + ' ' + stepName + ' ' + stream },
  }));
});

describe('command output', () => {
  it('opens a run with nodes on the output of its hosts', () => {
    render(
      <RunCommandOutput
        details={run('parent', [
          started('rollout', NodeStatus.Failed, { nodeRuns: { total: 3 } }),
        ])}
      >
        scheduler
      </RunCommandOutput>
    );
    expect(screen.getByText('hosts of rollout')).toBeVisible();
    fireEvent.click(screen.getByText('Scheduler log'));
    expect(screen.getByText('scheduler')).toBeVisible();
    expect(screen.queryByText('hosts of rollout')).toBeNull();
  });
  it('opens a run without nodes on its log and offers the output', () => {
    render(
      <RunCommandOutput
        details={run('plain', [started('start', NodeStatus.Running)])}
      >
        scheduler
      </RunCommandOutput>
    );
    expect(screen.getByText('scheduler')).toBeVisible();
    fireEvent.click(screen.getByText('Command output'));
    expect(screen.getByText('plain start stdout')).toBeVisible();
    expect(mocks.tail).toHaveBeenCalledWith(
      expect.objectContaining({ dagRunId: 'plain' }),
      expect.objectContaining({ live: true })
    );
  });

  // The log of a run goes on while its first step with nodes starts. The log
  // scrolls in a box of its own, whose scroll events do not bubble.
  it.each([
    ['clicks', fireEvent.click],
    ['scrolls', fireEvent.wheel],
  ])('keeps the scheduler log that the reader %s once nodes run', (_, use) => {
    const at = (nodeRuns?: object) =>
      run(
        'live',
        [started('rollout', NodeStatus.Running, { nodeRuns })],
        Status.Running
      );
    const view = render(
      <RunCommandOutput details={at()}>scheduler</RunCommandOutput>
    );
    use(screen.getByText('scheduler'));
    view.rerender(
      <RunCommandOutput details={at({ total: 3 })}>scheduler</RunCommandOutput>
    );
    expect(screen.getByText('scheduler')).toBeVisible();
  });

  // log_output: merged writes both streams to one file.
  it('shows a merged log once', () => {
    render(
      <RunCommandOutput
        details={run('plain', [
          started('start', NodeStatus.Success, {
            stdout: 'start.log',
            stderr: 'start.log',
          }),
        ])}
      >
        scheduler
      </RunCommandOutput>
    );
    fireEvent.click(screen.getByText('Command output'));
    expect(screen.getByText('stdout + stderr')).toBeVisible();
    expect(screen.getByText('plain start stdout')).toBeVisible();
    expect(screen.queryByText('plain start stderr')).toBeNull();
  });

  describe('the shown step of a live run', () => {
    const { Running, Success, Failed } = NodeStatus;
    const output = (build: NodeStatus, lint: NodeStatus) => (
      <RunCommandOutput
        details={run(
          'live',
          [started('build', build), started('lint', lint)],
          Status.Running
        )}
      >
        scheduler
      </RunCommandOutput>
    );
    const open = () => {
      const view = render(output(Running, Running));
      fireEvent.click(screen.getByText('Command output'));
      expect(screen.getByText('live build stdout')).toBeVisible();
      return view;
    };

    it('moves on once it succeeded', () => {
      open().rerender(output(Success, Running));
      expect(screen.getByText('live lint stdout')).toBeVisible();
    });

    it('stays while it runs, also when another step fails', () => {
      open().rerender(output(Running, Failed));
      expect(screen.getByText('live build stdout')).toBeVisible();
    });

    it('stays once the reader opened its full log', () => {
      const view = open();
      fireEvent.click(screen.getByText('Full log'));
      view.rerender(output(Success, Failed));
      expect(screen.getByText('expanded live')).toBeVisible();
      expect(screen.getByRole('combobox')).toHaveValue('build');
    });

    it('stays once the reader scrolled its output', () => {
      const view = open();
      fireEvent.wheel(screen.getByText('live build stdout'));
      view.rerender(output(Success, Running));
      expect(screen.getByText('live build stdout')).toBeVisible();
    });
  });
});
