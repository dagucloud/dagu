// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { act, renderHook, waitFor } from '@testing-library/react';
import React from 'react';
import { beforeEach, describe, expect, it, vi } from 'vitest';
import { ConfigContext, type Config } from '@/contexts/ConfigContext';
import {
  ProjectContext,
  type ProjectContextValue,
} from '@/contexts/ProjectContext';
import { useClient, useQuery } from '@/hooks/api';
import { useSSE } from '@/hooks/useSSE';
import { applyEdit } from '@/features/visual-editor/doc';
import { useEditorConnections } from '../useEditorConnections';

vi.mock('@/hooks/api', () => ({ useClient: vi.fn(), useQuery: vi.fn() }));
vi.mock('@/hooks/useSSE', () => ({ useSSE: vi.fn() }));
// The global mutate of the SWR cache.
const mutateCache = vi.hoisted(() => vi.fn());
vi.mock('swr', async (importOriginal) => ({
  ...(await importOriginal<object>()),
  useSWRConfig: () => ({ mutate: mutateCache }),
}));

// useQuery's swr-openapi type is too deep for tsc to instantiate against
// the mock helpers, so the mocks are given minimal shapes here.
const useQueryMock = vi.mocked(useQuery) as unknown as {
  mock: { calls: unknown[][] };
  mockReturnValue: (value: unknown) => void;
};
const getTools = vi.fn();
const mutate = vi.fn();
// The last connection attention of the live stream.
const stream = { data: null as unknown };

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
    (props: { spec: string }) =>
      useEditorConnections(options.workspace ?? '', remoteNode, props.spec),
    { wrapper, initialProps: { spec } }
  );
}

beforeEach(() => {
  vi.clearAllMocks();
  stream.data = null;
  useQueryMock.mockReturnValue({ data: { connections: [tracker] }, mutate });
  vi.mocked(useSSE).mockImplementation(() => ({
    data: stream.data,
    error: null,
    isConnected: true,
    isConnecting: false,
    shouldUseFallback: false,
  }));
  getTools.mockResolvedValue({ data: { servers: [] } });
  vi.mocked(useClient).mockReturnValue({
    GET: getTools,
  } as unknown as ReturnType<typeof useClient>);
});

describe('useEditorConnections', () => {
  // The model choices depend on the saved DAG and on the connections: a
  // change of either drops those of the DAG, for every consumer, and no
  // other change reads them again.
  it('drops the model choices of the DAG when it is saved or its list changes', () => {
    const wrapper = ({ children }: { children: React.ReactNode }) => (
      <ConfigContext.Provider value={{ connectionsEnabled: true } as Config}>
        <ProjectContext.Provider
          value={{ enabled: false } as ProjectContextValue}
        >
          {children}
        </ProjectContext.Provider>
      </ConfigContext.Provider>
    );
    const { rerender } = renderHook(
      (props: { spec: string; saved: string }) =>
        useEditorConnections('', 'local', props.spec, 'demo', props.saved),
      { wrapper, initialProps: { spec: 'a', saved: 'a' } }
    );
    rerender({ spec: 'ab', saved: 'a' });
    expect(mutateCache).not.toHaveBeenCalled();

    rerender({ spec: 'ab', saved: 'ab' });
    expect(mutateCache).toHaveBeenCalledTimes(1);
    const [matches] = mutateCache.mock.calls[0] as [(key: unknown) => boolean];
    const key = (dag: string, consumer: string) => [
      '/',
      '/model-choices',
      { params: { query: { dag, consumer, remoteNode: 'local' } } },
    ];
    expect(matches(key('demo', 'claude'))).toBe(true);
    expect(matches(key('demo', 'chat.completion'))).toBe(true);
    expect(matches(key('other', 'claude'))).toBe(false);
    expect(matches(['/', '/connections', {}])).toBe(false);

    useQueryMock.mockReturnValue({
      data: { connections: [{ ...tracker, status: 'connected' }] },
      mutate,
    });
    rerender({ spec: 'ab', saved: 'ab' });
    expect(mutateCache).toHaveBeenCalledTimes(2);
  });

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

  it('gives each connection as the server lists it', () => {
    const { result } = renderConnections('local', '', { workspace: 'ops' });

    expect(result.current).toEqual({
      state: 'ready',
      workspace: 'ops',
      list: [{ ...tracker, tools: { state: 'unread' } }],
      readFailed: false,
      refresh: expect.any(Function),
      readTools: expect.any(Function),
    });
  });

  // A failed read keeps the list read before, which may be out of date.
  it('marks a list whose read again failed', () => {
    useQueryMock.mockReturnValue({
      data: { connections: [tracker] },
      error: new Error('offline'),
      mutate,
    });
    const { result } = renderConnections('local', '');

    expect(result.current).toMatchObject({
      state: 'ready',
      list: [{ name: 'tracker' }],
      readFailed: true,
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
      refresh: expect.any(Function),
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
    ['a quoted key', 'steps:\n  - with: {"connection": "tracker"}\n'],
  ])('lists the tools of a connection named before %s', async (_, spec) => {
    renderConnections('local', spec);

    await waitFor(() => expect(getTools).toHaveBeenCalledTimes(1));
    expect(getTools.mock.calls[0]?.[1]).toMatchObject({
      params: { path: { name: 'tracker' } },
    });
  });

  // The server refuses to list the tools of a static mcp connection.
  it('asks no tools of a static mcp connection', () => {
    useQueryMock.mockReturnValue({
      data: { connections: [{ ...tracker, grant: 'static' }] },
      mutate,
    });
    const { result } = renderConnections('local', 'connection: tracker\n');

    expect(result.current).toMatchObject({
      list: [{ name: 'tracker', tools: { state: 'unlisted' } }],
    });
    expect(getTools).not.toHaveBeenCalled();
  });

  it('tells the tools of a named connection as they load', async () => {
    let answer: (value: unknown) => void = () => undefined;
    getTools.mockReturnValue(new Promise((resolve) => (answer = resolve)));
    const { result } = renderConnections('local', 'connection: tracker\n');

    const tools = () =>
      result.current.state === 'ready' ? result.current.list[0]?.tools : null;
    await waitFor(() => expect(tools()).toEqual({ state: 'loading' }));
    await act(async () => answer({ data: { servers: [] } }));
    expect(tools()).toEqual({ state: 'ready', servers: [] });
  });

  // A reconnect in another tab changes the attention that the live stream
  // sends: the list, and the tools that failed, are read again.
  it('reads again when the connection attention changes', async () => {
    getTools.mockRejectedValueOnce(new Error('needs reconnect'));
    stream.data = { needsReconnect: 1 };
    const { result, rerender } = renderConnections(
      'local',
      'connection: tracker\n'
    );
    const tools = () =>
      result.current.state === 'ready' ? result.current.list[0]?.tools : null;
    await waitFor(() => expect(tools()).toEqual({ state: 'failed' }));
    // The attention that the stream holds at the start changes nothing.
    expect(mutate).not.toHaveBeenCalled();

    stream.data = { needsReconnect: 0 };
    rerender({ spec: 'connection: tracker\n' });

    expect(mutate).toHaveBeenCalledTimes(1);
    await waitFor(() =>
      expect(tools()).toEqual({ state: 'ready', servers: [] })
    );
    expect(getTools).toHaveBeenCalledTimes(2);
  });

  // A connection that the step form picks reaches the text through the
  // editor's own edit, from which the YAML editor completes its tools.
  it.each([
    [
      'a block mapping',
      'steps:\n  - action: mcp.call\n    with:\n      tool: x\n',
      'tracker',
    ],
    [
      'a flow mapping',
      'steps:\n  - action: mcp.call\n    with: {tool: x}\n',
      'tracker',
    ],
    [
      'a name that YAML quotes',
      'steps:\n  - action: mcp.call\n    with:\n      tool: x\n',
      '123',
    ],
  ])(
    'lists the tools of a connection that the form sets in %s',
    async (_, text, name) => {
      useQueryMock.mockReturnValue({
        data: { connections: [{ ...tracker, name }] },
        mutate,
      });
      const edit = applyEdit(text, {
        kind: 'setStepField',
        step: 'steps[0]',
        path: ['with', 'connection'],
        value: name,
      });
      if (!edit.ok) throw new Error(edit.message);

      renderConnections('local', edit.text);
      await waitFor(() => expect(getTools).toHaveBeenCalledTimes(1));
      expect(getTools.mock.calls[0]?.[1]).toMatchObject({
        params: { path: { name } },
      });
    }
  );

  // A field asks for the tools of the connection that it shows, whatever
  // the text names.
  it('lists the tools that a field asks for, once', async () => {
    const { result } = renderConnections('local', '');
    const ready = () => {
      if (result.current.state !== 'ready') throw new Error('not ready');
      return result.current;
    };

    act(() => ready().readTools('tracker'));
    await waitFor(() =>
      expect(ready().list[0]?.tools).toEqual({ state: 'ready', servers: [] })
    );
    act(() => ready().readTools('tracker'));
    expect(getTools).toHaveBeenCalledTimes(1);
  });

  // A failed listing stays shown, marked, while a refresh reads it again.
  it('keeps a failed listing while it is read again', async () => {
    let answer: (value: unknown) => void = () => undefined;
    getTools
      .mockRejectedValueOnce(new Error('offline'))
      .mockReturnValueOnce(new Promise((resolve) => (answer = resolve)));
    const { result } = renderConnections('local', 'connection: tracker\n');
    const tools = () =>
      result.current.state === 'ready' ? result.current.list[0]?.tools : null;
    await waitFor(() => expect(tools()).toEqual({ state: 'failed' }));

    act(() => {
      if (result.current.state === 'ready') result.current.refresh();
    });
    await waitFor(() =>
      expect(tools()).toEqual({ state: 'failed', retrying: true })
    );
    await act(async () => answer({ data: { servers: [] } }));
    expect(tools()).toEqual({ state: 'ready', servers: [] });
  });

  // The servers that listed stay shown while the one that failed is read
  // again: the fields keep their controls under the cursor.
  it('lists again on refresh the tools that a server failed', async () => {
    const listed = { server: 'gmail', tools: [] };
    const failed = { server: 'drive', tools: [], error: 'API disabled' };
    let answer: (value: unknown) => void = () => undefined;
    getTools
      .mockResolvedValueOnce({ data: { servers: [listed, failed] } })
      .mockReturnValueOnce(new Promise((resolve) => (answer = resolve)));
    const { result } = renderConnections('local', 'connection: tracker\n');
    const tools = () =>
      result.current.state === 'ready' ? result.current.list[0]?.tools : null;
    await waitFor(() =>
      expect(tools()).toEqual({ state: 'ready', servers: [listed, failed] })
    );

    act(() => {
      if (result.current.state === 'ready') result.current.refresh();
    });
    await waitFor(() =>
      expect(tools()).toEqual({
        state: 'ready',
        servers: [listed, failed],
        retrying: true,
      })
    );
    await act(async () =>
      answer({ data: { servers: [listed, { server: 'drive', tools: [] }] } })
    );
    expect(tools()).toEqual({
      state: 'ready',
      servers: [listed, { server: 'drive', tools: [] }],
    });
    expect(getTools).toHaveBeenCalledTimes(2);
  });

  it('keeps the listed servers when a listing read again fails', async () => {
    const failed = { server: 'drive', tools: [], error: 'API disabled' };
    getTools
      .mockResolvedValueOnce({ data: { servers: [failed] } })
      .mockRejectedValueOnce(new Error('offline'));
    const { result } = renderConnections('local', 'connection: tracker\n');
    const tools = () =>
      result.current.state === 'ready' ? result.current.list[0]?.tools : null;
    await waitFor(() =>
      expect(tools()).toEqual({ state: 'ready', servers: [failed] })
    );

    act(() => {
      if (result.current.state === 'ready') result.current.refresh();
    });
    await waitFor(() => expect(getTools).toHaveBeenCalledTimes(2));
    await waitFor(() =>
      expect(tools()).toEqual({ state: 'ready', servers: [failed] })
    );
  });
});
