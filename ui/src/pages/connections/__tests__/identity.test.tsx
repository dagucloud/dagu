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
  ConnectionIdentityScope,
  ConnectionProviderName,
  ConnectionStatus,
  IdentitySetupErrorCode,
  IdentitySetupNoteCode,
  UserRole,
  type components,
} from '@/api/v1/schema';
import { AppBarContext } from '@/contexts/AppBarContext';
import { NamespaceContext } from '@/contexts/NamespaceContext';
import { IdentitySetup } from '@/features/identities/IdentitySetup';
import ConnectionsPage from '..';
import ConnectionPage from '../ConnectionPage';
import { needsNewTrust } from '../identity';

type Connection = components['schemas']['Connection'];
type SetupRequest = components['schemas']['IdentityRequest'];
type Setup = components['schemas']['IdentitySetup'];
type Handler = (init: { params?: unknown; body?: unknown }) => unknown;

const ROLE = 'arn:aws:iam::111122223333:role/dagu-etl';
const ISSUER = 'https://console.example.com/oidc/servers/0198';
const NAMESPACE = 'server:0198:namespace:ops';
const TRUST_BOUNDARY = /can use this identity.*use separate servers/;

/** What a handler returns to refuse the caller. */
const FORBIDDEN = Symbol('forbidden');

const mocks = vi.hoisted(() => ({
  routes: {} as Record<string, Handler>,
  bodies: {} as Record<string, unknown[]>,
  isAdmin: false,
  canWrite: true,
  role: 'manager',
}));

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
    const answer = await handler(init ?? {});
    if (answer === FORBIDDEN) {
      return {
        error: { message: 'Insufficient permissions' },
        response: { status: 403 },
      };
    }
    return { data: answer, response: { status: 200 } };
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
  useIsAdmin: () => mocks.isAdmin,
  useCanWrite: () => mocks.canWrite,
  useCanExecute: () => true,
}));
vi.mock('@/contexts/ConfigContext', () => ({
  useConfig: () => ({ authMode: 'builtin' }),
}));

function identityConnection(overrides: Partial<Connection> = {}): Connection {
  return {
    name: 'warehouse',
    namespace: 'ops',
    provider: ConnectionProviderName.aws,
    app: '',
    grant: ConnectionGrant.workload_identity,
    identity: { roleArn: ROLE },
    issuer: ISSUER,
    subjectPrefix: NAMESPACE,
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

/** The setup of an AWS role, whose documents say what the request asked. */
function awsSetup(body: SetupRequest): Setup {
  const asked = JSON.stringify(body);
  return {
    provider: ConnectionProviderName.aws,
    identity: {
      roleArn: ROLE,
      scope: ConnectionIdentityScope.dag,
      audience: 'sts.amazonaws.com',
    },
    issuer: ISSUER,
    subject: `${NAMESPACE}:dag:${body.dag}`,
    terraform: `terraform for ${asked}`,
    cli: `script for ${asked}`,
    trustBoundary: 'The server is one trust domain.',
    notes: [],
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

async function fill(
  user: ReturnType<typeof userEvent.setup>,
  field: HTMLElement,
  text: string
) {
  await user.click(field);
  await user.paste(text);
}

/** Renders the setup of a connection of provider alone. */
function renderSetup(
  provider: ConnectionProviderName,
  scope: ConnectionIdentityScope,
  { namespace = '', onError }: { namespace?: string; onError?: () => void } = {}
) {
  return render(
    <SWRConfig value={{ provider: () => new Map(), onError }}>
      <NamespaceContext.Provider value={{ namespace } as never}>
        <MemoryRouter>
          <IdentitySetup
            identity="warehouse"
            provider={provider}
            scope={scope}
            remoteNode="local"
          />
        </MemoryRouter>
      </NamespaceContext.Provider>
    </SWRConfig>
  );
}

/** Longer than the page waits for a person to stop typing. */
const typingSettles = () => new Promise((done) => setTimeout(done, 600));

const setupBodies = () => mocks.bodies['POST /identity/setup'] ?? [];

beforeEach(() => {
  mocks.routes = {
    'GET /connection-providers': () => ({
      redirects: [],
      providers: [
        {
          name: ConnectionProviderName.aws,
          available: true,
          userScopes: [],
          services: [],
          identityFields: [
            { name: 'roleArn', required: true },
            { name: 'region', required: false },
            { name: 'scope', required: false, default: 'dag' },
            {
              name: 'audience',
              required: false,
              default: 'sts.amazonaws.com',
            },
          ],
        },
      ],
    }),
    'GET /connections': () => ({ connections: [] }),
    'GET /connections/{name}': () => identityConnection(),
    'GET /dags': () => ({ dags: [{ fileName: 'daily' }] }),
    'POST /identity/setup': ({ body }) => awsSetup(body as SetupRequest),
  };
  mocks.bodies = {};
  mocks.isAdmin = false;
  mocks.canWrite = true;
  mocks.role = UserRole.manager;
});

describe('identity connection wizard', () => {
  it('asks for the settings that the server lists, and opens the page', async () => {
    const user = userEvent.setup();
    mocks.routes['POST /connections'] = () => identityConnection();
    renderAt('/connections');
    await user.click(
      await screen.findByRole('button', { name: 'New connection' })
    );
    const dialog = within(await screen.findByRole('dialog'));
    await user.click(dialog.getByRole('button', { name: /AWS/ }));
    await fill(user, dialog.getByLabelText('Name'), 'warehouse');
    const create = dialog.getByRole('button', { name: 'Create' });
    expect(create).toBeDisabled();
    expect(dialog.getByLabelText('Audience (optional)')).toHaveAttribute(
      'placeholder',
      'sts.amazonaws.com'
    );
    await fill(user, dialog.getByLabelText('Role ARN'), ` ${ROLE} `);
    await user.click(create);

    // A setting left empty is not sent, so its default applies.
    expect(mocks.bodies['POST /connections']).toEqual([
      {
        name: 'warehouse',
        provider: 'aws',
        services: [],
        identity: { roleArn: ROLE },
      },
    ]);
    expect(
      await screen.findByRole('heading', { name: 'Trust this server' })
    ).toBeVisible();
  });

  it('offers no identity connection to someone who cannot change DAGs', async () => {
    const user = userEvent.setup();
    mocks.canWrite = false;
    renderAt('/connections');
    await user.click(
      await screen.findByRole('button', { name: 'New connection' })
    );
    const dialog = within(await screen.findByRole('dialog'));
    const aws = dialog.getByRole('button', { name: /AWS/ });
    expect(aws).toBeDisabled();
    expect(aws).toHaveTextContent('Needs permission to change DAGs.');
  });

  it('asks first for what the provider needs, with an example', async () => {
    const user = userEvent.setup();
    mocks.routes['GET /connection-providers'] = () => ({
      redirects: [],
      providers: [
        {
          name: ConnectionProviderName.vault,
          available: true,
          userScopes: [],
          services: [],
          identityFields: [
            { name: 'address', required: true },
            { name: 'mount', required: false, default: 'jwt' },
            { name: 'scope', required: false, default: 'dag' },
            { name: 'audience', required: true },
          ],
        },
      ],
    });
    renderAt('/connections');
    await user.click(
      await screen.findByRole('button', { name: 'New connection' })
    );
    const dialog = within(await screen.findByRole('dialog'));
    await user.click(dialog.getByRole('button', { name: /Vault/ }));
    const audience = await dialog.findByLabelText('Audience');
    expect(audience).toHaveAttribute(
      'placeholder',
      'https://service.example.com'
    );
    expect(
      audience.compareDocumentPosition(
        dialog.getByLabelText('Auth mount (optional)')
      )
    ).toBe(Node.DOCUMENT_POSITION_FOLLOWING);
    expect(dialog.getByText(/^Each DAG needs its own setup/)).toBeVisible();
  });
});

describe('identity connection edit', () => {
  const OTHER_ROLE = 'arn:aws:iam::111122223333:role/dagu-load';
  const TRUST_NOTICE = 'Set up trust for the new settings.';
  let stored: Connection;

  beforeEach(() => {
    stored = identityConnection({
      identity: {
        roleArn: ROLE,
        region: 'us-east-1',
        scope: ConnectionIdentityScope.namespace,
      },
    });
    mocks.routes['GET /connections/{name}'] = () => stored;
    mocks.routes['PATCH /connections/{name}'] = ({ body }) => {
      stored = { ...stored, ...(body as Partial<Connection>) };
      return stored;
    };
    mocks.routes['POST /identity/setup'] = ({ body }) => ({
      ...awsSetup(body as SetupRequest),
      cli: `script for ${stored.identity?.roleArn}`,
    });
  });

  it('changes a role, keeps the rest, and shows the new setup', async () => {
    const user = userEvent.setup();
    mocks.routes['POST /identity/test'] = () => FORBIDDEN;
    renderAt('/connections/warehouse');
    expect(await screen.findByText(`script for ${ROLE}`)).toBeVisible();
    await user.click(screen.getByRole('button', { name: 'Test' }));
    expect(await screen.findByText('Insufficient permissions')).toBeVisible();

    await user.click(screen.getByRole('button', { name: 'Edit' }));
    const role = await screen.findByLabelText('Role ARN');
    expect(role).toHaveValue(ROLE);
    expect(screen.queryByLabelText('Name')).toBeNull();
    await user.clear(role);
    expect(screen.getByRole('button', { name: 'Save' })).toBeDisabled();
    await fill(user, role, OTHER_ROLE);
    await user.click(screen.getByRole('button', { name: 'Save' }));

    expect(await screen.findByText(TRUST_NOTICE)).toBeVisible();
    expect(mocks.bodies['PATCH /connections/{name}']).toEqual([
      {
        identity: {
          roleArn: OTHER_ROLE,
          region: 'us-east-1',
          scope: 'namespace',
        },
      },
    ]);
    expect(await screen.findByText(`script for ${OTHER_ROLE}`)).toBeVisible();
    // The script and the test of the old role are gone.
    expect(screen.queryByText(`script for ${ROLE}`)).toBeNull();
    expect(screen.queryByText('Insufficient permissions')).toBeNull();
  });

  // The region is in no token and in no setup.
  it('removes a setting that the person empties', async () => {
    const user = userEvent.setup();
    renderAt('/connections/warehouse');
    await user.click(await screen.findByRole('button', { name: 'Edit' }));
    await user.clear(await screen.findByLabelText('Region (optional)'));
    await user.click(screen.getByRole('button', { name: 'Save' }));

    expect(await screen.findByRole('button', { name: 'Edit' })).toBeVisible();
    expect(mocks.bodies['PATCH /connections/{name}']).toEqual([
      { identity: { roleArn: ROLE, scope: 'namespace' } },
    ]);
    expect(screen.queryByText('us-east-1')).toBeNull();
    expect(screen.queryByText(TRUST_NOTICE)).toBeNull();
  });

  it('keeps what the person typed when the server refuses it', async () => {
    const user = userEvent.setup();
    mocks.routes['PATCH /connections/{name}'] = () => FORBIDDEN;
    renderAt('/connections/warehouse');
    await user.click(await screen.findByRole('button', { name: 'Edit' }));
    await fill(user, await screen.findByLabelText('Audience (optional)'), 'x');
    await user.click(screen.getByRole('button', { name: 'Save' }));
    expect(await screen.findByText('Insufficient permissions')).toBeVisible();
    expect(screen.getByLabelText('Audience (optional)')).toHaveValue('x');

    await user.click(screen.getByRole('button', { name: 'Cancel' }));
    expect(screen.getByText('us-east-1')).toBeVisible();
    expect(screen.queryByText(TRUST_NOTICE)).toBeNull();
  });

  it.each([
    ['a developer', UserRole.developer, true],
    ['a manager who cannot change DAGs', UserRole.manager, false],
  ])('offers no edit to %s', async (_, role, canWrite) => {
    mocks.role = role;
    mocks.canWrite = canWrite;
    renderAt('/connections/warehouse');
    expect(await screen.findByText('us-east-1')).toBeVisible();
    expect(screen.queryByRole('button', { name: 'Edit' })).toBeNull();
  });
});

describe('a change that needs a new trust', () => {
  const POOL =
    'projects/123/locations/global/workloadIdentityPools/dagu/providers/osaka';
  const DEFAULT_AUDIENCE = `https://iam.googleapis.com/${POOL}`;
  const ACCOUNT = 'loader@example-plant.iam.gserviceaccount.com';
  // As the server lists them.
  const GCP = [
    { name: 'poolProvider', required: true },
    { name: 'serviceAccount', required: false },
    { name: 'project', required: false },
    {
      name: 'audience',
      required: false,
      default: 'https://iam.googleapis.com/<poolProvider>',
    },
    { name: 'scope', required: false, default: 'dag' },
  ];
  const AWS = [
    { name: 'roleArn', required: true },
    { name: 'region', required: false },
  ];
  type Target = components['schemas']['ConnectionIdentity'];

  it.each<[string, boolean, typeof AWS, Target, Target]>([
    [
      'a default written out',
      false,
      GCP,
      { poolProvider: POOL },
      {
        poolProvider: POOL,
        audience: DEFAULT_AUDIENCE,
        scope: ConnectionIdentityScope.dag,
      },
    ],
    [
      'a written-out default removed',
      false,
      GCP,
      { poolProvider: POOL, audience: DEFAULT_AUDIENCE },
      { poolProvider: POOL },
    ],
    [
      'another audience',
      true,
      GCP,
      { poolProvider: POOL },
      { poolProvider: POOL, audience: 'dagu' },
    ],
    [
      'a project beside a service account',
      false,
      GCP,
      { poolProvider: POOL, serviceAccount: ACCOUNT },
      { poolProvider: POOL, serviceAccount: ACCOUNT, project: 'plant' },
    ],
    [
      'a project without a service account',
      true,
      GCP,
      { poolProvider: POOL },
      { poolProvider: POOL, project: 'plant' },
    ],
    [
      'a region',
      false,
      AWS,
      { roleArn: ROLE },
      { roleArn: ROLE, region: 'us-east-1' },
    ],
    ['a role', true, AWS, { roleArn: ROLE }, { roleArn: `${ROLE}-2` }],
  ])('%s: %s', (_, needed, fields, before, after) => {
    expect(needsNewTrust(before, after, fields)).toBe(needed);
  });
});

describe('identity connection page', () => {
  it('shows the setup of the DAG that the person picks', async () => {
    const user = userEvent.setup();
    renderAt('/connections/warehouse');
    expect(await screen.findByText(TRUST_BOUNDARY)).toBeVisible();
    expect(screen.queryByText('Account')).toBeNull();
    // Nothing has shown yet that the provider trusts the identity.
    expect(screen.queryByText('Connected')).toBeNull();
    expect(screen.queryByRole('heading', { name: 'Tools' })).toBeNull();
    // The sub of this scope names one DAG, so there is no setup without it.
    expect(setupBodies()).toEqual([]);

    await user.click(screen.getByLabelText('DAG to trust'));
    await user.click(await screen.findByText('daily'));
    expect(await screen.findByText(`${NAMESPACE}:dag:daily`)).toBeVisible();
    expect(screen.getByText(ISSUER)).toBeVisible();
    expect(setupBodies()).toEqual([{ identity: 'warehouse', dag: 'daily' }]);
    expect(screen.getByText(TRUST_BOUNDARY)).toBeVisible();
    expect(screen.getByText(/^script for/)).toBeVisible();
    // AWS reads the keys at the issuer.
    expect(screen.queryByRole('tab', { name: 'Keys only' })).toBeNull();
    await user.click(screen.getByRole('tab', { name: 'Terraform' }));
    expect(screen.getByText(/^terraform for/)).toBeVisible();
    expect(screen.queryByText(/^script for/)).toBeNull();
  });

  it('tests the DAG that the person picked, and shows the answer', async () => {
    const user = userEvent.setup();
    const test: components['schemas']['IdentityTest'] = {
      ok: false,
      error: 'AccessDenied',
      issuer: ISSUER,
      subject: `${NAMESPACE}:dag:daily`,
      audience: 'sts.amazonaws.com',
      trust: 'The trust policy must accept the provider.',
      notes: ['The key is new.'],
    };
    mocks.routes['POST /identity/test'] = () => test;
    renderAt('/connections/warehouse');
    await user.type(
      await screen.findByLabelText('DAG to trust'),
      'daily{Enter}'
    );
    await user.click(await screen.findByRole('button', { name: 'Test' }));
    expect(await screen.findByText('AccessDenied')).toBeVisible();
    expect(
      screen.getAllByRole('heading', { level: 4 }).map((h) => h.textContent)
    ).toEqual(['1. Set up trust', '2. Test']);
    expect(screen.getByText('The test failed.')).toBeVisible();
    expect(screen.getByText(test.trust)).toBeVisible();
    expect(screen.getByText(test.notes[0]!)).toBeVisible();
    expect(mocks.bodies['POST /identity/test']).toEqual([
      { identity: 'warehouse', dag: 'daily' },
    ]);

    // Google Cloud accepts a token whose sub has no role.
    mocks.routes['POST /identity/test'] = () => ({
      ...test,
      ok: true,
      error: undefined,
      notes: ['It does not look at roles.'],
    });
    await user.click(screen.getByRole('button', { name: 'Test' }));
    expect(
      await screen.findByText('Access could not be confirmed.')
    ).toBeVisible();
    expect(screen.getByText('It does not look at roles.')).toBeVisible();
    expect(screen.queryByText(/Accepted as/)).toBeNull();

    mocks.routes['POST /identity/test'] = () => FORBIDDEN;
    await user.click(screen.getByRole('button', { name: 'Test' }));
    expect(await screen.findByText('Insufficient permissions')).toBeVisible();

    // The answer for one DAG is none for another.
    await user.type(screen.getByLabelText('DAG to trust'), '-2{Enter}');
    expect(await screen.findByText(`${NAMESPACE}:dag:daily-2`)).toBeVisible();
    expect(screen.queryByText('Insufficient permissions')).toBeNull();
  });

  // The setup of a provider that holds the keys needs the first one, which a
  // developer creates only by a test.
  it('asks for the setup again after a test', async () => {
    const user = userEvent.setup();
    mocks.routes['GET /connections/{name}'] = () =>
      identityConnection({
        identity: { roleArn: ROLE, scope: ConnectionIdentityScope.namespace },
      });
    let hasKey = false;
    mocks.routes['POST /identity/setup'] = ({ body }) =>
      hasKey
        ? awsSetup(body as SetupRequest)
        : {
            ...awsSetup(body as SetupRequest),
            terraform: undefined,
            cli: undefined,
            error: 'no key',
            errorCode: IdentitySetupErrorCode.no_key,
          };
    mocks.routes['POST /identity/test'] = () => {
      hasKey = true;
      return { ok: false, error: 'AccessDenied', trust: '', notes: [] };
    };
    renderAt('/connections/warehouse');
    expect(await screen.findByText(/has no signing key yet/)).toBeVisible();
    await user.click(screen.getByRole('button', { name: 'Test' }));
    expect(await screen.findByText(/^script for/)).toBeVisible();
    expect(screen.queryByText(/has no signing key yet/)).toBeNull();
  });

  // Bare, each of these names would be a number to the server's parser, which
  // reads the numbers of YAML 1.1 and 1.2.
  it.each(['2026', '0b1', '0o7'])(
    'quotes %s in the YAML for steps',
    async (name) => {
      mocks.routes['GET /connections/{name}'] = () =>
        identityConnection({ name });
      renderAt(`/connections/${name}`);
      const heading = await screen.findByRole('heading', {
        name: 'Use it in a DAG',
      });
      const section = within(heading.parentElement!);
      expect(section.getByText(`identity: "${name}"`)).toBeVisible();
      expect(section.getByRole('button', { name: 'Copy YAML' })).toBeVisible();
    }
  );

  it('shows why there is no setup', async () => {
    mocks.routes['GET /connections/{name}'] = () =>
      identityConnection({
        issuer: undefined,
        identity: { roleArn: ROLE, scope: ConnectionIdentityScope.namespace },
      });
    mocks.routes['POST /identity/setup'] = ({ body }) => ({
      ...awsSetup(body as SetupRequest),
      issuer: undefined,
      subject: NAMESPACE,
      terraform: undefined,
      cli: undefined,
      error: 'the server has no issuer',
    });
    renderAt('/connections/warehouse');
    expect(await screen.findByRole('alert')).toHaveTextContent(
      'the server has no issuer'
    );
    expect(screen.queryByLabelText('DAG to trust')).toBeNull();
    expect(setupBodies()).toEqual([{ identity: 'warehouse' }]);
    expect(screen.queryByRole('tab')).toBeNull();
  });

  it('asks for no setup while a name is typed', async () => {
    const user = userEvent.setup();
    renderAt('/connections/warehouse');
    const field = await screen.findByLabelText('DAG to trust');
    await user.type(field, 'dai');
    await typingSettles();
    expect(setupBodies()).toEqual([]);

    await user.type(field, 'ly');
    expect(await screen.findByText(`${NAMESPACE}:dag:daily`)).toBeVisible();
    // The next name takes the setup away before it is complete.
    await user.type(field, '-re');
    expect(screen.queryByText(/^script for/)).toBeNull();
    await typingSettles();
    expect(setupBodies()).toEqual([{ identity: 'warehouse', dag: 'daily' }]);
  });

  // The list holds only the first names that match.
  it('takes a name that Enter confirms', async () => {
    const user = userEvent.setup();
    renderAt('/connections/warehouse');
    await user.type(await screen.findByLabelText('DAG to trust'), 'etl{Enter}');
    expect(await screen.findByText(`${NAMESPACE}:dag:etl`)).toBeVisible();
  });

  it.each([
    ['an admin', true],
    ['others', false],
  ])('offers the library DAGs of a namespace to %s', async (_, isAdmin) => {
    mocks.isAdmin = isAdmin;
    const user = userEvent.setup();
    let query: unknown;
    mocks.routes['GET /dags'] = ({ params }) => ({
      dags: (params as { query: { library?: string } }).query.library
        ? [{ fileName: 'shared' }]
        : [{ fileName: 'daily' }],
    });
    mocks.routes['POST /identity/setup'] = ({ params, body }) => {
      ({ query } = params as { query: unknown });
      return {
        ...awsSetup(body as SetupRequest),
        subject: `${NAMESPACE}:library:shared`,
      };
    };
    renderSetup(ConnectionProviderName.aws, ConnectionIdentityScope.dag, {
      namespace: 'ops',
    });
    await user.click(screen.getByLabelText('DAG to trust'));
    expect(await screen.findByText('daily')).toBeVisible();
    await user.click(await screen.findByText('shared'));
    expect(
      await screen.findByText(`${NAMESPACE}:library:shared`)
    ).toBeVisible();
    expect(setupBodies()).toEqual([{ identity: 'warehouse', dag: 'shared' }]);
    expect(query).toEqual({ remoteNode: 'local', library: 'true' });
    expect(screen.queryAllByRole('button', { name: 'Test' })).toHaveLength(
      isAdmin ? 1 : 0
    );
  });

  it('shows the notes of the server, and explains its error', async () => {
    mocks.routes['POST /identity/setup'] = ({ body }) => ({
      ...awsSetup(body as SetupRequest),
      error: 'no key',
      errorCode: IdentitySetupErrorCode.no_key,
      notes: [
        { code: IdentitySetupNoteCode.inline_subject, message: 'The note.' },
      ],
    });
    renderSetup(ConnectionProviderName.aws, ConnectionIdentityScope.namespace);
    expect(await screen.findByRole('alert')).toHaveTextContent(
      /^This server has no signing key yet/
    );
    expect(screen.getByText('The note.')).toBeVisible();
  });

  it('leads an admin to connect the server, and offers no test', async () => {
    mocks.isAdmin = true;
    mocks.routes['POST /identity/setup'] = ({ body }) => ({
      ...awsSetup(body as SetupRequest),
      error: 'not connected',
      errorCode: IdentitySetupErrorCode.not_connected,
    });
    renderSetup(ConnectionProviderName.aws, ConnectionIdentityScope.namespace);
    expect(await screen.findByRole('alert')).toHaveTextContent(
      /^This server is not connected to Dagu Cloud/
    );
    expect(
      screen.getByRole('link', { name: 'Connect to Dagu Cloud' })
    ).toHaveAttribute('href', '/license');
    expect(screen.queryByRole('button', { name: 'Test' })).toBeNull();
  });

  it('shows a refusal in place, with the trust boundary', async () => {
    const onError = vi.fn();
    mocks.routes['POST /identity/setup'] = () => FORBIDDEN;
    renderSetup(ConnectionProviderName.aws, ConnectionIdentityScope.namespace, {
      onError,
    });
    expect(await screen.findByRole('alert')).toHaveTextContent(
      'Insufficient permissions'
    );
    expect(screen.getByText(TRUST_BOUNDARY)).toBeVisible();
    // This handler raises the notices in the corner of the page.
    expect(onError).not.toHaveBeenCalled();
  });

  it('offers the keys alone where the provider holds them', async () => {
    const user = userEvent.setup();
    mocks.routes['POST /identity/setup'] = ({ body }) => ({
      ...awsSetup(body as SetupRequest),
      provider: ConnectionProviderName.vault,
      keys: 'script for the keys',
    });
    renderSetup(
      ConnectionProviderName.vault,
      ConnectionIdentityScope.namespace
    );
    expect(await screen.findByText(/After a key rotation, run/)).toBeVisible();
    await user.click(screen.getByRole('tab', { name: 'Keys only' }));
    expect(screen.getByText('script for the keys')).toBeVisible();
    expect(
      screen.getByText(
        /an admin first replaces all keys on the Dagu Cloud page/
      )
    ).toBeVisible();
  });

  it.each([
    [{}, /DAGU_PROJECT and DAGU_ROLE/],
    [{ project: 'etl' }, /role to grant in DAGU_ROLE/],
    [
      { serviceAccount: 'loader@etl.example.com' },
      /adds trust, not permissions/,
    ],
  ])('says what the setup for %o grants', async (identity, text) => {
    mocks.routes['POST /identity/setup'] = ({ body }) => ({
      ...awsSetup(body as SetupRequest),
      provider: ConnectionProviderName.gcp,
      identity,
    });
    renderSetup(ConnectionProviderName.gcp, ConnectionIdentityScope.namespace);
    expect(await screen.findByText(text)).toBeVisible();
  });

  // The server then sends neither the issuer nor the sub.
  it('shows no setup without a usable server ID', async () => {
    mocks.routes['GET /connections/{name}'] = () =>
      identityConnection({ issuer: undefined, subjectPrefix: undefined });
    renderAt('/connections/warehouse');
    expect(await screen.findByText(ROLE)).toBeVisible();
    await waitFor(() =>
      expect(screen.queryByText('Trust this server')).toBeNull()
    );
    expect(setupBodies()).toEqual([]);
  });
});
