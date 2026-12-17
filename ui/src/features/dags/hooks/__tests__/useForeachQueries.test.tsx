// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { act, renderHook, waitFor } from '@testing-library/react';
import type { PropsWithChildren } from 'react';
import { SWRConfig } from 'swr';
import { expect, it, vi } from 'vitest';
import { Status, type components } from '@/api/v1/schema';
import { useForeachItems } from '../useForeachQueries';

const { fetch } = vi.hoisted(() => {
  vi.stubGlobal('getConfig', () => ({ apiURL: 'http://127.0.0.1/api/v1' }));
  return { fetch: vi.fn() };
});
vi.mock('@/lib/requestTimeout', () => ({ fetchWithTimeout: fetch }));

function response(total: number) {
  return Response.json({ total, items: [] });
}

it('coalesces readers per attempt and does not reuse an in-flight request after archive', async () => {
  let release!: (value: Response) => void;
  fetch
    .mockImplementationOnce(
      () =>
        new Promise<Response>((resolve) => {
          release = resolve;
        })
    )
    .mockResolvedValueOnce(response(1))
    .mockResolvedValueOnce(response(2));
  const cache = new Map();
  const wrapper = ({ children }: PropsWithChildren) => (
    <SWRConfig value={{ provider: () => cache, shouldRetryOnError: false }}>
      {children}
    </SWRConfig>
  );
  const { result, rerender } = renderHook(
    ({ status, attemptId }: { status: Status; attemptId: string }) => {
      const ref = {
        dagName: 'child',
        dagRunId: 'child-run',
        stepName: 'each',
        dagRun: {
          dagRunId: 'child-run',
          rootDAGRunName: 'parent',
          rootDAGRunId: 'root-run',
          status,
          attemptId,
        } as components['schemas']['DAGRunDetails'],
      };
      return [
        useForeachItems(ref, { page: 1 }, false).data,
        useForeachItems(ref, { page: 1 }, false).data,
      ];
    },
    { initialProps: { status: Status.Running, attemptId: 'first' }, wrapper }
  );
  await waitFor(() => expect(fetch).toHaveBeenCalledTimes(1));
  expect(fetch.mock.calls[0]![0].url).toContain(
    '/parent/root-run/sub-dag-runs/child-run/steps/each/foreach'
  );

  rerender({ status: Status.Success, attemptId: 'first' });
  await waitFor(() =>
    expect(result.current.map((data) => data?.total)).toEqual([1, 1])
  );
  await act(async () => release(response(0)));
  expect(result.current.map((data) => data?.total)).toEqual([1, 1]);
  expect(fetch).toHaveBeenCalledTimes(2);

  rerender({ status: Status.Success, attemptId: 'second' });
  await waitFor(() =>
    expect(result.current.map((data) => data?.total)).toEqual([2, 2])
  );
  expect(fetch).toHaveBeenCalledTimes(3);
});
