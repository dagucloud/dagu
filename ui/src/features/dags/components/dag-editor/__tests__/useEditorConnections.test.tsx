// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

import { renderHook, waitFor } from '@testing-library/react';
import React from 'react';
import { beforeEach, describe, expect, it, vi } from 'vitest';
import { ConfigContext, type Config } from '@/contexts/ConfigContext';
import {
  ProjectContext,
  type ProjectContextValue,
} from '@/contexts/ProjectContext';
import { useClient, useQuery } from '@/hooks/api';
import { useEditorConnections } from '../useEditorConnections';

vi.mock('@/hooks/api', () => ({ useClient: vi.fn(), useQuery: vi.fn() }));

// useQuery's swr-openapi type is too deep for tsc to instantiate against
// the mock helpers, so the mocks are given minimal shapes here.
const useQueryMock = vi.mocked(useQuery) as unknown as {
  mock: { calls: unknown[][] };
  mockReturnValue: (value: unknown) => void;
};
const getTools = vi.fn();

function lastQuery(): unknown[] {
  const calls = useQueryMock.mock.calls;
  return calls[calls.length - 1] ?? [];
}

const tracker = {
  name: 'tracker',
  provider: 'mcp',
  services: [],
  status: 'needs_reconnect',
  account: 'ops@example.com',
};

function renderConnections(
  remoteNode: string,
  spec: string,
  options: { workspace?: string; projects?: boolean } = {}
) {
  const wrapper = ({ children }: { children: React.ReactNode }) => (
    <ConfigContext.Provider value={{ connectionsEnabled: true } as Config}>
      <ProjectContext.Provider
        value={{ enabled: options.projects ?? false } as ProjectContextValue}
      >
        {children}
      </ProjectContext.Provider>
    </ConfigContext.Provider>
  );
  return renderHook(
    () => useEditorConnections(options.workspace ?? '', remoteNode, spec),
    { wrapper }
  );
}

beforeEach(() => {
  vi.clearAllMocks();
  useQueryMock.mockReturnValue({ data: { connections: [tracker] } });
  getTools.mockResolvedValue({ data: { servers: [] } });
  vi.mocked(useClient).mockReturnValue({
    GET: getTools,
  } as unknown as ReturnType<typeof useClient>);
});

describe('useEditorConnections', () => {
  // This server does not serve a remote node's connections: a request would
  // be refused, so none is sent.
  it('reads nothing for a DAG of a remote node', () => {
    const { result } = renderConnections('edge', 'connection: tracker\n');

    expect(lastQuery()[1]).toBeNull();
    expect(getTools).not.toHaveBeenCalled();
    expect(result.current).toEqual({ state: 'unavailable' });
  });

  it('reads the list once, without retrying a failure', () => {
    renderConnections('local', '');

    const [path, init, options] = lastQuery();
    expect(path).toBe('/connections');
    expect(init).toEqual({
      params: { query: { workspace: 'global', remoteNode: 'local' } },
    });
    expect(options).toMatchObject({ shouldRetryOnError: false });
  });

  it('gives the status and account of each connection', () => {
    const { result } = renderConnections('local', '', { workspace: 'ops' });

    expect(result.current).toEqual({
      state: 'ready',
      workspace: 'ops',
      list: [
        {
          name: 'tracker',
          provider: 'mcp',
          status: 'needs_reconnect',
          account: 'ops@example.com',
          servers: undefined,
        },
      ],
    });
  });

  it('tells a list that loads from one that failed', () => {
    useQueryMock.mockReturnValue({ data: undefined });
    expect(renderConnections('local', '').result.current).toEqual({
      state: 'loading',
    });

    useQueryMock.mockReturnValue({ data: undefined, error: new Error('x') });
    expect(renderConnections('local', '').result.current).toEqual({
      state: 'failed',
    });
  });

  // A project owns the connections of its DAGs: the API refuses a
  // workspace for them, so a DAG's workspace label must not reach it.
  it('reads the project connections for a DAG with a workspace label', () => {
    const { result } = renderConnections('local', '', {
      workspace: 'ops',
      projects: true,
    });

    expect(lastQuery()[1]).toEqual({
      params: { query: { workspace: 'global', remoteNode: 'local' } },
    });
    expect(result.current).toMatchObject({ workspace: 'global' });
  });

  it.each([
    ['a comment', 'steps:\n  - with:\n      connection: tracker # issues\n'],
    ['a flow mapping', 'steps:\n  - with: {connection: tracker, tool: x}\n'],
  ])('lists the tools of a connection named before %s', async (_, spec) => {
    renderConnections('local', spec);

    await waitFor(() => expect(getTools).toHaveBeenCalledTimes(1));
    expect(getTools.mock.calls[0]?.[1]).toMatchObject({
      params: { path: { name: 'tracker' } },
    });
  });
});
