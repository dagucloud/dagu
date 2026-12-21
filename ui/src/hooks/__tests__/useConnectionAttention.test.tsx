// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { renderHook } from '@testing-library/react';
import React from 'react';
import { beforeEach, describe, expect, it, vi } from 'vitest';
import { ConfigContext, type Config } from '@/contexts/ConfigContext';
import {
  NamespaceContext,
  type NamespaceContextValue,
} from '@/contexts/NamespaceContext';
import type { Namespace } from '@/lib/namespace';
import { useQuery } from '@/hooks/api';
import { useConnectionAttention } from '@/hooks/useConnectionAttention';
import { useSSE } from '@/hooks/useSSE';

vi.mock('@/hooks/api', () => ({ useQuery: vi.fn() }));
vi.mock('@/hooks/useSSE', () => ({ useSSE: vi.fn() }));
vi.mock('@/hooks/useSSECacheSync', () => ({
  sseFallbackOptions: () => ({}),
  useSSECacheSync: () => undefined,
}));
const node = vi.hoisted(() => ({ selected: 'local' }));
vi.mock('@/contexts/RemoteNodeContext', () => ({
  useRemoteNode: () => node.selected,
}));

// useQuery's swr-openapi type is too deep for tsc to instantiate against
// the mock helpers, so the mocks are given minimal shapes here.
const useQueryMock = vi.mocked(useQuery) as unknown as {
  mock: { calls: unknown[][] };
  mockReturnValue: (value: unknown) => void;
};
const useSSEMock = vi.mocked(useSSE);

function renderAttention(
  connectionsEnabled: boolean,
  namespaces?: Partial<NamespaceContextValue>
) {
  const wrapper = ({ children }: { children: React.ReactNode }) => (
    <ConfigContext.Provider value={{ connectionsEnabled } as Config}>
      {namespaces ? (
        <NamespaceContext.Provider
          value={{
            enabled: true,
            namespaces: [{ name: 'ops', displayName: 'ops' } as Namespace],
            loaded: true,
            error: null,
            namespace: 'ops',
            selectNamespace: vi.fn(),
            refresh: vi.fn(),
            ...namespaces,
          }}
        >
          {children}
        </NamespaceContext.Provider>
      ) : (
        children
      )}
    </ConfigContext.Provider>
  );
  return renderHook(() => useConnectionAttention(), { wrapper });
}

beforeEach(() => {
  vi.clearAllMocks();
  node.selected = 'local';
  useQueryMock.mockReturnValue({ data: undefined, mutate: vi.fn() });
  useSSEMock.mockReturnValue({
    data: null,
    error: null,
    isConnected: false,
    isConnecting: false,
    shouldUseFallback: false,
  } as unknown as ReturnType<typeof useSSE>);
});

describe('useConnectionAttention', () => {
  // A tab sends no badge request and opens no stream while connections are
  // off.
  it('neither streams nor reads while connections are off', () => {
    const { result } = renderAttention(false);

    expect(useSSEMock).toHaveBeenCalledWith(
      '/events/connection-attention',
      false,
      'local'
    );
    expect(useQueryMock.mock.calls[0]?.[1]).toBeNull();
    expect(result.current).toEqual({
      needsReconnect: 0,
      refreshTokenExpiring: 0,
      workspaces: [],
    });
  });

  it('streams and reads this server while connections are on', () => {
    renderAttention(true);

    expect(useSSEMock).toHaveBeenCalledWith(
      '/events/connection-attention',
      true,
      'local'
    );
    expect(useQueryMock.mock.calls[0]?.[1]).toEqual({
      params: { query: { remoteNode: 'local' } },
    });
  });

  // Until the namespace list answers, the selected namespace is a guess, such
  // as the default namespace, which a user with roles in other namespaces only
  // cannot read.
  it('waits for the namespace list before it streams or reads', () => {
    renderAttention(true, {
      loaded: false,
      namespaces: [],
      namespace: 'default',
    });

    expect(useSSEMock).toHaveBeenCalledWith(
      '/events/connection-attention',
      false,
      'local'
    );
    expect(useQueryMock.mock.calls[0]?.[1]).toBeNull();
  });

  // A user with a role in no namespace can read no namespace's count.
  it('reads nothing for a user who sees no namespace', () => {
    renderAttention(true, { namespaces: [] });

    expect(useQueryMock.mock.calls[0]?.[1]).toBeNull();
  });

  // A failed reload of the namespace list keeps the namespaces read before, so
  // the selected namespace is still one the user can read.
  it('keeps reading when a reload of the namespace list fails', () => {
    renderAttention(true, { loaded: false, error: new Error('timeout') });

    expect(useQueryMock.mock.calls[0]?.[1]).toEqual({
      params: { query: { remoteNode: 'local' } },
    });
  });

  // The count of another node names this server's default namespace, so it
  // does not wait for that node's namespace list.
  it('reads the default namespace while another node lists its namespaces', () => {
    node.selected = 'remote-1';
    renderAttention(true, { loaded: false });

    expect(useQueryMock.mock.calls[0]?.[1]).toEqual({
      params: { query: { remoteNode: 'local', namespace: 'default' } },
    });
  });

  // The namespace selected for another node may not exist on this server, so
  // the polled count names this server's default namespace.
  it('reads the default namespace while another node is selected', () => {
    node.selected = 'remote-1';
    renderAttention(true);

    expect(useSSEMock).toHaveBeenCalledWith(
      '/events/connection-attention',
      false,
      'local'
    );
    expect(useQueryMock.mock.calls[0]?.[1]).toEqual({
      params: { query: { remoteNode: 'local', namespace: 'default' } },
    });
  });
});
