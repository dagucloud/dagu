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
  UserRole,
  type components,
} from '@/api/v1/schema';
import { AppBarContext } from '@/contexts/AppBarContext';
import ConnectionsPage from '..';
import ConnectionPage from '../ConnectionPage';

type Connection = components['schemas']['Connection'];
type ModelCatalog = components['schemas']['ModelCatalog'];
type Handler = (init: { params?: unknown; body?: unknown }) => unknown;

const KEY = 'sk-test-0123456789';

const mocks = vi.hoisted(() => ({
  routes: {} as Record<string, Handler>,
  bodies: {} as Record<string, unknown[]>,
  role: 'manager',
}));

/** A handler's answer that the client reports as an API error. */
class ApiFailure {
  constructor(
    readonly status: number,
    readonly error: { code: string; message: string }
  ) {}
}

function call(method: string) {
  return async (path: string, init: { params?: unknown; body?: unknown }) => {
    const key = `${method} ${path}`;
    (mocks.bodies[key] ??= []).push(init?.body);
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
}));
vi.mock('@/contexts/ConfigContext', () => ({
  useConfig: () => ({ authMode: 'builtin' }),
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

function renderAt(path: string) {
  return render(
    <SWRConfig value={{ provider: () => new Map(), dedupingInterval: 0 }}>
      <AppBarContext.Provider
        value={
          {
            setTitle: vi.fn(),
            selectedRemoteNode: 'local',
            workspaces: [{ id: 'w1', name: 'ops' }],
          } as never
        }
      >
        <MemoryRouter initialEntries={[path]}>
          <Routes>
            <Route path="/connections" element={<ConnectionsPage />} />
            <Route path="/connections/:name" element={<ConnectionPage />} />
          </Routes>
        </MemoryRouter>
      </AppBarContext.Provider>
    </SWRConfig>
  );
}

beforeEach(() => {
  mocks.routes = {
    'GET /connection-providers': () => PROVIDERS,
    'GET /connections': () => ({ connections: [] }),
  };
  mocks.bodies = {};
  mocks.role = UserRole.manager;
});

/** Opens the model wizard, names the connection, and picks preset. */
async function startWizard(
  user: ReturnType<typeof userEvent.setup>,
  preset: string
) {
  renderAt('/connections?workspace=ops');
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
    expect(
      screen.getByText('chat.completion, codex, opencode, pi')
    ).toBeVisible();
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

  // A rejected key shows as such, and Rotate key sends the new key once
  // and clears its field.
  it('rotates a rejected key', async () => {
    const user = userEvent.setup();
    let record = connection({ status: ConnectionStatus.needs_reconnect });
    mocks.routes['GET /connections/{name}'] = () => record;
    mocks.routes['GET /connections/{name}/models'] = () => catalog(1);
    mocks.routes['PATCH /connections/{name}'] = () => {
      record = connection();
      return record;
    };

    renderAt('/connections/openai-team?workspace=ops');
    expect(await screen.findByText('Key rejected')).toBeVisible();
    await user.click(screen.getByRole('button', { name: 'Rotate key' }));
    const dialog = await screen.findByRole('dialog');
    const key = within(dialog).getByLabelText('API key');
    expect(key).toHaveAttribute('type', 'password');
    await user.type(key, KEY);
    await user.click(
      within(dialog).getByRole('button', { name: 'Rotate key' })
    );

    expect(await screen.findByText('Connected')).toBeVisible();
    expect(mocks.bodies['PATCH /connections/{name}']).toEqual([{ key: KEY }]);
    expect(screen.queryByRole('dialog')).toBeNull();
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
    expect(row).toHaveTextContent(
      /Key set Nov \d, 2026 \d\d:\d\d · Works with chat.completion, claude, opencode, pi/
    );
    expect(within(row).getByText('Key rejected')).toBeVisible();
  });
});
