// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

import { waitFor } from '@testing-library/react';
import { renderHook } from '@/test/renderHook';
import React from 'react';
import { afterEach, describe, expect, it, vi } from 'vitest';
import { ProjectState, UserRole } from '@/api/v1/schema';
import {
  AuthProvider,
  TOKEN_KEY,
  useAuth,
  useCanAccessGitSync,
  useCanExecute,
  useCanExecuteForWorkspace,
  useCanManageAPIKeys,
  useCanManageViews,
  useCanManageWebhooks,
  useCanTestNodes,
  useCanWrite,
  useCanWriteForWorkspace,
  useCanWriteGitSync,
} from '../AuthContext';
import { type Config, ConfigContext } from '../ConfigContext';
import { ProjectContext, type ProjectContextValue } from '../ProjectContext';

function renderExecuteChecks(runDags: boolean) {
  const config = {
    apiURL: '/api/v1',
    authMode: 'builtin',
    setupRequired: false,
    permissions: { writeDags: true, runDags },
  } as unknown as Config;
  const wrapper = ({ children }: { children: React.ReactNode }) => (
    <ConfigContext.Provider value={config}>
      <AuthProvider>{children}</AuthProvider>
    </ConfigContext.Provider>
  );
  return renderHook(
    () => ({
      user: useAuth().user,
      canExecute: useCanExecute(),
      canExecuteForWorkspace: useCanExecuteForWorkspace(''),
    }),
    { wrapper }
  );
}

describe('execute permission hooks', () => {
  afterEach(() => {
    localStorage.clear();
    vi.unstubAllGlobals();
  });

  // The server refuses runs when the run_dags permission is off, whatever
  // the user's role, so execute controls must follow it in builtin auth too.
  it.each([
    { runDags: true, expected: true },
    { runDags: false, expected: false },
  ])(
    'returns $expected for an operator when runDags is $runDags',
    async ({ runDags, expected }) => {
      localStorage.setItem(TOKEN_KEY, 'token');
      vi.stubGlobal(
        'fetch',
        vi.fn().mockResolvedValue(
          new Response(
            JSON.stringify({
              user: { id: 'user-1', username: 'op', role: UserRole.operator },
            }),
            { status: 200 }
          )
        )
      );

      const { result } = renderExecuteChecks(runDags);

      await waitFor(() => expect(result.current.user).not.toBeNull());
      expect(result.current.canExecute).toBe(expected);
      expect(result.current.canExecuteForWorkspace).toBe(expected);
    }
  );
});

// Nodes and webhooks are kept per project, so the server checks the role in
// the project, which a grant may raise above the server-wide one.
describe('write permission hooks', () => {
  afterEach(() => {
    localStorage.clear();
    vi.unstubAllGlobals();
  });

  // The server refuses DAG and Wiki changes when the write_dags permission
  // is off, whatever the user's role, so write controls must follow it in
  // builtin auth too.
  it.each([
    { writeDags: true, expected: true },
    { writeDags: false, expected: false },
  ])(
    'returns $expected for a developer when writeDags is $writeDags',
    async ({ writeDags, expected }) => {
      localStorage.setItem(TOKEN_KEY, 'token');
      vi.stubGlobal(
        'fetch',
        vi.fn().mockResolvedValue(
          new Response(
            JSON.stringify({
              user: { id: 'user-1', username: 'dev', role: UserRole.developer },
            }),
            { status: 200 }
          )
        )
      );
      const config = {
        apiURL: '/api/v1',
        authMode: 'builtin',
        setupRequired: false,
        permissions: { writeDags, runDags: true },
      } as unknown as Config;
      const wrapper = ({ children }: { children: React.ReactNode }) => (
        <ConfigContext.Provider value={config}>
          <AuthProvider>{children}</AuthProvider>
        </ConfigContext.Provider>
      );

      const { result } = renderHook(
        () => ({
          user: useAuth().user,
          canWrite: useCanWrite(),
          canWriteForWorkspace: useCanWriteForWorkspace(''),
          canWriteGitSync: useCanWriteGitSync(),
        }),
        { wrapper }
      );

      await waitFor(() => expect(result.current.user).not.toBeNull());
      expect(result.current.canWrite).toBe(expected);
      expect(result.current.canWriteForWorkspace).toBe(expected);
      expect(result.current.canWriteGitSync).toBe(expected);
    }
  );

  // Outside a project the server-wide role decides, and /auth/me leaves the
  // role out for a user whose only roles are project grants.
  it.each([
    { role: UserRole.developer, expected: true },
    { role: undefined, expected: false },
  ])(
    'lets a user with server-wide role $role use git sync: $expected',
    async ({ role, expected }) => {
      localStorage.setItem(TOKEN_KEY, 'token');
      vi.stubGlobal(
        'fetch',
        vi
          .fn()
          .mockResolvedValue(
            new Response(
              JSON.stringify({ user: { id: 'user-1', username: 'u', role } }),
              { status: 200 }
            )
          )
      );
      const config = {
        apiURL: '/api/v1',
        authMode: 'builtin',
        setupRequired: false,
        permissions: { writeDags: true, runDags: true },
      } as unknown as Config;
      const wrapper = ({ children }: { children: React.ReactNode }) => (
        <ConfigContext.Provider value={config}>
          <AuthProvider>{children}</AuthProvider>
        </ConfigContext.Provider>
      );

      const { result } = renderHook(
        () => ({
          user: useAuth().user,
          read: useCanAccessGitSync(),
          write: useCanWriteGitSync(),
        }),
        { wrapper }
      );

      await waitFor(() => expect(result.current.user).not.toBeNull());
      expect(result.current.read).toBe(expected);
      expect(result.current.write).toBe(expected);
    }
  );
});

describe('project-scoped permission hooks', () => {
  afterEach(() => {
    localStorage.clear();
    vi.unstubAllGlobals();
  });

  /** Renders hooks for a user whose role in the selected project, ops, is projectRole. */
  function renderInProject<T>(
    user: Record<string, unknown>,
    projectRole: UserRole,
    hooks: () => T
  ) {
    localStorage.setItem(TOKEN_KEY, 'token');
    vi.stubGlobal(
      'fetch',
      vi
        .fn()
        .mockResolvedValue(
          new Response(JSON.stringify({ user }), { status: 200 })
        )
    );
    const config = {
      apiURL: '/api/v1',
      authMode: 'builtin',
      setupRequired: false,
      permissions: { writeDags: true, runDags: true },
    } as unknown as Config;
    const projects: ProjectContextValue = {
      projects: [
        {
          name: 'ops',
          displayName: 'ops',
          createdAt: '2026-01-01T00:00:00Z',
          state: ProjectState.active,
          role: projectRole,
        },
      ],
      loaded: true,
      error: null,
      project: 'ops',
      selectProject: vi.fn(),
      refresh: vi.fn(),
    };
    const wrapper = ({ children }: { children: React.ReactNode }) => (
      <ConfigContext.Provider value={config}>
        <ProjectContext.Provider value={projects}>
          <AuthProvider>{children}</AuthProvider>
        </ProjectContext.Provider>
      </ConfigContext.Provider>
    );
    return renderHook(() => ({ user: useAuth().user, ...hooks() }), {
      wrapper,
    });
  }

  it('read the role in the selected project', async () => {
    const { result } = renderInProject(
      { id: 'user-1', username: 'v', role: UserRole.viewer },
      UserRole.developer,
      () => ({ webhooks: useCanManageWebhooks(), nodes: useCanTestNodes() })
    );

    await waitFor(() => expect(result.current.user).not.toBeNull());
    expect(result.current.webhooks).toBe(true);
    expect(result.current.nodes).toBe(true);
  });

  // A user without a server-wide role has only grants: the selected
  // project's role decides git sync, as the server checks it.
  it.each([
    { projectRole: UserRole.developer, write: true },
    { projectRole: UserRole.viewer, write: false },
  ])(
    'let a $projectRole grant read git sync, and pull and push: $write',
    async ({ projectRole, write }) => {
      const { result } = renderInProject(
        { id: 'user-1', username: 'grantee' },
        projectRole,
        () => ({
          read: useCanAccessGitSync(),
          write: useCanWriteGitSync(),
        })
      );

      await waitFor(() => expect(result.current.user).not.toBeNull());
      expect(result.current.read).toBe(true);
      expect(result.current.write).toBe(write);
    }
  );

  // A manager of a project manages the API keys limited to the projects
  // they manage, as the server allows.
  it.each([
    { projectRole: UserRole.manager, manage: true },
    { projectRole: UserRole.developer, manage: false },
  ])(
    'let a $projectRole grant manage API keys: $manage',
    async ({ projectRole, manage }) => {
      const { result } = renderInProject(
        { id: 'user-1', username: 'grantee' },
        projectRole,
        () => ({ manage: useCanManageAPIKeys() })
      );

      await waitFor(() => expect(result.current.user).not.toBeNull());
      expect(result.current.manage).toBe(manage);
    }
  );

  // The server lets a developer of a project edit the saved views that its
  // grants reach, such as those of a migrated v2 workspace.
  it.each([
    { projectRole: UserRole.developer, manage: true },
    { projectRole: UserRole.operator, manage: false },
  ])(
    'let a $projectRole grant manage saved views: $manage',
    async ({ projectRole, manage }) => {
      const { result } = renderInProject(
        { id: 'user-1', username: 'grantee' },
        projectRole,
        () => ({ manage: useCanManageViews() })
      );

      await waitFor(() => expect(result.current.user).not.toBeNull());
      expect(result.current.manage).toBe(manage);
    }
  );
});

describe('AuthProvider in a desktop session', () => {
  afterEach(() => {
    localStorage.clear();
    vi.unstubAllGlobals();
  });

  it('loads the desktop user without a token and stores none', async () => {
    vi.stubGlobal('daguDesktop', {
      openEventSource: vi.fn(),
      openWebSocket: vi.fn(),
    });
    const fetchMock = vi.fn().mockResolvedValue(
      new Response(
        JSON.stringify({
          user: { id: 'user-1', username: 'alice', role: UserRole.admin },
        }),
        { status: 200, headers: { 'Dagu-Desktop-Generation': 'g1' } }
      )
    );
    vi.stubGlobal('fetch', fetchMock);

    const { result } = renderExecuteChecks(true);

    await waitFor(() => expect(result.current.user?.username).toBe('alice'));
    const [url, init] = fetchMock.mock.calls[0]!;
    expect(url).toBe('/api/v1/auth/me');
    expect(new Headers(init.headers).has('Authorization')).toBe(false);
    expect(localStorage.getItem(TOKEN_KEY)).toBeNull();
  });
});
