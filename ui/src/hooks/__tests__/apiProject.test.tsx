// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

// While projects are on, each request of an operation that takes project
// names the project of the page, and the SWR key of a query holds it.

import { renderHook } from '@testing-library/react';
import React from 'react';
import { beforeEach, describe, expect, it, vi } from 'vitest';
import {
  ProjectContext,
  ProjectScopeProvider,
  type ProjectContextValue,
} from '@/contexts/ProjectContext';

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

function projects(enabled: boolean, project = 'ops'): ProjectContextValue {
  return {
    enabled,
    projects: [],
    loaded: true,
    error: null,
    project: enabled ? project : '',
    selectProject: vi.fn(),
    refresh: vi.fn(),
  };
}

function wrapper(value: ProjectContextValue, scoped?: string) {
  return function Wrapper({ children }: { children: React.ReactNode }) {
    return (
      <ProjectContext.Provider value={value}>
        <ProjectScopeProvider project={scoped}>{children}</ProjectScopeProvider>
      </ProjectContext.Provider>
    );
  };
}

async function queryInit(
  value: ProjectContextValue,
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

describe('project of API requests', () => {
  beforeEach(() => {
    swrQuery.mockReset();
    clientGET.mockReset();
  });

  it('names the selected project in a query that takes project', async () => {
    expect(
      await queryInit(projects(true), '/dags', {
        params: { query: { remoteNode: 'local' } },
      })
    ).toEqual({ params: { query: { remoteNode: 'local', namespace: 'ops' } } });
    expect(
      await queryInit(projects(true), '/dags/{fileName}', undefined)
    ).toEqual({ params: { query: { namespace: 'ops' } } });
  });

  it('leaves out a query that takes no project, or names its own', async () => {
    const list = { params: { query: { remoteNode: 'local' } } };
    expect(await queryInit(projects(true), '/namespaces', list)).toBe(list);
    const named = { params: { query: { namespace: 'infra' } } };
    expect(await queryInit(projects(true), '/dags', named)).toBe(named);
    // A page asks for no project with null; undefined names none.
    const none = { params: { query: { namespace: null } } };
    expect(await queryInit(projects(true), '/dags', none)).toBe(none);
    expect(
      await queryInit(projects(true), '/dags', {
        params: { query: { namespace: undefined } },
      })
    ).toEqual({ params: { query: { namespace: 'ops' } } });
    expect(await queryInit(projects(true), '/dags', null)).toBeNull();
  });

  it('names no project while projects are off', async () => {
    const init = { params: { query: { remoteNode: 'local' } } };
    expect(await queryInit(projects(false), '/dags', init)).toBe(init);
  });

  it('names the project of a part of the page that shows another', async () => {
    expect(
      await queryInit(projects(true), '/dags', undefined, 'infra')
    ).toEqual({ params: { query: { namespace: 'infra' } } });
  });

  it('names the project in a call of the client', async () => {
    const { useClient } = await import('../api');
    const { result } = renderHook(() => useClient(), {
      wrapper: wrapper(projects(true)),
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
