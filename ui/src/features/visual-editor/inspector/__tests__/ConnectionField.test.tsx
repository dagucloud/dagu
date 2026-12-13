// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

import {
  act,
  fireEvent,
  screen,
  waitFor,
  within,
} from '@testing-library/react';
import { beforeEach, describe, expect, it, vi } from 'vitest';
import {
  ConnectionAuthorizationPhase,
  ConnectionGrant,
  ConnectionProviderName,
  ConnectionRedirectMode,
  ConnectionStatus,
  OAuthAppKind,
  OAuthAppStatus,
  OAuthClientType,
  OAuthTokenAuth,
} from '@/api/v1/schema';
import { connectionHint } from '@/features/dags/components/dag-editor/__tests__/connectionHint';
import { useEditorConnections } from '@/features/dags/components/dag-editor/useEditorConnections';
import userEvent from '@/test/userEvent';
import type {
  EditorConnectionHint,
  EditorConnections,
  JSONSchema,
} from '../../contracts';
import { buildUiSchema } from '../widgets';
import { renderInspectorForm } from './formHarness';
import { createIssue, mcpCallSchema } from './mcpFixtures';

type Handler = (init: { params?: unknown; body?: unknown }) => unknown;

const PATTERN = '^[a-z0-9][a-z0-9-]{0,62}$';

// Whether the user manages the connections, as a manager does, and is an
// admin, who alone adds a client credentials connection.
const access = vi.hoisted(() => ({ manages: true, admin: false }));
vi.mock('@/pages/connections/shared', async (importOriginal) => ({
  ...(await importOriginal<object>()),
  useConnectionAccess: () => ({ canTest: true, canManage: access.manages }),
}));

// The API that the field's dialogs call, by method and path.
const api = vi.hoisted(() => ({
  routes: {} as Record<string, Handler>,
  calls: [] as string[],
}));

/** A handler's answer that the client reports as an API error. */
class ApiFailure {
  constructor(
    readonly status: number,
    readonly error: { code: string; message: string }
  ) {}
}

vi.mock('@/hooks/api', async () => {
  const { default: useSWR } = await import('swr');
  const call =
    (method: string) =>
    async (path: string, init: { params?: unknown; body?: unknown }) => {
      const key = `${method} ${path}`;
      api.calls.push(key);
      const handler = api.routes[key];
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
  useAuth: () => ({ user: { role: 'manager' } }),
  useIsAdmin: () => access.admin,
}));
vi.mock('@/contexts/ConfigContext', () => ({
  useConfig: () => ({ authMode: 'builtin', connectionsEnabled: true }),
}));
// The editor's list is read again on request alone.
vi.mock('@/hooks/useConnectionAttention', async (importOriginal) => ({
  ...(await importOriginal<object>()),
  useConnectionAttentionChange: () => undefined,
}));

beforeEach(() => {
  access.manages = true;
  access.admin = false;
  api.routes = {};
  api.calls = [];
});

const connectionProperty: JSONSchema = {
  type: 'string',
  pattern: PATTERN,
  description: 'Name of the connection whose token the request carries.',
};

// The with blocks of an http.request, of an mcp.call and of a model step,
// as the form gets them: the tool of an mcp.call and the model of a model
// step tell them apart.
const httpSchema: JSONSchema = {
  type: 'object',
  properties: { url: { type: 'string' }, connection: connectionProperty },
};
const mcpSchema: JSONSchema = {
  type: 'object',
  properties: { tool: { type: 'string' }, connection: connectionProperty },
};
const modelSchema: JSONSchema = {
  type: 'object',
  properties: { model: { type: 'string' }, connection: connectionProperty },
};

const github = connectionHint({
  name: 'github',
  provider: ConnectionProviderName.oauth2,
  status: ConnectionStatus.connected,
  account: 'octocat',
  tools: { state: 'none' },
});
const drive = connectionHint({
  name: 'drive',
  provider: ConnectionProviderName.google,
  status: ConnectionStatus.needs_reconnect,
  statusReason: 'invalid_grant: Token has been expired or revoked.',
  account: 'ops@example.com',
  tools: { state: 'unread' },
});
const tracker = connectionHint({
  name: 'tracker',
  provider: ConnectionProviderName.mcp,
  status: ConnectionStatus.connected,
  tools: { state: 'unread' },
});
const claude = connectionHint({
  name: 'claude',
  provider: ConnectionProviderName.model,
  status: ConnectionStatus.connected,
  tools: { state: 'none' },
  grant: ConnectionGrant.api_key,
});

function ready(
  list: EditorConnectionHint[],
  workspace = 'ops'
): EditorConnections {
  return {
    state: 'ready',
    workspace,
    list,
    refresh: vi.fn(async () => undefined),
    readTools: vi.fn(),
  };
}

function renderField(
  formData: Record<string, unknown>,
  options: {
    schema?: JSONSchema;
    connections?: EditorConnections;
    disabled?: boolean;
    project?: string;
  } = {}
) {
  const schema = options.schema ?? httpSchema;
  return renderInspectorForm(schema, formData, {
    uiSchema: buildUiSchema(schema, PATTERN),
    connections: options.connections ?? ready([github, drive, tracker, claude]),
    disabled: options.disabled,
    project: options.project,
  });
}

/** The connections of the workspace, as the server lists them. */
interface Server {
  list: EditorConnectionHint[];
  /** Whether a read fails, which keeps the list that was read last. */
  fails?: boolean;
  /** Holds each read until it settles. */
  held?: Promise<void>;
}

/**
 * Renders the field over the connections of server, which the editor's
 * refresh reads again, as it reads the list of the workspace.
 */
function renderLive(
  formData: Record<string, unknown>,
  server: Server,
  schema = httpSchema
) {
  let shown = true;
  const refresh = vi.fn(async () => {
    await server.held;
    if (!server.fails && shown) {
      view.setConnections(listed());
    }
  });
  const listed = (): EditorConnections => ({
    state: 'ready',
    workspace: 'ops',
    list: server.list,
    refresh,
    readTools: vi.fn(),
  });
  const view = renderField(formData, { schema, connections: listed() });
  return {
    ...view,
    refresh,
    unmount: () => {
      shown = false;
      view.unmount();
    },
  };
}

function trigger() {
  return screen.getByRole('button', { name: /^connection/ });
}

function openList() {
  fireEvent.click(trigger());
  return screen.getByRole('listbox');
}

function optionNames(listbox: HTMLElement): string[] {
  return within(listbox)
    .getAllByRole('option')
    .map((option) => option.textContent ?? '');
}

/** Lets the dialogs give the focus back, which they do on a later task. */
async function settle() {
  await act(() => new Promise((resolve) => setTimeout(resolve, 0)));
}

const REDIRECT_URI = 'http://127.0.0.1:1/oauth/callback';

/**
 * Routes of the wizard and of a sign-in through a pasted redirect, whose
 * confirm calls confirmed. The consent popup opens as the page asks.
 */
function signInRoutes(confirmed: () => void) {
  vi.spyOn(window, 'open').mockReturnValue({
    opener: {},
    location: { href: '' },
    close: vi.fn(),
  } as unknown as Window);
  api.routes['GET /connection-providers'] = () => ({
    redirects: [
      {
        mode: ConnectionRedirectMode.paste,
        clientType: OAuthClientType.desktop,
        redirectUri: REDIRECT_URI,
      },
    ],
    providers: [
      ConnectionProviderName.google,
      ConnectionProviderName.mcp,
      ConnectionProviderName.oauth2,
    ].map((name) => ({ name, available: true, userScopes: [], services: [] })),
  });
  api.routes['GET /oauth-apps'] = () => ({ apps: [] });
  api.routes['GET /oauth-apps/{appId}'] = () => ({
    id: 'app-1',
    clientId: 'dagu',
    clientType: OAuthClientType.desktop,
  });
  api.routes['POST /connections/{name}/authorization'] = () => ({
    session: 's1',
    authorizationUrl: 'https://auth.example.com/authorize',
    mode: ConnectionRedirectMode.paste,
    redirectUri: REDIRECT_URI,
    clientId: 'dagu',
    expiresAt: '2026-11-28T10:10:00Z',
  });
  api.routes['POST /connections/{name}/authorization/complete'] = () =>
    undefined;
  api.routes['GET /connections/{name}/authorization'] = () => ({
    phase: ConnectionAuthorizationPhase.confirm,
    account: 'ops@example.com',
    probes: [],
  });
  api.routes['POST /connections/{name}/authorization/confirm'] = () => {
    confirmed();
    return {};
  };
}

/** Signs in through the open connect dialog and confirms the account. */
async function signIn(
  user: ReturnType<typeof userEvent.setup>,
  dialog: HTMLElement
) {
  await user.click(
    within(dialog).getByRole('button', { name: 'Open sign-in' })
  );
  await user.type(
    await within(dialog).findByLabelText('Address the popup ended on'),
    `${REDIRECT_URI}?code=c&state=s`
  );
  await user.click(within(dialog).getByRole('button', { name: 'Continue' }));
  await user.click(
    await within(dialog).findByRole('button', { name: 'Confirm account' })
  );
}

/** The MCP connection linear, as the server lists it. */
function linear(status: ConnectionStatus): EditorConnectionHint {
  return connectionHint({
    name: 'linear',
    provider: ConnectionProviderName.mcp,
    status,
    tools: { state: 'unread' },
    resource: 'https://mcp.example.com/mcp',
  });
}

/** Adds linear through the MCP wizard, up to its connect dialog. */
async function addLinear(
  user: ReturnType<typeof userEvent.setup>,
  server: Server
) {
  api.routes['POST /connections'] = () => {
    const added = linear(ConnectionStatus.pending);
    server.list = [...server.list, added];
    return added;
  };
  openList();
  await user.click(screen.getByRole('button', { name: 'New connection' }));
  const wizard = await screen.findByRole('dialog');
  await user.click(
    await within(wizard).findByRole('button', { name: /Any MCP server/ })
  );
  await user.type(within(wizard).getByLabelText('Name'), 'linear');
  await user.type(
    within(wizard).getByLabelText('MCP server URL'),
    'https://mcp.example.com/mcp'
  );
  await user.click(
    within(wizard).getByRole('button', { name: 'Create and sign in' })
  );
  return screen.findByRole('dialog', { name: 'Connect linear' });
}

/** An oauth2 app with a client secret and no sign-in. */
const reportsApp = {
  id: 'reports-app',
  name: 'Reports',
  provider: ConnectionProviderName.oauth2,
  kind: OAuthAppKind.byo,
  clientId: 'reports',
  clientType: OAuthClientType.web,
  agent: false,
  pkce: true,
  status: OAuthAppStatus.ok,
  clientSecretConfigured: true,
  endpoints: { tokenUrl: 'https://auth.example.com/token' },
  tokenAuth: OAuthTokenAuth.client_secret_basic,
  createdAt: '2026-11-01T00:00:00Z',
  updatedAt: '2026-11-01T00:00:00Z',
};

/** The client credentials connection reports, as the server lists it. */
function reports(
  status: ConnectionStatus,
  statusReason?: string
): EditorConnectionHint {
  return connectionHint({
    name: 'reports',
    provider: ConnectionProviderName.oauth2,
    status,
    statusReason,
    tools: { state: 'none' },
    app: reportsApp.id,
    grant: ConnectionGrant.client_credentials,
  });
}

/**
 * Adds reports through the OAuth2 wizard as an admin. The server answers
 * the create with created, which fetched the client's token or not.
 */
async function addReports(
  user: ReturnType<typeof userEvent.setup>,
  server: Server,
  created: EditorConnectionHint
) {
  access.admin = true;
  signInRoutes(() => undefined);
  api.routes['GET /oauth-apps'] = () => ({ apps: [reportsApp] });
  api.routes['POST /connections'] = () => {
    server.list = [...server.list, created];
    return created;
  };
  openList();
  await user.click(screen.getByRole('button', { name: 'New connection' }));
  const wizard = await screen.findByRole('dialog');
  await user.click(
    await within(wizard).findByRole('button', { name: /Custom OAuth2/ })
  );
  await user.click(
    await within(wizard).findByRole('radio', { name: /Reports/ })
  );
  await user.click(within(wizard).getByRole('button', { name: 'Next' }));
  await user.type(within(wizard).getByLabelText('Name'), 'reports');
  await user.type(within(wizard).getByLabelText('Scopes'), 'read');
  await user.type(
    within(wizard).getByLabelText('Bound hosts'),
    'api.example.com'
  );
  await user.click(within(wizard).getByRole('button', { name: 'Create' }));
  await settle();
}

/**
 * Lets the authorization server refuse this server's Client ID Metadata
 * Document, as a sign-in of linear then reports.
 */
function refuseCIMD() {
  api.routes['GET /oauth-apps/{appId}'] = () => ({
    id: 'app-1',
    kind: OAuthAppKind.cimd,
    clientId: 'https://dagu.example.com/oauth/client-metadata.json',
    clientType: OAuthClientType.desktop,
  });
  api.routes['POST /connections/{name}/authorization/complete'] = () =>
    new ApiFailure(400, { code: 'bad_request', message: 'consent failed' });
  api.routes['GET /connections/{name}/authorization'] = () => ({
    phase: ConnectionAuthorizationPhase.failed,
    reason:
      'invalid_client: The authorization server refused this server’s Client ID Metadata Document.',
  });
  api.routes['GET /connections/{name}'] = () =>
    linear(ConnectionStatus.pending);
}

/** Signs in through the connect dialog until the session fails. */
async function failSignIn(
  user: ReturnType<typeof userEvent.setup>,
  dialog: HTMLElement
) {
  await user.click(
    within(dialog).getByRole('button', { name: 'Open sign-in' })
  );
  await user.type(
    await within(dialog).findByLabelText('Address the popup ended on'),
    `${REDIRECT_URI}?error=invalid_client&state=s`
  );
  await user.click(within(dialog).getByRole('button', { name: 'Continue' }));
  await within(dialog).findByText(/Signing in failed: invalid_client/);
}

describe('ConnectionField', () => {
  // An http.request sends the token to bound hosts: an mcp connection's
  // token is for its MCP server alone, and a model connection holds a key.
  it('lists the connections that the field can use', () => {
    renderField({});
    const listbox = openList();

    expect(optionNames(listbox)).toEqual([
      'githubOAuth2 · octocatConnected',
      'driveGoogle Workspace · ops@example.comNeeds reconnect',
    ]);
  });

  it('lists the mcp connections in an mcp.call', () => {
    renderField({}, { schema: mcpSchema });

    expect(optionNames(openList())).toEqual([
      'githubOAuth2 · octocatConnected',
      'driveGoogle Workspace · ops@example.comNeeds reconnect',
      'trackerMCP serverConnected',
    ]);
  });

  it('sets the picked connection', () => {
    const { onChange } = renderField({ url: 'https://api.github.com' });
    fireEvent.click(
      within(openList()).getByRole('option', { name: /^github/ })
    );

    expect(onChange.mock.lastCall?.[0]).toEqual({
      url: 'https://api.github.com',
      connection: 'github',
    });
    expect(screen.queryByRole('listbox')).toBeNull();
    expect(trigger()).toHaveTextContent('github');
    expect(trigger()).toHaveFocus();
  });

  it('finds a connection by its account', () => {
    renderField({});
    openList();
    fireEvent.change(
      screen.getByRole('combobox', { name: 'Search connections' }),
      { target: { value: 'OPS@' } }
    );

    expect(optionNames(screen.getByRole('listbox'))).toEqual([
      'driveGoogle Workspace · ops@example.comNeeds reconnect',
    ]);
  });

  it('is used from the keyboard', () => {
    const { onChange } = renderField({ connection: 'github' });
    fireEvent.keyDown(trigger(), { key: 'ArrowDown' });
    const search = screen.getByRole('combobox', { name: 'Search connections' });
    expect(search).toHaveFocus();
    // The list opens on the current connection.
    expect(
      screen.getByRole('option', { name: /^github/, selected: true })
    ).toBeInTheDocument();

    fireEvent.keyDown(search, { key: 'ArrowDown' });
    fireEvent.keyDown(search, { key: 'Enter' });
    expect(onChange.mock.lastCall?.[0]).toEqual({ connection: 'drive' });

    fireEvent.keyDown(trigger(), { key: 'ArrowDown' });
    fireEvent.keyDown(
      screen.getByRole('combobox', { name: 'Search connections' }),
      { key: 'Escape' }
    );
    expect(screen.queryByRole('listbox')).toBeNull();
    expect(trigger()).toHaveFocus();
  });

  it('offers to reconnect a connection that needs it', () => {
    renderField({ connection: 'drive' });

    expect(trigger()).toHaveTextContent('Needs reconnect');
    expect(
      screen.getByRole('button', { name: 'Reconnect drive' })
    ).toBeEnabled();
    expect(
      screen.getByRole('link', { name: 'Open connection drive' })
    ).toHaveAttribute('href', '/connections/drive?workspace=ops');
    // The trigger is described by why its connection needs a reconnect.
    expect(trigger()).toHaveAccessibleDescription(
      /invalid_grant: Token has been expired or revoked\./
    );
  });

  // A broken connection is removed and added again on its page.
  it('links a broken connection to its page alone', () => {
    renderField(
      { connection: 'drive' },
      {
        connections: ready([{ ...drive, status: ConnectionStatus.broken }]),
      }
    );

    expect(screen.queryByRole('button', { name: 'Reconnect drive' })).toBeNull();
    expect(
      screen.getByRole('link', { name: 'Open the connection to fix it' })
    ).toHaveAttribute('href', '/connections/drive?workspace=ops');
  });

  // The actions belong to the picker: a press on one while the list is
  // open keeps the focus, so the list stays and the action does not move
  // under the click.
  it('keeps the actions above the open list and its click', () => {
    renderField({ connection: 'drive' });
    openList();
    const reconnect = screen.getByRole('button', { name: 'Reconnect drive' });
    const search = screen.getByRole('combobox', { name: 'Search connections' });

    expect(fireEvent.mouseDown(reconnect)).toBe(false);
    expect(search).toHaveFocus();
    expect(
      reconnect.compareDocumentPosition(search) &
        Node.DOCUMENT_POSITION_FOLLOWING
    ).toBeTruthy();
  });

  // A new tab takes the project that the link names, not the one that
  // another tab selected last.
  it("links to the connection pages of the editor's project", () => {
    renderField({ connection: 'drive' }, { project: 'alpha' });
    expect(
      screen.getByRole('link', { name: 'Open connection drive' })
    ).toHaveAttribute('href', '/connections/drive?workspace=ops&project=alpha');
  });

  // Connecting needs a manager: a developer reads the list but cannot fix
  // a connection or add one, and is told who can.
  it('offers no action to a user who cannot manage connections', () => {
    access.manages = false;
    const view = renderField({ connection: 'drive' });
    expect(trigger()).toHaveTextContent('Needs reconnect');
    expect(screen.queryByRole('button', { name: 'Reconnect drive' })).toBeNull();
    expect(screen.queryByRole('link')).toBeNull();
    expect(
      screen.getByText(
        'Only a manager of this workspace adds or reconnects connections.'
      )
    ).toBeInTheDocument();

    view.unmount();
    renderField({}, { connections: ready([tracker, claude]) });
    openList();
    expect(
      screen.getByText(/No connection that this field can use yet\./)
    ).toHaveTextContent(
      'Only a manager of this workspace adds or reconnects connections.'
    );
    expect(screen.queryByRole('button', { name: 'New connection' })).toBeNull();
  });

  it('cuts a long name short and shows it whole on hover', () => {
    const name = `${'very-long-name-'.repeat(4)}api`;
    renderField(
      { connection: name },
      { connections: ready([{ ...github, name }]) }
    );

    expect(within(trigger()).getByTitle(name)).toHaveTextContent(name);
  });

  it.each([
    ['a name that the list lacks', 'gone', 'Unknown connection'],
    ['a connection of another provider', 'tracker', 'Not for this field'],
  ])('keeps %s, marked', (_, name, mark) => {
    const { onChange } = renderField({ connection: name });

    expect(trigger()).toHaveTextContent(name);
    expect(trigger()).toHaveTextContent(mark);
    const listbox = openList();
    expect(optionNames(listbox)[0]).toContain(mark);
    // Picking the value as it is changes nothing.
    fireEvent.click(within(listbox).getAllByRole('option')[0]!);
    expect(onChange).not.toHaveBeenCalled();
    expect(trigger()).toHaveTextContent(name);
  });

  it('takes a valid name that the list lacks', () => {
    const { onChange } = renderField({});
    openList();
    const search = screen.getByRole('combobox', { name: 'Search connections' });
    fireEvent.change(search, { target: { value: 'Not Valid' } });
    expect(screen.queryByRole('option')).toBeNull();
    expect(screen.getByText('No matching connections')).toBeInTheDocument();

    fireEvent.change(search, { target: { value: 'new-api' } });
    fireEvent.click(
      screen.getByRole('option', { name: 'Use the name new-api' })
    );
    expect(onChange.mock.lastCall?.[0]).toEqual({ connection: 'new-api' });
  });

  it('clears the value', () => {
    const { onChange } = renderField({ url: 'x', connection: 'github' });
    fireEvent.click(
      screen.getByRole('button', { name: 'Clear the connection' })
    );

    expect(onChange.mock.lastCall?.[0]).toEqual({ url: 'x' });
    expect(trigger()).toHaveTextContent('Choose a connection');
    expect(trigger()).toHaveFocus();
  });

  it('says when no connection fits and offers to add one', () => {
    renderField({}, { connections: ready([tracker, claude]) });
    openList();

    expect(
      screen.getByText('No connection that this field can use yet.')
    ).toBeInTheDocument();
    expect(
      screen.getByRole('button', { name: 'New connection' })
    ).toBeEnabled();
  });

  // No wizard adds a model connection: the CLI does, where the DAG reads
  // its connections. A command without its owner would add the connection
  // to the global workspace, or to the project that the shell addresses.
  it.each([
    ['its workspace', 'ops', undefined, ' --workspace ops'],
    ['the global workspace', 'global', undefined, ''],
    ['its project', 'global', 'alpha', ' --project alpha'],
  ])(
    'tells how to add a model connection in %s',
    (_, workspace, project, flag) => {
      renderField(
        {},
        {
          schema: modelSchema,
          connections: ready([github, tracker], workspace),
          project,
        }
      );
      openList();

      expect(
        screen.getByText('No connection that this field can use yet.')
      ).toBeVisible();
      expect(
        screen.getByText(/Add a model connection with/).closest('p')
      ).toHaveTextContent(
        `Add a model connection with dagu connection add model${flag}.`
      );
      expect(
        screen.queryByRole('button', { name: 'New connection' })
      ).toBeNull();
    }
  );

  it('tells how to add another model connection', () => {
    renderField({}, { schema: modelSchema });
    const listbox = openList();

    expect(optionNames(listbox)).toEqual(['claudeModel APIConnected']);
    expect(
      screen.getByText(/Add a model connection with/).closest('p')
    ).toHaveTextContent(
      'Add a model connection with dagu connection add model --workspace ops.'
    );
  });

  // The wizard offers only the providers whose connections the field can
  // use, so a new connection is never one that the field refuses.
  it.each([
    [httpSchema, ['Google Workspace', 'Custom OAuth2']],
    [mcpSchema, ['Google Workspace', 'Any MCP server', 'Custom OAuth2']],
  ])('offers the providers that the field can use', async (schema, tiles) => {
    const user = userEvent.setup();
    signInRoutes(() => undefined);
    renderField({}, { schema });
    openList();
    await user.click(screen.getByRole('button', { name: 'New connection' }));
    const wizard = await screen.findByRole('dialog');

    const offered = await within(wizard).findAllByRole('button', {
      name: /Google Workspace|Any MCP server|Custom OAuth2/,
    });
    expect(
      offered.map((tile) =>
        ['Google Workspace', 'Any MCP server', 'Custom OAuth2'].find((name) =>
          tile.textContent?.startsWith(name)
        )
      )
    ).toEqual(tiles);
  });

  // The wizard and the sign-in run over the editor. The list is read again
  // once the connection is added and once it signs in, and the field takes
  // the connection when the list shows it connected.
  it('adds a connection, signs it in and sets it', async () => {
    const user = userEvent.setup();
    const server = { list: [github, tracker] };
    signInRoutes(() => {
      server.list = [github, tracker, linear(ConnectionStatus.connected)];
    });
    const { onChange, refresh } = renderLive({}, server, mcpSchema);

    const connect = await addLinear(user, server);
    await signIn(user, connect);

    expect(
      await within(connect).findByText('linear is connected.')
    ).toBeVisible();
    expect(refresh).toHaveBeenCalledTimes(2);
    expect(onChange.mock.lastCall?.[0]).toEqual({ connection: 'linear' });
    // The starter DAGs, which open another DAG, are not offered.
    expect(api.calls).not.toContain('GET /connection-templates');

    await user.keyboard('{Escape}');
    await settle();
    expect(screen.queryByRole('dialog')).toBeNull();
    expect(trigger()).toHaveTextContent('linear');
    expect(trigger()).toHaveTextContent('Connected');
    expect(trigger()).toHaveFocus();
    expect(refresh).toHaveBeenCalledTimes(2);
  });

  // A sign-in that is cancelled keeps the connection, pending: the field
  // stays as it was, says so, and takes the connection once it signs in
  // from there.
  it('keeps a connection whose sign-in is cancelled unset', async () => {
    const user = userEvent.setup();
    const server: Server = { list: [github, tracker] };
    signInRoutes(() => {
      server.list = [github, tracker, linear(ConnectionStatus.connected)];
    });
    const { onChange, refresh } = renderLive(
      { connection: 'tracker' },
      server,
      mcpSchema
    );

    const connect = await addLinear(user, server);
    await user.click(within(connect).getByRole('button', { name: 'Cancel' }));
    await settle();

    expect(screen.queryByRole('dialog')).toBeNull();
    expect(refresh).toHaveBeenCalledTimes(1);
    expect(onChange).not.toHaveBeenCalled();
    expect(trigger()).toHaveTextContent('tracker');
    expect(trigger()).toHaveFocus();
    expect(
      screen.getByText('linear was added but is not connected yet.')
    ).toBeVisible();
    // The focus is back on the trigger, which the notice describes.
    expect(trigger()).toHaveAccessibleDescription(
      /linear was added but is not connected yet\./
    );
    expect(optionNames(openList())).toContain('linearMCP serverNot connected');

    await user.click(screen.getByRole('button', { name: 'Connect linear' }));
    const again = await screen.findByRole('dialog', { name: 'Connect linear' });
    await signIn(user, again);
    expect(
      await within(again).findByText('linear is connected.')
    ).toBeVisible();
    expect(onChange.mock.lastCall?.[0]).toEqual({ connection: 'linear' });
    expect(
      screen.queryByText('linear was added but is not connected yet.')
    ).toBeNull();
  });

  // A read that fails after the create leaves the field as it was, since
  // the list would show the connection as unknown, and offers to read it
  // again.
  it('reads the list again for an added connection that it lacks', async () => {
    const user = userEvent.setup();
    const server: Server = { list: [github], fails: true };
    const { onChange, refresh } = renderLive({}, server);

    await addReports(user, server, reports(ConnectionStatus.connected));

    expect(
      await screen.findByText('reports was added but is not listed yet.')
    ).toBeVisible();
    expect(onChange).not.toHaveBeenCalled();
    expect(trigger()).toHaveTextContent('Choose a connection');

    server.fails = false;
    await user.click(screen.getByRole('button', { name: 'Try again' }));
    expect(await within(trigger()).findByText('reports')).toBeVisible();
    expect(onChange.mock.lastCall?.[0]).toEqual({ connection: 'reports' });
    expect(refresh).toHaveBeenCalledTimes(2);
    expect(trigger()).toHaveFocus();
  });

  // A client credentials connection fetches its token as it is added, so
  // the field takes it at once, and says so to a screen reader.
  it('sets a client credentials connection once it is added', async () => {
    const user = userEvent.setup();
    const server: Server = { list: [github] };
    const { onChange, refresh } = renderLive({}, server);

    await addReports(user, server, reports(ConnectionStatus.connected));

    expect(await within(trigger()).findByText('reports')).toBeVisible();
    expect(onChange.mock.lastCall?.[0]).toEqual({ connection: 'reports' });
    expect(refresh).toHaveBeenCalledTimes(1);
    expect(screen.queryByRole('dialog')).toBeNull();
    expect(trigger()).toHaveFocus();
    expect(screen.getByRole('status')).toHaveTextContent(
      'reports is connected.'
    );
    expect(api.calls).not.toContain('POST /connections/{name}/token');
  });

  // The server keeps a client credentials connection whose first token
  // fetch failed, pending with the reason: as a cancelled sign-in does, it
  // stays unset until a fetch works.
  it('keeps a client credentials connection without a token unset', async () => {
    const user = userEvent.setup();
    const server: Server = { list: [github] };
    const { onChange } = renderLive({}, server);

    await addReports(
      user,
      server,
      reports(
        ConnectionStatus.pending,
        'invalid_client: The client secret is wrong.'
      )
    );

    expect(
      await screen.findByText('reports was added but is not connected yet.')
    ).toBeVisible();
    expect(
      screen.getByText('invalid_client: The client secret is wrong.')
    ).toBeVisible();
    expect(onChange).not.toHaveBeenCalled();

    api.routes['POST /connections/{name}/token'] = () => {
      server.list = [github, reports(ConnectionStatus.connected)];
      return {};
    };
    await user.click(screen.getByRole('button', { name: 'Connect reports' }));
    expect(await within(trigger()).findByText('reports')).toBeVisible();
    expect(onChange.mock.lastCall?.[0]).toEqual({ connection: 'reports' });
  });

  // A connection added under the name that the field already holds is the
  // field's own value, so the line of the value alone offers to connect it.
  it('shows one line for an added connection that the field names', async () => {
    const user = userEvent.setup();
    const server: Server = { list: [github] };
    renderLive({ connection: 'reports' }, server);

    await addReports(
      user,
      server,
      reports(
        ConnectionStatus.pending,
        'invalid_client: The client secret is wrong.'
      )
    );

    expect(
      await screen.findAllByRole('button', { name: 'Connect reports' })
    ).toHaveLength(1);
    expect(
      screen.getAllByText('invalid_client: The client secret is wrong.')
    ).toHaveLength(1);
    expect(
      screen.queryByText('reports was added but is not connected yet.')
    ).toBeNull();

    api.routes['POST /connections/{name}/token'] = () => {
      server.list = [github, reports(ConnectionStatus.connected)];
      return {};
    };
    await user.click(screen.getByRole('button', { name: 'Connect reports' }));
    expect(await within(trigger()).findByText('Connected')).toBeVisible();
    expect(screen.queryByRole('button', { name: 'Connect reports' })).toBeNull();
  });

  // The field takes an added connection only while it keeps the value that
  // it had: a pick made while the list is read wins.
  it('keeps a connection picked while the list is read', async () => {
    const user = userEvent.setup();
    let release: () => void = () => undefined;
    const server: Server = {
      list: [github],
      held: new Promise((resolve) => (release = resolve)),
    };
    const { onChange } = renderLive({}, server);

    await addReports(user, server, reports(ConnectionStatus.connected));
    expect(screen.getByText('Loading connections…')).toBeVisible();
    fireEvent.click(
      within(openList()).getByRole('option', { name: /^github/ })
    );
    await act(async () => release());

    expect(onChange.mock.calls).toEqual([[{ connection: 'github' }]]);
    expect(screen.queryByText(/reports was added/)).toBeNull();
  });

  // The form of another step, or a closed inspector, has no say in it.
  it('sets nothing once the form of the step is gone', async () => {
    const user = userEvent.setup();
    let release: () => void = () => undefined;
    const server: Server = {
      list: [github],
      held: new Promise((resolve) => (release = resolve)),
    };
    const view = renderLive({}, server);

    await addReports(user, server, reports(ConnectionStatus.connected));
    view.unmount();
    await act(async () => release());
    const other = renderField({}, { connections: ready(server.list) });

    expect(view.onChange).not.toHaveBeenCalled();
    expect(other.onChange).not.toHaveBeenCalled();
    expect(trigger()).toHaveTextContent('Choose a connection');
  });

  // A refused CIMD client is replaced by a DCR one, as on the connection
  // page; the list is read again for the new client.
  it('reads the list again once the client is replaced', async () => {
    const user = userEvent.setup();
    const server: Server = { list: [github, tracker] };
    signInRoutes(() => undefined);
    refuseCIMD();
    const { refresh } = renderLive({}, server, mcpSchema);

    const connect = await addLinear(user, server);
    await failSignIn(user, connect);
    api.routes['DELETE /connections/{name}'] = () => undefined;
    api.routes['POST /connections'] = () => linear(ConnectionStatus.pending);
    await user.click(
      within(connect).getByRole('button', { name: 'Add again with DCR' })
    );

    expect(
      await within(connect).findByRole('button', { name: 'Open sign-in' })
    ).toBeEnabled();
    expect(refresh).toHaveBeenCalledTimes(2);
  });

  // A connection removed for a new client that could not be added again is
  // gone: the field says nothing more of it.
  it('drops an added connection that is removed', async () => {
    const user = userEvent.setup();
    const server: Server = { list: [github, tracker] };
    signInRoutes(() => undefined);
    refuseCIMD();
    const { onChange, refresh } = renderLive(
      { connection: 'tracker' },
      server,
      mcpSchema
    );

    const connect = await addLinear(user, server);
    await failSignIn(user, connect);
    api.routes['DELETE /connections/{name}'] = () => {
      server.list = [github, tracker];
      return undefined;
    };
    api.routes['POST /connections'] = () =>
      new ApiFailure(400, {
        code: 'bad_request',
        message: 'offers no dynamic client registration',
      });
    await user.click(
      within(connect).getByRole('button', { name: 'Add again with DCR' })
    );
    await within(connect).findByText(/linear was removed/);
    await user.click(within(connect).getByRole('button', { name: 'Cancel' }));
    await settle();

    expect(screen.queryByRole('dialog')).toBeNull();
    expect(refresh).toHaveBeenCalledTimes(2);
    expect(screen.queryByText(/linear was added/)).toBeNull();
    expect(onChange).not.toHaveBeenCalled();
    expect(optionNames(openList())).not.toContain(
      'linearMCP serverNot connected'
    );
  });

  it('reconnects a connection and reads its status again', async () => {
    const user = userEvent.setup();
    const server: Server = { list: [github, drive] };
    signInRoutes(() => {
      server.list = [github, { ...drive, status: ConnectionStatus.connected }];
    });
    const { onChange, refresh } = renderLive({ connection: 'drive' }, server);

    await user.click(screen.getByRole('button', { name: 'Reconnect drive' }));
    const dialog = await screen.findByRole('dialog', {
      name: 'Reconnect drive',
    });
    await signIn(user, dialog);
    expect(
      await within(dialog).findByText('drive is connected.')
    ).toBeVisible();
    await user.keyboard('{Escape}');
    await settle();

    expect(refresh).toHaveBeenCalledTimes(1);
    expect(onChange).not.toHaveBeenCalled();
    expect(trigger()).toHaveTextContent('Connected');
    expect(screen.queryByRole('button', { name: 'Reconnect drive' })).toBeNull();
    expect(trigger()).toHaveFocus();
  });

  // A client credentials connection has no account to sign in: it fetches
  // the client's token again, in place.
  it('fetches the token of a client credentials connection', async () => {
    const user = userEvent.setup();
    const server: Server = { list: [reports(ConnectionStatus.pending)] };
    api.routes['POST /connections/{name}/token'] = () =>
      new ApiFailure(502, {
        code: 'bad_gateway',
        message: 'The token endpoint refused the client.',
      });
    const { refresh } = renderLive({ connection: 'reports' }, server);

    await user.click(screen.getByRole('button', { name: 'Connect reports' }));
    expect(await screen.findByRole('alert')).toHaveTextContent(
      'The token endpoint refused the client.'
    );
    expect(refresh).not.toHaveBeenCalled();
    expect(trigger()).toHaveFocus();

    api.routes['POST /connections/{name}/token'] = () => {
      server.list = [reports(ConnectionStatus.connected)];
      return {};
    };
    await user.click(screen.getByRole('button', { name: 'Connect reports' }));

    expect(await within(trigger()).findByText('Connected')).toBeVisible();
    expect(refresh).toHaveBeenCalledTimes(1);
    expect(screen.queryByRole('alert')).toBeNull();
    expect(screen.getByRole('status')).toHaveTextContent(
      'reports is connected.'
    );
  });

  it('shows the value of a read-only form without actions', () => {
    const view = renderField({ connection: 'github' }, { disabled: true });

    expect(trigger()).toBeDisabled();
    expect(trigger()).toHaveTextContent('github');
    expect(
      screen.queryByRole('button', { name: 'Clear the connection' })
    ).toBeNull();

    view.unmount();
    renderField({ connection: 'drive' }, { disabled: true });
    expect(screen.queryByRole('button', { name: 'Reconnect drive' })).toBeNull();
    expect(
      screen.getByRole('link', { name: 'Open the connection to fix it' })
    ).toHaveAttribute('href', '/connections/drive?workspace=ops');
  });

  // Without the list, the field takes any name as text, as before.
  it.each<EditorConnections>([
    { state: 'unavailable' },
    { state: 'failed', refresh: vi.fn(async () => undefined) },
  ])('takes text while the list is $state', (connections) => {
    const { onChange } = renderField({ connection: 'github' }, { connections });
    const input = screen.getByRole('textbox', { name: 'connection' });
    expect(input).toHaveValue('github');

    fireEvent.change(input, { target: { value: 'other' } });
    expect(onChange.mock.lastCall?.[0]).toEqual({ connection: 'other' });
    fireEvent.change(input, { target: { value: '' } });
    expect(onChange.mock.lastCall?.[0]).toEqual({});
  });

  it('reads a list that failed again', async () => {
    let read: () => void = () => undefined;
    const refresh = vi.fn(
      () => new Promise<void>((resolve) => (read = resolve))
    );
    renderField(
      { connection: 'github' },
      { connections: { state: 'failed', refresh } }
    );
    expect(
      screen.getByText("Couldn't load the connections.")
    ).toBeInTheDocument();

    const again = screen.getByRole('button', { name: 'Try again' });
    fireEvent.click(again);
    fireEvent.click(again);
    expect(refresh).toHaveBeenCalledTimes(1);
    expect(again).toHaveAttribute('aria-disabled', 'true');
    await act(async () => read());
    expect(again).not.toHaveAttribute('aria-disabled');
  });

  // Try again leaves with the failed list: the picker that replaces the
  // text box takes its focus, rather than the page.
  it('gives the focus of Try again to the picker', async () => {
    const user = userEvent.setup();
    const refresh = vi.fn(async () => view.setConnections(ready([github])));
    const view = renderField(
      { connection: 'github' },
      { connections: { state: 'failed', refresh } }
    );

    screen.getByRole('button', { name: 'Try again' }).focus();
    await user.keyboard('{Enter}');

    expect(trigger()).toHaveTextContent('Connected');
    expect(trigger()).toHaveFocus();
  });

  it('shows the text of a read-only form without the list', () => {
    renderField(
      { connection: 'github' },
      { connections: { state: 'unavailable' }, disabled: true }
    );

    expect(screen.getByRole('textbox', { name: 'connection' })).toBeDisabled();
  });

  // A loading list ends ready or failed: a text box in the meantime would
  // be replaced under the cursor.
  it('waits while the list loads', () => {
    const view = renderField(
      { connection: 'github' },
      { connections: { state: 'loading' } }
    );
    expect(trigger()).toBeDisabled();
    expect(trigger()).toHaveTextContent('github');
    expect(screen.queryByRole('textbox', { name: 'connection' })).toBeNull();

    view.setConnections(ready([github]));
    expect(trigger()).toBeEnabled();
    expect(trigger()).toHaveTextContent('Connected');
  });

  // A list read again that failed is the list read before, which may be out
  // of date: the field says so, and reads it again on request.
  it('reads again a list whose read again failed', async () => {
    const refresh = vi.fn(async () => undefined);
    renderField(
      { connection: 'drive' },
      {
        connections: {
          state: 'ready',
          workspace: 'ops',
          list: [github, drive],
          readFailed: true,
          refresh,
          readTools: vi.fn(),
        },
      }
    );

    expect(trigger()).toHaveTextContent('drive');
    expect(screen.getByText("Couldn't load the connections.")).toBeVisible();
    fireEvent.click(screen.getByRole('button', { name: 'Try again' }));
    await settle();
    expect(refresh).toHaveBeenCalledTimes(1);
  });

  it('keeps the text box while it has the focus', () => {
    const view = renderField(
      { connection: 'git' },
      { connections: { state: 'failed', refresh: vi.fn() } }
    );
    const input = screen.getByRole('textbox', { name: 'connection' });
    fireEvent.focus(input);

    view.setConnections(ready([github]));
    expect(screen.getByRole('textbox', { name: 'connection' })).toBe(input);

    fireEvent.blur(input);
    expect(screen.queryByRole('textbox', { name: 'connection' })).toBeNull();
    expect(trigger()).toHaveTextContent('Unknown connection');
  });
});

// The editor's own list and tools, read through the API, under the fields
// of an mcp.call.
describe('ConnectionField in an mcp.call', () => {
  const useOps = () => useEditorConnections('ops', 'local', null);

  function renderCall(
    formData: Record<string, unknown>,
    server: Server,
    tools: Handler
  ) {
    api.routes['GET /connections'] = () => ({ connections: server.list });
    api.routes['GET /connections/{name}/tools'] = tools;
    return renderInspectorForm(mcpCallSchema, formData, {
      uiSchema: buildUiSchema(mcpCallSchema, PATTERN),
      useConnections: useOps,
    });
  }

  const listing = () => ({ servers: [{ server: '', tools: [createIssue] }] });
  const toolTrigger = () => screen.getByRole('button', { name: /^tool/ });

  // A connection added in place lists its tools for the call, without a
  // reload of the editor.
  it('lists the tools of a connection that it adds', async () => {
    const user = userEvent.setup();
    const server: Server = { list: [github] };
    signInRoutes(() => {
      server.list = [github, linear(ConnectionStatus.connected)];
    });
    renderCall({}, server, listing);
    await waitFor(() => expect(trigger()).toBeEnabled());

    const connect = await addLinear(user, server);
    await signIn(user, connect);
    expect(
      await within(connect).findByText('linear is connected.')
    ).toBeVisible();
    await user.keyboard('{Escape}');
    await settle();

    await waitFor(() => expect(toolTrigger()).toBeEnabled());
    await user.click(toolTrigger());
    await user.click(screen.getByRole('option', { name: /^create_issue/ }));
    expect(screen.getByLabelText(/^title/)).toBeInTheDocument();
  });

  // A reconnect reads the list again, and with it the tools that failed to
  // list.
  it('lists the tools again once it reconnects a connection', async () => {
    const user = userEvent.setup();
    const server: Server = { list: [linear(ConnectionStatus.needs_reconnect)] };
    let connected = false;
    signInRoutes(() => {
      connected = true;
      server.list = [linear(ConnectionStatus.connected)];
    });
    renderCall({ connection: 'linear', tool: 'create_issue' }, server, () =>
      connected
        ? listing()
        : new ApiFailure(409, {
            code: 'needs_reconnect',
            message: 'Reconnect linear.',
          })
    );
    expect(
      await screen.findByText("Couldn't list the tools of this connection.")
    ).toBeVisible();

    await user.click(screen.getByRole('button', { name: 'Reconnect linear' }));
    const dialog = await screen.findByRole('dialog', {
      name: 'Reconnect linear',
    });
    await signIn(user, dialog);
    expect(
      await within(dialog).findByText('linear is connected.')
    ).toBeVisible();
    await user.keyboard('{Escape}');
    await settle();

    expect(await screen.findByLabelText(/^title/)).toBeInTheDocument();
    expect(
      screen.queryByText("Couldn't list the tools of this connection.")
    ).toBeNull();
  });
});
