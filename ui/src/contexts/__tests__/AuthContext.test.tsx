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
  useCanWriteWorkspaceSettings,
  useWorkspaceWriteCheck,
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
  // builtin auth too. Workspace settings take the role alone.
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
          canWriteChecked: useWorkspaceWriteCheck()(''),
          canWriteGitSync: useCanWriteGitSync(),
          canWriteWorkspaceSettings: useCanWriteWorkspaceSettings(''),
        }),
        { wrapper }
      );

      await waitFor(() => expect(result.current.user).not.toBeNull());
      expect(result.current.canWrite).toBe(expected);
      expect(result.current.canWriteForWorkspace).toBe(expected);
      expect(result.current.canWriteChecked).toBe(expected);
      expect(result.current.canWriteGitSync).toBe(expected);
      expect(result.current.canWriteWorkspaceSettings).toBe(true);
    }
  );
});

describe('project-scoped permission hooks', () => {
  afterEach(() => {
    localStorage.clear();
    vi.unstubAllGlobals();
  });

  /** Renders hooks for a user whose role in the selected project, projectName, is projectRole. */
  function renderInProject<T>(
    user: Record<string, unknown>,
    projectRole: UserRole,
    hooks: () => T,
    projectName = 'ops'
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
      enabled: true,
      projects: [
        {
          name: projectName,
          displayName: projectName,
          createdAt: '2026-01-01T00:00:00Z',
          state: ProjectState.active,
          role: projectRole,
        },
      ],
      loaded: true,
      error: null,
      project: projectName,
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

  // After migration, a user once limited to workspaces has only grants:
  // the selected project's role decides git sync, as the server checks it.
  it.each([
    { projectRole: UserRole.developer, write: true },
    { projectRole: UserRole.viewer, write: false },
  ])(
    'let a $projectRole grant read git sync, and pull and push: $write',
    async ({ projectRole, write }) => {
      const { result } = renderInProject(
        {
          id: 'user-1',
          username: 'grantee',
          role: UserRole.viewer,
          workspaceAccess: { all: false, grants: [] },
        },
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
        {
          id: 'user-1',
          username: 'grantee',
          role: UserRole.viewer,
          workspaceAccess: { all: false, grants: [] },
        },
        projectRole,
        () => ({ manage: useCanManageAPIKeys() })
      );

      await waitFor(() => expect(result.current.user).not.toBeNull());
      expect(result.current.manage).toBe(manage);
    }
  );

  // Saved views belong to the project, so its developers change them.
  it.each([
    { projectRole: UserRole.developer, manage: true },
    { projectRole: UserRole.operator, manage: false },
  ])(
    'let a $projectRole grant manage saved views: $manage',
    async ({ projectRole, manage }) => {
      const { result } = renderInProject(
        {
          id: 'user-1',
          username: 'grantee',
          role: UserRole.viewer,
          workspaceAccess: { all: false, grants: [] },
        },
        projectRole,
        () => ({ manage: useCanManageViews() })
      );

      await waitFor(() => expect(result.current.user).not.toBeNull());
      expect(result.current.manage).toBe(manage);
    }
  );

  // Migration keeps a view saved for a workspace in the default project,
  // where the workspace's developer has only the viewer grant it adds.
  it("let a workspace's developer manage its view in the default project", async () => {
    const { result } = renderInProject(
      {
        id: 'user-1',
        username: 'grantee',
        role: UserRole.viewer,
        workspaceAccess: {
          all: false,
          grants: [{ workspace: 'ops', role: UserRole.developer }],
        },
      },
      UserRole.viewer,
      () => ({
        scoped: useCanManageViews('ops'),
        unscoped: useCanManageViews(),
      }),
      'default'
    );

    await waitFor(() => expect(result.current.user).not.toBeNull());
    expect(result.current.scoped).toBe(true);
    expect(result.current.unscoped).toBe(false);
  });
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
