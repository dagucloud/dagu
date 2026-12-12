// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

import { renderHook } from '@testing-library/react';
import React from 'react';
import { beforeEach, describe, expect, it, vi } from 'vitest';
import { ConfigContext, type Config } from '@/contexts/ConfigContext';
import {
  ProjectContext,
  type ProjectContextValue,
} from '@/contexts/ProjectContext';
import type { Project } from '@/lib/project';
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
  projects?: Partial<ProjectContextValue>
) {
  const wrapper = ({ children }: { children: React.ReactNode }) => (
    <ConfigContext.Provider value={{ connectionsEnabled } as Config}>
      {projects ? (
        <ProjectContext.Provider
          value={{
            enabled: true,
            projects: [{ name: 'ops', displayName: 'ops' } as Project],
            loaded: true,
            error: null,
            project: 'ops',
            selectProject: vi.fn(),
            refresh: vi.fn(),
            ...projects,
          }}
        >
          {children}
        </ProjectContext.Provider>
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

  // Until the project list answers, the selected project is a guess, such
  // as the default project, which a user with roles in other projects only
  // cannot read.
  it('waits for the project list before it streams or reads', () => {
    renderAttention(true, { loaded: false, projects: [], project: 'default' });

    expect(useSSEMock).toHaveBeenCalledWith(
      '/events/connection-attention',
      false,
      'local'
    );
    expect(useQueryMock.mock.calls[0]?.[1]).toBeNull();
  });

  // A user with a role in no project can read no project's count.
  it('reads nothing for a user who sees no project', () => {
    renderAttention(true, { projects: [] });

    expect(useQueryMock.mock.calls[0]?.[1]).toBeNull();
  });

  // A failed reload of the project list keeps the projects read before, so
  // the selected project is still one the user can read.
  it('keeps reading when a reload of the project list fails', () => {
    renderAttention(true, { loaded: false, error: new Error('timeout') });

    expect(useQueryMock.mock.calls[0]?.[1]).toEqual({
      params: { query: { remoteNode: 'local' } },
    });
  });

  // The count of another node names this server's default project, so it
  // does not wait for that node's project list.
  it('reads the default project while another node lists its projects', () => {
    node.selected = 'remote-1';
    renderAttention(true, { loaded: false });

    expect(useQueryMock.mock.calls[0]?.[1]).toEqual({
      params: { query: { remoteNode: 'local', project: 'default' } },
    });
  });

  // The project selected for another node may not exist on this server, so
  // the polled count names this server's default project.
  it('reads the default project while another node is selected', () => {
    node.selected = 'remote-1';
    renderAttention(true);

    expect(useSSEMock).toHaveBeenCalledWith(
      '/events/connection-attention',
      false,
      'local'
    );
    expect(useQueryMock.mock.calls[0]?.[1]).toEqual({
      params: { query: { remoteNode: 'local', project: 'default' } },
    });
  });
});
