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
  ProjectState,
  UserRole,
  type components,
} from '@/api/v1/schema';
import { AppBarContext } from '@/contexts/AppBarContext';
import { ConfigContext, type Config } from '@/contexts/ConfigContext';
import {
  ProjectContext,
  type ProjectContextValue,
} from '@/contexts/ProjectContext';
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

function makeConfig(licenseOverrides: Partial<Config['license']> = {}): Config {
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
      ...licenseOverrides,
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

const NO_PROJECTS: ProjectContextValue = {
  enabled: false,
  projects: [],
  loaded: false,
  error: null,
  project: '',
  selectProject: () => undefined,
  refresh: () => undefined,
};

function renderPage({
  license,
  apiKeys,
  projects = NO_PROJECTS,
}: {
  license?: Partial<Config['license']>;
  apiKeys: APIKey[];
  projects?: ProjectContextValue;
}) {
  const fetchMock = vi.fn().mockResolvedValue({
    ok: true,
    json: async () => ({ apiKeys }),
  });
  vi.stubGlobal('fetch', fetchMock);

  render(
    <ConfigContext.Provider value={makeConfig(license)}>
      <AppBarContext.Provider value={appBarValue}>
        <ProjectContext.Provider value={projects}>
          <MemoryRouter>
            <APIKeysPage />
          </MemoryRouter>
        </ProjectContext.Provider>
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
    const project = (name: string, displayName: string, role: UserRole) => ({
      name,
      displayName,
      createdAt: '2026-01-01T00:00:00Z',
      state: ProjectState.active,
      role,
    });
    const { fetchMock } = renderPage({
      apiKeys: [
        {
          ...makeAPIKey('1'),
          workspaceAccess: { all: false, grants: [] },
          projectGrants: [{ project: 'weather', role: UserRole.operator }],
        },
      ],
      projects: {
        ...NO_PROJECTS,
        enabled: true,
        loaded: true,
        project: 'weather',
        projects: [
          project('weather', 'Weather', UserRole.manager),
          project('infra', 'Infrastructure', UserRole.developer),
        ],
      },
    });
    expect(await screen.findByText('Project roles only')).toBeVisible();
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
    await user.click(await screen.findByRole('option', { name: 'ci-bot' }));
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

  // While projects are on, a manager of a project who is not an admin
  // manages the keys limited to the projects they manage.
  it('lets a project manager create a key for the projects they manage', async () => {
    const { dialog, fetchMock } = await openCreateAsManager();

    expect(within(dialog).getByLabelText('Server-wide role')).toBeDisabled();
    expect(
      within(dialog).queryByText('Infrastructure')
    ).not.toBeInTheDocument();
    expect(await createKey(dialog, fetchMock)).toMatchObject({
      role: UserRole.viewer,
      workspaceAccess: { all: false, grants: [] },
      projectGrants: [{ project: 'weather', role: UserRole.viewer }],
    });
  });

  // The server lets a manager own only the user-owned keys they create, so
  // the dialog fills in the manager rather than ask for a user ID.
  it('makes a project manager the owner of a user-owned key', async () => {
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
          <ProjectContext.Provider value={NO_PROJECTS}>
            <MemoryRouter>
              <APIKeysPage />
            </MemoryRouter>
          </ProjectContext.Provider>
        </AppBarContext.Provider>
      </ConfigContext.Provider>
    );
    const { rerender } = render(page('local'));
    expect((await screen.findAllByText('api-key-1')).length).toBeGreaterThan(0);

    rerender(page('worker-1'));

    expect(screen.queryAllByText('api-key-1')).toHaveLength(0);
  });

  it('warns and disables creation when a community install reaches 2 API keys', async () => {
    renderPage({
      apiKeys: [makeAPIKey('1'), makeAPIKey('2')],
    });

    expect(
      await screen.findByText(/Community installs can manage up to 2 API keys/i)
    ).toBeVisible();
    expect(
      screen.getByRole('button', { name: /create api key/i })
    ).toBeDisabled();
  });

  it('does not warn licensed installs with more than 2 API keys', async () => {
    renderPage({
      license: {
        valid: true,
        plan: 'pro',
        expiry: '2026-05-22T00:00:00Z',
        features: ['audit', 'rbac'],
        community: false,
        source: 'file',
      },
      apiKeys: [makeAPIKey('1'), makeAPIKey('2'), makeAPIKey('3')],
    });

    await waitFor(() => {
      expect(screen.getAllByText('api-key-3')[0]).toBeVisible();
    });

    expect(
      screen.queryByText(/Community installs can manage up to 2 API keys/i)
    ).not.toBeInTheDocument();
    expect(
      screen.getByRole('button', { name: /create api key/i })
    ).toBeEnabled();
  });

  it('names the free plan when it reaches 2 API keys', async () => {
    renderPage({
      license: {
        valid: true,
        plan: 'free',
        features: [],
        community: false,
        source: 'file',
      },
      apiKeys: [makeAPIKey('1'), makeAPIKey('2')],
    });

    expect(
      await screen.findByText('The Free plan supports up to 2 API keys.')
    ).toBeVisible();
    expect(screen.getByText(/Revoke a key to create another/)).toBeVisible();
    expect(
      screen.getByRole('button', { name: /create api key/i })
    ).toBeDisabled();
  });

  it('warns when an inactive loaded license reaches 2 API keys', async () => {
    renderPage({
      license: {
        valid: false,
        gracePeriod: false,
        community: false,
        plan: 'pro',
        source: 'file',
      },
      apiKeys: [makeAPIKey('1'), makeAPIKey('2')],
    });

    expect(
      await screen.findByText(/Community installs can manage up to 2 API keys/i)
    ).toBeVisible();
  });

  // When a user's key's effective access differs from its own, the row
  // shows the whole effective access: the server-wide role and every
  // workspace and project the key reaches, each with the key's own role
  // beside it where the owner lowers it. Equal access is not marked.
  const OWNER_LIMIT = "Limited by the owner's access";
  const userKey = (
    access: Pick<APIKey, 'role' | 'workspaceAccess' | 'projectGrants'>,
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
  const projectsEnabled: ProjectContextValue = {
    ...NO_PROJECTS,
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
      name: 'project grant',
      key: userKey(
        {
          role: UserRole.viewer,
          workspaceAccess: noWorkspace,
          projectGrants: [{ project: 'intraday', role: UserRole.developer }],
        },
        {
          role: UserRole.viewer,
          workspaceAccess: noWorkspace,
          projectGrants: [{ project: 'intraday', role: UserRole.viewer }],
        }
      ),
      shown: ['Project intraday: developer → viewer'],
    },
    {
      name: 'project grant the owner lacks',
      key: userKey(
        {
          role: UserRole.viewer,
          workspaceAccess: noWorkspace,
          projectGrants: [{ project: 'intraday', role: UserRole.operator }],
        },
        { role: UserRole.viewer, workspaceAccess: noWorkspace }
      ),
      projects: projectsEnabled,
      shown: ['No project roles'],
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
      // The server-wide role becomes a grant on one project with the same
      // role, which the row still names.
      name: 'server-wide role kept in one project',
      key: userKey(
        { role: UserRole.viewer, workspaceAccess: allWorkspaces },
        {
          role: UserRole.viewer,
          workspaceAccess: noWorkspace,
          projectGrants: [{ project: 'intraday', role: UserRole.viewer }],
        }
      ),
      projects: projectsEnabled,
      shown: ['Project intraday: viewer'],
    },
    {
      // A workspace and a project of the same name, as migration can
      // leave them, are told apart by type.
      name: 'workspace and project of the same name',
      key: userKey(
        { role: UserRole.developer, workspaceAccess: allWorkspaces },
        {
          role: UserRole.viewer,
          workspaceAccess: {
            all: false,
            grants: [{ workspace: 'ops', role: UserRole.developer }],
          },
          projectGrants: [{ project: 'ops', role: UserRole.viewer }],
        }
      ),
      projects: projectsEnabled,
      shown: ['Workspace ops: developer', 'Project ops: developer → viewer'],
    },
    {
      // While projects are off, a key for every workspace whose owner
      // has no named workspace reaches none.
      name: 'key left with no workspace',
      key: userKey(
        { role: UserRole.viewer, workspaceAccess: allWorkspaces },
        { role: UserRole.viewer, workspaceAccess: noWorkspace }
      ),
      shown: ['No workspace roles'],
    },
  ])('shows an owner limit of a $name', async ({ key, projects, shown }) => {
    renderPage({ apiKeys: [key], projects });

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

  it('does not mark a user key its owner does not limit', async () => {
    const access = {
      role: UserRole.viewer,
      workspaceAccess: noWorkspace,
      projectGrants: [{ project: 'intraday', role: UserRole.operator }],
    };
    renderPage({ apiKeys: [userKey(access, access)] });

    await screen.findByText('api-key-user');
    expect(screen.queryByText(OWNER_LIMIT)).not.toBeInTheDocument();
  });
});

// While projects are on, the editor does not show workspace grants, and an
// edit that keeps them sends no workspace access, so they still give a role.
describe('accessError', () => {
  const saved = {
    role: UserRole.viewer,
    workspaceAccess: {
      all: false,
      grants: [{ workspace: 'ops', role: UserRole.operator }],
    },
    projectGrants: [{ project: 'weather', role: UserRole.operator }],
  };

  it.each([
    ['keeps a workspace grant', saved, null],
    [
      'leaves no role',
      { ...saved, workspaceAccess: { all: false, grants: [] } },
      'need a role',
    ],
  ])('lets an edit drop the last project grant when it %s', (_c, s, want) => {
    const draft = accessDraftOf(s, true);
    draft.projectAccess = { role: null, grants: [] };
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
