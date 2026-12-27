// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { act, cleanup, renderHook } from '@testing-library/react';
import React from 'react';
import { SWRConfig } from 'swr';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { SandboxState } from '@/api/v1/schema';
import { WORKER_HOST_READ } from '../hosts';
import { useSandboxes } from '../paths';

// The states of the sandbox dev in the answers of the server, one per read;
// the last one stays. FAILED fails the read instead.
const FAILED = 'failed';
const server = vi.hoisted(() => ({ states: [] as string[], reads: 0 }));

// The real SWR runs the reads, so the reads go on as in the app.
vi.mock('@/hooks/api', async () => {
  const { default: useSWR } = await import('swr');
  return {
    useQuery: (path: string, init: unknown, config: object) =>
      useSWR(
        init === null ? null : [path, init],
        async () => {
          server.reads++;
          const state =
            server.states.length > 1 ? server.states.shift() : server.states[0];
          if (state === FAILED) throw new Error('the worker did not answer');
          return { sandboxes: [{ name: 'dev', state }] };
        },
        config
      ),
  };
});

const INIT = { params: { query: { remoteNode: 'local' } } };

function wrapper({ children }: { children: React.ReactNode }) {
  return (
    <SWRConfig value={{ provider: () => new Map(), dedupingInterval: 0 }}>
      {children}
    </SWRConfig>
  );
}

async function wait(ms: number) {
  await act(() => vi.advanceTimersByTimeAsync(ms));
}

describe('useSandboxes', () => {
  beforeEach(() => {
    vi.useFakeTimers();
    server.reads = 0;
  });

  afterEach(() => {
    cleanup();
    vi.useRealTimers();
    Reflect.deleteProperty(document, 'visibilityState');
  });

  // The read after a stop finds the sandbox stopping: the reads go on until
  // it stopped, and none follows while nothing stops.
  it('reads again while a sandbox stops', async () => {
    server.states = [
      SandboxState.running,
      SandboxState.stopping,
      SandboxState.stopping,
      SandboxState.stopped,
    ];
    const { result } = renderHook(() => useSandboxes(INIT), { wrapper });
    await wait(0);
    await wait(20_000);
    expect(server.reads).toBe(1);

    await act(() => result.current.mutate());
    expect(result.current.data?.sandboxes[0]?.state).toBe(
      SandboxState.stopping
    );
    await wait(5_000);
    expect(server.reads).toBe(3);
    await wait(5_000);
    expect(result.current.data?.sandboxes[0]?.state).toBe(SandboxState.stopped);
    await wait(20_000);
    expect(server.reads).toBe(4);
  });

  // A read that fails, which nobody retries on the host of a worker, leaves
  // the sandbox stopping in the last list: the reads go on.
  it('reads again after a read failed', async () => {
    server.states = [
      SandboxState.stopping,
      FAILED,
      SandboxState.stopping,
      SandboxState.stopped,
    ];
    const { result } = renderHook(() => useSandboxes(INIT, WORKER_HOST_READ), {
      wrapper,
    });
    await wait(0);
    await wait(5_000);
    expect(server.reads).toBe(2);

    await wait(10_000);
    expect(result.current.data?.sandboxes[0]?.state).toBe(SandboxState.stopped);
    await wait(20_000);
    expect(server.reads).toBe(4);
  });

  it('reads nothing while the tab is hidden', async () => {
    server.states = [SandboxState.stopping];
    renderHook(() => useSandboxes(INIT), { wrapper });
    await wait(0);
    Object.defineProperty(document, 'visibilityState', {
      configurable: true,
      get: () => 'hidden',
    });
    act(() => {
      document.dispatchEvent(new Event('visibilitychange'));
    });

    await wait(20_000);
    expect(server.reads).toBe(1);
  });
});
