// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { act, render, screen, waitFor } from '@testing-library/react';
import { renderHook } from '@/test/renderHook';
import React from 'react';
import useSWR from 'swr';
import { afterEach, describe, expect, it, vi } from 'vitest';
import { NamespaceState, UserRole } from '@/api/v1/schema';
import { getSessionHeaders } from '@/lib/authHeaders';
import { handleAuthResponse, setAuthSession } from '@/lib/authSession';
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
import {
  NamespaceContext,
  type NamespaceContextValue,
} from '../NamespaceContext';

describe('session query revalidation', () => {
  afterEach(() => {
    localStorage.clear();
    vi.unstubAllGlobals();
    vi.useRealTimers();
  });

  // Fake timers hold SWR's two-second dedupe window open, so the page
  // mounts again while SWR still tracks its request from the old session.
  it.each(['login', 'completeSetup', 'external sign-in'] as const)(
    'refetches remounted and mounted queries after a 401 and %s',
    async (signIn) => {
      vi.useFakeTimers();
      localStorage.setItem(TOKEN_KEY, 'old-token');
      const config = {
        apiURL: '/api/v1',
        authMode: 'builtin',
        setupRequired: signIn === 'completeSetup',
      } as Config;
      vi.stubGlobal('getConfig', () => config);
      const session = {
        token: 'new-token',
        user: {
          id: 'user-1',
          username: 'op',
          role: UserRole.operator,
          workspaceAccess: { all: true, grants: [] },
          createdAt: '2026-01-01T00:00:00Z',
          updatedAt: '2026-01-01T00:00:00Z',
        },
      };
      vi.stubGlobal(
        'fetch',
        vi.fn(async () => new Response(JSON.stringify(session)))
      );

      let resolveOldRequest!: (data: string) => void;
      const oldRequest = new Promise<string>((resolve) => {
        resolveOldRequest = resolve;
      });
      const pageRequest = vi.fn((authorization: string | undefined) =>
        authorization === 'Bearer old-token'
          ? oldRequest
          : Promise.resolve('new page data')
      );
      const mountedRequest = vi.fn(async (authorization: string | undefined) =>
        authorization === 'Bearer new-token'
          ? 'new shared data'
          : 'old shared data'
      );

      function Page() {
        const { data, isLoading } = useSWR(['auth-page', signIn], () =>
          pageRequest(getSessionHeaders().Authorization)
        );
        return <div>{isLoading ? 'Page loading' : data}</div>;
      }

      function Routes() {
        const auth = useAuth();
        const { data } = useSWR(['auth-shared', signIn], () =>
          mountedRequest(getSessionHeaders().Authorization)
        );
        return (
          <>
            <div>{data}</div>
            {!auth.isLoading &&
              (auth.isAuthenticated ? (
                <Page />
              ) : (
                <button
                  onClick={() => {
                    if (signIn === 'login') void auth.login('op', 'password');
                    else if (signIn === 'completeSetup')
                      auth.completeSetup(session);
                    else setAuthSession(session.token, null, 'external');
                  }}
                >
                  Sign in
                </button>
              ))}
          </>
        );
      }

      await act(async () => {
        render(
          <ConfigContext.Provider value={config}>
            <AuthProvider>
              <Routes />
            </AuthProvider>
          </ConfigContext.Provider>
        );
      });
      expect(screen.getByText('Page loading')).toBeInTheDocument();
      expect(pageRequest.mock.calls).toEqual([['Bearer old-token']]);
      expect(screen.getByText('old shared data')).toBeInTheDocument();

      await act(async () => {
        handleAuthResponse(new Response(null, { status: 401 }));
      });
      expect(screen.queryByText('Page loading')).not.toBeInTheDocument();
      expect(screen.queryByText('old shared data')).not.toBeInTheDocument();
      expect(mountedRequest.mock.calls).toEqual([['Bearer old-token']]);

      await act(async () => {
        screen.getByRole('button', { name: 'Sign in' }).click();
      });
      expect(pageRequest.mock.calls).toEqual([
        ['Bearer old-token'],
        ['Bearer new-token'],
      ]);
      expect(mountedRequest.mock.calls).toEqual([
        ['Bearer old-token'],
        ['Bearer new-token'],
      ]);
      expect(screen.getByText('new shared data')).toBeInTheDocument();
      expect(screen.getByText('new page data')).toBeInTheDocument();

      await act(async () => {
        resolveOldRequest('old page data');
      });
      expect(screen.getByText('new page data')).toBeInTheDocument();
    }
  );
});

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

// Nodes and webhooks are kept per namespace, so the server checks the role in
// the namespace, which a grant may raise above the server-wide one.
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

describe('namespace-scoped permission hooks', () => {
  afterEach(() => {
    localStorage.clear();
    vi.unstubAllGlobals();
  });

  /** Renders hooks for a user whose role in the selected namespace, namespaceName, is namespaceRole. */
  function renderInNamespace<T>(
    user: Record<string, unknown>,
    namespaceRole: UserRole,
    hooks: () => T,
    namespaceName = 'ops'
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
    const namespaces: NamespaceContextValue = {
      enabled: true,
      namespaces: [
        {
          name: namespaceName,
          displayName: namespaceName,
          createdAt: '2026-01-01T00:00:00Z',
          state: NamespaceState.active,
          role: namespaceRole,
        },
      ],
      loaded: true,
      error: null,
      namespace: namespaceName,
      selectNamespace: vi.fn(),
      refresh: vi.fn(),
    };
    const wrapper = ({ children }: { children: React.ReactNode }) => (
      <ConfigContext.Provider value={config}>
        <NamespaceContext.Provider value={namespaces}>
          <AuthProvider>{children}</AuthProvider>
        </NamespaceContext.Provider>
      </ConfigContext.Provider>
    );
    return renderHook(() => ({ user: useAuth().user, ...hooks() }), {
      wrapper,
    });
  }

  it('read the role in the selected namespace', async () => {
    const { result } = renderInNamespace(
      { id: 'user-1', username: 'v', role: UserRole.viewer },
      UserRole.developer,
      () => ({ webhooks: useCanManageWebhooks(), nodes: useCanTestNodes() })
    );

    await waitFor(() => expect(result.current.user).not.toBeNull());
    expect(result.current.webhooks).toBe(true);
    expect(result.current.nodes).toBe(true);
  });

  // After migration, a user once limited to workspaces has only grants:
  // the selected namespace's role decides git sync, as the server checks it.
  it.each([
    { namespaceRole: UserRole.developer, write: true },
    { namespaceRole: UserRole.viewer, write: false },
  ])(
    'let a $namespaceRole grant read git sync, and pull and push: $write',
    async ({ namespaceRole, write }) => {
      const { result } = renderInNamespace(
        {
          id: 'user-1',
          username: 'grantee',
          role: UserRole.viewer,
          workspaceAccess: { all: false, grants: [] },
        },
        namespaceRole,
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

  // A manager of a namespace manages the API keys limited to the namespaces
  // they manage, as the server allows.
  it.each([
    { namespaceRole: UserRole.manager, manage: true },
    { namespaceRole: UserRole.developer, manage: false },
  ])(
    'let a $namespaceRole grant manage API keys: $manage',
    async ({ namespaceRole, manage }) => {
      const { result } = renderInNamespace(
        {
          id: 'user-1',
          username: 'grantee',
          role: UserRole.viewer,
          workspaceAccess: { all: false, grants: [] },
        },
        namespaceRole,
        () => ({ manage: useCanManageAPIKeys() })
      );

      await waitFor(() => expect(result.current.user).not.toBeNull());
      expect(result.current.manage).toBe(manage);
    }
  );

  // Saved views belong to the namespace, so its developers change them.
  it.each([
    { namespaceRole: UserRole.developer, manage: true },
    { namespaceRole: UserRole.operator, manage: false },
  ])(
    'let a $namespaceRole grant manage saved views: $manage',
    async ({ namespaceRole, manage }) => {
      const { result } = renderInNamespace(
        {
          id: 'user-1',
          username: 'grantee',
          role: UserRole.viewer,
          workspaceAccess: { all: false, grants: [] },
        },
        namespaceRole,
        () => ({ manage: useCanManageViews() })
      );

      await waitFor(() => expect(result.current.user).not.toBeNull());
      expect(result.current.manage).toBe(manage);
    }
  );

  // Migration keeps a view saved for a workspace in the default namespace,
  // where the workspace's developer has only the viewer grant it adds.
  it("let a workspace's developer manage its view in the default namespace", async () => {
    const { result } = renderInNamespace(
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
