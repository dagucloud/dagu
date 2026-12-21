// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

// While namespaces are on, each request of an operation that takes namespace
// names the namespace of the page, and the SWR key of a query holds it.

import { renderHook } from '@testing-library/react';
import React from 'react';
import { beforeEach, describe, expect, it, vi } from 'vitest';
import {
  NamespaceContext,
  NamespaceScopeProvider,
  type NamespaceContextValue,
} from '@/contexts/NamespaceContext';

const swrQuery = vi.hoisted(() => vi.fn());
const clientGET = vi.hoisted(() => vi.fn());

vi.mock('swr-openapi', () => ({
  createQueryHook: () => swrQuery,
  createImmutableHook: () => vi.fn(),
  createInfiniteHook: () => vi.fn(),
}));

vi.mock('openapi-fetch', () => ({
  default: () => ({ GET: clientGET, use: vi.fn() }),
}));

function namespaces(
  enabled: boolean,
  namespace = 'ops'
): NamespaceContextValue {
  return {
    enabled,
    namespaces: [],
    loaded: true,
    error: null,
    namespace: enabled ? namespace : '',
    selectNamespace: vi.fn(),
    refresh: vi.fn(),
  };
}

function wrapper(value: NamespaceContextValue, scoped?: string) {
  return function Wrapper({ children }: { children: React.ReactNode }) {
    return (
      <NamespaceContext.Provider value={value}>
        <NamespaceScopeProvider namespace={scoped}>
          {children}
        </NamespaceScopeProvider>
      </NamespaceContext.Provider>
    );
  };
}

async function queryInit(
  value: NamespaceContextValue,
  path: string,
  init: unknown,
  scoped?: string
): Promise<unknown> {
  const { useQuery } = await import('../api');
  renderHook(
    () => (useQuery as unknown as (...a: unknown[]) => unknown)(path, init),
    { wrapper: wrapper(value, scoped) }
  );
  return swrQuery.mock.calls[swrQuery.mock.calls.length - 1]?.[1];
}

describe('namespace of API requests', () => {
  beforeEach(() => {
    swrQuery.mockReset();
    clientGET.mockReset();
  });

  it('names the selected namespace in a query that takes namespace', async () => {
    expect(
      await queryInit(namespaces(true), '/dags', {
        params: { query: { remoteNode: 'local' } },
      })
    ).toEqual({ params: { query: { remoteNode: 'local', namespace: 'ops' } } });
    expect(
      await queryInit(namespaces(true), '/dags/{fileName}', undefined)
    ).toEqual({ params: { query: { namespace: 'ops' } } });
  });

  it('leaves out a query that takes no namespace, or names its own', async () => {
    const list = { params: { query: { remoteNode: 'local' } } };
    expect(await queryInit(namespaces(true), '/namespaces', list)).toBe(list);
    const named = { params: { query: { namespace: 'infra' } } };
    expect(await queryInit(namespaces(true), '/dags', named)).toBe(named);
    // A page asks for no namespace with null; undefined names none.
    const none = { params: { query: { namespace: null } } };
    expect(await queryInit(namespaces(true), '/dags', none)).toBe(none);
    expect(
      await queryInit(namespaces(true), '/dags', {
        params: { query: { namespace: undefined } },
      })
    ).toEqual({ params: { query: { namespace: 'ops' } } });
    expect(await queryInit(namespaces(true), '/dags', null)).toBeNull();
  });

  it('names no namespace while namespaces are off', async () => {
    const init = { params: { query: { remoteNode: 'local' } } };
    expect(await queryInit(namespaces(false), '/dags', init)).toBe(init);
  });

  it('names the namespace of a part of the page that shows another', async () => {
    expect(
      await queryInit(namespaces(true), '/dags', undefined, 'infra')
    ).toEqual({ params: { query: { namespace: 'infra' } } });
  });

  it('names the namespace in a call of the client', async () => {
    const { useClient } = await import('../api');
    const { result } = renderHook(() => useClient(), {
      wrapper: wrapper(namespaces(true)),
    });
    void result.current.GET('/dag-runs', {
      params: { query: { remoteNode: 'local' } },
    });
    void result.current.GET('/namespaces', {
      params: { query: { remoteNode: 'local' } },
    });
    expect(clientGET.mock.calls).toEqual([
      [
        '/dag-runs',
        { params: { query: { remoteNode: 'local', namespace: 'ops' } } },
      ],
      ['/namespaces', { params: { query: { remoteNode: 'local' } } }],
    ]);
  });
});
