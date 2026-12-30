// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { MemoryRouter } from 'react-router-dom';
import {
  fireEvent,
  render,
  screen,
  waitFor,
  within,
} from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import {
  APIKeyAllowedSurfaces,
  APIKeyAttributionClass,
  NamespaceState,
  ServiceAccountManager,
  UserRole,
  type components,
} from '@/api/v1/schema';
import { AppBarContext } from '@/contexts/AppBarContext';
import { ConfigContext, type Config } from '@/contexts/ConfigContext';
import {
  NamespaceContext,
  type NamespaceContextValue,
} from '@/contexts/NamespaceContext';
import APIKeysPage from '..';
import { APIKeyFormModal } from '../APIKeyFormModal';
import { accessDraftOf, accessError } from '../keyForm';
import { buildMCPServerURL } from '@/features/mcp-clients/mcpSetupPrompt';
import userEvent from '@/test/userEvent';

const auth = vi.hoisted(() => ({ admin: true }));

// The service-account requests go through the typed API client.
const client = vi.hoisted(() => ({
  GET: vi.fn(),
  POST: vi.fn(),
  PATCH: vi.fn(),
  DELETE: vi.fn(),
}));

vi.mock('@/hooks/api', async (importOriginal) => ({
  ...(await importOriginal<typeof import('@/hooks/api')>()),
  useClient: () => client,
}));

vi.mock('@/contexts/AuthContext', () => ({
  TOKEN_KEY: 'daguToken',
  useIsAdmin: () => auth.admin,
  useAuth: () => ({ user: { id: 'user-mgr1', username: 'mgr1' } }),
  useCanManageAPIKeys: () => true,
}));

type APIKey = components['schemas']['APIKey'];

const originalClipboard = Object.getOwnPropertyDescriptor(
  navigator,
  'clipboard'
);

const appBarValue = {
  title: '',
  setTitle: () => undefined,
  remoteNodes: ['local'],
  setRemoteNodes: () => undefined,
  selectedRemoteNode: 'local',
  selectRemoteNode: () => undefined,
  workspaces: [],
};

function makeConfig(authMode: Config['authMode'] = 'builtin'): Config {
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
    authMode,
    setupRequired: false,
    oidcEnabled: false,
    oidcButtonLabel: '',
    proxyEnabled: false,
    proxyButtonLabel: '',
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
    permissions: {
      writeDags: true,
      runDags: true,
    },
    license: {
      valid: false,
      plan: '',
      expiry: '',
      features: [],
      gracePeriod: false,
      graceEndsAt: '',
      community: true,
      source: '',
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

function makeAPIKey(id: string): APIKey {
  return {
    id,
    name: `api-key-${id}`,
    role: UserRole.viewer,
    workspaceAccess: { all: true, grants: [] },
    allowedSurfaces: [
      APIKeyAllowedSurfaces.rest_api,
      APIKeyAllowedSurfaces.mcp,
    ],
    attributionClass: APIKeyAttributionClass.service_account,
    serviceAccountId: `api_key:${id}`,
    serviceAccountName: `api-key-${id}`,
    keyPrefix: `dagu_${id}`,
    createdAt: '2026-05-22T00:00:00Z',
    updatedAt: '2026-05-22T00:00:00Z',
    createdBy: 'admin',
    lastUsedAt: null,
  };
}

const NO_NAMESPACES: NamespaceContextValue = {
  enabled: false,
  namespaces: [],
  loaded: false,
  error: null,
  namespace: '',
  selectNamespace: () => undefined,
  refresh: () => undefined,
};

function renderPage({
  apiKeys,
  namespaces = NO_NAMESPACES,
  authMode,
  remoteNode = 'local',
}: {
  apiKeys: APIKey[];
  namespaces?: NamespaceContextValue;
  authMode?: Config['authMode'];
  remoteNode?: string;
}) {
  const fetchMock = vi.fn().mockResolvedValue({
    ok: true,
    json: async () => ({ apiKeys }),
  });
  vi.stubGlobal('fetch', fetchMock);

  render(
    <ConfigContext.Provider value={makeConfig(authMode)}>
      <AppBarContext.Provider
        value={{ ...appBarValue, selectedRemoteNode: remoteNode }}
      >
        <NamespaceContext.Provider value={namespaces}>
          <MemoryRouter>
            <APIKeysPage />
          </MemoryRouter>
        </NamespaceContext.Provider>
      </AppBarContext.Provider>
    </ConfigContext.Provider>
  );

  return { fetchMock };
}

describe('APIKeysPage', () => {
  beforeEach(() => {
    localStorage.setItem('daguToken', 'test-token');
  });

  afterEach(() => {
    vi.unstubAllGlobals();
    localStorage.clear();
    auth.admin = true;
    vi.clearAllMocks();
  });

  /**
   * Opens the create dialog as a manager of weather, and a developer of
   * infra, who is not an admin, with one key of weather listed.
   */
  async function openCreateAsManager() {
    auth.admin = false;
    const namespace = (name: string, displayName: string, role: UserRole) => ({
      name,
      displayName,
      createdAt: '2026-01-01T00:00:00Z',
      state: NamespaceState.active,
      role,
    });
    const { fetchMock } = renderPage({
      apiKeys: [
        {
          ...makeAPIKey('1'),
          workspaceAccess: { all: false, grants: [] },
          namespaceGrants: [{ namespace: 'weather', role: UserRole.operator }],
        },
      ],
      namespaces: {
        ...NO_NAMESPACES,
        enabled: true,
        loaded: true,
        namespace: 'weather',
        namespaces: [
          namespace('weather', 'Weather', UserRole.manager),
          namespace('infra', 'Infrastructure', UserRole.developer),
        ],
      },
    });
    expect(await screen.findByText('Namespace roles only')).toBeVisible();
    fireEvent.click(screen.getByRole('button', { name: /create api key/i }));
    const dialog = await screen.findByRole('dialog');
    fireEvent.change(within(dialog).getByLabelText('Name'), {
      target: { value: 'ci' },
    });
    fireEvent.click(within(dialog).getByRole('checkbox', { name: 'Weather' }));
    fetchMock.mockResolvedValueOnce({
      ok: true,
      json: async () => ({ key: 'dagu_secret' }),
    });
    return { dialog, fetchMock };
  }

  /** Creates the key in dialog and returns the body of the request. */
  async function createKey(
    dialog: HTMLElement,
    fetchMock: ReturnType<typeof vi.fn>
  ) {
    fireEvent.click(within(dialog).getByRole('button', { name: 'Create key' }));
    await screen.findByText('API Key Created');
    const calls = fetchMock.mock.calls;
    const [, init] = calls[calls.length - 1] as [string, RequestInit];
    return JSON.parse(init.body as string);
  }

  /**
   * Opens the service-account picker of a form. The picker stays disabled
   * until the account list answers, and a click on it before then opens
   * nothing.
   */
  async function openAccountPicker(
    user: ReturnType<typeof userEvent.setup>,
    form: HTMLElement
  ) {
    const picker = within(form).getByRole('combobox', {
      name: 'Service account',
    });
    await waitFor(() => expect(picker).toBeEnabled());
    await user.click(picker);
  }

  // A service account's key takes the account's access, so the form asks
  // for the account instead of access and an owner.
  // Only built-in authentication keeps API keys, so without it the page
  // offers no agent setup that would fail.
  it.each([
    ['builtin', true],
    ['none', false],
  ] as const)(
    'with %s authentication, offers to connect an agent: %s',
    async (authMode, offered) => {
      renderPage({ apiKeys: [makeAPIKey('1')], authMode });

      expect((await screen.findAllByText('api-key-1')).length).toBeGreaterThan(
        0
      );
      expect(
        screen.queryAllByRole('button', { name: 'Connect an AI agent' })
      ).toHaveLength(offered ? 1 : 0);
    }
  );

  it('creates a key for a service account', async () => {
    const user = userEvent.setup();
    client.GET.mockResolvedValue({
      data: {
        serviceAccounts: [
          {
            id: 'sa-1',
            name: 'ci-bot',
            role: UserRole.operator,
            workspaceAccess: { all: true, grants: [] },
            disabled: false,
            keyCount: 0,
            createdAt: '2026-05-22T00:00:00Z',
            updatedAt: '2026-05-22T00:00:00Z',
          },
          {
            ...serviceAccount('sa-2', 'orqlet', UserRole.operator),
            managedBy: ServiceAccountManager.config,
          },
        ],
      },
      response: { ok: true, status: 200 },
    });
    client.POST.mockResolvedValue({
      data: { key: 'dagu_secret', apiKey: makeAPIKey('9') },
      response: { ok: true, status: 201 },
    });
    renderPage({ apiKeys: [] });

    await user.click(
      await screen.findByRole('button', { name: /create api key/i })
    );
    const dialog = await screen.findByRole('dialog');
    await user.click(
      within(dialog).getByRole('button', { name: 'Service account' })
    );
    expect(within(dialog).queryByLabelText('Owner User ID')).toBeNull();
    await openAccountPicker(user, dialog);
    const option = await screen.findByRole('option', { name: 'ci-bot' });
    // The server configuration manages orqlet, which takes no new key.
    expect(screen.queryByRole('option', { name: 'orqlet' })).toBeNull();
    await user.click(option);
    expect(within(dialog).getByText('operator')).toBeVisible();
    fireEvent.change(within(dialog).getByLabelText('Name'), {
      target: { value: 'deploy' },
    });
    await user.click(
      within(dialog).getByRole('button', { name: 'Create key' })
    );

    expect(await screen.findByText('API Key Created')).toBeVisible();
    expect(client.POST).toHaveBeenCalledWith(
      '/service-accounts/{serviceAccountId}/keys',
      expect.objectContaining({
        params: {
          path: { serviceAccountId: 'sa-1' },
          query: { remoteNode: 'local' },
        },
        body: expect.objectContaining({ name: 'deploy' }),
      })
    );
  });

  // The account dialog opens inside the key form, with another account
  // already picked; saving the account picks it and must not submit the key
  // form, which would create a key for the other account.
  it('creates a service account from the key form and picks it', async () => {
    const user = userEvent.setup();
    const account = {
      id: 'sa-2',
      name: 'deploy-bot',
      role: UserRole.viewer,
      workspaceAccess: { all: true, grants: [] },
      disabled: false,
      keyCount: 0,
      createdAt: '2026-05-22T00:00:00Z',
      updatedAt: '2026-05-22T00:00:00Z',
    };
    client.GET.mockResolvedValue({
      data: { serviceAccounts: [{ ...account, id: 'sa-1', name: 'ci-bot' }] },
      response: { ok: true, status: 200 },
    });
    client.POST.mockResolvedValue({
      data: { serviceAccount: account },
      response: { ok: true, status: 201 },
    });
    renderPage({ apiKeys: [] });

    await user.click(
      await screen.findByRole('button', { name: /create api key/i })
    );
    const form = await screen.findByRole('dialog');
    fireEvent.change(within(form).getByLabelText('Name'), {
      target: { value: 'deploy' },
    });
    await user.click(
      within(form).getByRole('button', { name: 'Service account' })
    );
    await openAccountPicker(user, form);
    await user.click(await screen.findByRole('option', { name: 'ci-bot' }));
    await user.click(
      within(form).getByRole('button', { name: 'New service account' })
    );
    const accountDialog = await screen.findByRole('dialog', {
      name: 'Create service account',
    });
    fireEvent.change(within(accountDialog).getByLabelText('Name'), {
      target: { value: 'deploy-bot' },
    });
    await user.click(
      within(accountDialog).getByRole('button', { name: 'Create account' })
    );

    await waitFor(() => expect(screen.getAllByRole('dialog')).toHaveLength(1));
    // The new account is picked: the form shows the access the key takes.
    expect(
      within(screen.getByRole('dialog')).getByText('viewer')
    ).toBeVisible();
    expect(client.POST).toHaveBeenCalledTimes(1);
    expect(client.POST).toHaveBeenCalledWith(
      '/service-accounts',
      expect.anything()
    );
  });

  /** An account listed by the service-account API. */
  function serviceAccount(id: string, name: string, role: UserRole) {
    return {
      id,
      name,
      role,
      workspaceAccess: { all: true, grants: [] },
      disabled: false,
      keyCount: 0,
      createdAt: '2026-05-22T00:00:00Z',
      updatedAt: '2026-05-22T00:00:00Z',
    };
  }

  /** Opens Create API Key and switches it to a service account's key. */
  async function openServiceAccountKeyForm(
    user: ReturnType<typeof userEvent.setup>
  ) {
    renderPage({ apiKeys: [] });
    await user.click(
      await screen.findByRole('button', { name: /create api key/i })
    );
    const form = await screen.findByRole('dialog');
    fireEvent.change(within(form).getByLabelText('Name'), {
      target: { value: 'deploy' },
    });
    await user.click(
      within(form).getByRole('button', { name: 'Service account' })
    );
    return form;
  }

  // The answer of a create holds the only copy of the secret, so the form
  // cannot be closed while it is pending.
  it('keeps the key form open until a slow create answers', async () => {
    const user = userEvent.setup();
    client.GET.mockResolvedValue({
      data: {
        serviceAccounts: [serviceAccount('sa-1', 'ci-bot', UserRole.operator)],
      },
      response: { ok: true, status: 200 },
    });
    let answer: (value: unknown) => void = () => undefined;
    client.POST.mockReturnValue(new Promise((resolve) => (answer = resolve)));
    const form = await openServiceAccountKeyForm(user);
    await openAccountPicker(user, form);
    await user.click(await screen.findByRole('option', { name: 'ci-bot' }));
    await user.click(within(form).getByRole('button', { name: 'Create key' }));

    expect(within(form).getByRole('button', { name: 'Cancel' })).toBeDisabled();
    await user.keyboard('{Escape}');
    expect(screen.getByRole('dialog')).toBeInTheDocument();
    answer({
      data: { key: 'dagu_secret', apiKey: makeAPIKey('9') },
      response: { ok: true, status: 201 },
    });
    expect(await screen.findByText('API Key Created')).toBeVisible();
  });

  // An account created while the list is still loading stays picked when
  // the older list answers.
  it('keeps an account created before the list answers', async () => {
    const user = userEvent.setup();
    let list: (value: unknown) => void = () => undefined;
    client.GET.mockReturnValue(new Promise((resolve) => (list = resolve)));
    client.POST.mockResolvedValue({
      data: {
        serviceAccount: serviceAccount('sa-2', 'deploy-bot', UserRole.viewer),
      },
      response: { ok: true, status: 201 },
    });
    const form = await openServiceAccountKeyForm(user);
    await user.click(
      within(form).getByRole('button', { name: 'New service account' })
    );
    const accountDialog = await screen.findByRole('dialog', {
      name: 'Create service account',
    });
    fireEvent.change(within(accountDialog).getByLabelText('Name'), {
      target: { value: 'deploy-bot' },
    });
    await user.click(
      within(accountDialog).getByRole('button', { name: 'Create account' })
    );
    await waitFor(() => expect(screen.getAllByRole('dialog')).toHaveLength(1));

    list({
      data: {
        serviceAccounts: [serviceAccount('sa-1', 'ci-bot', UserRole.operator)],
      },
      response: { ok: true, status: 200 },
    });
    // Both accounts are offered once the list is in, and the new one stays
    // picked.
    await user.click(
      within(form).getByRole('combobox', { name: 'Service account' })
    );
    expect(await screen.findByRole('option', { name: 'ci-bot' })).toBeVisible();
    expect(screen.getByRole('option', { name: 'deploy-bot' })).toHaveAttribute(
      'aria-selected',
      'true'
    );
    await user.keyboard('{Escape}');
    expect(within(form).getByText('viewer')).toBeVisible();
  });

  // Saving a key another session revoked closes the editor, so the same
  // change cannot be sent again, and leaves the reason on the page.
  it('closes the editor of a service account key found gone', async () => {
    const user = userEvent.setup();
    client.PATCH.mockResolvedValue({
      error: { message: 'not found' },
      response: { ok: false, status: 404 },
    });
    renderPage({
      apiKeys: [
        {
          ...makeAPIKey('1'),
          serviceAccountId: 'sa-1',
          serviceAccountName: 'ci-bot',
        },
      ],
    });
    const row = (await screen.findByText('api-key-1')).closest('tr')!;
    await user.click(within(row).getByRole('button'));
    await user.click(await screen.findByRole('menuitem', { name: 'Edit' }));
    const dialog = await screen.findByRole('dialog');
    await user.click(
      within(dialog).getByRole('button', { name: 'Save changes' })
    );

    await waitFor(() =>
      expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
    );
    expect(
      screen.getByText(
        'The service account or key no longer exists, or you no longer manage it.'
      )
    ).toBeVisible();
    expect(client.PATCH).toHaveBeenCalledTimes(1);
  });

  // While namespaces are on, a manager of a namespace who is not an admin
  // manages the keys limited to the namespaces they manage.
  it('lets a namespace manager create a key for the namespaces they manage', async () => {
    const { dialog, fetchMock } = await openCreateAsManager();

    expect(within(dialog).getByLabelText('Server-wide role')).toBeDisabled();
    expect(
      within(dialog).queryByText('Infrastructure')
    ).not.toBeInTheDocument();
    expect(await createKey(dialog, fetchMock)).toMatchObject({
      role: UserRole.viewer,
      workspaceAccess: { all: false, grants: [] },
      namespaceGrants: [{ namespace: 'weather', role: UserRole.viewer }],
    });
  });

  // The server lets a manager own only the user-owned keys they create, so
  // the dialog fills in the manager rather than ask for a user ID.
  it('makes a namespace manager the owner of a user-owned key', async () => {
    const { dialog, fetchMock } = await openCreateAsManager();

    const owner = within(dialog).getByLabelText('Owner User ID');
    expect(owner).toHaveValue('user-mgr1');
    expect(owner).toHaveAttribute('readonly');
    expect(await createKey(dialog, fetchMock)).toMatchObject({
      attributionClass: APIKeyAttributionClass.user_owned,
      ownerUserId: 'user-mgr1',
    });
  });

  // Rows of one node must not stay to act on while another node's list
  // loads: an action would reach the new node with the old row.
  it('drops the rows of the previous node when another is selected', async () => {
    const fetchMock = vi
      .fn()
      .mockResolvedValueOnce({
        ok: true,
        json: async () => ({ apiKeys: [makeAPIKey('1')] }),
      })
      .mockReturnValue(new Promise(() => undefined));
    vi.stubGlobal('fetch', fetchMock);
    const page = (node: string) => (
      <ConfigContext.Provider value={makeConfig()}>
        <AppBarContext.Provider
          value={{
            ...appBarValue,
            remoteNodes: ['local', 'worker-1'],
            selectedRemoteNode: node,
          }}
        >
          <NamespaceContext.Provider value={NO_NAMESPACES}>
            <MemoryRouter>
              <APIKeysPage />
            </MemoryRouter>
          </NamespaceContext.Provider>
        </AppBarContext.Provider>
      </ConfigContext.Provider>
    );
    const { rerender } = render(page('local'));
    expect((await screen.findAllByText('api-key-1')).length).toBeGreaterThan(0);

    rerender(page('worker-1'));

    expect(screen.queryAllByText('api-key-1')).toHaveLength(0);
  });

  // When a user's key's effective access differs from its own, the row
  // shows the whole effective access: the server-wide role and every
  // workspace and namespace the key reaches, each with the key's own role
  // beside it where the owner lowers it. Equal access is not marked.
  const OWNER_LIMIT = "Limited by the owner's access";
  const userKey = (
    access: Pick<APIKey, 'role' | 'workspaceAccess' | 'namespaceGrants'>,
    effectiveAccess: APIKey['effectiveAccess']
  ): APIKey => ({
    ...makeAPIKey('user'),
    ...access,
    attributionClass: APIKeyAttributionClass.user_owned,
    ownerUserId: 'user-alice',
    effectiveAccess,
  });
  const noWorkspace = { all: false, grants: [] };
  const allWorkspaces = { all: true, grants: [] };
  const namespacesEnabled: NamespaceContextValue = {
    ...NO_NAMESPACES,
    enabled: true,
    loaded: true,
  };

  it.each([
    {
      name: 'server-wide role',
      key: userKey(
        { role: UserRole.developer, workspaceAccess: allWorkspaces },
        { role: UserRole.viewer, workspaceAccess: allWorkspaces }
      ),
      shown: ['Server-wide role: developer → viewer'],
    },
    {
      name: 'namespace grant',
      key: userKey(
        {
          role: UserRole.viewer,
          workspaceAccess: noWorkspace,
          namespaceGrants: [
            { namespace: 'intraday', role: UserRole.developer },
          ],
        },
        {
          role: UserRole.viewer,
          workspaceAccess: noWorkspace,
          namespaceGrants: [{ namespace: 'intraday', role: UserRole.viewer }],
        }
      ),
      shown: ['Namespace intraday: developer → viewer'],
    },
    {
      name: 'namespace grant the owner lacks',
      key: userKey(
        {
          role: UserRole.viewer,
          workspaceAccess: noWorkspace,
          namespaceGrants: [{ namespace: 'intraday', role: UserRole.operator }],
        },
        { role: UserRole.viewer, workspaceAccess: noWorkspace }
      ),
      namespaces: namespacesEnabled,
      shown: ['No namespace roles'],
    },
    {
      name: 'workspace grant',
      key: userKey(
        {
          role: UserRole.viewer,
          workspaceAccess: {
            all: false,
            grants: [{ workspace: 'ops', role: UserRole.developer }],
          },
        },
        {
          role: UserRole.viewer,
          workspaceAccess: {
            all: false,
            grants: [{ workspace: 'ops', role: UserRole.viewer }],
          },
        }
      ),
      shown: ['Workspace ops: developer → viewer'],
    },
    {
      // The server-wide role becomes a grant on one namespace with the same
      // role, which the row still names.
      name: 'server-wide role kept in one namespace',
      key: userKey(
        { role: UserRole.viewer, workspaceAccess: allWorkspaces },
        {
          role: UserRole.viewer,
          workspaceAccess: noWorkspace,
          namespaceGrants: [{ namespace: 'intraday', role: UserRole.viewer }],
        }
      ),
      namespaces: namespacesEnabled,
      shown: ['Namespace intraday: viewer'],
    },
    {
      // A workspace and a namespace of the same name, as migration can
      // leave them, are told apart by type.
      name: 'workspace and namespace of the same name',
      key: userKey(
        { role: UserRole.developer, workspaceAccess: allWorkspaces },
        {
          role: UserRole.viewer,
          workspaceAccess: {
            all: false,
            grants: [{ workspace: 'ops', role: UserRole.developer }],
          },
          namespaceGrants: [{ namespace: 'ops', role: UserRole.viewer }],
        }
      ),
      namespaces: namespacesEnabled,
      shown: ['Workspace ops: developer', 'Namespace ops: developer → viewer'],
    },
    {
      // While namespaces are off, a key for every workspace whose owner
      // has no named workspace reaches none.
      name: 'key left with no workspace',
      key: userKey(
        { role: UserRole.viewer, workspaceAccess: allWorkspaces },
        { role: UserRole.viewer, workspaceAccess: noWorkspace }
      ),
      shown: ['No workspace roles'],
    },
  ])('shows an owner limit of a $name', async ({ key, namespaces, shown }) => {
    renderPage({ apiKeys: [key], namespaces });

    const row = (await screen.findByText('api-key-user')).closest('tr');
    expect(within(row!).getByText(OWNER_LIMIT)).toBeVisible();
    for (const text of shown) {
      expect(within(row!).getByText(text)).toBeVisible();
    }
  });

  // A service account's key links to its account, which holds its access;
  // editing it here changes only the key's own fields.
  it('links a service-account key to its account and edits the key', async () => {
    const user = userEvent.setup();
    renderPage({
      apiKeys: [
        {
          ...makeAPIKey('1'),
          serviceAccountId: 'sa-1',
          serviceAccountName: 'ci-bot',
        },
      ],
    });

    const row = (await screen.findByText('api-key-1')).closest('tr')!;
    expect(within(row).getByRole('link', { name: 'ci-bot' })).toHaveAttribute(
      'href',
      '/service-accounts/sa-1'
    );
    await user.click(within(row).getByRole('button'));
    await user.click(await screen.findByRole('menuitem', { name: 'Edit' }));

    const dialog = await screen.findByRole('dialog');
    expect(within(dialog).getByLabelText('Name')).toHaveValue('api-key-1');
    expect(within(dialog).queryByLabelText('Owner User ID')).toBeNull();
    expect(within(dialog).queryByText('Server-wide role')).toBeNull();
  });

  // A node older than service accounts names no account for such a key, and
  // the user-key form cannot edit it, so only Revoke is offered.
  it('offers only Revoke for a service-account key with no account', async () => {
    const user = userEvent.setup();
    renderPage({
      apiKeys: [{ ...makeAPIKey('1'), serviceAccountId: undefined }],
    });

    const row = (await screen.findAllByText('api-key-1'))[0]!.closest('tr')!;
    await user.click(within(row).getByRole('button'));
    expect(
      await screen.findByRole('menuitem', { name: 'Revoke' })
    ).toBeVisible();
    expect(
      screen.queryByRole('menuitem', { name: 'Edit' })
    ).not.toBeInTheDocument();
    expect(
      screen.queryByRole('menuitem', { name: 'Rotate' })
    ).not.toBeInTheDocument();
  });

  // Rotate works on a service account's key from this page too, through its
  // account; a user's key has no account to rotate within.
  it('rotates a service-account key and not a user key', async () => {
    const user = userEvent.setup();
    // Rotate reads the stored key before it changes anything.
    client.GET.mockResolvedValue({
      data: {
        serviceAccount: serviceAccount('sa-1', 'ci-bot', UserRole.operator),
        apiKeys: [{ ...makeAPIKey('1'), serviceAccountId: 'sa-1' }],
      },
      response: { ok: true, status: 200 },
    });
    client.POST.mockResolvedValue({
      data: { apiKey: makeAPIKey('2'), key: 'dagu_rotated' },
      response: { ok: true, status: 201 },
    });
    client.PATCH.mockResolvedValue({
      data: { apiKey: makeAPIKey('1') },
      response: { ok: true, status: 200 },
    });
    renderPage({
      apiKeys: [
        {
          ...makeAPIKey('1'),
          serviceAccountId: 'sa-1',
          serviceAccountName: 'ci-bot',
        },
        {
          ...makeAPIKey('user'),
          attributionClass: APIKeyAttributionClass.user_owned,
        },
      ],
    });

    const userRow = (await screen.findByText('api-key-user')).closest('tr')!;
    await user.click(within(userRow).getByRole('button'));
    expect(await screen.findByRole('menuitem', { name: 'Edit' })).toBeVisible();
    expect(screen.queryByRole('menuitem', { name: 'Rotate' })).toBeNull();
    await user.keyboard('{Escape}');

    const row = screen.getByText('api-key-1').closest('tr')!;
    await user.click(within(row).getByRole('button'));
    await user.click(await screen.findByRole('menuitem', { name: 'Rotate' }));
    const dialog = await screen.findByRole('dialog');
    await user.click(within(dialog).getByRole('button', { name: 'Rotate' }));

    expect(await screen.findByText('dagu_rotated')).toBeVisible();
    expect(client.POST).toHaveBeenCalledWith(
      '/service-accounts/{serviceAccountId}/keys',
      expect.objectContaining({
        params: {
          path: { serviceAccountId: 'sa-1' },
          query: { remoteNode: 'local' },
        },
      })
    );
    expect(client.PATCH).toHaveBeenCalledTimes(1);
  });

  // A key never changes whom it belongs to, so editing a user's key sends
  // no attribution class.
  it('edits a user key without its attribution class', async () => {
    const user = userEvent.setup();
    const { fetchMock } = renderPage({
      apiKeys: [
        {
          ...makeAPIKey('1'),
          attributionClass: APIKeyAttributionClass.user_owned,
          ownerUserId: 'user-alice',
        },
      ],
    });

    const row = (await screen.findByText('api-key-1')).closest('tr')!;
    await user.click(within(row).getByRole('button'));
    await user.click(await screen.findByRole('menuitem', { name: 'Edit' }));
    const dialog = await screen.findByRole('dialog');
    expect(
      within(dialog).queryByLabelText('Attribution')
    ).not.toBeInTheDocument();
    await user.click(
      within(dialog).getByRole('button', { name: 'Save changes' })
    );

    await waitFor(() => expect(fetchMock).toHaveBeenCalledTimes(3));
    const [url, init] = fetchMock.mock.calls[1] as [string, RequestInit];
    expect(url).toContain('/api-keys/1');
    const body = JSON.parse(init.body as string);
    expect(body).not.toHaveProperty('attributionClass');
    expect(body.ownerUserId).toBe('user-alice');
  });

  // A node name is free text. Unencoded, prod&eu reaches the server as prod.
  it('encodes the remote node name when it lists, edits and revokes', async () => {
    const user = userEvent.setup();
    const { fetchMock } = renderPage({
      apiKeys: [
        {
          ...makeAPIKey('1'),
          attributionClass: APIKeyAttributionClass.user_owned,
          ownerUserId: 'user-alice',
        },
      ],
      remoteNode: 'prod&eu',
    });
    const openMenuItem = async (name: string) => {
      const row = (await screen.findByText('api-key-1')).closest('tr')!;
      await user.click(within(row).getByRole('button'));
      await user.click(await screen.findByRole('menuitem', { name }));
      return screen.findByRole('dialog');
    };
    const requests = () =>
      fetchMock.mock.calls.map(
        ([url, init]) => `${init?.method ?? 'GET'} ${url}`
      );
    const list = 'GET /api/v1/api-keys?remoteNode=prod%26eu';

    const edit = await openMenuItem('Edit');
    await user.click(
      within(edit).getByRole('button', { name: 'Save changes' })
    );
    await waitFor(() =>
      expect(requests()).toEqual([
        list,
        'PATCH /api/v1/api-keys/1?remoteNode=prod%26eu',
        list,
      ])
    );
    await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull());

    const confirm = await openMenuItem('Revoke');
    await user.click(within(confirm).getByRole('button', { name: 'Revoke' }));
    await waitFor(() =>
      expect(requests().slice(3)).toEqual([
        'DELETE /api/v1/api-keys/1?remoteNode=prod%26eu',
        list,
      ])
    );
  });

  it('does not mark a user key its owner does not limit', async () => {
    const access = {
      role: UserRole.viewer,
      workspaceAccess: noWorkspace,
      namespaceGrants: [{ namespace: 'intraday', role: UserRole.operator }],
    };
    renderPage({ apiKeys: [userKey(access, access)] });

    await screen.findByText('api-key-user');
    expect(screen.queryByText(OWNER_LIMIT)).not.toBeInTheDocument();
  });
});

// While namespaces are on, the editor does not show workspace grants, and an
// edit that keeps them sends no workspace access, so they still give a role.
describe('accessError', () => {
  const saved = {
    role: UserRole.viewer,
    workspaceAccess: {
      all: false,
      grants: [{ workspace: 'ops', role: UserRole.operator }],
    },
    namespaceGrants: [{ namespace: 'weather', role: UserRole.operator }],
  };

  it.each([
    ['keeps a workspace grant', saved, null],
    [
      'leaves no role',
      { ...saved, workspaceAccess: { all: false, grants: [] } },
      'need a role',
    ],
  ])('lets an edit drop the last namespace grant when it %s', (_c, s, want) => {
    const draft = accessDraftOf(s, true);
    draft.namespaceAccess = { role: null, grants: [] };
    expect(accessError(draft, true, 'need a role', s)).toBe(want);
  });
});

describe('buildMCPServerURL', () => {
  const origin = window.location.origin;

  it.each([
    ['/', `${origin}/mcp`],
    ['', `${origin}/mcp`],
    [undefined, `${origin}/mcp`],
    ['/dagu', `${origin}/dagu/mcp`],
    ['/dagu/', `${origin}/dagu/mcp`],
  ])('resolves base path %o to %s', (basePath, expected) => {
    expect(buildMCPServerURL(basePath)).toBe(expected);
  });
});

describe('APIKeyFormModal', () => {
  beforeEach(() => {
    localStorage.setItem('daguToken', 'test-token');
    Object.defineProperty(navigator, 'clipboard', {
      configurable: true,
      value: {
        writeText: vi.fn().mockResolvedValue(undefined),
      },
    });
  });

  afterEach(() => {
    vi.unstubAllGlobals();
    localStorage.clear();
    if (originalClipboard) {
      Object.defineProperty(navigator, 'clipboard', originalClipboard);
    } else {
      Reflect.deleteProperty(navigator, 'clipboard');
    }
  });

  /**
   * Drives the modal through a successful create so the tests can act on the
   * one screen where the plaintext key exists.
   */
  async function createKey({
    mcpSurface,
    remoteNode = 'local',
  }: {
    mcpSurface: boolean;
    remoteNode?: string;
  }) {
    vi.stubGlobal(
      'fetch',
      vi.fn().mockResolvedValue({
        ok: true,
        json: async () => ({ key: 'dagu_test_secret' }),
      })
    );

    render(
      <ConfigContext.Provider value={makeConfig()}>
        <AppBarContext.Provider
          value={{ ...appBarValue, selectedRemoteNode: remoteNode }}
        >
          <APIKeyFormModal
            open
            onClose={() => undefined}
            onSuccess={() => undefined}
          />
        </AppBarContext.Provider>
      </ConfigContext.Provider>
    );

    fireEvent.change(screen.getByLabelText('Name'), {
      target: { value: 'mcp-bot' },
    });
    if (!mcpSurface) {
      fireEvent.click(screen.getByRole('checkbox', { name: 'MCP' }));
    }
    // A remote node has its own users, so the owner is named there.
    const owner = screen.getByLabelText('Owner User ID');
    expect(owner).toHaveValue(remoteNode === 'local' ? 'user-mgr1' : '');
    fireEvent.change(owner, { target: { value: 'user-remote' } });
    fireEvent.click(screen.getByRole('button', { name: 'Create key' }));
    await screen.findByText('API Key Created');
  }

  it('copies a setup prompt carrying the MCP URL and the new key', async () => {
    await createKey({ mcpSurface: true });

    fireEvent.click(
      screen.getByRole('button', { name: 'Copy MCP setup prompt' })
    );

    await waitFor(() =>
      expect(navigator.clipboard.writeText).toHaveBeenCalledOnce()
    );
    const prompt = vi.mocked(navigator.clipboard.writeText).mock.calls[0]?.[0];
    expect(prompt).toContain(`${window.location.origin}/mcp`);
    expect(prompt).toContain('Authorization: Bearer dagu_test_secret');
  });

  it('encodes the remote node name when it creates a key', async () => {
    await createKey({ mcpSurface: true, remoteNode: 'prod&eu' });

    expect(fetch).toHaveBeenCalledExactlyOnceWith(
      '/api/v1/api-keys?remoteNode=prod%26eu',
      expect.objectContaining({ method: 'POST' })
    );
  });

  it.each([
    ['the key does not accept the MCP surface', { mcpSurface: false }],
    [
      'the key was created on a remote node',
      { mcpSurface: true, remoteNode: 'worker-1' },
    ],
  ])('omits the setup prompt when %s', async (_label, options) => {
    await createKey(options);

    expect(
      screen.queryByRole('button', { name: 'Copy MCP setup prompt' })
    ).not.toBeInTheDocument();
  });
});
