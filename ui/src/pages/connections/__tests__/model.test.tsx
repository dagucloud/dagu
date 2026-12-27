// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { render, screen, waitFor, within } from '@testing-library/react';
import userEvent from '@/test/userEvent';
import React from 'react';
import { MemoryRouter, Route, Routes } from 'react-router-dom';
import { SWRConfig } from 'swr';
import { beforeEach, describe, expect, it, vi } from 'vitest';
import {
  ConnectionGrant,
  ConnectionProviderName,
  ConnectionStatus,
  ModelAuth,
  ModelProtocolName,
  OAuthAppStatus,
  UserRole,
  type components,
} from '@/api/v1/schema';
import { AppBarContext } from '@/contexts/AppBarContext';
import {
  NamespaceContext,
  type NamespaceContextValue,
} from '@/contexts/NamespaceContext';
import { CLI_PROVIDERS } from '@/test/cliProviders';
import ConnectionsPage from '..';
import ConnectionPage from '../ConnectionPage';

type Connection = components['schemas']['Connection'];
type ModelCatalog = components['schemas']['ModelCatalog'];
type OAuthApp = components['schemas']['OAuthApp'];
type Handler = (init: { params?: unknown; body?: unknown }) => unknown;

const KEY = 'sk-test-0123456789';

const mocks = vi.hoisted(() => ({
  routes: {} as Record<string, Handler>,
  bodies: {} as Record<string, unknown[]>,
  // The fetch that each request asked the client to use in place of its
  // own, by route.
  fetches: {} as Record<string, unknown>,
  role: 'manager',
  fetchWithTimeout: vi.fn(),
}));

/** A handler's answer that the client reports as an API error. */
class ApiFailure {
  constructor(
    readonly status: number,
    readonly error: { code: string; message: string }
  ) {}
}

function call(method: string) {
  return async (
    path: string,
    init: { params?: unknown; body?: unknown; fetch?: unknown }
  ) => {
    const key = `${method} ${path}`;
    (mocks.bodies[key] ??= []).push(init?.body);
    if (init?.fetch) mocks.fetches[key] = init.fetch;
    const handler = mocks.routes[key];
    if (!handler) {
      return {
        error: { message: `no route ${key}` },
        response: { status: 404 },
      };
    }
    const data = await handler(init ?? {});
    if (data instanceof ApiFailure) {
      return { error: data.error, response: { status: data.status } };
    }
    return { data, response: { status: 200 } };
  };
}

vi.mock('@/hooks/api', async () => {
  const { default: useSWR } = await import('swr');
  const client = {
    GET: call('GET'),
    POST: call('POST'),
    PATCH: call('PATCH'),
    DELETE: call('DELETE'),
  };
  return {
    useClient: () => client,
    // As in swr-openapi, null params skip the request.
    useQuery: (path: string, params: unknown, options: object) =>
      useSWR(
        params === null ? null : [path, params],
        async () => {
          const result = await client.GET(path, params as never);
          if (result.error) throw result.error;
          return result.data;
        },
        options
      ),
  };
});
vi.mock('@/contexts/AuthContext', () => ({
  useAuth: () => ({ user: { role: mocks.role } }),
  useIsAdmin: () => mocks.role === UserRole.admin,
  useCanWriteForWorkspace: () => true,
}));
vi.mock('@/contexts/ConfigContext', () => ({
  useConfig: () => ({ authMode: 'builtin' }),
}));
vi.mock('@/lib/requestTimeout', async (importOriginal) => ({
  ...(await importOriginal<object>()),
  fetchWithTimeout: mocks.fetchWithTimeout,
}));

const PROVIDERS = {
  redirects: [],
  providers: [
    {
      name: ConnectionProviderName.model,
      available: true,
      userScopes: [],
      services: [],
      modelPresets: [
        {
          name: 'openai',
          local: false,
          protocols: [
            {
              protocol: ModelProtocolName.openai_responses,
              baseUrl: 'https://api.openai.com/v1',
              auth: ModelAuth.bearer,
              hasModelsUrl: true,
            },
            {
              protocol: ModelProtocolName.openai_chat,
              baseUrl: 'https://api.openai.com/v1',
              auth: ModelAuth.bearer,
              hasModelsUrl: false,
            },
          ],
        },
        {
          name: 'custom',
          local: false,
          protocols: Object.values(ModelProtocolName).map((protocol) => ({
            protocol,
            hasModelsUrl: false,
          })),
        },
        {
          name: 'ollama',
          local: true,
          protocols: [
            {
              protocol: ModelProtocolName.openai_chat,
              baseUrl: 'http://localhost:11434/v1',
              auth: ModelAuth.bearer,
              hasModelsUrl: true,
            },
          ],
        },
      ],
    },
  ],
};

function connection(overrides: Partial<Connection> = {}): Connection {
  return {
    name: 'openai-team',
    workspace: 'ops',
    provider: ConnectionProviderName.model,
    app: '',
    grant: ConnectionGrant.api_key,
    preset: 'openai',
    protocols: {
      [ModelProtocolName.openai_responses]: {
        origin: 'https://api.openai.com',
        auth: ModelAuth.bearer,
      },
      [ModelProtocolName.openai_chat]: {
        origin: 'https://api.openai.com',
        auth: ModelAuth.bearer,
      },
    },
    keySet: true,
    keyUpdatedAt: '2026-11-04T10:00:00Z',
    services: [],
    scopes: [],
    boundHosts: [],
    allowTokenExport: false,
    status: ConnectionStatus.connected,
    grantedScopes: [],
    refreshTokenConfigured: false,
    createdAt: '2026-11-04T10:00:00Z',
    updatedAt: '2026-11-04T10:00:00Z',
    ...overrides,
  };
}

function catalog(count: number, overrides: Partial<ModelCatalog> = {}) {
  return {
    models: Array.from({ length: count }, (_, i) => ({
      id: `model-${i}`,
      efforts: [],
    })),
    truncated: false,
    refreshedAt: '2026-11-04T10:00:05Z',
    ...overrides,
  };
}

function renderAt(path: string, namespaces?: NamespaceContextValue) {
  const routes = (
    <MemoryRouter initialEntries={[path]}>
      <Routes>
        <Route path="/connections" element={<ConnectionsPage />} />
        <Route path="/connections/:name" element={<ConnectionPage />} />
      </Routes>
    </MemoryRouter>
  );
  return render(
    <SWRConfig value={{ provider: () => new Map(), dedupingInterval: 0 }}>
      <AppBarContext.Provider
        value={
          {
            setTitle: vi.fn(),
            selectedRemoteNode: 'local',
            workspaces: [
              { id: 'w1', name: 'ops' },
              { id: 'w2', name: 'Ops' },
            ],
          } as never
        }
      >
        {namespaces ? (
          <NamespaceContext.Provider value={namespaces}>
            {routes}
          </NamespaceContext.Provider>
        ) : (
          routes
        )}
      </AppBarContext.Provider>
    </SWRConfig>
  );
}

beforeEach(() => {
  mocks.routes = {
    'GET /cli-providers': () => ({ providers: CLI_PROVIDERS }),
    'GET /connection-providers': () => PROVIDERS,
    'GET /connections': () => ({ connections: [] }),
  };
  mocks.bodies = {};
  mocks.fetches = {};
  mocks.role = UserRole.manager;
  mocks.fetchWithTimeout.mockReset();
});

/**
 * Expects the request of route to wait for the server's longest read of
 * the models: 300 seconds of ai.models_timeout_sec and 5 seconds more.
 */
function expectModelReadTimeout(route: string) {
  const fetch = mocks.fetches[route] as (request: Request) => unknown;
  const request = new Request('http://localhost/api');
  void fetch(request);
  expect(mocks.fetchWithTimeout.mock.lastCall).toEqual([
    request,
    undefined,
    expect.any(Number),
  ]);
  expect(mocks.fetchWithTimeout.mock.lastCall?.[2]).toBeGreaterThan(305_000);
}

/** Opens the model wizard, names the connection, and picks preset. */
async function startWizard(
  user: ReturnType<typeof userEvent.setup>,
  preset: string,
  namespaces?: NamespaceContextValue,
  path = '/connections?workspace=ops'
) {
  renderAt(path, namespaces);
  await user.click(
    await screen.findByRole('button', { name: 'New connection' })
  );
  const dialog = await screen.findByRole('dialog');
  await user.click(within(dialog).getByRole('button', { name: /Model API/ }));
  await user.type(await within(dialog).findByLabelText('Name'), 'llm');
  await user.click(within(dialog).getByRole('combobox', { name: 'Preset' }));
  await user.click(await screen.findByRole('option', { name: preset }));
  return dialog;
}

describe('model wizard', () => {
  // The preset fills the protocols, and a protocol left unchecked is not
  // sent. A refused create clears the key field, so a retry needs the key
  // again; the key shows nowhere else.
  it('creates a connection from a preset', async () => {
    const user = userEvent.setup();
    const created = connection({ name: 'llm' });
    mocks.routes['POST /connections'] = () =>
      new ApiFailure(400, { code: 'bad_request', message: 'refused' });
    mocks.routes['GET /connections/{name}'] = () => created;
    mocks.routes['GET /connections/{name}/models'] = () => catalog(0);

    const dialog = await startWizard(user, 'openai');
    expect(
      within(dialog).getByLabelText('Base URL of openai-responses')
    ).toHaveValue('https://api.openai.com/v1');
    await user.click(within(dialog).getByLabelText('openai-chat'));
    expect(within(dialog).queryByText('No key')).toBeNull();
    const key = within(dialog).getByLabelText('API key');
    expect(key).toHaveAttribute('type', 'password');
    const create = within(dialog).getByRole('button', { name: 'Create' });
    expect(create).toBeDisabled();
    await user.type(key, KEY);
    await user.click(create);

    expect(await within(dialog).findByRole('alert')).toHaveTextContent(
      'refused'
    );
    expect(key).toHaveValue('');
    expect(create).toBeDisabled();
    expect(document.body.textContent).not.toContain(KEY);

    mocks.routes['POST /connections'] = () => created;
    await user.type(key, KEY);
    await user.click(create);

    expect(
      await screen.findByRole('heading', { name: 'llm' })
    ).toBeInTheDocument();
    expect(mocks.bodies['POST /connections']?.[1]).toEqual({
      name: 'llm',
      provider: 'model',
      preset: 'openai',
      grant: 'api_key',
      key: KEY,
      protocols: {
        'openai-responses': {
          baseUrl: 'https://api.openai.com/v1',
          auth: 'bearer',
        },
      },
    });
    expect(screen.queryByRole('dialog')).toBeNull();
  });

  // A key entered for one preset is never sent with another.
  it('asks for the key again after a preset change', async () => {
    const user = userEvent.setup();

    const dialog = await startWizard(user, 'openai');
    await user.type(within(dialog).getByLabelText('API key'), KEY);
    const create = within(dialog).getByRole('button', { name: 'Create' });
    expect(create).toBeEnabled();
    await user.click(within(dialog).getByRole('combobox', { name: 'Preset' }));
    await user.click(await screen.findByRole('option', { name: 'ollama' }));

    expect(within(dialog).getByLabelText('API key')).toHaveValue('');
    expect(create).toBeDisabled();
  });

  // The models URL of custom reads through a protocol the connection
  // serves, so unchecking the chosen one asks for another.
  it('asks for a served protocol of a custom models URL', async () => {
    const user = userEvent.setup();

    const dialog = await startWizard(user, 'custom');
    await user.click(within(dialog).getByLabelText('openai-chat'));
    await user.type(
      within(dialog).getByLabelText('Base URL of openai-chat'),
      'https://llm.example.com/v1'
    );
    await user.type(
      within(dialog).getByLabelText('Models URL'),
      'https://llm.example.com/v1/models'
    );
    const protocol = within(dialog).getByRole('combobox', {
      name: 'Protocol of the models URL',
    });
    expect(protocol).toHaveAccessibleDescription(
      'Pick the protocol that reads the models URL.'
    );
    await user.click(protocol);
    await user.click(
      await screen.findByRole('option', { name: 'openai-chat' })
    );
    expect(protocol).not.toHaveAccessibleDescription();
    await user.type(within(dialog).getByLabelText('API key'), KEY);
    expect(
      within(dialog).getByRole('button', { name: 'Create' })
    ).toBeEnabled();

    await user.click(within(dialog).getByLabelText('openai-chat'));

    expect(protocol).toHaveTextContent('Protocol');
    expect(protocol).toHaveAccessibleDescription(
      'Pick the protocol that reads the models URL.'
    );
    expect(
      within(dialog).getByRole('button', { name: 'Create' })
    ).toBeDisabled();
  });

  // A local-model preset takes no key, and a key sent over http warns.
  it('offers no key for a local model', async () => {
    const user = userEvent.setup();
    mocks.routes['POST /connections'] = () =>
      connection({
        name: 'llm',
        preset: 'ollama',
        grant: ConnectionGrant.none,
      });

    const dialog = await startWizard(user, 'ollama');
    expect(
      within(dialog).getByText(/crosses the network unencrypted/)
    ).toBeVisible();
    await user.click(within(dialog).getByRole('radio', { name: /No key/ }));
    expect(within(dialog).queryByLabelText('API key')).toBeNull();
    expect(
      within(dialog).queryByText(/crosses the network unencrypted/)
    ).toBeNull();
    await user.click(within(dialog).getByRole('button', { name: 'Create' }));

    await waitFor(() =>
      expect(mocks.bodies['POST /connections']?.[0]).toEqual({
        name: 'llm',
        provider: 'model',
        preset: 'ollama',
        grant: 'none',
        protocols: {
          'openai-chat': {
            baseUrl: 'http://localhost:11434/v1',
            auth: 'bearer',
          },
        },
      })
    );
  });
});

describe('model connection page', () => {
  it('shows the key, what can use it, and the model list', async () => {
    mocks.routes['GET /connections/{name}'] = () => connection();
    mocks.routes['GET /connections/{name}/models'] = () =>
      catalog(14, {
        error: 'the provider answered 503',
        errorAt: '2026-11-05T10:00:00Z',
      });

    renderAt('/connections/openai-team?workspace=ops');

    expect(await screen.findByText(/^Key set Nov \d, 2026/)).toBeVisible();
    expect(await screen.findByText('chat.completion, paired')).toBeVisible();
    expect(await screen.findByText(/^14 models, read Nov/)).toBeVisible();
    expect(screen.getByText(/the provider answered 503/)).toBeVisible();
    for (const action of ['Rotate key', 'Reload', 'Test', 'Remove']) {
      expect(screen.getByRole('button', { name: action })).toBeVisible();
    }
    expect(screen.queryByText('Tools')).toBeNull();
  });

  // Reload answers with the catalog it saved, which the page shows.
  it('reloads the model list', async () => {
    const user = userEvent.setup();
    mocks.routes['GET /connections/{name}'] = () => connection();
    mocks.routes['GET /connections/{name}/models'] = () => catalog(2);
    mocks.routes['POST /connections/{name}/models/reload'] = () => catalog(3);

    renderAt('/connections/openai-team?workspace=ops');
    await screen.findByText(/^2 models, read/);
    await user.click(screen.getByRole('button', { name: 'Reload' }));

    expect(await screen.findByText(/^3 models, read/)).toBeVisible();
    expectModelReadTimeout('POST /connections/{name}/models/reload');
  });

  // A developer reads and tests the models, even of a rejected key, which
  // the test reports without calling the provider; a viewer does neither.
  it.each<[UserRole, string[]]>([
    [UserRole.developer, ['Reload', 'Test']],
    [UserRole.viewer, []],
  ])('offers a %s the actions of the role', async (role, actions) => {
    const user = userEvent.setup();
    mocks.role = role;
    mocks.routes['GET /connections/{name}'] = () =>
      connection({ status: ConnectionStatus.needs_reconnect });
    mocks.routes['GET /connections/{name}/models'] = () => catalog(1);
    mocks.routes['POST /connections/{name}/test'] = () => ({
      services: [{ service: '', ok: false, error: 'Rotate the key.' }],
    });

    renderAt('/connections/openai-team?workspace=ops');
    await screen.findByText('Key rejected');
    await waitFor(() =>
      expect(screen.queryAllByRole('button', { name: 'Test' })).toHaveLength(
        actions.length > 0 ? 1 : 0
      )
    );

    for (const action of ['Rotate key', 'Reload', 'Test', 'Remove']) {
      if (actions.includes(action)) {
        expect(screen.getByRole('button', { name: action })).toBeVisible();
      } else {
        expect(screen.queryByRole('button', { name: action })).toBeNull();
      }
    }
    if (actions.length === 0) {
      expect(screen.queryByText('Models')).toBeNull();
      expect(mocks.bodies['GET /connections/{name}/models']).toBeUndefined();
      return;
    }
    await user.click(screen.getByRole('button', { name: 'Test' }));
    expect(await screen.findByText('Rotate the key.')).toBeVisible();
    expectModelReadTimeout('POST /connections/{name}/test');
  });

  // Without the protocol that its preset reads the models with, the
  // connection has no models URL, so nothing can read its models.
  it('offers neither Reload nor Test without a models URL', async () => {
    mocks.routes['GET /connections/{name}'] = () =>
      connection({
        protocols: {
          [ModelProtocolName.openai_chat]: {
            origin: 'https://api.openai.com',
            auth: ModelAuth.bearer,
          },
        },
      });

    renderAt('/connections/openai-team?workspace=ops');

    expect(
      await screen.findByText('No models URL, so Dagu reads no model list.')
    ).toBeVisible();
    expect(screen.getByRole('button', { name: 'Rotate key' })).toBeVisible();
    expect(screen.queryByRole('button', { name: 'Reload' })).toBeNull();
    expect(screen.queryByRole('button', { name: 'Test' })).toBeNull();
    expect(mocks.bodies['GET /connections/{name}/models']).toBeUndefined();
  });

  // A rejected key shows as such. Rotate key takes no blank key, which the
  // server would ignore; a refused rotation clears the field and keeps the
  // dialog open, and a good one sends the key once.
  it('rotates a rejected key', async () => {
    const user = userEvent.setup();
    let record = connection({ status: ConnectionStatus.needs_reconnect });
    mocks.routes['GET /connections/{name}'] = () => record;
    mocks.routes['GET /connections/{name}/models'] = () => catalog(1);
    mocks.routes['PATCH /connections/{name}'] = () =>
      new ApiFailure(400, { code: 'bad_request', message: 'refused' });

    renderAt('/connections/openai-team?workspace=ops');
    expect(await screen.findByText('Key rejected')).toBeVisible();
    await user.click(screen.getByRole('button', { name: 'Rotate key' }));
    const dialog = await screen.findByRole('dialog');
    const key = within(dialog).getByLabelText('API key');
    const rotate = within(dialog).getByRole('button', { name: 'Rotate key' });
    expect(key).toHaveAttribute('type', 'password');
    await user.type(key, '   {Enter}');
    expect(rotate).toBeDisabled();
    expect(mocks.bodies['PATCH /connections/{name}']).toBeUndefined();

    await user.clear(key);
    await user.type(key, KEY);
    await user.click(rotate);
    expect(await within(dialog).findByRole('alert')).toHaveTextContent(
      'refused'
    );
    expect(key).toHaveValue('');
    expect(rotate).toBeDisabled();

    mocks.routes['PATCH /connections/{name}'] = () => {
      record = connection();
      return record;
    };
    await user.type(key, KEY);
    await user.click(rotate);

    expect(await screen.findByText('Connected')).toBeVisible();
    expect(mocks.bodies['PATCH /connections/{name}']).toEqual([
      { key: KEY },
      { key: KEY },
    ]);
    expect(screen.queryByRole('dialog')).toBeNull();
  });

  // The catalog read after a rotation sends the key to the models URL.
  it('warns of an http models URL on rotation', async () => {
    const user = userEvent.setup();
    mocks.routes['GET /connections/{name}'] = () =>
      connection({
        preset: 'custom',
        modelsUrl: {
          origin: 'http://llm.internal:8000',
          protocol: ModelProtocolName.openai_chat,
        },
      });
    mocks.routes['GET /connections/{name}/models'] = () => catalog(1);

    renderAt('/connections/openai-team?workspace=ops');
    await user.click(await screen.findByRole('button', { name: 'Rotate key' }));

    expect(
      within(await screen.findByRole('dialog')).getByText(
        /crosses the network unencrypted/
      )
    ).toBeVisible();
  });

  it('says what Remove deletes', async () => {
    const user = userEvent.setup();
    mocks.routes['GET /connections/{name}'] = () => connection();
    mocks.routes['GET /connections/{name}/models'] = () => catalog(1);

    renderAt('/connections/openai-team?workspace=ops');
    await user.click(await screen.findByRole('button', { name: 'Remove' }));

    const dialog = await screen.findByRole('dialog');
    expect(
      within(dialog).getByText(/Its key and model list are deleted/)
    ).toBeVisible();
    expect(within(dialog).queryByText(/revokes/)).toBeNull();
  });
});

describe('connections list', () => {
  it('shows a model connection without an account', async () => {
    mocks.routes['GET /connections'] = () => ({
      connections: [
        connection({
          protocols: {
            [ModelProtocolName.anthropic_messages]: {
              origin: 'https://api.anthropic.com',
              auth: ModelAuth.x_api_key,
            },
          },
          preset: 'anthropic',
          status: ConnectionStatus.needs_reconnect,
        }),
      ],
    });

    renderAt('/connections?workspace=ops');

    const row = (
      await screen.findByRole('link', { name: 'openai-team' })
    ).closest('tr')!;
    expect(row).toHaveTextContent('Model API · anthropic');
    await waitFor(() =>
      expect(row).toHaveTextContent(
        /Key set Nov \d, 2026 \d\d:\d\d · Works with chat.completion, tooled/
      )
    );
    expect(within(row).getByText('Key rejected')).toBeVisible();
  });
});

function sharedKey(overrides: Partial<OAuthApp> = {}): OAuthApp {
  return {
    id: 'app-1',
    name: 'llm',
    provider: ConnectionProviderName.model,
    agent: false,
    pkce: true,
    preset: 'openai',
    protocols: {
      [ModelProtocolName.openai_responses]: {
        origin: 'https://api.openai.com',
        auth: ModelAuth.bearer,
      },
    },
    keySet: true,
    keyUpdatedAt: '2026-11-04T10:00:00Z',
    status: OAuthAppStatus.ok,
    clientSecretConfigured: false,
    createdAt: '2026-11-04T10:00:00Z',
    updatedAt: '2026-11-04T10:00:00Z',
    ...overrides,
  };
}

const NAMESPACES_ON = {
  enabled: true,
  namespaces: [
    { name: 'default', displayName: 'Main', role: UserRole.admin },
    { name: 'research', displayName: 'Research', role: UserRole.admin },
  ],
  loaded: true,
  error: null,
  namespace: 'default',
  selectNamespace: vi.fn(),
  refresh: vi.fn(),
} as unknown as NamespaceContextValue;

/** The recipients that a shared key's dialog lists under Shared with. */
function recipients(dialog: HTMLElement): (string | null)[] {
  const list = within(dialog).getByText('Shared with').nextElementSibling;
  return [...(list?.querySelectorAll('li') ?? [])].map(
    (item) => item.textContent
  );
}

describe('shared keys', () => {
  // A share refused for a namespace that has a connection of the name keeps
  // the created key, so the next pick shares it without creating it again.
  // The key field is cleared after the request and shows nowhere.
  it('creates a shared key and shares it', async () => {
    const user = userEvent.setup();
    mocks.role = UserRole.admin;
    mocks.routes['GET /oauth-apps'] = () => ({ apps: [] });
    mocks.routes['POST /oauth-apps'] = () => {
      mocks.routes['GET /oauth-apps'] = () => ({ apps: [sharedKey()] });
      return sharedKey();
    };
    mocks.routes['POST /oauth-apps/{appId}/shares'] = () =>
      new ApiFailure(409, {
        code: 'already_exists',
        message: 'Connection "llm" already exists in ops.',
      });

    const dialog = await startWizard(user, 'openai');
    await user.click(within(dialog).getByRole('radio', { name: /Shared key/ }));
    // The page's workspace is picked until the admin picks otherwise.
    expect(within(dialog).getByLabelText('ops')).toBeChecked();
    expect(within(dialog).getByLabelText('Global')).not.toBeChecked();
    const key = within(dialog).getByLabelText('API key');
    expect(key).toHaveAttribute('type', 'password');
    const create = within(dialog).getByRole('button', {
      name: 'Create and share',
    });
    expect(create).toBeDisabled();
    await user.type(key, KEY);
    await user.click(create);

    expect(await within(dialog).findByRole('alert')).toHaveTextContent(
      'Connection "llm" already exists in ops.'
    );
    expect(within(dialog).queryByLabelText('API key')).toBeNull();
    expect(document.body.textContent).not.toContain(KEY);

    mocks.routes['POST /oauth-apps/{appId}/shares'] = () => ({
      namespaces: ['global'],
    });
    await user.click(within(dialog).getByLabelText('ops'));
    await user.click(within(dialog).getByLabelText('Global'));
    await user.click(within(dialog).getByRole('button', { name: 'Share' }));

    await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull());
    expect(mocks.bodies['POST /oauth-apps']).toEqual([
      {
        name: 'llm',
        provider: 'model',
        preset: 'openai',
        key: KEY,
        protocols: {
          'openai-responses': {
            baseUrl: 'https://api.openai.com/v1',
            auth: 'bearer',
          },
          'openai-chat': {
            baseUrl: 'https://api.openai.com/v1',
            auth: 'bearer',
          },
        },
      },
    ]);
    expect(mocks.bodies['POST /oauth-apps/{appId}/shares']).toEqual([
      { namespaces: ['ops'] },
      { namespaces: ['global'] },
    ]);
    // The workspace got no connection, so the page lists the new key.
    expect(await screen.findByRole('button', { name: 'llm' })).toBeVisible();
  });

  // While namespaces are on, all namespaces includes those created later, and
  // a share that reaches this namespace opens its connection.
  it('shares a key with all namespaces', async () => {
    const user = userEvent.setup();
    mocks.role = UserRole.admin;
    mocks.routes['GET /oauth-apps'] = () => ({ apps: [] });
    mocks.routes['POST /oauth-apps'] = () => sharedKey();
    mocks.routes['POST /oauth-apps/{appId}/shares'] = () => ({
      namespaces: ['default', 'research'],
    });
    mocks.routes['GET /connections/{name}'] = () =>
      connection({ name: 'llm', app: 'app-1', sharedKey: 'llm' });
    mocks.routes['GET /connections/{name}/models'] = () => catalog(1);

    const dialog = await startWizard(user, 'openai', NAMESPACES_ON);
    await user.click(within(dialog).getByRole('radio', { name: /Shared key/ }));
    await user.click(
      within(dialog).getByLabelText(
        'All namespaces, and each namespace created later'
      )
    );
    expect(within(dialog).getByLabelText('Research (research)')).toBeChecked();
    await user.type(within(dialog).getByLabelText('API key'), KEY);
    await user.click(
      within(dialog).getByRole('button', { name: 'Create and share' })
    );

    expect(
      await screen.findByRole('heading', { name: 'llm' })
    ).toBeInTheDocument();
    expect(mocks.bodies['POST /oauth-apps/{appId}/shares']).toEqual([
      { all: true },
    ]);
  });

  // The target cannot change while the create is pending, and the key
  // leaves its field as soon as the create settles, before Share starts.
  it('locks the target while the key is created', async () => {
    const user = userEvent.setup();
    mocks.role = UserRole.admin;
    mocks.routes['GET /oauth-apps'] = () => ({ apps: [] });
    let created!: () => void;
    mocks.routes['POST /oauth-apps'] = () =>
      new Promise((resolve) => {
        created = () => resolve(sharedKey());
      });
    let keyAtShare: string | undefined;
    mocks.routes['POST /oauth-apps/{appId}/shares'] = () => {
      keyAtShare = (document.getElementById('model-key') as HTMLInputElement)
        .value;
      return { namespaces: ['global'] };
    };

    const dialog = await startWizard(user, 'openai');
    await user.click(within(dialog).getByRole('radio', { name: /Shared key/ }));
    await user.type(within(dialog).getByLabelText('API key'), KEY);
    await user.click(
      within(dialog).getByRole('button', { name: 'Create and share' })
    );

    await waitFor(() => expect(created).toBeDefined());
    expect(within(dialog).getByLabelText('ops')).toBeDisabled();
    expect(within(dialog).getByLabelText('Global')).toBeDisabled();
    created();

    await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull());
    expect(keyAtShare).toBe('');
    expect(mocks.bodies['POST /oauth-apps/{appId}/shares']).toEqual([
      { namespaces: ['ops'] },
    ]);
  });

  // The API takes no workspace with uppercase letters, so the picker
  // neither offers one nor picks it for its own page.
  it('never shares with a workspace the API refuses', async () => {
    const user = userEvent.setup();
    mocks.role = UserRole.admin;
    mocks.routes['GET /oauth-apps'] = () => ({ apps: [] });

    const dialog = await startWizard(
      user,
      'openai',
      undefined,
      '/connections?workspace=Ops'
    );
    await user.click(within(dialog).getByRole('radio', { name: /Shared key/ }));
    await user.type(within(dialog).getByLabelText('API key'), KEY);

    const upper = within(dialog).getByLabelText('Ops');
    expect(upper).toBeDisabled();
    expect(upper).not.toBeChecked();
    expect(
      within(dialog).getByRole('button', { name: 'Create and share' })
    ).toBeDisabled();
  });

  // A namespace name has no lowercase rule, so a namespace such as Ops is the
  // default target of its own page.
  it('shares with a namespace of uppercase letters', async () => {
    const user = userEvent.setup();
    mocks.role = UserRole.admin;
    mocks.routes['GET /oauth-apps'] = () => ({ apps: [] });
    const namespaces = {
      ...NAMESPACES_ON,
      namespaces: [{ name: 'Ops', displayName: 'Ops', role: UserRole.admin }],
      namespace: 'Ops',
    } as NamespaceContextValue;

    const dialog = await startWizard(user, 'openai', namespaces);
    await user.click(within(dialog).getByRole('radio', { name: /Shared key/ }));

    const ops = within(dialog).getByLabelText('Ops');
    expect(ops).toBeChecked();
    expect(ops).toBeEnabled();
    expect(within(dialog).queryByText(/uppercase letters/)).toBeNull();
  });

  // The answer of a Share names its recipients at once, so while the
  // refresh is pending, Share neither offers them again nor all namespaces,
  // which they would refuse.
  it('shares an unused key with one namespace, then offers all no more', async () => {
    const user = userEvent.setup();
    mocks.role = UserRole.admin;
    mocks.routes['GET /oauth-apps'] = () => ({ apps: [sharedKey()] });
    mocks.routes['GET /oauth-apps/{appId}/shares'] = () => ({
      all: false,
      namespaces: [],
    });
    mocks.routes['POST /oauth-apps/{appId}/shares'] = () => {
      mocks.routes['GET /oauth-apps/{appId}/shares'] = () =>
        new Promise(() => undefined);
      return { namespaces: ['research'] };
    };

    renderAt('/connections', NAMESPACES_ON);
    await user.click(await screen.findByRole('button', { name: 'llm' }));
    const dialog = await screen.findByRole('dialog');
    expect(await within(dialog).findByText('Not shared yet.')).toBeVisible();
    await user.click(within(dialog).getByRole('button', { name: 'Share' }));
    await user.click(within(dialog).getByLabelText('Research (research)'));
    await user.click(within(dialog).getByRole('button', { name: 'Share' }));

    await waitFor(() =>
      expect(recipients(dialog)).toEqual(['Research (research)'])
    );
    await user.click(within(dialog).getByRole('button', { name: 'Share' }));
    expect(within(dialog).getByLabelText('Research (research)')).toBeDisabled();
    expect(
      within(dialog).getByLabelText(
        'All namespaces, and each namespace created later'
      )
    ).toBeDisabled();
    expect(mocks.bodies['POST /oauth-apps/{appId}/shares']).toEqual([
      { namespaces: ['research'] },
    ]);
  });

  it('offers no shared key to a manager', async () => {
    const user = userEvent.setup();
    mocks.routes['GET /oauth-apps'] = () => ({ apps: [sharedKey()] });

    const dialog = await startWizard(user, 'openai');

    expect(
      within(dialog).getByRole('radio', { name: /Own key/ })
    ).toBeVisible();
    expect(
      within(dialog).queryByRole('radio', { name: /Shared key/ })
    ).toBeNull();
    expect(screen.queryByText('Shared keys')).toBeNull();
    expect(mocks.bodies['GET /oauth-apps']).toBeUndefined();
  });

  // The row and the dialog show the key's origins and when it was set,
  // never the key. Rotate key sends the new key to the app; Delete shows
  // why the server refused it.
  it('manages a shared key', async () => {
    const user = userEvent.setup();
    mocks.role = UserRole.admin;
    mocks.routes['GET /oauth-apps'] = () => ({
      apps: [
        sharedKey({ status: OAuthAppStatus.invalid }),
        sharedKey({ id: 'g', name: 'google', provider: 'google' as never }),
      ],
    });
    mocks.routes['GET /oauth-apps/{appId}/shares'] = () => ({
      all: false,
      namespaces: ['global', 'ops'],
    });
    mocks.routes['PATCH /oauth-apps/{appId}'] = () => sharedKey();
    mocks.routes['DELETE /oauth-apps/{appId}'] = () =>
      new ApiFailure(409, {
        code: 'conflict',
        message: 'Shared key "llm" is used by connections ops/llm.',
      });

    renderAt('/connections?workspace=ops');
    const name = await screen.findByRole('button', { name: 'llm' });
    const row = name.closest('tr')!;
    expect(row).toHaveTextContent('openai · https://api.openai.com');
    expect(row).toHaveTextContent(/Key set Nov \d, 2026/);
    expect(within(row).getByText('Key rejected')).toBeVisible();
    expect(screen.queryByRole('button', { name: 'google' })).toBeNull();

    await user.click(name);
    const dialog = await screen.findByRole('dialog');
    await waitFor(() => expect(recipients(dialog)).toEqual(['Global', 'ops']));

    await user.click(
      within(dialog).getByRole('button', { name: 'Rotate key' })
    );
    const rotate = await screen.findByRole('dialog', {
      name: 'Rotate the key of llm',
    });
    await user.type(within(rotate).getByLabelText('API key'), KEY);
    await user.click(
      within(rotate).getByRole('button', { name: 'Rotate key' })
    );
    await waitFor(() =>
      expect(mocks.bodies['PATCH /oauth-apps/{appId}']).toEqual([{ key: KEY }])
    );

    await user.click(
      await within(await screen.findByRole('dialog')).findByRole('button', {
        name: 'Delete',
      })
    );
    const confirm = await screen.findByRole('dialog', {
      name: 'Delete shared key',
    });
    await user.click(within(confirm).getByRole('button', { name: 'Delete' }));

    expect(await screen.findByRole('alert')).toHaveTextContent(
      'Shared key "llm" is used by connections ops/llm.'
    );
    expect(document.body.textContent).not.toContain(KEY);
  });

  // A key shared with all namespaces shares again with a namespace whose
  // connection was removed, which the shares no longer list.
  it('shares a key with all namespaces again with one namespace', async () => {
    const user = userEvent.setup();
    mocks.role = UserRole.admin;
    mocks.routes['GET /oauth-apps'] = () => ({ apps: [sharedKey()] });
    mocks.routes['GET /oauth-apps/{appId}/shares'] = () => ({
      all: true,
      namespaces: ['default'],
    });
    mocks.routes['POST /oauth-apps/{appId}/shares'] = () => ({
      namespaces: ['research'],
    });

    renderAt('/connections', NAMESPACES_ON);
    await user.click(await screen.findByRole('button', { name: 'llm' }));
    const dialog = await screen.findByRole('dialog');
    // The recipients are the namespaces that hold a connection; the flag
    // only adds the namespaces created later.
    expect(await within(dialog).findByText('Main (default)')).toBeVisible();
    expect(
      within(dialog).getByText('Each namespace created later')
    ).toBeVisible();
    await user.click(within(dialog).getByRole('button', { name: 'Share' }));
    expect(within(dialog).getByLabelText('Main (default)')).toBeDisabled();
    // A namespace on the key already would refuse all namespaces.
    expect(
      within(dialog).getByLabelText(
        'All namespaces, and each namespace created later'
      )
    ).toBeDisabled();
    expect(
      within(dialog).getByText(/already has a connection on this key/)
    ).toBeVisible();
    await user.click(within(dialog).getByLabelText('Research (research)'));
    await user.click(within(dialog).getByRole('button', { name: 'Share' }));

    await waitFor(() =>
      expect(mocks.bodies['POST /oauth-apps/{appId}/shares']).toEqual([
        { namespaces: ['research'] },
      ])
    );
  });

  // An admin rotates a shared key, not the connections on it; a manager
  // still removes the connection from its namespace.
  it('shows a connection on a shared key', async () => {
    const user = userEvent.setup();
    const onKey = connection({ app: 'app-1', sharedKey: 'team-openai' });
    mocks.routes['GET /connections'] = () => ({ connections: [onKey] });
    mocks.routes['GET /connections/{name}'] = () => onKey;
    mocks.routes['GET /connections/{name}/models'] = () => catalog(1);

    renderAt('/connections?workspace=ops');
    const row = (
      await screen.findByRole('link', { name: 'openai-team' })
    ).closest('tr')!;
    expect(row).toHaveTextContent(/^openai-team.*Shared key team-openai · /);
    expect(row).not.toHaveTextContent('Key set');

    await user.click(within(row).getByRole('link', { name: 'openai-team' }));
    expect(await screen.findByText('Shared key team-openai')).toBeVisible();
    expect(screen.queryByRole('button', { name: 'Rotate key' })).toBeNull();
    await user.click(screen.getByRole('button', { name: 'Remove' }));
    expect(
      within(await screen.findByRole('dialog')).getByText(
        /The shared key team-openai and its other connections stay/
      )
    ).toBeVisible();
  });
});
