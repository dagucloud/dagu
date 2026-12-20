// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { render, screen } from '@testing-library/react';
import { afterEach, describe, expect, it, vi } from 'vitest';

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
}));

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
    return {
      data: { content: 'polled line', totalLines: 1, lineCount: 1 },
      isLoading: false,
    };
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
