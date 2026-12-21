// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { renderHook } from '@testing-library/react';
import type { ReactNode } from 'react';
import { MemoryRouter } from 'react-router-dom';
import { beforeEach, describe, expect, it, vi } from 'vitest';
import {
  BackfillOnFailure,
  BackfillRerun,
  BackfillStatus,
  type components,
} from '@/api/v1/schema';
import { useBackfillNotice } from '../useBackfillNotice';

type Backfill = components['schemas']['Backfill'];

const sse = vi.hoisted(() => ({
  data: null as Backfill | null,
  connected: true,
  calls: [] as unknown[][],
}));

vi.mock('@/hooks/useBackfillSSE', () => ({
  useBackfillSSE: (...args: unknown[]) => {
    sse.calls.push(args);
    return {
      data: sse.data,
      isConnected: sse.connected,
      isConnecting: false,
      shouldUseFallback: false,
    };
  },
}));
const post = vi.fn();
const showError = vi.fn();
const mutate = vi.fn();
vi.mock('@/hooks/api', () => ({
  useQuery: () => ({ data: undefined }),
  useClient: () => ({ POST: post }),
}));
vi.mock('@/components/ui/error-modal', () => ({
  useErrorModal: () => ({ showError }),
}));
vi.mock('@/contexts/NamespaceContext', () => ({
  useRequestNamespace: () => 'ops',
}));
vi.mock('swr', async (importOriginal) => ({
  ...(await importOriginal<typeof import('swr')>()),
  useSWRConfig: () => ({ mutate }),
}));

const wrapper = ({ children }: { children: ReactNode }) => (
  <MemoryRouter>{children}</MemoryRouter>
);

function backfill(overrides: Partial<Backfill> = {}): Backfill {
  return {
    id: 'bf123456',
    dag: 'etl',
    status: BackfillStatus.running,
    submittedAt: '2026-11-01T00:00:00Z',
    rerun: BackfillRerun.none,
    maxConcurrency: 1,
    onFailure: BackfillOnFailure.stop,
    slotCount: 28,
    counts: { succeeded: 12, pending: 16 },
    ...overrides,
  };
}

describe('useBackfillNotice', () => {
  beforeEach(() => {
    vi.clearAllMocks();
    sse.data = null;
    sse.connected = true;
    sse.calls = [];
  });

  it('shows the progress of an open backfill from its live feed', () => {
    sse.data = backfill({ counts: { succeeded: 13, failed: 1, pending: 14 } });
    const { result } = renderHook(
      () => useBackfillNotice(backfill(), 'local', true),
      { wrapper }
    );

    expect(result.current?.message).toBe(
      'Backfill running: 14 of 28 slots done, 1 failed'
    );
    expect(result.current?.dismissible).toBeFalsy();
    expect(sse.calls[sse.calls.length - 1]).toEqual([
      'bf123456',
      true,
      'local',
    ]);
  });

  it('dismisses a failure in both DAG caches for this node and namespace', async () => {
    const failed = backfill({
      status: BackfillStatus.failed,
      counts: { succeeded: 8, failed: 1, 'not run': 19 },
    });
    const first = renderHook(() => useBackfillNotice(failed, 'local', true), {
      wrapper,
    });
    expect(first.result.current?.message).toBe(
      'Backfill failed: 20 slots did not succeed'
    );
    expect(sse.calls[sse.calls.length - 1]).toEqual([
      'bf123456',
      false,
      'local',
    ]);

    post.mockResolvedValueOnce({ response: { status: 204 } });
    expect(first.result.current?.dismissible).toBe(true);
    expect(await first.result.current?.dismiss?.()).toBe(true);
    expect(post).toHaveBeenCalledWith('/backfills/{backfillId}/dismissal', {
      params: {
        path: { backfillId: failed.id },
        query: { remoteNode: 'local' },
      },
    });
    const [matches, update, options] = mutate.mock.calls[0]!;
    const key = (path: string, remoteNode = 'local', namespace = 'ops') => [
      'get',
      path,
      { params: { query: { remoteNode, namespace } } },
    ];
    expect(matches(key('/dags'))).toBe(true);
    expect(matches(key('/dags/{fileName}'))).toBe(true);
    expect(matches(key('/dags', 'other'))).toBe(false);
    expect(matches(key('/dags', 'local', 'other'))).toBe(false);
    expect(matches(key('/backfills'))).toBe(false);
    const other = { id: 'other' };
    expect(update({ latestBackfill: failed }).latestBackfill).toBeUndefined();
    expect(update({ latestBackfill: other }).latestBackfill).toBe(other);
    expect(
      update({ dags: [{ backfill: failed }, { backfill: other }] }).dags
    ).toEqual([{ backfill: undefined }, { backfill: other }]);
    expect(options).toEqual({ revalidate: true });
  });

  it.each(['server', 'network'])(
    'keeps the notice on %s failure',
    async (kind) => {
      const failed = backfill({ status: BackfillStatus.failed });
      const { result } = renderHook(
        () => useBackfillNotice(failed, 'local', true),
        { wrapper }
      );
      if (kind === 'server')
        post.mockResolvedValueOnce({ error: { message: 'open' } });
      else post.mockRejectedValueOnce(new Error('offline'));
      expect(await result.current?.dismiss?.()).toBe(false);
      expect(result.current?.dismissible).toBe(true);
      expect(showError).toHaveBeenCalledOnce();
      expect(mutate).not.toHaveBeenCalled();
    }
  );

  it('shows viewers the failure without a dismiss action', () => {
    const failed = backfill({ status: BackfillStatus.failed });
    const { result } = renderHook(
      () => useBackfillNotice(failed, 'local', false),
      { wrapper }
    );
    expect(result.current?.dismissible).toBe(false);
    expect(result.current?.dismiss).toBeUndefined();
  });

  it('shows nothing without a latest backfill', () => {
    const { result } = renderHook(
      () => useBackfillNotice(undefined, 'local', true),
      {
        wrapper,
      }
    );
    expect(result.current).toBeNull();
  });

  it('stops following a backfill once its feed says it ended', () => {
    sse.data = backfill({
      status: BackfillStatus.succeeded,
      counts: { succeeded: 28 },
    });
    const { result } = renderHook(
      () => useBackfillNotice(backfill(), 'local', true),
      { wrapper }
    );

    expect(result.current).toBeNull();
    expect(sse.calls[sse.calls.length - 1]).toEqual([
      'bf123456',
      false,
      'local',
    ]);
  });

  it("keeps the workflow's counts over a feed that went down", () => {
    sse.data = backfill({ counts: { succeeded: 20, pending: 8 } });
    sse.connected = false;
    const { result } = renderHook(
      () => useBackfillNotice(backfill(), 'local', true),
      { wrapper }
    );

    expect(result.current?.message).toBe(
      'Backfill running: 12 of 28 slots done'
    );
  });

  it("opens the backfill in a new tab under the app's base path", () => {
    const open = vi.spyOn(window, 'open').mockReturnValue(null);
    const { result } = renderHook(
      () => useBackfillNotice(backfill(), 'local', true),
      {
        wrapper: ({ children }: { children: ReactNode }) => (
          <MemoryRouter basename="/dagu" initialEntries={['/dagu/dags/etl']}>
            {children}
          </MemoryRouter>
        ),
      }
    );

    result.current?.action?.run({ metaKey: true, ctrlKey: false });
    expect(open).toHaveBeenCalledWith(
      '/dagu/backfills/bf123456?remoteNode=local',
      '_blank',
      'noopener'
    );
    open.mockRestore();
  });

  // The workflow's details read can bring newer counts than the feed gave;
  // the feed's older snapshot must not come back over them.
  it('keeps a newer read over an older snapshot of the feed', () => {
    sse.data = backfill({ counts: { succeeded: 14, pending: 14 } });
    const { result, rerender } = renderHook(
      ({ latest }) => useBackfillNotice(latest, 'local', true),
      { wrapper, initialProps: { latest: backfill() } }
    );
    expect(result.current?.message).toBe(
      'Backfill running: 14 of 28 slots done'
    );

    rerender({ latest: backfill({ counts: { succeeded: 20, pending: 8 } }) });
    expect(result.current?.message).toBe(
      'Backfill running: 20 of 28 slots done'
    );
  });
});
