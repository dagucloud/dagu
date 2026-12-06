// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

import { render, screen, waitFor, within } from '@testing-library/react';
import userEvent from '@/test/userEvent';
import React from 'react';
import { MemoryRouter, Route, Routes } from 'react-router-dom';
import { SWRConfig } from 'swr';
import { beforeEach, describe, expect, it, vi } from 'vitest';
import {
  ConnectionAccess,
  ConnectionGrant,
  ConnectionProviderName,
  ConnectionRedirectMode,
  ConnectionStatus,
  OAuthAppKind,
  OAuthAppStatus,
  OAuthClientType,
  OAuthTokenAuth,
  UserRole,
  type components,
} from '@/api/v1/schema';
import { AppBarContext } from '@/contexts/AppBarContext';
import ConnectionsPage from '..';
import ConnectionPage from '../ConnectionPage';

type OAuthApp = components['schemas']['OAuthApp'];
type Handler = (init: { params?: unknown; body?: unknown }) => unknown;

const mocks = vi.hoisted(() => ({
  routes: {} as Record<string, Handler>,
  bodies: {} as Record<string, unknown>,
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
    mocks.bodies[key] = init?.body;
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

const CALLBACK_URI = 'https://dagu.example.com/oauth/callback';

function app(overrides: Partial<OAuthApp>): OAuthApp {
  return {
    id: 'agent-web',
    name: 'Google agents',
    provider: ConnectionProviderName.google,
    kind: OAuthAppKind.byo,
    clientId: 'agent.apps.googleusercontent.com',
    clientType: OAuthClientType.web,
    agent: true,
    pkce: true,
    status: OAuthAppStatus.ok,
    clientSecretConfigured: true,
    createdAt: '2026-11-01T00:00:00Z',
    updatedAt: '2026-11-01T00:00:00Z',
    ...overrides,
  };
}

function preset(name: string, apis: string[], writeScopes: string[] = []) {
  return {
    name,
    readScopes: [`https://www.googleapis.com/auth/${name}.readonly`],
    writeScopes,
    apis,
    enableApisUrl: `https://console.cloud.google.com/apis/enableflow?apiid=${apis.join(',')}`,
    preview: false,
  };
}

const CALLBACK = {
  mode: ConnectionRedirectMode.server_callback,
  clientType: OAuthClientType.web,
  redirectUri: CALLBACK_URI,
};
// The redirects of a server without a public URL.
const DESKTOP_ONLY = [
  {
    mode: ConnectionRedirectMode.loopback,
    clientType: OAuthClientType.desktop,
  },
  {
    mode: ConnectionRedirectMode.paste,
    clientType: OAuthClientType.desktop,
    redirectUri: 'http://127.0.0.1:1/oauth/callback',
  },
];

function routes(apps: OAuthApp[], redirects = [CALLBACK, ...DESKTOP_ONLY]) {
  mocks.routes['GET /connections'] = () => ({ connections: [] });
  mocks.routes['GET /connection-providers'] = () => ({
    redirects,
    providers: [
      {
        name: ConnectionProviderName.google,
        available: true,
        userScopes: ['openid', 'email'],
        setupLinks: {
          clients: 'https://console.cloud.google.com/auth/clients',
          consentScreen: 'https://console.cloud.google.com/auth/audience',
        },
        services: [
          preset(
            'gmail',
            ['gmail.googleapis.com', 'gmailmcp.googleapis.com'],
            ['https://www.googleapis.com/auth/gmail.modify']
          ),
          preset('drive', ['drive.googleapis.com', 'drivemcp.googleapis.com']),
        ],
      },
      otherProvider(ConnectionProviderName.microsoft, false),
      otherProvider(ConnectionProviderName.mcp),
      otherProvider(ConnectionProviderName.oauth2),
    ],
  });
  mocks.routes['GET /oauth-apps'] = () => ({ apps });
}

/** A provider without presets, as the server lists it. */
function otherProvider(name: ConnectionProviderName, available = true) {
  return { name, available, userScopes: [], services: [] };
}

function renderPage() {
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
        <MemoryRouter initialEntries={['/connections?workspace=ops']}>
          <Routes>
            <Route path="/connections" element={<ConnectionsPage />} />
            <Route path="/connections/:name" element={<ConnectionPage />} />
          </Routes>
        </MemoryRouter>
      </AppBarContext.Provider>
    </SWRConfig>
  );
}

/** Walks the gallery and the Services and Agents steps. */
async function throughAgents(user: ReturnType<typeof userEvent.setup>) {
  renderPage();
  await user.click(
    await screen.findByRole('button', { name: 'New connection' })
  );
  const dialog = await screen.findByRole('dialog');
  expect(
    within(dialog).getByRole('button', { name: /Microsoft 365/ })
  ).toBeDisabled();
  await user.click(
    within(dialog).getByRole('button', { name: /Google Workspace/ })
  );
  await user.type(await within(dialog).findByLabelText('Name'), 'work');
  await user.click(within(dialog).getByLabelText('Gmail'));
  await user.click(within(dialog).getByLabelText('Drive'));
  await user.click(
    within(dialog).getByRole('combobox', { name: 'Access for Gmail' })
  );
  await user.click(
    await screen.findByRole('option', { name: 'Read and write' })
  );
  expect(
    within(dialog).getByText('https://www.googleapis.com/auth/gmail.modify')
  ).toBeVisible();
  await user.click(within(dialog).getByRole('button', { name: 'Next' }));
  await user.click(within(dialog).getByRole('radio', { name: /AI agents/ }));
  await user.click(within(dialog).getByRole('button', { name: 'Next' }));
  return dialog;
}

beforeEach(() => {
  mocks.routes = {};
  mocks.bodies = {};
  mocks.role = UserRole.manager;
});

describe('NewConnectionDialog', () => {
  // The gallery has one tile for each provider the server lists, in its
  // order, and one the server cannot connect is not available yet. A
  // provider without the flag, as an older server lists it, is available.
  it('renders the gallery from the provider list', async () => {
    const user = userEvent.setup();
    routes([]);
    mocks.routes['GET /connection-providers'] = () => ({
      redirects: [CALLBACK],
      providers: [
        { name: ConnectionProviderName.mcp, userScopes: [], services: [] },
        otherProvider(ConnectionProviderName.oauth2, false),
      ],
    });

    renderPage();
    await user.click(
      await screen.findByRole('button', { name: 'New connection' })
    );
    const dialog = await screen.findByRole('dialog');

    const tiles = await within(dialog).findAllByRole('button', {
      name: /Any MCP server|Custom OAuth2|Google Workspace/,
    });
    expect(tiles).toHaveLength(2);
    expect(tiles[0]).toHaveAccessibleName(/^Any MCP server/);
    expect(tiles[0]).toBeEnabled();
    expect(tiles[1]).toHaveAccessibleName('Custom OAuth2Not available yet.');
    expect(tiles[1]).toBeDisabled();
  });

  // A manager picks a fitting app. Creating the connection opens its page
  // with the connect dialog, which runs Consent and Done.
  it('creates a connection and opens sign-in', async () => {
    const user = userEvent.setup();
    routes([
      app({}),
      app({ id: 'std', name: 'Google standard', agent: false }),
    ]);
    mocks.routes['POST /connections'] = () => ({});
    mocks.routes['GET /connections/{name}'] = () => ({
      name: 'work',
      workspace: 'ops',
      provider: ConnectionProviderName.google,
      app: 'agent-web',
      grant: ConnectionGrant.authorization_code,
      services: [],
      scopes: [],
      boundHosts: [],
      allowTokenExport: false,
      status: ConnectionStatus.pending,
      grantedScopes: [],
      refreshTokenConfigured: false,
      createdAt: '2026-11-01T00:00:00Z',
      updatedAt: '2026-11-01T00:00:00Z',
    });
    mocks.routes['GET /oauth-apps/{appId}'] = () => app({});

    const dialog = await throughAgents(user);
    expect(within(dialog).queryByText('Google standard')).toBeNull();
    expect(
      within(dialog).getByText(
        /their authors can read this connection’s tokens/
      )
    ).toBeVisible();
    await user.click(
      within(dialog).getByRole('radio', { name: /Google agents/ })
    );
    expect(
      within(dialog).getAllByText('agent.apps.googleusercontent.com').length
    ).toBeGreaterThan(0);
    await user.click(
      within(dialog).getByRole('button', { name: 'Create and sign in' })
    );

    expect(
      await screen.findByRole('dialog', { name: 'Connect work' })
    ).toBeVisible();
    expect(mocks.bodies['POST /connections']).toEqual({
      name: 'work',
      app: 'agent-web',
      services: [
        { name: 'gmail', access: ConnectionAccess.write },
        { name: 'drive', access: ConnectionAccess.read },
      ],
    });
  });

  it('tells a manager what to ask an admin for', async () => {
    const user = userEvent.setup();
    routes([app({ id: 'std', agent: false })]);

    const dialog = await throughAgents(user);

    expect(
      within(dialog).getByText(
        'Ask an admin to register a Google OAuth app with:'
      )
    ).toBeVisible();
    expect(
      within(dialog).getByText('Client type: Web application')
    ).toBeVisible();
    expect(within(dialog).getByText(CALLBACK_URI)).toBeVisible();
    expect(
      within(dialog).queryByRole('button', { name: 'Register app' })
    ).toBeNull();
  });

  // An admin with no fitting app follows the checklist and uploads the
  // client JSON, which registers an app for agents and selects it.
  it('registers an app from the admin checklist', async () => {
    const user = userEvent.setup();
    mocks.role = UserRole.admin;
    routes([]);
    mocks.routes['POST /oauth-apps'] = () => {
      const registered = app({ id: 'new-app', name: 'Google (AI agents)' });
      mocks.routes['GET /oauth-apps'] = () => ({ apps: [registered] });
      return registered;
    };

    const dialog = await throughAgents(user);

    expect(
      within(dialog).getByRole('link', { name: 'Enable APIs in Google Cloud' })
    ).toHaveAttribute(
      'href',
      'https://console.cloud.google.com/apis/enableflow?apiid=gmail.googleapis.com,gmailmcp.googleapis.com,drive.googleapis.com,drivemcp.googleapis.com'
    );
    expect(within(dialog).getByText(CALLBACK_URI)).toBeVisible();
    expect(
      within(dialog).getByText(
        'Tick “Use this client for an AI-powered agent”.'
      )
    ).toBeVisible();

    const json = '{"web":{"client_id":"agent.apps.googleusercontent.com"}}';
    await user.upload(
      within(dialog).getByLabelText('Client JSON file'),
      new File([json], 'client_secret.json', { type: 'application/json' })
    );
    await user.click(
      within(dialog).getByRole('button', { name: 'Register app' })
    );

    expect(
      await within(dialog).findByRole('radio', { name: /Google \(AI agents\)/ })
    ).toBeChecked();
    expect(
      within(dialog).getByRole('button', { name: 'Create and sign in' })
    ).toBeEnabled();
    expect(mocks.bodies['POST /oauth-apps']).toEqual({
      name: 'Google (AI agents)',
      provider: 'google',
      clientFile: json,
      agent: true,
    });
  });

  // A server without a public URL cannot sign in through a web client, so
  // the browser refuses its JSON instead of registering an unusable app.
  it('refuses a web client the server cannot use', async () => {
    const user = userEvent.setup();
    mocks.role = UserRole.admin;
    routes([], DESKTOP_ONLY);

    const dialog = await throughAgents(user);
    expect(
      within(dialog).getByText(/Choose the application type Desktop app/)
    ).toBeVisible();
    await user.upload(
      within(dialog).getByLabelText('Client JSON file'),
      new File(['{"web":{"client_id":"x"}}'], 'client.json', {
        type: 'application/json',
      })
    );
    await user.click(
      within(dialog).getByRole('button', { name: 'Register app' })
    );

    expect(
      await within(dialog).findByText(/it cannot sign in through a web client/)
    ).toBeVisible();
    expect(mocks.bodies).not.toHaveProperty(['POST /oauth-apps']);
    expect(
      within(dialog).getByRole('button', { name: 'Create and sign in' })
    ).toBeDisabled();
  });

  it('flags a name the workspace already has', async () => {
    const user = userEvent.setup();
    routes([app({})]);
    mocks.routes['GET /connections'] = () => ({
      connections: [{ name: 'work', workspace: 'ops' }],
    });

    renderPage();
    await user.click(
      await screen.findByRole('button', { name: 'New connection' })
    );
    const dialog = await screen.findByRole('dialog');
    await user.click(
      within(dialog).getByRole('button', { name: /Google Workspace/ })
    );
    await user.type(await within(dialog).findByLabelText('Name'), 'work');
    await user.click(within(dialog).getByLabelText('Gmail'));

    expect(
      within(dialog).getByText(/already has a connection named work/)
    ).toBeVisible();
    expect(
      within(dialog).getByRole('link', { name: 'Open it' })
    ).toHaveAttribute('href', '/connections/work?workspace=ops');
    expect(within(dialog).getByRole('button', { name: 'Next' })).toBeDisabled();
  });

  // A failed app list is not an empty one: the step offers a retry, not
  // the request to an admin.
  it('retries an app list that failed to load', async () => {
    const user = userEvent.setup();
    routes([app({})]);
    const listed = mocks.routes['GET /oauth-apps']!;
    delete mocks.routes['GET /oauth-apps'];

    const dialog = await throughAgents(user);
    expect(
      await within(dialog).findByText('no route GET /oauth-apps')
    ).toBeVisible();
    expect(within(dialog).queryByText(/Ask an admin to register/)).toBeNull();

    mocks.routes['GET /oauth-apps'] = listed;
    await user.click(within(dialog).getByRole('button', { name: 'Try again' }));
    expect(
      await within(dialog).findByRole('radio', { name: /Google agents/ })
    ).toBeVisible();
  });

  // The browser reads a hand-edited file as the server's decoder does: a
  // null "web" is absent, and keys match regardless of case.
  it('accepts a desktop client file with a null web key', async () => {
    const user = userEvent.setup();
    mocks.role = UserRole.admin;
    routes([], DESKTOP_ONLY);
    mocks.routes['POST /oauth-apps'] = () =>
      app({ id: 'desk', clientType: OAuthClientType.desktop });

    const dialog = await throughAgents(user);
    const json = '{"web":null,"Installed":{"client_id":"x"}}';
    await user.upload(
      within(dialog).getByLabelText('Client JSON file'),
      new File([json], 'client.json', { type: 'application/json' })
    );
    await user.click(
      within(dialog).getByRole('button', { name: 'Register app' })
    );

    await waitFor(() =>
      expect(mocks.bodies['POST /oauth-apps']).toMatchObject({
        clientFile: json,
      })
    );
    expect(
      within(dialog).queryByText(/cannot sign in through a web client/)
    ).toBeNull();
  });
});

function oauth2App(overrides: Partial<OAuthApp> = {}): OAuthApp {
  return app({
    id: 'example',
    name: 'Example',
    provider: ConnectionProviderName.oauth2,
    clientId: 'dagu',
    agent: false,
    endpoints: {
      authorizeUrl: 'https://auth.example.com/authorize',
      tokenUrl: 'https://auth.example.com/token',
    },
    tokenAuth: OAuthTokenAuth.client_secret_basic,
    ...overrides,
  });
}

/** Puts text in field at once, as a paste does. */
async function fill(
  user: ReturnType<typeof userEvent.setup>,
  field: HTMLElement,
  text: string
) {
  await user.click(field);
  await user.paste(text);
}

/** The page of the connection the OAuth2 wizard creates. */
function createdConnectionRoute(grant: ConnectionGrant) {
  mocks.routes['GET /connections/{name}'] = () => ({
    name: 'work',
    workspace: 'ops',
    provider: ConnectionProviderName.oauth2,
    app: 'example',
    grant,
    services: [],
    scopes: ['read'],
    boundHosts: ['api.example.com'],
    allowTokenExport: false,
    status:
      grant === ConnectionGrant.client_credentials
        ? ConnectionStatus.connected
        : ConnectionStatus.pending,
    grantedScopes: [],
    refreshTokenConfigured: false,
    createdAt: '2026-11-01T00:00:00Z',
    updatedAt: '2026-11-01T00:00:00Z',
  });
  mocks.routes['GET /oauth-apps/{appId}'] = () => oauth2App();
  mocks.routes['GET /connections/{name}/tools'] = () => ({ servers: [] });
}

async function openOAuth2Wizard(user: ReturnType<typeof userEvent.setup>) {
  renderPage();
  await user.click(
    await screen.findByRole('button', { name: 'New connection' })
  );
  const dialog = await screen.findByRole('dialog');
  await user.click(
    within(dialog).getByRole('button', { name: /Custom OAuth2/ })
  );
  return dialog;
}

/** Fills the connection step, checking a bound host on the way. */
async function nameConnection(
  user: ReturnType<typeof userEvent.setup>,
  dialog: HTMLElement
) {
  await fill(user, within(dialog).getByLabelText('Name'), 'work');
  await fill(user, within(dialog).getByLabelText('Scopes'), 'read');
  const hosts = within(dialog).getByLabelText('Bound hosts');
  await fill(user, hosts, 'https://api.example.com');
  expect(within(dialog).getByText(/Not a host: https:/)).toBeVisible();
  await user.clear(hosts);
  await fill(user, hosts, 'api.example.com');
}

describe('OAuth2 wizard', () => {
  // The admin's form checks each URL as the server does, and sends the
  // secret once: nothing shows it after the app is registered.
  it('registers an app with a write-only secret', async () => {
    const user = userEvent.setup();
    mocks.role = UserRole.admin;
    routes([]);
    mocks.routes['POST /oauth-apps'] = () => {
      const registered = oauth2App();
      mocks.routes['GET /oauth-apps'] = () => ({ apps: [registered] });
      return registered;
    };

    const dialog = await openOAuth2Wizard(user);
    const register = await within(dialog).findByRole('button', {
      name: 'Register app',
    });
    await fill(user, within(dialog).getByLabelText('App name'), 'Example');
    const authorize = within(dialog).getByLabelText('Authorization URL');
    await fill(user, authorize, 'http://auth.example.com/authorize');
    expect(within(dialog).getByText(/Use HTTPS/)).toBeVisible();
    expect(register).toBeDisabled();
    await user.clear(authorize);
    await fill(user, authorize, 'https://auth.example.com/authorize');
    await fill(
      user,
      within(dialog).getByLabelText('Token URL'),
      'http://[::ffff:127.0.0.1]:9000/token'
    );
    await fill(user, within(dialog).getByLabelText('Client ID'), 'dagu');
    expect(within(dialog).queryByText(/Use HTTPS/)).toBeNull();
    expect(within(dialog).getByText(CALLBACK_URI)).toBeVisible();
    const secret = within(dialog).getByLabelText('Client secret');
    expect(secret).toHaveAttribute('type', 'password');
    await fill(user, secret, 's3cret');
    await user.click(
      within(dialog).getByRole('combobox', {
        name: 'How the client sends its secret',
      })
    );
    await user.click(
      await screen.findByRole('option', {
        name: 'In the form (client_secret_post)',
      })
    );
    const authParams = within(dialog).getByLabelText(
      'Authorization parameters'
    );
    // One key=value per line: a line without '=' or a repeated key is
    // refused, and a value keeps its own '=' and '&' undecoded.
    for (const bad of ['offline', 'prompt=login\nprompt=none']) {
      await user.clear(authParams);
      await fill(user, authParams, bad);
      expect(
        within(dialog).getByText(/Write one key=value per line/)
      ).toBeVisible();
      expect(register).toBeDisabled();
    }
    await user.clear(authParams);
    await fill(
      user,
      authParams,
      'audience=https://api.example.com/?a=b&c=%20d\nprompt=login\n'
    );
    await user.click(register);

    expect(
      await within(dialog).findByRole('radio', { name: /Example/ })
    ).toBeChecked();
    expect(within(dialog).queryByDisplayValue('s3cret')).toBeNull();
    expect(mocks.bodies['POST /oauth-apps']).toEqual({
      name: 'Example',
      provider: 'oauth2',
      clientId: 'dagu',
      clientSecret: 's3cret',
      clientType: OAuthClientType.web,
      endpoints: {
        authorizeUrl: 'https://auth.example.com/authorize',
        tokenUrl: 'http://[::ffff:127.0.0.1]:9000/token',
      },
      pkce: true,
      tokenAuth: OAuthTokenAuth.client_secret_post,
      authorizationParams: {
        audience: 'https://api.example.com/?a=b&c=%20d',
        prompt: 'login',
      },
    });
  });

  it('shows the server’s refusal of an app', async () => {
    const user = userEvent.setup();
    mocks.role = UserRole.admin;
    routes([]);
    mocks.routes['POST /oauth-apps'] = () =>
      new ApiFailure(400, {
        code: 'bad_request',
        message: 'token URL: it holds credentials',
      });

    const dialog = await openOAuth2Wizard(user);
    await fill(
      user,
      await within(dialog).findByLabelText('App name'),
      'Example'
    );
    await fill(
      user,
      within(dialog).getByLabelText('Token URL'),
      'https://auth.example.com/token'
    );
    await fill(user, within(dialog).getByLabelText('Client ID'), 'dagu');
    // An app with neither a sign-in nor a secret would be hidden once
    // registered, so the form does not send it.
    const register = within(dialog).getByRole('button', {
      name: 'Register app',
    });
    expect(register).toBeDisabled();
    expect(
      within(dialog).getByText(/An app needs an authorization URL/)
    ).toBeVisible();
    await fill(
      user,
      within(dialog).getByLabelText('Authorization URL'),
      'https://auth.example.com/authorize'
    );
    await user.click(register);

    expect(await within(dialog).findByRole('alert')).toHaveTextContent(
      'token URL: it holds credentials'
    );
    // A public client sends neither a secret nor how to send one.
    expect(mocks.bodies['POST /oauth-apps']).toMatchObject({
      clientSecret: undefined,
      tokenAuth: undefined,
    });
  });

  // A public client has no secret, so a secret typed before switching to
  // it is never sent; the device URL is what makes the app usable.
  it('registers a public client without a secret', async () => {
    const user = userEvent.setup();
    mocks.role = UserRole.admin;
    routes([]);
    mocks.routes['POST /oauth-apps'] = (init) => {
      const registered = oauth2App({
        clientType: OAuthClientType.public,
        endpoints: (init.body as OAuthApp).endpoints,
      });
      mocks.routes['GET /oauth-apps'] = () => ({ apps: [registered] });
      return registered;
    };

    const dialog = await openOAuth2Wizard(user);
    const register = await within(dialog).findByRole('button', {
      name: 'Register app',
    });
    await fill(user, within(dialog).getByLabelText('App name'), 'Example');
    await fill(
      user,
      within(dialog).getByLabelText('Token URL'),
      'https://auth.example.com/token'
    );
    await fill(user, within(dialog).getByLabelText('Client ID'), 'dagu');
    await fill(user, within(dialog).getByLabelText('Client secret'), 's3cret');
    await user.click(
      within(dialog).getByRole('combobox', { name: 'Client type' })
    );
    await user.click(
      await screen.findByRole('option', { name: 'Public client (device code)' })
    );
    expect(register).toBeDisabled();
    await fill(
      user,
      within(dialog).getByLabelText('Device authorization URL'),
      'https://auth.example.com/device'
    );
    await user.click(register);

    expect(
      await within(dialog).findByRole('radio', { name: /Example/ })
    ).toBeChecked();
    expect(mocks.bodies['POST /oauth-apps']).toEqual({
      name: 'Example',
      provider: 'oauth2',
      clientId: 'dagu',
      clientSecret: undefined,
      clientType: OAuthClientType.public,
      endpoints: {
        tokenUrl: 'https://auth.example.com/token',
        deviceUrl: 'https://auth.example.com/device',
      },
      pkce: true,
      tokenAuth: undefined,
    });
  });

  // An app without an authorization URL serves only client credentials,
  // which an admin may choose; its page opens without signing in.
  it('creates a client credentials connection as admin', async () => {
    const user = userEvent.setup();
    mocks.role = UserRole.admin;
    routes([
      oauth2App({ endpoints: { tokenUrl: 'https://auth.example.com/token' } }),
    ]);
    mocks.routes['POST /connections'] = () => ({});
    createdConnectionRoute(ConnectionGrant.client_credentials);

    const dialog = await openOAuth2Wizard(user);
    await user.click(
      await within(dialog).findByRole('radio', { name: /Example/ })
    );
    await user.click(within(dialog).getByRole('button', { name: 'Next' }));
    await nameConnection(user, dialog);
    expect(
      within(dialog).getByRole('radio', { name: /Sign in an account/ })
    ).toBeDisabled();
    expect(
      within(dialog).getByRole('radio', { name: /Client credentials/ })
    ).toBeChecked();
    expect(
      within(dialog).getByText(/acts as the OAuth app itself/)
    ).toBeVisible();
    await user.click(within(dialog).getByRole('button', { name: 'Create' }));

    expect(await screen.findByRole('heading', { name: 'work' })).toBeVisible();
    expect(screen.queryByRole('dialog')).toBeNull();
    expect(mocks.bodies['POST /connections']).toEqual({
      name: 'work',
      app: 'example',
      grant: 'client_credentials',
      services: [],
      scopes: ['read'],
      boundHosts: ['api.example.com'],
    });
  });

  // Each wizard lists only its own provider's apps, so an app picked in
  // one does not carry into the other.
  it('drops a Google app when Custom OAuth2 opens', async () => {
    const user = userEvent.setup();
    routes([app({}), oauth2App()]);

    const dialog = await throughAgents(user);
    await user.click(
      within(dialog).getByRole('radio', { name: /Google agents/ })
    );
    for (let i = 0; i < 3; i++) {
      await user.click(within(dialog).getByRole('button', { name: 'Back' }));
    }
    await user.click(
      within(dialog).getByRole('button', { name: /Custom OAuth2/ })
    );

    expect(
      await within(dialog).findByRole('radio', { name: /Example/ })
    ).not.toBeChecked();
    expect(within(dialog).getByRole('button', { name: 'Next' })).toBeDisabled();
  });

  // A comma is valid in a scope, but a list typed as the CLI's --scopes
  // takes it is more likely, so the step warns and still lets it through.
  it('warns about a comma in a scope', async () => {
    const user = userEvent.setup();
    routes([oauth2App()]);

    const dialog = await openOAuth2Wizard(user);
    await user.click(
      await within(dialog).findByRole('radio', { name: /Example/ })
    );
    await user.click(within(dialog).getByRole('button', { name: 'Next' }));
    await fill(user, within(dialog).getByLabelText('Name'), 'work');
    await fill(
      user,
      within(dialog).getByLabelText('Bound hosts'),
      'api.example.com'
    );
    await fill(
      user,
      within(dialog).getByLabelText('Scopes'),
      'openid,offline_access,read'
    );

    expect(
      within(dialog).getByText(
        'A comma does not separate scopes: openid,offline_access,read. Separate scopes with spaces.'
      )
    ).toBeVisible();
    expect(
      within(dialog).getByRole('button', { name: 'Create and sign in' })
    ).toBeEnabled();
  });

  // client_credentials needs admin, so a manager neither sees an app that
  // serves only it nor chooses the grant.
  it('signs in a manager’s connection', async () => {
    const user = userEvent.setup();
    routes([
      oauth2App(),
      oauth2App({
        id: 'reports',
        name: 'Reports',
        endpoints: { tokenUrl: 'https://auth.example.com/token' },
      }),
    ]);
    mocks.routes['POST /connections'] = () => ({});
    createdConnectionRoute(ConnectionGrant.authorization_code);

    const dialog = await openOAuth2Wizard(user);
    await user.click(
      await within(dialog).findByRole('radio', { name: /Example/ })
    );
    expect(within(dialog).queryByRole('radio', { name: /Reports/ })).toBeNull();
    await user.click(within(dialog).getByRole('button', { name: 'Next' }));
    await nameConnection(user, dialog);
    expect(
      within(dialog).queryByRole('radio', { name: /Client credentials/ })
    ).toBeNull();
    await user.click(
      within(dialog).getByRole('button', { name: 'Create and sign in' })
    );

    expect(
      await screen.findByRole('dialog', { name: 'Connect work' })
    ).toBeVisible();
    expect(mocks.bodies['POST /connections']).toMatchObject({
      grant: 'authorization_code',
      scopes: ['read'],
      boundHosts: ['api.example.com'],
    });
  });

  // A public client with a device URL signs in only with a code, so a
  // manager's connection on it takes the device code grant.
  it('signs in with a code on a public client', async () => {
    const user = userEvent.setup();
    const device = oauth2App({
      clientType: OAuthClientType.public,
      endpoints: {
        tokenUrl: 'https://auth.example.com/token',
        deviceUrl: 'https://auth.example.com/device',
      },
    });
    routes([device]);
    mocks.routes['POST /connections'] = () => ({});
    createdConnectionRoute(ConnectionGrant.device_code);
    mocks.routes['GET /oauth-apps/{appId}'] = () => device;

    const dialog = await openOAuth2Wizard(user);
    await user.click(
      await within(dialog).findByRole('radio', { name: /Example/ })
    );
    await user.click(within(dialog).getByRole('button', { name: 'Next' }));
    await nameConnection(user, dialog);
    await user.click(
      within(dialog).getByRole('button', { name: 'Create and sign in' })
    );

    const connect = await screen.findByRole('dialog', { name: 'Connect work' });
    expect(
      within(connect).getByRole('button', { name: 'Get a sign-in code' })
    ).toBeEnabled();
    expect(mocks.bodies['POST /connections']).toMatchObject({
      grant: 'device_code',
    });
  });
});

const MCP_URL = 'https://mcp.example.com/mcp';

function mcpApp(overrides: Partial<OAuthApp> = {}): OAuthApp {
  return app({
    id: 'tracker-client',
    name: 'Tracker',
    provider: ConnectionProviderName.mcp,
    clientId: 'tracker',
    agent: false,
    endpoints: {
      authorizeUrl: 'https://auth.example.com/authorize',
      tokenUrl: 'https://auth.example.com/token',
    },
    ...overrides,
  });
}

/** The page of the connection the MCP wizard creates. */
function createdMCPRoute() {
  mocks.routes['GET /connections/{name}'] = () => ({
    name: 'linear',
    workspace: 'ops',
    provider: ConnectionProviderName.mcp,
    app: 'cimd-1',
    grant: ConnectionGrant.authorization_code,
    services: [],
    scopes: [],
    boundHosts: [],
    resource: MCP_URL,
    allowTokenExport: false,
    status: ConnectionStatus.pending,
    grantedScopes: [],
    refreshTokenConfigured: false,
    createdAt: '2026-11-01T00:00:00Z',
    updatedAt: '2026-11-01T00:00:00Z',
  });
  mocks.routes['GET /oauth-apps/{appId}'] = () =>
    mcpApp({ id: 'cimd-1', kind: OAuthAppKind.cimd });
}

async function openMCPWizard(user: ReturnType<typeof userEvent.setup>) {
  renderPage();
  await user.click(
    await screen.findByRole('button', { name: 'New connection' })
  );
  const dialog = await screen.findByRole('dialog');
  await user.click(
    within(dialog).getByRole('button', { name: /Any MCP server/ })
  );
  expect(
    within(dialog).getByRole('heading', { name: 'Connect an MCP server' })
  ).toBeVisible();
  return dialog;
}

/** Fills the name and URL, and opens the advanced settings. */
async function advanced(
  user: ReturnType<typeof userEvent.setup>,
  dialog: HTMLElement
) {
  await fill(user, within(dialog).getByLabelText('Name'), 'linear');
  await fill(user, within(dialog).getByLabelText('MCP server URL'), MCP_URL);
  await user.click(
    within(dialog).getByRole('button', { name: 'Advanced settings' })
  );
}

describe('MCP wizard', () => {
  // The URL must be HTTPS, as the server requires, even to a loopback
  // address. Without advanced settings, the server picks the client and
  // the scopes, and the connect dialog opens on the new connection.
  it('creates a connection from an HTTPS URL', async () => {
    const user = userEvent.setup();
    routes([]);
    mocks.routes['POST /connections'] = () => ({});
    createdMCPRoute();

    const dialog = await openMCPWizard(user);
    await fill(user, within(dialog).getByLabelText('Name'), 'linear');
    const url = within(dialog).getByLabelText('MCP server URL');
    const create = within(dialog).getByRole('button', {
      name: 'Create and sign in',
    });
    for (const insecure of [
      'http://mcp.example.com/mcp',
      'http://127.0.0.1:8080/mcp',
    ]) {
      await fill(user, url, insecure);
      expect(within(dialog).getByText(/Use HTTPS/)).toBeVisible();
      expect(create).toBeDisabled();
      await user.clear(url);
    }
    await fill(user, url, `${MCP_URL}#tools`);
    expect(within(dialog).getByText(/has a fragment/)).toBeVisible();
    await user.clear(url);
    await fill(user, url, MCP_URL);
    await user.click(create);

    expect(
      await screen.findByRole('dialog', { name: 'Connect linear' })
    ).toBeVisible();
    expect(mocks.bodies['POST /connections']).toEqual({
      name: 'linear',
      resource: MCP_URL,
      services: [],
    });
  });

  it('sends the chosen client kind and scopes', async () => {
    const user = userEvent.setup();
    routes([]);
    mocks.routes['POST /connections'] = () => ({});
    createdMCPRoute();

    const dialog = await openMCPWizard(user);
    await advanced(user, dialog);
    expect(
      within(dialog).getByRole('radio', { name: /Automatic/ })
    ).toBeChecked();
    await user.click(
      within(dialog).getByRole('radio', {
        name: /Dynamic client registration/,
      })
    );
    await fill(user, within(dialog).getByLabelText('Scopes'), 'read write');
    await user.click(
      within(dialog).getByRole('button', { name: 'Create and sign in' })
    );

    expect(
      await screen.findByRole('dialog', { name: 'Connect linear' })
    ).toBeVisible();
    expect(mocks.bodies['POST /connections']).toEqual({
      name: 'linear',
      resource: MCP_URL,
      services: [],
      scopes: ['read', 'write'],
      client: 'dcr',
    });
  });

  // Naming an app skips discovery, so the request carries the app and no
  // client kind. Only an mcp app that a user registered, and that this
  // server can sign in through, is offered: on a server without a public
  // URL, neither a web client nor a public one qualifies.
  it('names an mcp app an admin added', async () => {
    const user = userEvent.setup();
    routes(
      [
        mcpApp({ clientType: OAuthClientType.desktop }),
        mcpApp({ id: 'web', name: 'Web MCP' }),
        mcpApp({
          id: 'public',
          name: 'Public MCP',
          clientType: OAuthClientType.public,
        }),
        mcpApp({ id: 'cimd-1', name: 'MCP auth', kind: OAuthAppKind.cimd }),
        oauth2App(),
      ],
      DESKTOP_ONLY
    );
    mocks.routes['POST /connections'] = () => ({});
    createdMCPRoute();

    const dialog = await openMCPWizard(user);
    await advanced(user, dialog);
    await user.click(
      within(dialog).getByRole('radio', { name: /An MCP app an admin added/ })
    );
    const create = within(dialog).getByRole('button', {
      name: 'Create and sign in',
    });
    expect(create).toBeDisabled();
    await user.click(
      await within(dialog).findByRole('radio', { name: /Tracker/ })
    );
    for (const hidden of [/Web MCP/, /Public MCP/, /MCP auth/, /Example/]) {
      expect(within(dialog).queryByRole('radio', { name: hidden })).toBeNull();
    }
    await user.click(create);

    expect(
      await screen.findByRole('dialog', { name: 'Connect linear' })
    ).toBeVisible();
    expect(mocks.bodies['POST /connections']).toEqual({
      name: 'linear',
      resource: MCP_URL,
      services: [],
      app: 'tracker-client',
    });
  });

  // An authorization server that takes no CIMD client fails the create
  // with the server's reason, which a DCR client may get past.
  it('offers DCR when a chosen CIMD client is refused', async () => {
    const user = userEvent.setup();
    routes([]);
    const refusal =
      'authorization server https://auth.example.com takes no Client ID Metadata Document.';
    mocks.routes['POST /connections'] = ({ body }) =>
      (body as { client?: string }).client === 'cimd'
        ? new ApiFailure(400, { code: 'bad_request', message: refusal })
        : {};
    createdMCPRoute();

    const dialog = await openMCPWizard(user);
    await advanced(user, dialog);
    await user.click(
      within(dialog).getByRole('radio', {
        name: /Client ID Metadata Document/,
      })
    );
    await user.click(
      within(dialog).getByRole('button', { name: 'Create and sign in' })
    );
    expect(await within(dialog).findByRole('alert')).toHaveTextContent(refusal);
    await user.click(
      within(dialog).getByRole('button', { name: 'Try again with DCR' })
    );

    expect(
      await screen.findByRole('dialog', { name: 'Connect linear' })
    ).toBeVisible();
    expect(mocks.bodies['POST /connections']).toMatchObject({
      client: 'dcr',
    });
  });

  it('drops the MCP draft when a tile is picked', async () => {
    const user = userEvent.setup();
    routes([]);

    const dialog = await openMCPWizard(user);
    await advanced(user, dialog);
    await user.click(
      within(dialog).getByRole('radio', {
        name: /Dynamic client registration/,
      })
    );
    await user.click(within(dialog).getByRole('button', { name: 'Back' }));
    await user.click(
      within(dialog).getByRole('button', { name: /Any MCP server/ })
    );

    expect(within(dialog).getByLabelText('MCP server URL')).toHaveValue('');
    await user.click(
      within(dialog).getByRole('button', { name: 'Advanced settings' })
    );
    expect(
      within(dialog).getByRole('radio', { name: /Automatic/ })
    ).toBeChecked();
  });
});
