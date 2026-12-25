// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { fireEvent, render, screen } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import { components, Stream } from '@/api/v1/schema';
import { InlineLogViewer } from '../InlineLogViewer';

type Details = components['schemas']['DAGRunDetails'];

const log = vi.hoisted(() => ({
  sse: {
    data: null as null | Record<string, unknown>,
    isConnected: false,
    shouldUseFallback: false,
  },
  sseCalls: 0,
  intervals: [] as number[],
  polled: {} as { data?: unknown; error?: unknown },
  mutate: vi.fn(),
}));

const POLLED = {
  data: { content: 'polled line', totalLines: 1, lineCount: 1 },
};

vi.mock('@/hooks/useStepLogSSE', () => ({
  useStepLogSSE: () => {
    log.sseCalls++;
    return { ...log.sse, error: null, isConnecting: false };
  },
}));

vi.mock('../../../hooks/useStepLogQuery', () => ({
  isSubDAGRun: (dagRun?: Details) =>
    !!dagRun && dagRun.rootDAGRunId !== dagRun.dagRunId,
  useStepLogQuery: (
    _source: unknown,
    _query: unknown,
    options: { refreshInterval: number }
  ) => {
    log.intervals.push(options.refreshInterval);
    return { ...log.polled, isLoading: false, mutate: log.mutate };
  },
}));

const rootRun = {
  name: 'deploy',
  dagRunId: 'run-1',
  rootDAGRunName: 'deploy',
  rootDAGRunId: 'run-1',
} as Details;

function renderLog(dagRun: Details = rootRun) {
  return render(
    <InlineLogViewer
      dagName={dagRun.name}
      dagRunId={dagRun.dagRunId}
      stepName="plan"
      stream={Stream.stdout}
      dagRun={dagRun}
      live
      sse
    />
  );
}

beforeEach(() => {
  log.polled = POLLED;
  log.mutate.mockReset();
});

afterEach(() => {
  log.sse = { data: null, isConnected: false, shouldUseFallback: false };
  log.sseCalls = 0;
  log.intervals.length = 0;
});

describe('InlineLogViewer with sse', () => {
  it('shows the streamed tail and does not poll while the stream is up', () => {
    log.sse = {
      data: {
        stdoutContent: 'streamed line',
        totalLines: 1,
        lineCount: 1,
        hasMore: false,
      },
      isConnected: true,
      shouldUseFallback: false,
    };

    renderLog();

    expect(screen.getByText('streamed line')).toBeVisible();
    expect(log.intervals.every((interval) => interval === 0)).toBe(true);
  });

  it('shows as many streamed lines as a poll reads', () => {
    const lines = Array.from({ length: 150 }, (_, i) => `line ${i + 1}`);
    log.sse = {
      data: {
        stdoutContent: lines.join('\n') + '\n',
        totalLines: 150,
        lineCount: 150,
        hasMore: false,
      },
      isConnected: true,
      shouldUseFallback: false,
    };

    renderLog();

    expect(screen.getByText('line 150')).toBeVisible();
    expect(screen.getByText('line 51')).toBeVisible();
    expect(screen.queryByText('line 50')).toBeNull();
  });

  it('polls while the stream is unavailable', () => {
    log.sse = { data: null, isConnected: false, shouldUseFallback: true };

    renderLog();

    expect(screen.getByText('polled line')).toBeVisible();
    expect(log.intervals[log.intervals.length - 1]).toBe(2000);
  });

  // The step log topic addresses root runs only.
  it('polls the log of a sub run without a stream', () => {
    renderLog({ ...rootRun, dagRunId: 'child-1' });

    expect(log.sseCalls).toBe(0);
    expect(log.intervals[log.intervals.length - 1]).toBe(2000);
  });
});

// An approver reads this log before a decision, so a failed read must not
// look like a step that printed nothing.
describe('InlineLogViewer after a failed read', () => {
  const failure = { code: 'internal_error', message: 'permission denied' };

  it('shows the error in place of the empty log and reads again on request', () => {
    log.polled = { error: failure };
    renderLog();

    expect(screen.getByRole('alert')).toHaveTextContent('permission denied');
    expect(screen.queryByText('<No log output>')).toBeNull();
    fireEvent.click(screen.getByRole('button', { name: 'Try again' }));
    expect(log.mutate).toHaveBeenCalledTimes(1);
  });

  // The lines can come from a read made while the step still ran.
  it('keeps the lines of an earlier read below the error', () => {
    log.polled = { ...POLLED, error: failure };
    renderLog();

    expect(screen.getByText('polled line')).toBeVisible();
    expect(screen.getByRole('alert')).toHaveTextContent('permission denied');
  });

  it('shows a log that does not exist yet as empty', () => {
    log.polled = { error: { code: 'not_found', message: 'log not found' } };
    renderLog();

    expect(screen.getByText('<No log output>')).toBeVisible();
    expect(screen.queryByRole('alert')).toBeNull();
  });
});
