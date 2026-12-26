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
  UserRole,
  type components,
} from '@/api/v1/schema';
import { AppBarContext } from '@/contexts/AppBarContext';
import ConnectionsPage from '..';
import ConnectionPage from '../ConnectionPage';

type Connection = components['schemas']['Connection'];
type Handler = (init: { params?: unknown; body?: unknown }) => unknown;

const URL_WITH_KEY = 'https://mcp.example.com/mcp?api_key=k1';

const mocks = vi.hoisted(() => ({
  routes: {} as Record<string, Handler>,
  bodies: {} as Record<string, unknown[]>,
  // The fetch that each request asked the client to use in place of its
  // own, by route.
  fetches: {} as Record<string, unknown>,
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

function staticConnection(overrides: Partial<Connection> = {}): Connection {
  return {
    name: 'tracker',
    workspace: 'ops',
    provider: ConnectionProviderName.mcp,
    app: '',
    grant: ConnectionGrant.static,
    host: 'mcp.example.com',
    tokenSet: false,
    headers: [],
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

function headers(...names: string[]) {
  return names.map((name) => ({ name, updatedAt: '2026-11-04T10:00:00Z' }));
}

function tools(...names: string[]) {
  return {
    servers: [
      {
        server: '',
        tools: names.map((name) => ({ name, inputSchema: {} })),
      },
    ],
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

/** Puts text in field at once, as a paste does. */
async function fill(
  user: ReturnType<typeof userEvent.setup>,
  field: HTMLElement,
  text: string
) {
  await user.click(field);
  await user.paste(text);
}

/** Opens the MCP wizard and fills the name and URL. */
async function startWizard(user: ReturnType<typeof userEvent.setup>) {
  renderAt('/connections?workspace=ops');
  await user.click(
    await screen.findByRole('button', { name: 'New connection' })
  );
  const dialog = await screen.findByRole('dialog');
  await user.click(
    within(dialog).getByRole('button', { name: /Any MCP server/ })
  );
  await fill(user, within(dialog).getByLabelText('Name'), 'tracker');
  await fill(
    user,
    within(dialog).getByLabelText('MCP server URL'),
    URL_WITH_KEY
  );
  return dialog;
}

beforeEach(() => {
  mocks.routes = {
    'GET /connection-providers': () => ({
      redirects: [],
      providers: [
        {
          name: ConnectionProviderName.mcp,
          available: true,
          userScopes: [],
          services: [],
        },
      ],
    }),
    'GET /connections': () => ({ connections: [] }),
  };
  mocks.bodies = {};
  mocks.fetches = {};
  mocks.role = UserRole.manager;
});

describe('static MCP wizard', () => {
  // A sign-in refuses a credential in the URL's query, which a static
  // connection stores encrypted. The values go once, in the create. The
  // create's probe stores no catalog, so the wizard lists the tools once,
  // and the list then shows the row with the stored count.
  it('creates a connection with headers', async () => {
    const user = userEvent.setup();
    const record = staticConnection({
      headers: headers('x-api-key', 'x-team'),
    });
    mocks.routes['POST /connections'] = () => record;
    const dialog = await startWizard(user);
    expect(within(dialog).getByText(/holds a credential/)).toBeVisible();

    await user.click(within(dialog).getByRole('radio', { name: /^Headers/ }));
    expect(within(dialog).queryByText(/holds a credential/)).toBeNull();
    const create = within(dialog).getByRole('button', { name: 'Create' });
    expect(create).toBeDisabled();
    await fill(
      user,
      within(dialog).getByLabelText('Name of header 1'),
      'x-api-key'
    );
    const value = within(dialog).getByLabelText('Value of header 1');
    expect(value).toHaveAttribute('type', 'password');
    await fill(user, value, 'secret-1');
    await user.click(
      within(dialog).getByRole('button', { name: 'Add header' })
    );
    await fill(
      user,
      within(dialog).getByLabelText('Name of header 2'),
      'x team'
    );
    await fill(
      user,
      within(dialog).getByLabelText('Value of header 2'),
      'secret-2'
    );
    expect(within(dialog).getByText(/A header name starts/)).toBeVisible();
    expect(create).toBeDisabled();
    // Names that differ only by case would become one header.
    await user.clear(within(dialog).getByLabelText('Name of header 2'));
    await fill(
      user,
      within(dialog).getByLabelText('Name of header 2'),
      'X-Api-Key'
    );
    expect(
      within(dialog).getByText(/Two headers have the name X-Api-Key/)
    ).toBeVisible();
    expect(create).toBeDisabled();
    await user.clear(within(dialog).getByLabelText('Name of header 2'));
    await fill(
      user,
      within(dialog).getByLabelText('Name of header 2'),
      'x-team'
    );
    let stored = false;
    mocks.routes['GET /connections/{name}/tools'] = () => {
      stored = true;
      return tools('search', 'create_issue', 'close_issue');
    };
    mocks.routes['GET /connections'] = () => ({
      connections: [{ ...record, catalog: stored ? { toolCount: 3 } : {} }],
    });
    await user.click(create);

    await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull());
    expect(mocks.bodies['POST /connections']).toEqual([
      {
        name: 'tracker',
        grant: 'static',
        resource: URL_WITH_KEY,
        headers: { 'x-api-key': 'secret-1', 'x-team': 'secret-2' },
      },
    ]);
    const row = (await screen.findByRole('link', { name: 'tracker' })).closest(
      'tr'
    )!;
    expect(row).toHaveTextContent('mcp.example.com');
    expect(row).toHaveTextContent('Headers x-api-key, x-team');
    expect(await within(row).findByText(/3 tools/)).toBeVisible();
    expect(row).toHaveTextContent('Connected');
    expect(mocks.bodies['GET /connections/{name}/tools']).toHaveLength(1);
    // The listing waits for the server's own deadline, not the default.
    expect(mocks.fetches['GET /connections/{name}/tools']).toBeDefined();
  });

  // The server's refusal shows as it came, and the token leaves its field,
  // so a retry asks for it again.
  it('asks for the token again after a refusal', async () => {
    const user = userEvent.setup();
    const refusal = 'token: a value has a control character';
    mocks.routes['POST /connections'] = () =>
      new ApiFailure(400, { code: 'bad_request', message: refusal });
    const dialog = await startWizard(user);

    await user.click(within(dialog).getByRole('radio', { name: /^Token/ }));
    const token = within(dialog).getByLabelText('Token');
    await fill(user, token, 'tok-1');
    await user.click(within(dialog).getByRole('button', { name: 'Create' }));

    expect(await within(dialog).findByRole('alert')).toHaveTextContent(refusal);
    expect(token).toHaveValue('');
    // The URL, whose query holds a key, leaves its field too.
    expect(within(dialog).getByLabelText('MCP server URL')).toHaveValue('');
    expect(
      within(dialog).getByRole('button', { name: 'Create' })
    ).toBeDisabled();
    expect(mocks.bodies['POST /connections']).toEqual([
      {
        name: 'tracker',
        grant: 'static',
        resource: URL_WITH_KEY,
        token: 'tok-1',
      },
    ]);
  });

  it('takes at most 16 headers', async () => {
    const user = userEvent.setup();
    const dialog = await startWizard(user);

    await user.click(within(dialog).getByRole('radio', { name: /^Headers/ }));
    const add = within(dialog).getByRole('button', { name: 'Add header' });
    for (let i = 1; i < 16; i++) await user.click(add);

    expect(within(dialog).getByLabelText('Name of header 16')).toBeVisible();
    expect(add).toBeDisabled();
  });
});

describe('static MCP connections list', () => {
  // A connection whose probe failed shows why, and one that is connected
  // the count of its stored catalog or why its listing failed. The rows
  // read what the list holds, and list no tools of their own.
  it('shows the credential and the tools or the error', async () => {
    mocks.routes['GET /connections'] = () => ({
      connections: [
        staticConnection({
          name: 'tokened',
          tokenSet: true,
          catalog: { toolCount: 1 },
        }),
        staticConnection({
          name: 'probed',
          headers: headers('x-api-key'),
          status: ConnectionStatus.pending,
          statusReason: 'The server answered 403.',
        }),
        staticConnection({
          name: 'open',
          host: 'open.example.com:8443',
          catalog: { toolCount: 2, error: 'The server is unavailable.' },
        }),
      ],
    });
    renderAt('/connections?workspace=ops');

    const row = async (name: string) =>
      (await screen.findByRole('link', { name })).closest('tr')!;
    const tokened = await row('tokened');
    expect(tokened).toHaveTextContent('mcp.example.com · Token set');
    expect(await within(tokened).findByText(/1 tool/)).toBeVisible();
    const probed = await row('probed');
    expect(probed).toHaveTextContent('Headers x-api-key');
    expect(probed).toHaveTextContent('The server answered 403.');
    expect(probed).toHaveTextContent('Not connected');
    const open = await row('open');
    expect(open).toHaveTextContent('open.example.com:8443 · No credential');
    expect(
      await within(open).findByText('The server is unavailable.')
    ).toBeVisible();
    expect(open).not.toHaveTextContent('2 tools');
    expect(mocks.bodies['GET /connections/{name}/tools']).toBeUndefined();
  });
});

describe('static MCP connection page', () => {
  // Rotation asks for every value again: the header rows keep the current
  // names with empty values, and a rotation to a token sends an empty set
  // of headers, which removes them.
  // A rotation that the server refuses after it wrote the values still
  // changed the status: the page reads it again behind the dialog, which
  // keeps the error.
  it('reads the connection again after a refused rotation', async () => {
    const user = userEvent.setup();
    const refusal = 'the server rejected the new credential';
    let record = staticConnection({ tokenSet: true });
    mocks.routes['GET /connections/{name}'] = () => record;
    mocks.routes['GET /connections/{name}/tools'] = () => tools('search');
    mocks.routes['PATCH /connections/{name}'] = () => {
      record = staticConnection({
        tokenSet: true,
        status: ConnectionStatus.needs_reconnect,
      });
      return new ApiFailure(409, { code: 'conflict', message: refusal });
    };
    renderAt('/connections/tracker?workspace=ops');

    await user.click(
      await screen.findByRole('button', { name: 'Rotate credentials' })
    );
    const dialog = await screen.findByRole('dialog');
    await fill(user, within(dialog).getByLabelText('Token'), 'tok-2');
    await user.click(
      within(dialog).getByRole('button', { name: 'Rotate credentials' })
    );

    expect(await within(dialog).findByText(refusal)).toBeVisible();
    expect(await screen.findByText('Credential rejected')).toBeInTheDocument();
    expect(within(dialog).getByLabelText('Token')).toHaveValue('');
  });

  it('rotates a rejected credential', async () => {
    const user = userEvent.setup();
    let record = staticConnection({
      headers: headers('x-api-key', 'x-team'),
      status: ConnectionStatus.needs_reconnect,
    });
    mocks.routes['GET /connections/{name}'] = () => record;
    mocks.routes['PATCH /connections/{name}'] = () => {
      record = staticConnection({ tokenSet: true });
      return record;
    };
    mocks.routes['GET /connections/{name}/tools'] = () => tools('search');
    renderAt('/connections/tracker?workspace=ops');

    expect(await screen.findByText('Credential rejected')).toBeVisible();
    expect(screen.queryByRole('button', { name: 'Test' })).toBeNull();
    await user.click(
      screen.getByRole('button', { name: 'Rotate credentials' })
    );
    const dialog = await screen.findByRole('dialog');
    expect(
      within(dialog).getByRole('radio', { name: /^Headers/ })
    ).toBeChecked();
    expect(within(dialog).getByLabelText('Name of header 1')).toHaveValue(
      'x-api-key'
    );
    expect(within(dialog).getByLabelText('Name of header 2')).toHaveValue(
      'x-team'
    );
    expect(within(dialog).getByLabelText('Value of header 1')).toHaveValue('');
    const rotate = within(dialog).getByRole('button', {
      name: 'Rotate credentials',
    });
    expect(rotate).toBeDisabled();

    await user.click(within(dialog).getByRole('radio', { name: /^Token/ }));
    await fill(user, within(dialog).getByLabelText('Token'), 'tok-2');
    const url = within(dialog).getByLabelText('New MCP server URL');
    expect(url).toHaveValue('');
    await fill(user, url, URL_WITH_KEY);
    await user.click(rotate);

    await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull());
    expect(mocks.bodies['PATCH /connections/{name}']).toEqual([
      { headers: {}, token: 'tok-2', resource: URL_WITH_KEY },
    ]);
    expect(await screen.findByText('Token set')).toBeVisible();
    expect(await screen.findByText('search')).toBeVisible();
  });

  // A create that stopped before its URL was stored leaves a broken
  // connection, which a rotation repairs only with the URL.
  it('repairs a broken connection with its URL', async () => {
    const user = userEvent.setup();
    mocks.routes['GET /connections/{name}'] = () =>
      staticConnection({ status: ConnectionStatus.broken });
    mocks.routes['PATCH /connections/{name}'] = () => staticConnection();
    renderAt('/connections/tracker?workspace=ops');

    await user.click(
      await screen.findByRole('button', { name: 'Rotate credentials' })
    );
    const dialog = await screen.findByRole('dialog');
    expect(within(dialog).getByRole('radio', { name: /^None/ })).toBeChecked();
    const rotate = within(dialog).getByRole('button', {
      name: 'Rotate credentials',
    });
    expect(rotate).toBeDisabled();
    await fill(
      user,
      within(dialog).getByLabelText('MCP server URL'),
      URL_WITH_KEY
    );
    await user.click(rotate);

    await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull());
    expect(mocks.bodies['PATCH /connections/{name}']).toEqual([
      { headers: {}, resource: URL_WITH_KEY },
    ]);
  });

  // A Test that the server refuses may still have changed the status, as
  // after a 401, so the page reads the connection again and keeps the
  // error.
  it('reads the connection again after a failed Test', async () => {
    const user = userEvent.setup();
    const refusal =
      'connection "tracker": the server rejected the stored credential; rotate the credentials';
    let record = staticConnection({ tokenSet: true });
    mocks.routes['GET /connections/{name}'] = () => record;
    mocks.routes['GET /connections/{name}/tools'] = () => tools('search');
    mocks.routes['POST /connections/{name}/test'] = () => {
      record = staticConnection({
        tokenSet: true,
        status: ConnectionStatus.needs_reconnect,
      });
      return new ApiFailure(409, { code: 'conflict', message: refusal });
    };
    renderAt('/connections/tracker?workspace=ops');

    await user.click(await screen.findByRole('button', { name: 'Test' }));

    expect(await screen.findByText('Credential rejected')).toBeVisible();
    expect(screen.getByRole('alert')).toHaveTextContent(refusal);
    expect(screen.queryByRole('button', { name: 'Test' })).toBeNull();
  });
});
