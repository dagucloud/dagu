// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { act, render, screen, waitFor, within } from '@testing-library/react';
import userEvent from '@/test/userEvent';
import React from 'react';
import { MemoryRouter, Route, Routes } from 'react-router-dom';
import { SWRConfig } from 'swr';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import {
  ConnectionAccess,
  ConnectionAuthorizationPhase,
  ConnectionGrant,
  ConnectionProviderName,
  ConnectionRedirectMode,
  ConnectionStatus,
  ConnectionToolCallResponseStatus,
  ErrorCode,
  OAuthAppKind,
  OAuthClientType,
  UserRole,
  type components,
} from '@/api/v1/schema';
import { AppBarContext } from '@/contexts/AppBarContext';
import {
  NamespaceContext,
  type NamespaceContextValue,
} from '@/contexts/NamespaceContext';
import ConnectionsPage from '..';
import ConnectionPage from '../ConnectionPage';

type Connection = components['schemas']['Connection'];
type Handler = (init: { params?: unknown; body?: unknown }) => unknown;

// The requests that DELETE .../authorization received.
let deletes: { params?: unknown }[] = [];

const mocks = vi.hoisted(() => ({
  routes: {} as Record<string, Handler>,
  events: [] as string[],
  role: 'manager',
  // The user's workspace grants; undefined gives the role in every one.
  workspaceAccess: undefined as
    | { all: boolean; grants: { workspace: string; role: string }[] }
    | undefined,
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
    mocks.events.push(key);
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
  useAuth: () => ({
    user: { role: mocks.role, workspaceAccess: mocks.workspaceAccess },
  }),
  useIsAdmin: () => mocks.role === 'admin',
  useCanWriteForWorkspace: () => true,
}));
vi.mock('@/contexts/ConfigContext', () => ({
  useConfig: () => ({ authMode: 'builtin' }),
}));

function connection(overrides: Partial<Connection> = {}): Connection {
  return {
    name: 'work',
    workspace: 'ops',
    provider: ConnectionProviderName.google,
    app: 'app-1',
    grant: ConnectionGrant.authorization_code,
    services: [
      { name: 'gmail', access: ConnectionAccess.read, missingScopes: [] },
    ],
    scopes: [],
    boundHosts: [],
    allowTokenExport: false,
    status: ConnectionStatus.connected,
    account: 'ops@example.com',
    grantedScopes: ['openid', 'email'],
    refreshTokenConfigured: true,
    createdAt: '2026-11-01T00:00:00Z',
    updatedAt: '2026-11-01T00:00:00Z',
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
            workspaces: [{ id: 'w1', name: 'ops' }],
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
  deletes = [];
  mocks.routes = {};
  mocks.events = [];
  mocks.role = UserRole.manager;
  mocks.workspaceAccess = undefined;
});

afterEach(() => {
  vi.useRealTimers();
  vi.restoreAllMocks();
});

const AUTHORIZATION_URL = 'https://accounts.google.com/o/oauth2/v2/auth?x=1';
const CALLBACK_URI = 'https://dagu.example.com/oauth/callback';

/** Routes for a reconnect of a web client in server callback mode. */
function serverCallbackRoutes(start: Handler = () => serverCallbackStart()) {
  mocks.routes['GET /connections/{name}'] = () => connection();
  mocks.routes['GET /connections/{name}/tools'] = () => ({ servers: [] });
  mocks.routes['GET /connection-providers'] = () => ({
    redirects: [
      {
        mode: ConnectionRedirectMode.server_callback,
        clientType: OAuthClientType.web,
        redirectUri: CALLBACK_URI,
      },
    ],
    providers: [],
  });
  mocks.routes['GET /oauth-apps/{appId}'] = () => ({
    id: 'app-1',
    clientId: 'web.apps.googleusercontent.com',
    clientType: OAuthClientType.web,
  });
  mocks.routes['POST /connections/{name}/authorization'] = start;
  mocks.routes['DELETE /connections/{name}/authorization'] = (init) => {
    deletes.push(init);
    return undefined;
  };
}

function serverCallbackStart() {
  return {
    session: 's1',
    authorizationUrl: AUTHORIZATION_URL,
    mode: ConnectionRedirectMode.server_callback,
    redirectUri: CALLBACK_URI,
    clientId: 'web.apps.googleusercontent.com',
    expiresAt: new Date(Date.now() + 10 * 60_000).toISOString(),
  };
}

function stubPopup() {
  const popup = { opener: {}, location: { href: '' }, close: vi.fn() };
  vi.spyOn(window, 'open').mockReturnValue(popup as unknown as Window);
  return popup;
}

/** How many times the dialog read the session's state. */
function reads(): number {
  return mocks.events.filter(
    (event) => event === 'GET /connections/{name}/authorization'
  ).length;
}

/** The session handles that DELETE .../authorization cancelled. */
function cancelled(): unknown[] {
  return deletes.map(
    (init) => (init.params as { query: { session: string } }).query.session
  );
}

async function openDialog(user: ReturnType<typeof userEvent.setup>) {
  renderAt('/connections/work?workspace=ops');
  await user.click(await screen.findByRole('button', { name: 'Reconnect' }));
  const dialog = await screen.findByRole('dialog');
  await within(dialog).findByText(CALLBACK_URI);
  return dialog;
}

describe('ConnectionsPage', () => {
  it('lists the workspace connections', async () => {
    mocks.routes['GET /connections'] = () => ({
      connections: [
        connection(),
        connection({
          name: 'mail',
          account: undefined,
          status: ConnectionStatus.needs_reconnect,
        }),
      ],
    });

    renderAt('/connections?workspace=ops');

    const link = await screen.findByRole('link', { name: 'work' });
    expect(link).toHaveAttribute('href', '/connections/work?workspace=ops');
    const row = link.closest('tr')!;
    expect(within(row).getByText('Google Workspace')).toBeVisible();
    expect(within(row).getByText('ops@example.com')).toBeVisible();
    expect(within(row).getByText('Connected')).toBeVisible();
    const other = screen.getByRole('link', { name: 'mail' }).closest('tr')!;
    expect(within(other).getByText('Needs reconnect')).toBeVisible();
  });

  // The time left is computed at render from the expiry the list carries,
  // with the boundary of the badge: a warning from two days before. Only a
  // connected connection counts down.
  it('shows the time left on a reported refresh token expiry', async () => {
    vi.useFakeTimers({ toFake: ['Date'] });
    const now = new Date('2026-11-29T12:00:00Z').getTime();
    vi.setSystemTime(now);
    const hour = 60 * 60_000;
    const at = (hours: number) => new Date(now + hours * hour).toISOString();
    mocks.routes['GET /connections'] = () => ({
      connections: [
        connection({ name: 'soon', refreshTokenExpiresAt: at(47) }),
        connection({ name: 'later', refreshTokenExpiresAt: at(49) }),
        connection({ name: 'ended', refreshTokenExpiresAt: at(-24) }),
        connection({
          name: 'broken',
          status: ConnectionStatus.needs_reconnect,
          refreshTokenExpiresAt: at(1),
        }),
        connection({ name: 'lasting' }),
      ],
    });

    renderAt('/connections?workspace=ops');

    const row = async (name: string) =>
      (await screen.findByRole('link', { name })).closest('tr')!;
    expect(
      within(await row('soon')).getByText('Sign-in ends in 2 days')
    ).toHaveClass('text-warning');
    expect(
      within(await row('later')).getByText('Sign-in ends in 2 days')
    ).not.toHaveClass('text-warning');
    expect(
      within(await row('ended')).getByText('Sign-in ended a day ago')
    ).toHaveClass('text-warning');
    expect(within(await row('broken')).queryByText(/Sign-in/)).toBeNull();
    expect(within(await row('lasting')).queryByText(/Sign-in/)).toBeNull();
  });
});

/** Namespaces on, with the user a manager of the selected namespace. */
const NAMESPACES_ON = {
  enabled: true,
  namespaces: [
    { name: 'default', displayName: 'Main', role: UserRole.manager },
  ],
  loaded: true,
  error: null,
  namespace: 'default',
  selectNamespace: vi.fn(),
  refresh: vi.fn(),
} as unknown as NamespaceContextValue;

// While namespaces are on, the page's namespace owns its connections: the
// workspace an older link names is ignored rather than refused by the API.
describe('Connections in a namespace', () => {
  it('lists the namespace connections from an older link', async () => {
    const queries: unknown[] = [];
    mocks.routes['GET /connections'] = ({ params }) => {
      queries.push((params as { query: unknown }).query);
      return { connections: [connection({ workspace: 'global' })] };
    };

    renderAt('/connections?workspace=ops', NAMESPACES_ON);

    expect(await screen.findByRole('link', { name: 'work' })).toBeVisible();
    expect(queries).toEqual([{ workspace: 'global', remoteNode: 'local' }]);
    expect(screen.queryByRole('combobox', { name: 'Workspace' })).toBeNull();

    await userEvent
      .setup()
      .click(screen.getByRole('button', { name: 'New connection' }));
    expect(
      await screen.findByText('The connection belongs to namespace Main.')
    ).toBeVisible();
  });

  it('opens a namespace connection from an older link', async () => {
    const queries: unknown[] = [];
    mocks.routes['GET /connections/{name}'] = ({ params }) => {
      queries.push((params as { query: unknown }).query);
      return connection({ workspace: 'global' });
    };
    mocks.routes['GET /connections/{name}/tools'] = () => ({ servers: [] });

    renderAt('/connections/work?workspace=ops', NAMESPACES_ON);

    expect(await screen.findByText('ops@example.com')).toBeVisible();
    expect(queries[0]).toEqual({ workspace: 'global', remoteNode: 'local' });
    expect(screen.queryByText('Workspace')).toBeNull();
    // The details name the namespace by its display name.
    expect(screen.getByText('Namespace').nextElementSibling).toHaveTextContent(
      'Main'
    );
  });
});

describe('ConnectionPage', () => {
  it('shows status, reason, and missing scopes to a viewer', async () => {
    mocks.role = UserRole.viewer;
    mocks.routes['GET /connections/{name}'] = () =>
      connection({
        status: ConnectionStatus.needs_reconnect,
        statusReason: 'invalid_grant: Token has been expired or revoked.',
        services: [
          {
            name: 'gmail',
            access: ConnectionAccess.write,
            missingScopes: ['https://www.googleapis.com/auth/gmail.modify'],
          },
        ],
      });

    renderAt('/connections/work?workspace=ops');

    expect(
      await screen.findByText(
        'invalid_grant: Token has been expired or revoked.'
      )
    ).toBeVisible();
    expect(screen.getByText('Needs reconnect')).toBeVisible();
    expect(
      screen.getByText('https://www.googleapis.com/auth/gmail.modify')
    ).toBeVisible();
    expect(screen.queryByRole('button', { name: 'Reconnect' })).toBeNull();
    expect(screen.queryByRole('button', { name: 'Remove' })).toBeNull();
  });

  // A model key and a static mcp token are the connection's own
  // credential, which neither a sign-in nor a token fetch replaces.
  it.each([
    [
      'a model key',
      {
        provider: ConnectionProviderName.model,
        grant: ConnectionGrant.api_key,
        status: ConnectionStatus.needs_reconnect,
      },
    ],
    [
      'a static mcp token',
      {
        provider: ConnectionProviderName.mcp,
        grant: ConnectionGrant.static,
        host: 'mcp.example.com',
        status: ConnectionStatus.pending,
      },
    ],
  ])('offers no connect to a connection with %s', async (_, overrides) => {
    mocks.routes['GET /connections/{name}'] = () =>
      connection({ app: '', services: [], account: undefined, ...overrides });

    renderAt('/connections/work?workspace=ops');

    expect(await screen.findByRole('button', { name: 'Remove' })).toBeVisible();
    expect(
      screen.queryByRole('button', { name: /^(Connect|Reconnect)$/ })
    ).toBeNull();
  });

  // A paste session on a desktop client: the popup opens before the start
  // request, the redirect URI and client ID show before consent, and the
  // pasted address leads to the account to confirm.
  it('reconnects through a pasted redirect', async () => {
    const user = userEvent.setup();
    const popup = { opener: {}, location: { href: '' }, close: vi.fn() };
    vi.spyOn(window, 'open').mockImplementation(() => {
      mocks.events.push('open');
      return popup as unknown as Window;
    });
    const redirectUri = 'http://127.0.0.1:1/oauth/callback';
    const clientId = '123-abc.apps.googleusercontent.com';
    let completed: unknown;
    let confirmed: unknown;
    mocks.routes['GET /connections/{name}'] = () => connection();
    mocks.routes['GET /connections/{name}/tools'] = () => ({ servers: [] });
    mocks.routes['GET /connection-providers'] = () => ({
      redirects: [
        { mode: ConnectionRedirectMode.loopback, clientType: 'desktop' },
        {
          mode: ConnectionRedirectMode.paste,
          clientType: OAuthClientType.desktop,
          redirectUri,
        },
      ],
      providers: [],
    });
    mocks.routes['GET /oauth-apps/{appId}'] = () => ({
      id: 'app-1',
      clientId,
      clientType: OAuthClientType.desktop,
    });
    mocks.routes['POST /connections/{name}/authorization'] = () => ({
      session: 's1',
      authorizationUrl: 'https://accounts.google.com/o/oauth2/v2/auth?x=1',
      mode: ConnectionRedirectMode.paste,
      redirectUri,
      clientId,
      expiresAt: '2026-11-28T10:10:00Z',
    });
    mocks.routes['POST /connections/{name}/authorization/complete'] = (
      init
    ) => {
      completed = init.body;
      return undefined;
    };
    mocks.routes['GET /connections/{name}/authorization'] = () => ({
      phase: ConnectionAuthorizationPhase.confirm,
      account: 'other@example.com',
      probes: [{ service: 'gmail', ok: true }],
    });
    mocks.routes['POST /connections/{name}/authorization/confirm'] = (init) => {
      confirmed = init.body;
      return connection();
    };

    renderAt('/connections/work?workspace=ops');
    await user.click(await screen.findByRole('button', { name: 'Reconnect' }));
    const dialog = await screen.findByRole('dialog');
    expect(await within(dialog).findByText(redirectUri)).toBeVisible();
    expect(within(dialog).getByText(clientId)).toBeVisible();
    expect(
      within(dialog).getByText(/the popup ends on a page that fails to load/)
    ).toBeVisible();

    mocks.events = [];
    await user.click(
      within(dialog).getByRole('button', { name: 'Open sign-in' })
    );
    await waitFor(() =>
      expect(popup.location.href).toBe(
        'https://accounts.google.com/o/oauth2/v2/auth?x=1'
      )
    );
    expect(mocks.events.slice(0, 2)).toEqual([
      'open',
      'POST /connections/{name}/authorization',
    ]);

    const pasted = `${redirectUri}?code=c&state=s`;
    await user.type(
      within(dialog).getByLabelText('Address the popup ended on'),
      pasted
    );
    await user.click(within(dialog).getByRole('button', { name: 'Continue' }));
    expect(await within(dialog).findByText('other@example.com')).toBeVisible();
    expect(completed).toEqual({ redirectUrl: pasted });
    expect(
      within(dialog).getByText(/This is not ops@example.com/)
    ).toBeVisible();

    await user.click(
      within(dialog).getByRole('button', { name: 'Confirm account' })
    );
    expect(await within(dialog).findByText('work is connected.')).toBeVisible();
    expect(confirmed).toEqual({ session: 's1' });
  });

  // The poll runs only while a server callback session waits, and ends
  // once the session reaches confirm.
  // Before sign-in, a web app on this host without a public URL shows the
  // localhost callback it recorded, where the server redirects, not the
  // callback at this page's origin.
  it('shows the recorded localhost callback to register', async () => {
    const recorded = 'http://localhost:8080/oauth/callback';
    const here = 'http://localhost:8081/oauth/callback';
    serverCallbackRoutes();
    mocks.routes['GET /connection-providers'] = () => ({
      appCallbacks: true,
      redirects: [
        {
          mode: ConnectionRedirectMode.server_callback,
          clientType: OAuthClientType.web,
          redirectUri: here,
        },
      ],
      providers: [],
    });
    mocks.routes['GET /oauth-apps/{appId}'] = () => ({
      id: 'app-1',
      clientId: 'web.apps.googleusercontent.com',
      clientType: OAuthClientType.web,
      callbackUri: recorded,
    });
    const user = userEvent.setup();
    renderAt('/connections/work?workspace=ops');
    await user.click(await screen.findByRole('button', { name: 'Reconnect' }));
    const dialog = await screen.findByRole('dialog');

    expect(await within(dialog).findByText(recorded)).toBeVisible();
    expect(within(dialog).queryByText(here)).toBeNull();
  });

  it('polls a server callback session until confirm', async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    const user = userEvent.setup({ advanceTimers: vi.advanceTimersByTime });
    stubPopup();
    serverCallbackRoutes();
    const phases = [
      { phase: ConnectionAuthorizationPhase.waiting },
      {
        phase: ConnectionAuthorizationPhase.confirm,
        account: 'ops@example.com',
      },
    ];
    let reads = 0;
    mocks.routes['GET /connections/{name}/authorization'] = () =>
      phases[Math.min(reads++, phases.length - 1)];

    const dialog = await openDialog(user);
    await user.click(
      within(dialog).getByRole('button', { name: 'Open sign-in' })
    );
    expect(
      await within(dialog).findByRole('button', { name: 'Copy sign-in link' })
    ).toBeVisible();

    await act(() => vi.advanceTimersByTimeAsync(2000));
    await act(() => vi.advanceTimersByTimeAsync(2000));
    expect(
      await within(dialog).findByRole('button', { name: 'Confirm account' })
    ).toBeVisible();
    expect(reads).toBe(2);
    await act(() => vi.advanceTimersByTimeAsync(10_000));
    expect(reads).toBe(2);

    await user.click(within(dialog).getByRole('button', { name: 'Cancel' }));
    await waitFor(() => expect(cancelled()).toEqual(['s1']));
  });

  it('cancels a waiting session on close', async () => {
    const user = userEvent.setup();
    stubPopup();
    serverCallbackRoutes();
    mocks.routes['GET /connections/{name}/authorization'] = () => ({
      phase: ConnectionAuthorizationPhase.waiting,
    });

    const dialog = await openDialog(user);
    await user.click(
      within(dialog).getByRole('button', { name: 'Open sign-in' })
    );
    await within(dialog).findByRole('button', { name: 'Copy sign-in link' });
    await user.click(within(dialog).getByRole('button', { name: 'Cancel' }));

    await waitFor(() => expect(cancelled()).toEqual(['s1']));
    expect(screen.queryByRole('dialog')).toBeNull();
  });

  // The start request returns after the dialog closed: its session is
  // cancelled, and the popup never reaches the consent page.
  it('cancels a session that starts after close', async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    const user = userEvent.setup({ advanceTimers: vi.advanceTimersByTime });
    const popup = stubPopup();
    let respond: (value: unknown) => void = () => {};
    serverCallbackRoutes(
      () =>
        new Promise((resolve) => {
          respond = resolve;
        })
    );

    const dialog = await openDialog(user);
    await user.click(
      within(dialog).getByRole('button', { name: 'Open sign-in' })
    );
    await user.click(within(dialog).getByRole('button', { name: 'Cancel' }));
    await act(async () => respond(serverCallbackStart()));

    await waitFor(() => expect(cancelled()).toEqual(['s1']));
    expect(popup.close).toHaveBeenCalled();
    expect(popup.location.href).toBe('');
    await act(() => vi.advanceTimersByTimeAsync(4000));
    expect(reads()).toBe(0);
  });

  // The cutoff runs on the browser's clock: a server whose expiresAt reads
  // as past here still gets polled, until 10 minutes after the start.
  it('ends a waiting session at its local deadline', async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    const user = userEvent.setup({ advanceTimers: vi.advanceTimersByTime });
    stubPopup();
    serverCallbackRoutes(() => ({
      ...serverCallbackStart(),
      expiresAt: new Date(Date.now() - 60 * 60_000).toISOString(),
    }));
    mocks.routes['GET /connections/{name}/authorization'] = () => ({
      phase: ConnectionAuthorizationPhase.waiting,
    });

    const dialog = await openDialog(user);
    await user.click(
      within(dialog).getByRole('button', { name: 'Open sign-in' })
    );
    await act(() => vi.advanceTimersByTimeAsync(4000));
    expect(reads()).toBe(2);
    expect(within(dialog).queryByText(/Signing in failed/)).toBeNull();

    await act(() => vi.advanceTimersByTimeAsync(10 * 60_000));
    expect(
      within(dialog).getByText('Signing in failed: expired')
    ).toBeVisible();
    expect(cancelled()).toEqual(['s1']);
    const total = reads();
    await act(() => vi.advanceTimersByTimeAsync(4000));
    expect(reads()).toBe(total);
  });

  it('ends the session on a refused read', async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    const user = userEvent.setup({ advanceTimers: vi.advanceTimersByTime });
    stubPopup();
    serverCallbackRoutes();

    const dialog = await openDialog(user);
    await user.click(
      within(dialog).getByRole('button', { name: 'Open sign-in' })
    );
    await act(() => vi.advanceTimersByTimeAsync(2000));
    expect(
      within(dialog).getByText(
        'Signing in failed: no route GET /connections/{name}/authorization'
      )
    ).toBeVisible();
    await act(() => vi.advanceTimersByTimeAsync(4000));
    expect(reads()).toBe(1);
  });

  // A confirm refused because the session ended reads the session again,
  // which offers another start.
  it('reads the session after a failed confirm', async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    const user = userEvent.setup({ advanceTimers: vi.advanceTimersByTime });
    stubPopup();
    serverCallbackRoutes();
    const phases = [
      {
        phase: ConnectionAuthorizationPhase.confirm,
        account: 'ops@example.com',
      },
      { phase: ConnectionAuthorizationPhase.failed, reason: 'expired' },
    ];
    let count = 0;
    mocks.routes['GET /connections/{name}/authorization'] = () =>
      phases[Math.min(count++, phases.length - 1)];

    const dialog = await openDialog(user);
    await user.click(
      within(dialog).getByRole('button', { name: 'Open sign-in' })
    );
    await act(() => vi.advanceTimersByTimeAsync(2000));
    await user.click(
      within(dialog).getByRole('button', { name: 'Confirm account' })
    );

    expect(
      await within(dialog).findByRole('button', { name: 'Try again' })
    ).toBeVisible();
    expect(
      within(dialog).getByText('Signing in failed: expired')
    ).toBeVisible();
  });

  // A confirm in flight may already have made the new tokens live, so the
  // dialog cannot be cancelled until it answers.
  it('keeps the dialog open while a confirm runs', async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    const user = userEvent.setup({ advanceTimers: vi.advanceTimersByTime });
    stubPopup();
    serverCallbackRoutes();
    mocks.routes['GET /connections/{name}/authorization'] = () => ({
      phase: ConnectionAuthorizationPhase.confirm,
      account: 'ops@example.com',
    });
    let respond: (value: unknown) => void = () => {};
    mocks.routes['POST /connections/{name}/authorization/confirm'] = () =>
      new Promise((resolve) => {
        respond = resolve;
      });

    const dialog = await openDialog(user);
    await user.click(
      within(dialog).getByRole('button', { name: 'Open sign-in' })
    );
    await act(() => vi.advanceTimersByTimeAsync(2000));
    await user.click(
      within(dialog).getByRole('button', { name: 'Confirm account' })
    );
    expect(
      within(dialog).getByRole('button', { name: 'Cancel' })
    ).toBeDisabled();

    await act(async () => respond(connection()));
    expect(await within(dialog).findByText('work is connected.')).toBeVisible();
    expect(cancelled()).toEqual([]);
  });

  // Done offers the starter DAGs, which become DAGs of the connection's
  // workspace.
  it('creates a DAG from a starter once connected', async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    const user = userEvent.setup({ advanceTimers: vi.advanceTimersByTime });
    stubPopup();
    serverCallbackRoutes();
    mocks.routes['GET /connections/{name}/authorization'] = () => ({
      phase: ConnectionAuthorizationPhase.confirm,
      account: 'ops@example.com',
    });
    mocks.routes['POST /connections/{name}/authorization/confirm'] = () =>
      connection();
    let templateQuery: unknown;
    mocks.routes['GET /connection-templates'] = (init) => {
      templateQuery = (init.params as { query: unknown }).query;
      return {
        templates: [
          {
            id: 'mcp-call',
            description: 'Call one tool',
            spec: 'steps:\n  - id: call\n    action: mcp.call\n    with:\n      connection: work\n      tool: t\n',
          },
        ],
      };
    };
    // The first create fails without an answer, as on a dropped network.
    mocks.routes['POST /dags'] = () => {
      throw new Error('network down');
    };

    const dialog = await openDialog(user);
    await user.click(
      within(dialog).getByRole('button', { name: 'Open sign-in' })
    );
    await act(() => vi.advanceTimersByTimeAsync(2000));
    await user.click(
      within(dialog).getByRole('button', { name: 'Confirm account' })
    );
    await user.click(
      await within(dialog).findByRole('button', { name: 'Create DAG' })
    );
    expect(templateQuery).toEqual({ connection: 'work', remoteNode: 'local' });
    await user.type(
      await screen.findByLabelText('Workflow name'),
      'ops-call{Enter}'
    );
    expect(await screen.findByText('Could not create the DAG.')).toBeVisible();
    expect(screen.getByLabelText('Workflow name')).toBeEnabled();

    let created: { name: string; spec?: string } | undefined;
    mocks.routes['POST /dags'] = (init) => {
      created = init.body as typeof created;
      return {};
    };
    await user.type(screen.getByLabelText('Workflow name'), '{Enter}');

    await waitFor(() => expect(created?.name).toBe('ops-call'));
    expect(created?.spec).toContain('connection: work');
    expect(created?.spec).toContain('workspace=ops');
  });

  it('links to sign-in when the popup is blocked', async () => {
    const user = userEvent.setup();
    vi.spyOn(window, 'open').mockReturnValue(null);
    serverCallbackRoutes();
    mocks.routes['GET /connections/{name}/authorization'] = () => ({
      phase: ConnectionAuthorizationPhase.waiting,
    });

    const dialog = await openDialog(user);
    await user.click(
      within(dialog).getByRole('button', { name: 'Open sign-in' })
    );

    expect(
      await within(dialog).findByText(/The browser blocked the popup/)
    ).toBeVisible();
    expect(
      within(dialog).getByRole('link', { name: 'Open sign-in page' })
    ).toHaveAttribute('href', AUTHORIZATION_URL);
  });
});

describe('Device code sign-in', () => {
  const VERIFICATION_URI = 'https://auth.example.com/device';

  // The start requests' bodies.
  let starts: unknown[] = [];

  /** Routes for a reconnect of a device_code connection on a public client. */
  function deviceCodeRoutes(start: Handler = () => deviceCodeStart()) {
    starts = [];
    mocks.routes['GET /connections/{name}'] = () =>
      connection({
        provider: ConnectionProviderName.oauth2,
        grant: ConnectionGrant.device_code,
        services: [],
      });
    mocks.routes['GET /connections/{name}/tools'] = () => ({ servers: [] });
    // Paste needs a desktop client, so no offer fits a public one.
    mocks.routes['GET /connection-providers'] = () => ({
      redirects: [
        {
          mode: ConnectionRedirectMode.paste,
          clientType: OAuthClientType.desktop,
          redirectUri: 'http://127.0.0.1:1/oauth/callback',
        },
      ],
      providers: [],
    });
    mocks.routes['GET /oauth-apps/{appId}'] = () => ({
      id: 'app-1',
      clientId: 'cli',
      clientType: OAuthClientType.public,
      endpoints: { deviceUrl: 'https://auth.example.com/device/code' },
    });
    mocks.routes['POST /connections/{name}/authorization'] = (init) => {
      starts.push(init.body);
      return start(init);
    };
    mocks.routes['DELETE /connections/{name}/authorization'] = (init) => {
      deletes.push(init);
      return undefined;
    };
  }

  function deviceCodeStart() {
    return {
      session: 's1',
      authorizationUrl: `${VERIFICATION_URI}?user_code=WDJB-MJHT`,
      mode: ConnectionRedirectMode.device_code,
      redirectUri: '',
      clientId: 'cli',
      expiresAt: new Date(Date.now() + 10 * 60_000).toISOString(),
      userCode: 'WDJB-MJHT',
      verificationUri: VERIFICATION_URI,
    };
  }

  async function startSignIn(user: ReturnType<typeof userEvent.setup>) {
    renderAt('/connections/work?workspace=ops');
    await user.click(await screen.findByRole('button', { name: 'Reconnect' }));
    const dialog = await screen.findByRole('dialog');
    await user.click(
      await within(dialog).findByRole('button', { name: 'Get a sign-in code' })
    );
    return dialog;
  }

  // The server polls the provider; the dialog shows the code without a
  // popup and reads the session until it reaches confirm.
  it('shows the code and polls until confirm', async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    const user = userEvent.setup({ advanceTimers: vi.advanceTimersByTime });
    const open = vi.spyOn(window, 'open');
    deviceCodeRoutes();
    const phases = [
      { phase: ConnectionAuthorizationPhase.waiting },
      {
        phase: ConnectionAuthorizationPhase.confirm,
        account: 'ops@example.com',
      },
    ];
    let polls = 0;
    mocks.routes['GET /connections/{name}/authorization'] = () =>
      phases[Math.min(polls++, phases.length - 1)];

    const dialog = await startSignIn(user);

    expect(await within(dialog).findByText('WDJB-MJHT')).toBeVisible();
    expect(within(dialog).getByText(VERIFICATION_URI)).toBeVisible();
    expect(
      within(dialog).getByRole('link', { name: 'Open sign-in page' })
    ).toHaveAttribute('href', `${VERIFICATION_URI}?user_code=WDJB-MJHT`);
    expect(open).not.toHaveBeenCalled();
    expect(starts).toEqual([{ mode: ConnectionRedirectMode.device_code }]);

    await act(() => vi.advanceTimersByTimeAsync(4000));
    expect(
      await within(dialog).findByRole('button', { name: 'Confirm account' })
    ).toBeVisible();
  });

  it('explains a denied sign-in', async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    const user = userEvent.setup({ advanceTimers: vi.advanceTimersByTime });
    deviceCodeRoutes();
    mocks.routes['GET /connections/{name}/authorization'] = () => ({
      phase: ConnectionAuthorizationPhase.failed,
      reason: 'access_denied: The user said no',
    });

    const dialog = await startSignIn(user);
    await act(() => vi.advanceTimersByTimeAsync(2000));

    expect(await within(dialog).findByRole('alert')).toHaveTextContent(
      'The sign-in was denied.'
    );
    expect(
      within(dialog).getByRole('button', { name: 'Try again' })
    ).toBeVisible();
  });

  it('explains an expired code', async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    const user = userEvent.setup({ advanceTimers: vi.advanceTimersByTime });
    deviceCodeRoutes();
    mocks.routes['GET /connections/{name}/authorization'] = () => ({
      phase: ConnectionAuthorizationPhase.failed,
      reason: 'expired_token',
    });

    const dialog = await startSignIn(user);
    await act(() => vi.advanceTimersByTimeAsync(2000));

    expect(await within(dialog).findByRole('alert')).toHaveTextContent(
      'The code expired before anyone entered it. Try again for a new code.'
    );
  });

  it('explains a full server', async () => {
    const user = userEvent.setup();
    deviceCodeRoutes(
      () =>
        new ApiFailure(429, {
          code: ErrorCode.rate_limited,
          message: 'too many device code sessions are waiting',
        })
    );

    const dialog = await startSignIn(user);

    expect(await within(dialog).findByRole('alert')).toHaveTextContent(
      'Too many sign-ins with a code are waiting on this server.'
    );
  });
});

describe('OAuth2 connection page', () => {
  // The body of the last PATCH of the connection.
  let patched: unknown;

  function oauth2Routes(grant: ConnectionGrant, scopes = ['read']) {
    let current = connection({
      provider: ConnectionProviderName.oauth2,
      grant,
      services: [],
      scopes,
      boundHosts: ['api.example.com'],
      grantedScopes: ['read'],
    });
    patched = undefined;
    mocks.routes['GET /connections/{name}'] = () => current;
    mocks.routes['GET /connections/{name}/tools'] = () => ({ servers: [] });
    mocks.routes['GET /oauth-apps/{appId}'] = () => ({
      id: 'app-1',
      name: 'Example',
    });
    mocks.routes['PATCH /connections/{name}'] = ({ body }) => {
      patched = body;
      current = { ...current, ...(body as Partial<Connection>) };
      return current;
    };
  }

  // A manager changes a signed-in connection; its token keeps the old
  // scopes until a reconnect asks for the new ones.
  it('changes scopes and bound hosts', async () => {
    const user = userEvent.setup();
    oauth2Routes(ConnectionGrant.authorization_code);

    renderAt('/connections/work?workspace=ops');
    expect(await screen.findByText('Example')).toBeVisible();
    await user.click(
      screen.getByRole('button', { name: 'Edit scopes and hosts' })
    );
    const scopes = screen.getByLabelText('Scopes');
    expect(scopes).toHaveValue('read');
    await user.clear(scopes);
    await user.type(scopes, 'read "write"');
    expect(screen.getByText(/Not a scope: "write"/)).toBeVisible();
    expect(screen.getByRole('button', { name: 'Save' })).toBeDisabled();
    await user.clear(scopes);
    await user.type(scopes, 'read write');
    const hosts = screen.getByLabelText('Bound hosts');
    await user.clear(hosts);
    await user.type(hosts, 'api.example.com, files.example.com');
    await user.click(screen.getByRole('button', { name: 'Save' }));

    expect(
      await screen.findByText('Reconnect to ask for the new scopes.')
    ).toBeVisible();
    expect(patched).toEqual({
      scopes: ['read', 'write'],
      boundHosts: ['api.example.com', 'files.example.com'],
    });
    expect(screen.getByText('files.example.com')).toBeVisible();
  });

  // The scopes and hosts of a client credentials connection are an
  // admin's, and its reconnect fetches the client's token again.
  it('leaves client credentials scopes to an admin', async () => {
    const user = userEvent.setup();
    oauth2Routes(ConnectionGrant.client_credentials);
    mocks.routes['POST /connections/{name}/token'] = () => connection();

    renderAt('/connections/work?workspace=ops');
    await user.click(await screen.findByRole('button', { name: 'Reconnect' }));

    await waitFor(() =>
      expect(mocks.events).toContain('POST /connections/{name}/token')
    );
    expect(screen.queryByRole('dialog')).toBeNull();
    expect(
      screen.queryByRole('button', { name: 'Edit scopes and hosts' })
    ).toBeNull();
  });

  // Reading apps needs developer or above, or manager in some workspace,
  // so a viewer sees the app's ID without asking for it.
  it('shows a viewer the app ID', async () => {
    mocks.role = UserRole.viewer;
    oauth2Routes(ConnectionGrant.authorization_code);

    renderAt('/connections/work?workspace=ops');

    expect(await screen.findByText('app-1')).toBeVisible();
    expect(mocks.events).not.toContain('GET /oauth-apps/{appId}');
  });

  // A scope token may hold a comma, and a hosts-only edit sends no
  // scopes, so it cannot split or rewrite one.
  it('keeps scopes on a hosts-only edit', async () => {
    const user = userEvent.setup();
    oauth2Routes(ConnectionGrant.authorization_code, [
      'urn:example:read,write',
    ]);

    renderAt('/connections/work?workspace=ops');
    await user.click(
      await screen.findByRole('button', { name: 'Edit scopes and hosts' })
    );
    expect(screen.queryByText(/Not a scope/)).toBeNull();
    expect(
      screen.getByText(
        /A comma does not separate scopes: urn:example:read,write/
      )
    ).toBeVisible();
    await user.type(screen.getByLabelText('Bound hosts'), ' files.example.com');
    await user.click(screen.getByRole('button', { name: 'Save' }));

    await waitFor(() =>
      expect(patched).toEqual({
        boundHosts: ['api.example.com', 'files.example.com'],
      })
    );
    expect(screen.getByText('urn:example:read,write')).toBeVisible();
  });

  it('lets an admin change client credentials scopes', async () => {
    const user = userEvent.setup();
    mocks.role = UserRole.admin;
    oauth2Routes(ConnectionGrant.client_credentials);

    renderAt('/connections/work?workspace=ops');
    await user.click(
      await screen.findByRole('button', { name: 'Edit scopes and hosts' })
    );
    expect(
      screen.getByText('Saving new scopes fetches a token for them at once.')
    ).toBeVisible();
    await user.type(screen.getByLabelText('Scopes'), ' admin');
    await user.click(screen.getByRole('button', { name: 'Save' }));

    await waitFor(() =>
      expect(patched).toEqual({
        scopes: ['read', 'admin'],
        boundHosts: ['api.example.com'],
      })
    );
    expect(
      screen.queryByText('Reconnect to ask for the new scopes.')
    ).toBeNull();
  });
});

describe('MCP connection page', () => {
  const MCP_URL = 'https://mcp.example.com/mcp';

  function mcpConnection(overrides: Partial<Connection> = {}): Connection {
    return connection({
      provider: ConnectionProviderName.mcp,
      app: 'cimd-1',
      services: [],
      resource: MCP_URL,
      ...overrides,
    });
  }

  function mcpRoutes(current: Connection) {
    mocks.routes['GET /connections/{name}'] = () => current;
    mocks.routes['GET /connections/{name}/tools'] = () => ({ servers: [] });
    mocks.routes['GET /oauth-apps/{appId}'] = () => ({
      id: 'cimd-1',
      name: 'MCP auth.example.com',
      kind: OAuthAppKind.cimd,
      clientId: 'https://dagu.example.com/oauth/client-metadata.json',
      clientType: OAuthClientType.desktop,
    });
  }

  it('shows the server URL and client kind', async () => {
    mcpRoutes(mcpConnection({ grantedScopes: ['read', 'offline_access'] }));

    renderAt('/connections/work?workspace=ops');

    expect(await screen.findByText(MCP_URL)).toBeVisible();
    expect(
      await screen.findByText('Client ID Metadata Document (CIMD)')
    ).toBeVisible();
    expect(screen.getByText('offline_access')).toBeVisible();
  });

  const REDIRECT_URI = 'http://127.0.0.1:1/oauth/callback';
  const pending = { status: ConnectionStatus.pending, account: undefined };

  /**
   * Routes for a paste session of the connection that current returns,
   * which the authorization server refuses as a CIMD client.
   */
  function refusedRoutes(current: () => Connection) {
    stubPopup();
    mcpRoutes(current());
    mocks.routes['GET /connections/{name}'] = current;
    mocks.routes['GET /connection-providers'] = () => ({
      redirects: [
        {
          mode: ConnectionRedirectMode.paste,
          clientType: OAuthClientType.desktop,
          redirectUri: REDIRECT_URI,
        },
      ],
      providers: [],
    });
    mocks.routes['POST /connections/{name}/authorization'] = () => ({
      session: 's1',
      authorizationUrl: 'https://auth.example.com/authorize?x=1',
      mode: ConnectionRedirectMode.paste,
      redirectUri: REDIRECT_URI,
      clientId: 'https://dagu.example.com/oauth/client-metadata.json',
      expiresAt: new Date(Date.now() + 10 * 60_000).toISOString(),
    });
    mocks.routes['POST /connections/{name}/authorization/complete'] = () =>
      new ApiFailure(400, {
        code: ErrorCode.bad_request,
        message: 'consent failed',
      });
    mocks.routes['GET /connections/{name}/authorization'] = () => ({
      phase: ConnectionAuthorizationPhase.failed,
      reason:
        'invalid_client: The authorization server refused this server’s Client ID Metadata Document.',
    });
    mocks.routes['DELETE /connections/{name}'] = () => undefined;
  }

  /** Signs in through the dialog until the session fails. */
  async function failSignIn(
    user: ReturnType<typeof userEvent.setup>,
    button: string
  ) {
    renderAt('/connections/work?workspace=ops');
    await user.click(await screen.findByRole('button', { name: button }));
    const dialog = await screen.findByRole('dialog');
    await user.click(
      await within(dialog).findByRole('button', { name: 'Open sign-in' })
    );
    await user.type(
      await within(dialog).findByLabelText('Address the popup ended on'),
      `${REDIRECT_URI}?error=invalid_client&state=s`
    );
    await user.click(within(dialog).getByRole('button', { name: 'Continue' }));
    await within(dialog).findByText(/Signing in failed: invalid_client/);
    return dialog;
  }

  // The connection's client never changes, so after the authorization
  // server refuses the CIMD client, the way through is to add the
  // connection again with a DCR client, as the server's reason says.
  it('adds a refused CIMD connection again with DCR', async () => {
    const user = userEvent.setup();
    let current = mcpConnection(pending);
    let created: unknown;
    refusedRoutes(() => current);
    mocks.routes['POST /connections'] = ({ body }) => {
      created = body;
      current = mcpConnection({ ...pending, app: 'dcr-1' });
      return current;
    };

    const dialog = await failSignIn(user, 'Connect');
    mocks.events = [];
    await user.click(
      within(dialog).getByRole('button', { name: 'Add again with DCR' })
    );

    expect(
      await within(dialog).findByRole('button', { name: 'Open sign-in' })
    ).toBeEnabled();
    expect(mocks.events.slice(0, 3)).toEqual([
      'GET /connections/{name}',
      'DELETE /connections/{name}',
      'POST /connections',
    ]);
    expect(created).toEqual({
      name: 'work',
      resource: MCP_URL,
      client: 'dcr',
      services: [],
    });
  });

  // Another manager may add the connection again and sign in while this
  // dialog still shows the old failure, so the offer reads the connection
  // first and removes nothing that signed in.
  it('keeps a connection that signed in since', async () => {
    const user = userEvent.setup();
    let current = mcpConnection(pending);
    refusedRoutes(() => current);

    const dialog = await failSignIn(user, 'Connect');
    current = mcpConnection({ app: 'dcr-1' });
    await user.click(
      within(dialog).getByRole('button', { name: 'Add again with DCR' })
    );

    expect(
      await screen.findByRole('dialog', { name: 'Reconnect work' })
    ).toBeVisible();
    expect(mocks.events).not.toContain('DELETE /connections/{name}');
  });

  // Once the delete went through, the dialog holds the create-only retry
  // until it succeeds, and closing it leaves the removed connection's page.
  it('retries only the create after a partial failure', async () => {
    const user = userEvent.setup();
    refusedRoutes(() => mcpConnection(pending));
    mocks.routes['POST /connections'] = () =>
      new ApiFailure(400, {
        code: ErrorCode.bad_request,
        message: 'offers no dynamic client registration',
      });
    mocks.routes['GET /connections'] = () => ({ connections: [] });

    const dialog = await failSignIn(user, 'Connect');
    const offer = within(dialog).getByRole('button', {
      name: 'Add again with DCR',
    });
    await user.click(offer);
    expect(
      await within(dialog).findByText(
        'work was removed, but adding it again failed: offers no dynamic client registration'
      )
    ).toBeVisible();
    expect(
      within(dialog).queryByRole('button', { name: 'Try again' })
    ).toBeNull();

    mocks.events = [];
    await user.click(offer);
    await waitFor(() => expect(mocks.events).toContain('POST /connections'));
    expect(mocks.events).not.toContain('DELETE /connections/{name}');

    await user.click(within(dialog).getByRole('button', { name: 'Cancel' }));
    expect(
      await screen.findByText('No connections in this workspace.')
    ).toBeVisible();
  });

  // Removing a connection that signed in would revoke a working token.
  it('offers no DCR to a connection that signed in', async () => {
    const user = userEvent.setup();
    refusedRoutes(() => mcpConnection());

    const dialog = await failSignIn(user, 'Reconnect');

    expect(
      within(dialog).queryByRole('button', { name: 'Add again with DCR' })
    ).toBeNull();
  });
});

describe('Tools panel', () => {
  type ConnectionTool = components['schemas']['ConnectionTool'];

  // MCP's default dialect, which the schema form does not compile as is.
  const SEARCH: ConnectionTool = {
    name: 'search_threads',
    inputSchema: {
      $schema: 'https://json-schema.org/draft/2020-12/schema',
      type: 'object',
      properties: { query: { type: 'string' } },
      required: ['query'],
    },
    annotations: { readOnlyHint: true },
  };
  const SEND: ConnectionTool = {
    name: 'send_message',
    inputSchema: {
      type: 'object',
      properties: { draft_id: { type: 'string' } },
    },
  };
  const DONE = {
    status: ConnectionToolCallResponseStatus.done,
    output: { content: [{ type: 'text', text: 'Message sent.' }] },
  };
  const CONFIRM = {
    status: ConnectionToolCallResponseStatus.confirm,
    call: 'c1',
    confirmation: {
      message: 'Send the draft to ops@example.com?',
      requestedSchema: {
        type: 'object',
        properties: { remember: { type: 'boolean', title: 'Remember' } },
      },
    },
    expiresAt: '2026-11-01T00:10:00Z',
  };

  // The bodies that the call endpoint received, and the requests that the
  // confirmation endpoint received.
  let calls: unknown[] = [];
  let answers: { params?: unknown; body?: unknown }[] = [];

  beforeEach(() => {
    calls = [];
    answers = [];
    mocks.role = UserRole.developer;
    mocks.routes['GET /connections/{name}'] = () => connection();
    mocks.routes['GET /connections/{name}/tools'] = () => ({
      servers: [{ server: 'gmail', tools: [SEARCH, SEND] }],
    });
  });

  function respondToCalls(...responses: unknown[]) {
    mocks.routes['POST /connections/{name}/tools/{tool}/call'] = (init) => {
      calls.push(init.body);
      return responses.shift();
    };
  }

  /** Answers each answer with the next response, and the last one after. */
  function respondToAnswers(...responses: unknown[]) {
    mocks.routes['POST /connections/{name}/calls/{call}/confirmation'] = (
      init
    ) => {
      answers.push(init);
      return responses.length > 1 ? responses.shift() : responses[0];
    };
  }

  async function openTool(
    user: ReturnType<typeof userEvent.setup>,
    name: string
  ) {
    renderAt('/connections/work?workspace=ops');
    await user.click(await screen.findByRole('button', { name }));
  }

  /** Opens search_threads and calls it until the server's form shows. */
  async function openConfirmation(user: ReturnType<typeof userEvent.setup>) {
    await openTool(user, 'search_threads');
    await user.type(screen.getByRole('textbox', { name: /query/ }), 'x');
    await user.click(screen.getByRole('button', { name: 'Try it' }));
    return screen.findByRole('region', { name: 'Confirmation request' });
  }

  it('builds a form from the input schema and shows the result', async () => {
    const user = userEvent.setup();
    respondToCalls(DONE);
    await openTool(user, 'search_threads');

    // query is required, so the form does not call without it.
    await user.click(screen.getByRole('button', { name: 'Try it' }));
    expect(calls).toEqual([]);

    await user.type(
      screen.getByRole('textbox', { name: /query/ }),
      'is:unread'
    );
    await user.click(screen.getByRole('button', { name: 'Try it' }));

    const result = await screen.findByRole('region', { name: 'Result' });
    expect(within(result).getByText(/Message sent\./)).toBeVisible();
    expect(calls).toEqual([
      { server: 'gmail', arguments: { query: 'is:unread' } },
    ]);
  });

  it('asks before calling a tool that is not read-only', async () => {
    const user = userEvent.setup();
    respondToCalls(DONE);
    await openTool(user, 'send_message');

    await user.click(screen.getByRole('button', { name: 'Try it' }));
    const question = await screen.findByRole('dialog');
    expect(
      within(question).getByText(/send_message is not marked read-only/)
    ).toBeVisible();
    expect(calls).toEqual([]);

    await user.click(within(question).getByRole('button', { name: 'Call' }));
    expect(await screen.findByRole('region', { name: 'Result' })).toBeVisible();
    expect(calls).toHaveLength(1);
  });

  it('answers the server form through the confirmation endpoint', async () => {
    const user = userEvent.setup();
    respondToCalls(CONFIRM);
    respondToAnswers(DONE);

    const form = await openConfirmation(user);
    expect(
      within(form).getByText('Send the draft to ops@example.com?')
    ).toBeVisible();
    await user.click(within(form).getByRole('checkbox', { name: 'Remember' }));
    await user.click(within(form).getByRole('button', { name: 'Accept' }));

    expect(await screen.findByRole('region', { name: 'Result' })).toBeVisible();
    expect(answers).toEqual([
      expect.objectContaining({
        params: {
          path: { name: 'work', call: 'c1' },
          query: { workspace: 'ops', remoteNode: 'local' },
        },
        body: { action: 'accept', content: { remember: true } },
      }),
    ]);
  });

  it('cancels an unanswered form when the panel closes', async () => {
    const user = userEvent.setup();
    respondToCalls(CONFIRM);
    respondToAnswers(DONE);
    await openConfirmation(user);

    await user.click(screen.getByRole('button', { name: 'search_threads' }));

    await waitFor(() =>
      expect(answers.map((answer) => answer.body)).toEqual([
        { action: 'cancel' },
      ])
    );
  });

  // The panel closes while the call is under way; the form that the call
  // then returns is cancelled, so it holds no call slot.
  it('cancels a form that arrives after the panel closes', async () => {
    const user = userEvent.setup();
    let respond: (value: unknown) => void = () => undefined;
    respondToCalls(new Promise((resolve) => (respond = resolve)));
    respondToAnswers(DONE);
    await openTool(user, 'search_threads');
    await user.type(screen.getByRole('textbox', { name: /query/ }), 'x');
    await user.click(screen.getByRole('button', { name: 'Try it' }));
    await screen.findByText('Calling search_threads…');

    await user.click(screen.getByRole('button', { name: 'search_threads' }));
    await act(async () => respond(CONFIRM));

    await waitFor(() =>
      expect(answers.map((answer) => answer.body)).toEqual([
        { action: 'cancel' },
      ])
    );
  });

  // A refused answer, such as one over the size bound, leaves the server's
  // form waiting, so the form stays to be answered again.
  it('keeps the form when an answer is refused', async () => {
    const user = userEvent.setup();
    respondToCalls(CONFIRM);
    respondToAnswers(
      new ApiFailure(413, {
        code: ErrorCode.payload_too_large,
        message: 'content is over 64 KiB',
      }),
      DONE
    );
    const form = await openConfirmation(user);

    await user.click(within(form).getByRole('button', { name: 'Accept' }));
    expect(await within(form).findByRole('alert')).toHaveTextContent(
      'content is over 64 KiB'
    );

    await user.click(within(form).getByRole('button', { name: 'Decline' }));
    expect(await screen.findByRole('region', { name: 'Result' })).toBeVisible();
    expect(answers.map((answer) => answer.body)).toEqual([
      { action: 'accept', content: {} },
      { action: 'decline' },
    ]);
  });

  // Another replica, or the end of the call, answers call_not_found; the
  // page offers to call the tool again with the same arguments.
  it('offers to call again when the call is gone', async () => {
    const user = userEvent.setup();
    respondToCalls(CONFIRM, DONE);
    respondToAnswers(
      new ApiFailure(404, {
        code: ErrorCode.call_not_found,
        message: 'call not found',
      })
    );
    const form = await openConfirmation(user);
    await user.click(within(form).getByRole('button', { name: 'Accept' }));

    const alert = await screen.findByRole('alert');
    expect(alert).toHaveTextContent('This server no longer holds the call.');
    await user.click(within(alert).getByRole('button', { name: 'Call again' }));

    expect(await screen.findByRole('region', { name: 'Result' })).toBeVisible();
    expect(calls).toEqual([
      { server: 'gmail', arguments: { query: 'x' } },
      { server: 'gmail', arguments: { query: 'x' } },
    ]);
  });

  // A declined call that is already gone ended as the person asked.
  it('reports a declined call that is gone as ended', async () => {
    const user = userEvent.setup();
    respondToCalls(CONFIRM);
    respondToAnswers(
      new ApiFailure(404, {
        code: ErrorCode.call_not_found,
        message: 'call not found',
      })
    );
    const form = await openConfirmation(user);
    await user.click(within(form).getByRole('button', { name: 'Decline' }));

    expect(await screen.findByText('The call has ended.')).toBeVisible();
    expect(screen.queryByRole('button', { name: 'Call again' })).toBeNull();
  });

  it('cancels the form on show when the page is left', async () => {
    const user = userEvent.setup();
    respondToCalls(CONFIRM);
    respondToAnswers(DONE);
    await openConfirmation(user);

    window.dispatchEvent(new Event('pagehide'));

    await waitFor(() =>
      expect(answers).toEqual([
        expect.objectContaining({
          body: { action: 'cancel' },
          keepalive: true,
        }),
      ])
    );
    expect(await screen.findByText('The call has ended.')).toBeVisible();
  });

  // The role that counts is the one in the connection's workspace, ops.
  it.each([
    { role: UserRole.viewer, grant: undefined, tryIt: false },
    { role: UserRole.admin, grant: UserRole.viewer, tryIt: false },
    { role: UserRole.viewer, grant: UserRole.developer, tryIt: true },
  ])(
    'offers Try it only to a developer of the workspace: $role, ops $grant',
    async ({ role, grant, tryIt }) => {
      mocks.role = role;
      if (grant) {
        mocks.workspaceAccess = {
          all: false,
          grants: [{ workspace: 'ops', role: grant }],
        };
      }
      renderAt('/connections/work?workspace=ops');
      expect(await screen.findByText('Connected')).toBeVisible();

      if (!tryIt) {
        expect(
          screen.queryByRole('button', { name: 'search_threads' })
        ).toBeNull();
        return;
      }
      const user = userEvent.setup();
      await user.click(
        await screen.findByRole('button', { name: 'search_threads' })
      );
      expect(screen.getByRole('button', { name: 'Try it' })).toBeEnabled();
    }
  );

  it('copies the tool as an mcp.call step', async () => {
    const user = userEvent.setup();
    await openTool(user, 'search_threads');
    // Dagu resolves $ in a step's strings, so the copy escapes it; a
    // backslash before $ keeps its own escape.
    await user.type(
      screen.getByRole('textbox', { name: /query/ }),
      'is:unread $USD a\\$b'
    );

    await user.click(screen.getByRole('button', { name: 'Copy as step' }));

    expect(await navigator.clipboard.readText()).toBe(
      [
        '- id: call_gmail_search_threads',
        '  action: mcp.call',
        '  with:',
        '    connection: work',
        '    server: gmail',
        '    tool: search_threads',
        '    arguments:',
        '      query: is:unread \\$USD a\\\\\\$b',
        '',
      ].join('\n')
    );
  });
});
