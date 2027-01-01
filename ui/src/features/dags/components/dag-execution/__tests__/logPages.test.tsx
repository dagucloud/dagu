// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { act, fireEvent, render, screen } from '@testing-library/react';
import useSWR, { SWRConfig, type SWRConfiguration } from 'swr';
import { afterEach, beforeEach, expect, it, vi } from 'vitest';
import { NodeStatus } from '@/api/v1/schema';
import { UserPreferencesProvider } from '@/contexts/UserPreference';
import ExecutionLog from '../ExecutionLog';
import StepLog from '../StepLog';

type LogQuery = { tail?: number; offset?: number; limit?: number };

const server = vi.hoisted(() => ({ lines: 0 }));

vi.mock('@/contexts/ConfigContext', () => ({
  useConfig: () => ({ apiURL: '/api/v1' }),
}));
vi.mock('@/contexts/RemoteNodeContext', () => ({
  useRemoteNode: () => 'local',
}));
vi.mock('@/hooks/useStepLogSSE', () => ({
  useStepLogSSE: () => ({ data: null, shouldUseFallback: true }),
}));
vi.mock('@/hooks/useDAGRunLogsSSE', () => ({
  useDAGRunLogsSSE: () => ({ data: null, shouldUseFallback: true }),
}));
// The answers go through the real cache, which outlives the page they are for.
vi.mock('@/hooks/api', () => ({
  useQuery: (
    path: string,
    init: { params: { query: LogQuery } } | null,
    options: SWRConfiguration
  ) =>
    useSWR(
      init && [path, init.params.query],
      ([, query]: [string, LogQuery]) => Promise.resolve(readLog(query)),
      options
    ),
}));

/** Answers as the server does for a large log: a total is counted only by a
 * read that reaches the end of the log, and is estimated otherwise. */
function readLog({ tail = 0, offset, limit = tail }: LogQuery) {
  const first = offset ?? Math.max(1, server.lines - tail + 1);
  const last = Math.min(server.lines, first + limit - 1);
  const lines = [];
  for (let line = first; line <= last; line++) lines.push(`line ${line}`);
  const hasMore = offset ? last < server.lines : first > 1;
  return {
    content: lines.join('\n'),
    lineCount: lines.length,
    totalLines: hasMore ? last + 1 : server.lines,
    hasMore,
    isEstimate: hasMore,
  };
}

const settle = () => act(() => vi.advanceTimersByTimeAsync(3100));

beforeEach(() => {
  vi.useFakeTimers();
});
afterEach(() => {
  vi.useRealTimers();
});

it.each(['run', 'step'])(
  'opens a page of a %s log that grew to it after it was past the end',
  async (log) => {
    server.lines = 2500;
    render(
      <SWRConfig value={{ provider: () => new Map() }}>
        <UserPreferencesProvider>
          {log === 'run' ? (
            <ExecutionLog name="example" dagRunId="run" />
          ) : (
            <StepLog
              dagName="example"
              dagRunId="run"
              stepName="build"
              status={NodeStatus.Running}
            />
          )}
        </UserPreferencesProvider>
      </SWRConfig>
    );
    await settle();
    fireEvent.click(screen.getByRole('button', { name: 'Page View' }));
    await settle();
    const page = screen.getByLabelText('Page');
    const openPage = async (value: string) => {
      fireEvent.change(page, { target: { value } });
      fireEvent.keyDown(page, { key: 'Enter' });
      await settle();
    };

    await openPage('5');
    expect(page).toHaveValue(3);
    expect(screen.getByText('line 2500')).toBeInTheDocument();

    server.lines = 8500;
    await openPage('1');
    await openPage('5');
    expect(page).toHaveValue(5);
    expect(screen.getByText('line 4001')).toBeInTheDocument();
  }
);
