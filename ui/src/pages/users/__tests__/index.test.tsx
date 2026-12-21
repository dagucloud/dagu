// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { render, screen, waitFor } from '@testing-library/react';
import userEvent from '@/test/userEvent';
import { MemoryRouter } from 'react-router-dom';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import {
  NamespaceState,
  UserAuthProvider,
  UserRole,
  type components,
} from '@/api/v1/schema';
import { AppBarContext } from '@/contexts/AppBarContext';
import { ConfigContext, type Config } from '@/contexts/ConfigContext';
import { LicenseContext } from '@/contexts/LicenseContext';
import { NamespaceContext } from '@/contexts/NamespaceContext';
import UsersPage from '..';
import { UserFormModal } from '../UserFormModal';

vi.mock('@/contexts/AuthContext', () => ({
  TOKEN_KEY: 'daguToken',
  useAuth: () => ({ user: { id: 'admin' } }),
  useIsAdmin: () => true,
}));

type User = components['schemas']['User'];
type UsersListResponse = components['schemas']['UsersListResponse'];

function makeConfig(features: string[] = ['rbac']): Config {
  return {
    apiURL: '/api/v1',
    basePath: '/',
    title: 'Dagu',
    navbarColor: '',
    tz: 'UTC',
    tzOffsetInSec: 0,
    version: 'test',
    maxDashboardPageLimit: 100,
    remoteNodes: 'local',
    initialWorkspaces: [],
    authMode: 'builtin',
    setupRequired: false,
    oidcEnabled: true,
    oidcButtonLabel: 'Login with SSO',
    proxyEnabled: true,
    proxyButtonLabel: 'Continue with SSO',
    terminalEnabled: false,
    gitSyncEnabled: false,
    updateAvailable: false,
    latestVersion: '',
    upgradeCommand: '',
    installMethod: 'binary',
    restartRequired: false,
    restartCommand: '',
    restartStopsRuns: false,
    restartCanKeepRuns: false,
    webUpgradeAvailable: false,
    permissions: { writeDags: true, runDags: true },
    license: {
      valid: true,
      plan: 'pro',
      expiry: '2027-01-01T00:00:00Z',
      features,
      gracePeriod: false,
      community: false,
      source: 'file',
      warningCode: '',
    },
    paths: {
      dagsDir: '',
      logDir: '',
      suspendFlagsDir: '',
      adminLogsDir: '',
      baseConfig: '',
      dagRunsDir: '',
      queueDir: '',
      procDir: '',
      serviceRegistryDir: '',
      configFileUsed: '',
      gitSyncDir: '',
      auditLogsDir: '',
    },
  };
}

function makeUser(overrides: Partial<User> = {}): User {
  return {
    id: 'oidc-user',
    username: 'oidc-user@example.com',
    role: UserRole.viewer,
    workspaceAccess: {
      all: false,
      grants: [{ workspace: 'payments', role: UserRole.operator }],
    },
    authProvider: UserAuthProvider.oidc,
    isDisabled: false,
    createdAt: '2026-07-20T00:00:00Z',
    updatedAt: '2026-07-20T00:00:00Z',
    ...overrides,
  };
}

const appBarValue = {
  title: '',
  setTitle: () => undefined,
  remoteNodes: ['local'],
  setRemoteNodes: () => undefined,
  selectedRemoteNode: 'local',
  selectRemoteNode: () => undefined,
  workspaces: [{ id: 'payments', name: 'payments' }],
};

function renderPage(
  response: components['schemas']['UsersListResponse'],
  {
    namespacesOn = false,
    features,
  }: { namespacesOn?: boolean; features?: string[] } = {}
) {
  const fetchMock = vi.fn().mockResolvedValue({
    ok: true,
    json: async () => response,
  });
  vi.stubGlobal('fetch', fetchMock);

  render(
    <MemoryRouter>
      <ConfigContext.Provider value={makeConfig(features)}>
        <AppBarContext.Provider value={appBarValue}>
          <NamespaceContext.Provider
            value={{
              enabled: namespacesOn,
              namespaces: [],
              loaded: true,
              error: null,
              namespace: namespacesOn ? 'default' : '',
              selectNamespace: () => undefined,
              refresh: () => undefined,
            }}
          >
            <UsersPage />
          </NamespaceContext.Provider>
        </AppBarContext.Provider>
      </ConfigContext.Provider>
    </MemoryRouter>
  );

  return fetchMock;
}

describe('UsersPage', () => {
  beforeEach(() => {
    localStorage.setItem('daguToken', 'test-token');
    localStorage.setItem('dagu_auth_token', 'test-token');
  });

  afterEach(() => {
    vi.unstubAllGlobals();
    localStorage.clear();
  });

  it('marks OIDC users as managed when the selected node enables access sync', async () => {
    renderPage({
      users: [
        makeUser(),
        makeUser({
          id: 'local-user',
          username: 'local-user',
          authProvider: UserAuthProvider.builtin,
        }),
      ],
      oidcWorkspaceAccessSyncEnabled: true,
      managedRoleProviders: [UserAuthProvider.oidc],
      managedWorkspaceAccessProviders: [UserAuthProvider.oidc],
    });

    expect(await screen.findByText('Managed by SSO')).toBeVisible();
    expect(screen.getByText('Local')).toBeVisible();
  });

  it('marks only the OIDC role as managed for role-only sync', async () => {
    renderPage({
      users: [makeUser()],
      oidcWorkspaceAccessSyncEnabled: false,
      managedRoleProviders: [UserAuthProvider.oidc],
      managedWorkspaceAccessProviders: [],
    });

    expect(await screen.findByText('Role managed by SSO')).toBeVisible();
    expect(screen.queryByText('Managed by SSO')).not.toBeInTheDocument();
  });

  it('treats an empty managed-provider list as unmanaged', async () => {
    renderPage({
      users: [makeUser()],
      managedRoleProviders: [],
      managedWorkspaceAccessProviders: [],
    });

    expect(await screen.findByText('SSO')).toBeVisible();
    expect(screen.queryByText('Managed by SSO')).not.toBeInTheDocument();
  });

  it('supports older nodes that only report the OIDC sync flag', async () => {
    renderPage({
      users: [makeUser()],
      oidcWorkspaceAccessSyncEnabled: true,
    } as UsersListResponse);

    expect(await screen.findByText('Managed by SSO')).toBeVisible();
  });

  it('does not offer local password reset for OIDC users', async () => {
    const user = userEvent.setup();
    renderPage({
      users: [makeUser()],
      oidcWorkspaceAccessSyncEnabled: true,
      managedRoleProviders: [UserAuthProvider.oidc],
      managedWorkspaceAccessProviders: [UserAuthProvider.oidc],
    });

    await user.click(
      await screen.findByRole('button', {
        name: 'Actions for oidc-user@example.com',
      })
    );

    expect(
      screen.queryByRole('menuitem', { name: 'Reset password' })
    ).not.toBeInTheDocument();
  });

  it('marks proxy authorization as managed and hides password reset', async () => {
    const user = userEvent.setup();
    renderPage({
      users: [
        makeUser({
          id: 'proxy-user',
          username: 'proxy-user',
          authProvider: UserAuthProvider.proxy,
        }),
      ],
      managedRoleProviders: [UserAuthProvider.proxy],
      managedWorkspaceAccessProviders: [UserAuthProvider.proxy],
    });

    expect(await screen.findByText('Managed by Proxy')).toBeVisible();
    await user.click(
      screen.getByRole('button', { name: 'Actions for proxy-user' })
    );
    expect(
      screen.queryByRole('menuitem', { name: 'Reset password' })
    ).not.toBeInTheDocument();
  });

  // While namespaces are on, a user limited to no workspace has roles in
  // single namespaces only, though the API reports the role viewer.
  it('shows the role of a user with namespace roles only', async () => {
    const namespaceOnly = {
      authProvider: UserAuthProvider.builtin,
      workspaceAccess: { all: false, grants: [] },
      namespaceGrants: [{ namespace: 'weather', role: UserRole.manager }],
    };
    renderPage(
      {
        users: [
          makeUser({ id: 'mgr1', username: 'mgr1', ...namespaceOnly }),
          makeUser({
            id: 'ops',
            username: 'ops',
            role: UserRole.operator,
            authProvider: UserAuthProvider.builtin,
            workspaceAccess: { all: true, grants: [] },
          }),
        ],
        managedRoleProviders: [],
        managedWorkspaceAccessProviders: [],
      },
      { namespacesOn: true }
    );

    expect(await screen.findByText('Namespace roles only')).toBeVisible();
    expect(screen.getByText('operator')).toBeVisible();
    expect(screen.queryByText('viewer')).not.toBeInTheDocument();
  });

  it('offers password reset for local users', async () => {
    const user = userEvent.setup();
    renderPage({
      users: [
        makeUser({
          id: 'local-user',
          username: 'local-user',
          authProvider: UserAuthProvider.builtin,
        }),
      ],
      managedRoleProviders: [],
      managedWorkspaceAccessProviders: [],
    });

    await user.click(
      await screen.findByRole('button', { name: 'Actions for local-user' })
    );

    expect(
      screen.getByRole('menuitem', { name: 'Reset password' })
    ).toBeVisible();
  });

  it('manages users without a license', async () => {
    const user = userEvent.setup();
    renderPage(
      {
        users: [
          makeUser({
            id: 'local-user',
            username: 'local-user',
            authProvider: UserAuthProvider.builtin,
          }),
        ],
        managedRoleProviders: [],
        managedWorkspaceAccessProviders: [],
      },
      { features: [] }
    );

    expect(
      await screen.findByRole('button', { name: 'Add user' })
    ).toBeVisible();
    expect(
      screen.getByText('Without a license, every user you add is an admin.')
    ).toBeVisible();
    // The page shows Add user before the list loads.
    await user.click(
      await screen.findByRole('button', { name: 'Actions for local-user' })
    );
    for (const name of ['Edit', 'Disable', 'Delete']) {
      expect(screen.getByRole('menuitem', { name })).toBeVisible();
    }
  });

  it('creates an admin without a license', async () => {
    const fetchMock = vi.fn().mockResolvedValue({ ok: true });
    vi.stubGlobal('fetch', fetchMock);
    const user = userEvent.setup();

    render(
      <ConfigContext.Provider value={makeConfig([])}>
        <AppBarContext.Provider value={appBarValue}>
          <UserFormModal
            open
            onClose={() => undefined}
            onSuccess={() => undefined}
          />
        </AppBarContext.Provider>
      </ConfigContext.Provider>
    );

    expect(screen.queryByRole('combobox')).not.toBeInTheDocument();
    expect(screen.getByText('admin')).toBeVisible();
    await user.type(screen.getByLabelText('Username'), 'alice');
    await user.type(screen.getByLabelText('Password'), 'password123');
    await user.click(screen.getByRole('button', { name: 'Create' }));

    await waitFor(() => expect(fetchMock).toHaveBeenCalledOnce());
    const request = fetchMock.mock.calls[0]?.[1] as RequestInit;
    expect(JSON.parse(request.body as string)).toEqual({
      username: 'alice',
      password: 'password123',
      role: UserRole.admin,
    });
  });

  // A server whose license has not loaded may allow other roles, so the form
  // waits instead of creating an admin.
  it('waits for the license before saving', () => {
    render(
      <ConfigContext.Provider value={makeConfig([])}>
        <LicenseContext.Provider value={{ mutate: vi.fn() }}>
          <AppBarContext.Provider value={appBarValue}>
            <UserFormModal
              open
              onClose={() => undefined}
              onSuccess={() => undefined}
            />
          </AppBarContext.Provider>
        </LicenseContext.Provider>
      </ConfigContext.Provider>
    );

    expect(screen.getByRole('status')).toHaveTextContent('Checking license…');
    expect(screen.getByRole('button', { name: 'Create' })).toBeDisabled();
  });

  // A user given another role under a license that has since lapsed keeps
  // it through an edit.
  it('keeps the role of a user it edits without a license', async () => {
    const fetchMock = vi.fn().mockResolvedValue({ ok: true });
    vi.stubGlobal('fetch', fetchMock);
    const user = userEvent.setup();

    render(
      <ConfigContext.Provider value={makeConfig([])}>
        <AppBarContext.Provider value={appBarValue}>
          <UserFormModal
            open
            user={makeUser({
              authProvider: UserAuthProvider.builtin,
              workspaceAccess: { all: true, grants: [] },
            })}
            onClose={() => undefined}
            onSuccess={() => undefined}
          />
        </AppBarContext.Provider>
      </ConfigContext.Provider>
    );

    expect(screen.getByText('viewer')).toBeVisible();
    await user.click(screen.getByRole('button', { name: 'Update' }));

    await waitFor(() => expect(fetchMock).toHaveBeenCalledOnce());
    const request = fetchMock.mock.calls[0]?.[1] as RequestInit;
    expect(JSON.parse(request.body as string)).toEqual({
      username: 'oidc-user@example.com',
    });
  });

  it('clears managed user state when a node refresh fails', async () => {
    const fetchMock = vi
      .fn()
      .mockResolvedValueOnce({
        ok: true,
        json: async () => ({
          users: [makeUser()],
          oidcWorkspaceAccessSyncEnabled: true,
          managedRoleProviders: [UserAuthProvider.oidc],
          managedWorkspaceAccessProviders: [UserAuthProvider.oidc],
        }),
      })
      .mockResolvedValueOnce({ ok: false });
    vi.stubGlobal('fetch', fetchMock);

    const view = render(
      <MemoryRouter>
        <ConfigContext.Provider value={makeConfig()}>
          <AppBarContext.Provider value={appBarValue}>
            <UsersPage />
          </AppBarContext.Provider>
        </ConfigContext.Provider>
      </MemoryRouter>
    );

    expect(await screen.findByText('Managed by SSO')).toBeVisible();

    view.rerender(
      <MemoryRouter>
        <ConfigContext.Provider value={makeConfig()}>
          <AppBarContext.Provider
            value={{ ...appBarValue, selectedRemoteNode: 'remote-a' }}
          >
            <UsersPage />
          </AppBarContext.Provider>
        </ConfigContext.Provider>
      </MemoryRouter>
    );

    expect(await screen.findByText('Failed to fetch users')).toBeVisible();
    expect(screen.queryByText('oidc-user@example.com')).not.toBeInTheDocument();
    expect(screen.queryByText('Managed by SSO')).not.toBeInTheDocument();
  });

  it('keeps identity fields editable while omitting managed access from PATCH', async () => {
    const fetchMock = vi.fn().mockResolvedValue({ ok: true });
    vi.stubGlobal('fetch', fetchMock);
    const onSuccess = vi.fn();
    const user = userEvent.setup();

    render(
      <ConfigContext.Provider value={makeConfig()}>
        <AppBarContext.Provider value={appBarValue}>
          <UserFormModal
            open
            user={makeUser({
              workspaceAccess: {
                all: false,
                grants: [
                  { workspace: 'future-workspace', role: UserRole.developer },
                ],
              },
            })}
            managedRoleProviders={[UserAuthProvider.oidc]}
            managedWorkspaceAccessProviders={[UserAuthProvider.oidc]}
            onClose={() => undefined}
            onSuccess={onSuccess}
          />
        </AppBarContext.Provider>
      </ConfigContext.Provider>
    );

    expect(screen.getByLabelText('Role managed by SSO')).toHaveTextContent(
      'viewer'
    );
    expect(screen.getByText('future-workspace')).toBeVisible();
    expect(screen.getByText('Workspace not currently available')).toBeVisible();

    const username = screen.getByLabelText('Username');
    await user.clear(username);
    await user.type(username, 'renamed@example.com');
    await user.click(screen.getByRole('button', { name: 'Update' }));

    await waitFor(() => expect(fetchMock).toHaveBeenCalledOnce());
    const request = fetchMock.mock.calls[0]?.[1] as RequestInit;
    expect(request.method).toBe('PATCH');
    expect(JSON.parse(request.body as string)).toEqual({
      username: 'renamed@example.com',
    });
    expect(onSuccess).toHaveBeenCalledOnce();
  });

  it('keeps workspace access editable when only the OIDC role is managed', async () => {
    const fetchMock = vi.fn().mockResolvedValue({ ok: true });
    vi.stubGlobal('fetch', fetchMock);
    const onSuccess = vi.fn();
    const user = userEvent.setup();

    render(
      <ConfigContext.Provider value={makeConfig()}>
        <AppBarContext.Provider value={appBarValue}>
          <UserFormModal
            open
            user={makeUser()}
            managedRoleProviders={[UserAuthProvider.oidc]}
            managedWorkspaceAccessProviders={[]}
            onClose={() => undefined}
            onSuccess={onSuccess}
          />
        </AppBarContext.Provider>
      </ConfigContext.Provider>
    );

    expect(screen.getByLabelText('Role managed by SSO')).toHaveTextContent(
      'viewer'
    );
    expect(screen.getByText('Role managed by SSO')).toBeVisible();
    expect(screen.getByText('payments')).toBeVisible();

    const username = screen.getByLabelText('Username');
    await user.clear(username);
    await user.type(username, 'renamed@example.com');
    await user.click(screen.getByRole('button', { name: 'Update' }));

    await waitFor(() => expect(fetchMock).toHaveBeenCalledOnce());
    const request = fetchMock.mock.calls[0]?.[1] as RequestInit;
    expect(JSON.parse(request.body as string)).toEqual({
      username: 'renamed@example.com',
      workspaceAccess: {
        all: false,
        grants: [{ workspace: 'payments', role: UserRole.operator }],
      },
    });
    expect(onSuccess).toHaveBeenCalledOnce();
  });

  // While namespaces are on, a user may have roles in single namespaces only.
  it('creates a user with a role in one namespace and no server-wide role', async () => {
    const fetchMock = vi.fn().mockResolvedValue({ ok: true });
    vi.stubGlobal('fetch', fetchMock);
    const user = userEvent.setup();
    const namespace = (name: string, displayName: string) => ({
      name,
      displayName,
      createdAt: '2026-01-01T00:00:00Z',
      state: NamespaceState.active,
      role: UserRole.admin,
    });

    render(
      <ConfigContext.Provider value={makeConfig()}>
        <AppBarContext.Provider value={appBarValue}>
          <NamespaceContext.Provider
            value={{
              enabled: true,
              namespaces: [
                namespace('payments', 'Payments'),
                namespace('infra', 'Infrastructure'),
              ],
              loaded: true,
              error: null,
              namespace: 'payments',
              selectNamespace: () => undefined,
              refresh: () => undefined,
            }}
          >
            <UserFormModal
              open
              onClose={() => undefined}
              onSuccess={() => undefined}
            />
          </NamespaceContext.Provider>
        </AppBarContext.Provider>
      </ConfigContext.Provider>
    );

    await user.type(screen.getByLabelText('Username'), 'alice');
    await user.type(screen.getByLabelText('Password'), 'password123');
    await user.click(screen.getByRole('button', { name: 'Create' }));
    expect(
      screen.getByText(
        'Choose a server-wide role or a role in at least one namespace.'
      )
    ).toBeVisible();
    expect(fetchMock).not.toHaveBeenCalled();

    await user.click(screen.getByRole('checkbox', { name: 'Payments' }));
    await user.click(
      screen.getByRole('combobox', { name: 'Payments Namespace roles' })
    );
    await user.click(screen.getByRole('option', { name: 'Developer' }));
    await user.click(screen.getByRole('button', { name: 'Create' }));

    await waitFor(() => expect(fetchMock).toHaveBeenCalledOnce());
    const request = fetchMock.mock.calls[0]?.[1] as RequestInit;
    expect(JSON.parse(request.body as string)).toEqual({
      username: 'alice',
      password: 'password123',
      role: UserRole.viewer,
      workspaceAccess: { all: false, grants: [] },
      namespaceGrants: [{ namespace: 'payments', role: UserRole.developer }],
    });
  });

  // An edit leaves out the access it did not change, so a revocation made
  // since the form opened stays, and so do the workspace grants it hides.
  it('keeps the access of a user it edits', async () => {
    const fetchMock = vi.fn().mockResolvedValue({ ok: true });
    vi.stubGlobal('fetch', fetchMock);
    const user = userEvent.setup();

    render(
      <ConfigContext.Provider value={makeConfig()}>
        <AppBarContext.Provider value={appBarValue}>
          <NamespaceContext.Provider
            value={{
              enabled: true,
              namespaces: [],
              loaded: true,
              error: null,
              namespace: 'payments',
              selectNamespace: () => undefined,
              refresh: () => undefined,
            }}
          >
            <UserFormModal
              open
              user={makeUser({
                authProvider: UserAuthProvider.builtin,
                namespaceGrants: [
                  { namespace: 'payments', role: UserRole.operator },
                ],
              })}
              onClose={() => undefined}
              onSuccess={() => undefined}
            />
          </NamespaceContext.Provider>
        </AppBarContext.Provider>
      </ConfigContext.Provider>
    );

    await user.click(screen.getByRole('button', { name: 'Update' }));

    await waitFor(() => expect(fetchMock).toHaveBeenCalledOnce());
    const request = fetchMock.mock.calls[0]?.[1] as RequestInit;
    expect(JSON.parse(request.body as string)).toEqual({
      username: 'oidc-user@example.com',
    });
  });

  // A user limited to workspaces has no role the editor shows, but an edit
  // that leaves access alone is still saved.
  it('saves a rename of a user limited to workspaces', async () => {
    const fetchMock = vi.fn().mockResolvedValue({ ok: true });
    vi.stubGlobal('fetch', fetchMock);
    const user = userEvent.setup();

    render(
      <ConfigContext.Provider value={makeConfig()}>
        <AppBarContext.Provider value={appBarValue}>
          <NamespaceContext.Provider
            value={{
              enabled: true,
              namespaces: [],
              loaded: true,
              error: null,
              namespace: 'payments',
              selectNamespace: () => undefined,
              refresh: () => undefined,
            }}
          >
            <UserFormModal
              open
              user={makeUser({ authProvider: UserAuthProvider.builtin })}
              onClose={() => undefined}
              onSuccess={() => undefined}
            />
          </NamespaceContext.Provider>
        </AppBarContext.Provider>
      </ConfigContext.Provider>
    );

    await user.type(screen.getByLabelText('Username'), '2');
    await user.click(screen.getByRole('button', { name: 'Update' }));

    await waitFor(() => expect(fetchMock).toHaveBeenCalledOnce());
    const request = fetchMock.mock.calls[0]?.[1] as RequestInit;
    expect(JSON.parse(request.body as string)).toEqual({
      username: 'oidc-user@example.com2',
    });
  });

  // A role set by SSO stays, but local access may still drop it server-wide.
  it('lets an SSO role apply to granted namespaces only', async () => {
    const fetchMock = vi.fn().mockResolvedValue({ ok: true });
    vi.stubGlobal('fetch', fetchMock);
    const user = userEvent.setup();

    render(
      <ConfigContext.Provider value={makeConfig()}>
        <AppBarContext.Provider value={appBarValue}>
          <NamespaceContext.Provider
            value={{
              enabled: true,
              namespaces: [],
              loaded: true,
              error: null,
              namespace: 'payments',
              selectNamespace: () => undefined,
              refresh: () => undefined,
            }}
          >
            <UserFormModal
              open
              user={makeUser({
                workspaceAccess: { all: true, grants: [] },
                namespaceGrants: [
                  { namespace: 'payments', role: UserRole.operator },
                ],
              })}
              managedRoleProviders={[UserAuthProvider.oidc]}
              managedWorkspaceAccessProviders={[]}
              onClose={() => undefined}
              onSuccess={() => undefined}
            />
          </NamespaceContext.Provider>
        </AppBarContext.Provider>
      </ConfigContext.Provider>
    );

    await user.click(
      screen.getByRole('combobox', { name: 'Server-wide role' })
    );
    expect(
      screen.getAllByRole('option').map((option) => option.textContent)
    ).toEqual(['None, namespace roles only', 'Viewer']);
    await user.click(
      screen.getByRole('option', { name: 'None, namespace roles only' })
    );
    await user.click(screen.getByRole('button', { name: 'Update' }));

    await waitFor(() => expect(fetchMock).toHaveBeenCalledOnce());
    const request = fetchMock.mock.calls[0]?.[1] as RequestInit;
    const body = JSON.parse(request.body as string);
    expect(body).not.toHaveProperty('role');
    expect(body.workspaceAccess).toEqual({ all: false, grants: [] });
  });

  it('renders proxy authorization as read-only when managed', () => {
    render(
      <ConfigContext.Provider value={makeConfig()}>
        <AppBarContext.Provider value={appBarValue}>
          <UserFormModal
            open
            user={makeUser({
              authProvider: UserAuthProvider.proxy,
              username: 'proxy-user',
            })}
            managedRoleProviders={[UserAuthProvider.proxy]}
            managedWorkspaceAccessProviders={[UserAuthProvider.proxy]}
            onClose={() => undefined}
            onSuccess={() => undefined}
          />
        </AppBarContext.Provider>
      </ConfigContext.Provider>
    );

    expect(screen.getByLabelText('Role managed by Proxy')).toBeVisible();
    expect(screen.getByText('Managed by Proxy')).toBeVisible();
  });
});
