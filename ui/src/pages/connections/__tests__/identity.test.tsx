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

type Connection = components['schemas']['Connection'];
type SetupRequest = components['schemas']['IdentitySetupRequest'];
type Setup = components['schemas']['IdentitySetup'];
type Handler = (init: { params?: unknown; body?: unknown }) => unknown;

const ROLE = 'arn:aws:iam::111122223333:role/dagu-etl';
const ISSUER = 'https://console.example.com/oidc/servers/0198';
const NAMESPACE = 'server:0198:namespace:ops';

/** What a handler returns to refuse the caller. */
const FORBIDDEN = Symbol('forbidden');

const mocks = vi.hoisted(() => ({
  routes: {} as Record<string, Handler>,
  bodies: {} as Record<string, unknown[]>,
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
  useAuth: () => ({ user: { role: UserRole.manager } }),
  useIsAdmin: () => false,
}));
vi.mock('@/contexts/ConfigContext', () => ({
  useConfig: () => ({ authMode: 'builtin' }),
}));

function identityConnection(overrides: Partial<Connection> = {}): Connection {
  return {
    name: 'warehouse',
    workspace: 'ops',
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
    cloudFormation: {
      template: 'the template',
      templateFile: 'dagu-aws-trust.yaml',
      cli: 'the stack script',
      account: '111122223333',
      quickCreateLink: 'https://console.aws.amazon.com/cloudformation',
    },
    trustBoundary: 'DAG authors can mint a token with any sub.',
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
  {
    namespaces = false,
    onError,
  }: { namespaces?: boolean; onError?: () => void } = {}
) {
  return render(
    <SWRConfig value={{ provider: () => new Map(), onError }}>
      <NamespaceContext.Provider
        value={{ enabled: namespaces, namespace: '' } as never}
      >
        <IdentitySetup
          identity={{ connection: 'warehouse' }}
          provider={provider}
          scope={scope}
          workspace="ops"
          remoteNode="local"
        />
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
});

describe('identity connection wizard', () => {
  it('asks for the settings that the server lists, and opens the page', async () => {
    const user = userEvent.setup();
    mocks.routes['POST /connections'] = () => identityConnection();
    renderAt('/connections?workspace=ops');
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
    renderAt('/connections?workspace=ops');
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
    // One role cannot trust a second DAG.
    expect(dialog.getByText(/^The role trusts one DAG/)).toBeVisible();
  });
});

describe('identity connection page', () => {
  it('shows the setup of the DAG that the person picks', async () => {
    const user = userEvent.setup();
    renderAt('/connections/warehouse?workspace=ops');
    expect(
      await screen.findByText(/can mint a token with any sub/)
    ).toBeVisible();
    expect(screen.queryByText('Account')).toBeNull();
    expect(screen.queryByRole('heading', { name: 'Tools' })).toBeNull();
    // The sub of this scope names one DAG, so there is no setup without it.
    expect(setupBodies()).toEqual([]);

    await user.click(screen.getByLabelText('DAG to trust'));
    await user.click(await screen.findByText('daily'));
    expect(await screen.findByText(`${NAMESPACE}:dag:daily`)).toBeVisible();
    expect(screen.getByText(ISSUER)).toBeVisible();
    expect(setupBodies()).toEqual([{ connection: 'warehouse', dag: 'daily' }]);
    expect(screen.getByText(/can mint a token with any sub/)).toBeVisible();
    expect(screen.getByText(/^terraform for/)).toBeVisible();

    // No document of the old answer stays to copy.
    await user.click(
      screen.getByRole('checkbox', { name: /already has an IAM OIDC provider/ })
    );
    expect(screen.queryByText(/^terraform for/)).toBeNull();
    expect(
      await screen.findByText(/^terraform for .*"providerExists":true/)
    ).toBeVisible();

    await user.click(screen.getByRole('tab', { name: 'CloudFormation' }));
    expect(
      screen.getByRole('link', { name: /Create the stack/ })
    ).toHaveAttribute('href', 'https://console.aws.amazon.com/cloudformation');
    expect(
      screen.getByText(/Sign in to AWS account 111122223333/)
    ).toBeVisible();
    expect(
      screen.getByText(/must already list the audience sts\.amazonaws\.com/)
    ).toBeVisible();
    expect(
      screen.getByText(/^The script saves the template as dagu-aws-trust\.yaml/)
    ).toBeVisible();
    expect(screen.getByText('the stack script')).toBeVisible();

    // Another answer shows in the form that was picked.
    await user.click(
      screen.getByRole('checkbox', { name: /already has an IAM OIDC provider/ })
    );
    expect(
      await screen.findByRole('link', { name: /Create the stack/ })
    ).toBeVisible();
  });

  it('shows the token that a test minted and what the provider said', async () => {
    const user = userEvent.setup();
    mocks.routes['GET /connections/{name}'] = () =>
      identityConnection({
        identity: { roleArn: ROLE, scope: ConnectionIdentityScope.namespace },
      });
    const test = {
      issuer: ISSUER,
      subject: `${NAMESPACE}:tested`,
      audience: 'sts.amazonaws.com',
      trust: 'The trust policy must accept the provider.',
      notes: ['This sub names the test.'],
    };
    mocks.routes['POST /connections/{name}/test'] = () => ({
      services: [{ service: '', ok: false, error: 'AccessDenied' }],
      identity: test,
    });
    renderAt('/connections/warehouse?workspace=ops');
    const results = async () => {
      await user.click(await screen.findByRole('button', { name: 'Test' }));
      const heading = await screen.findByRole('heading', {
        name: 'Test results',
      });
      return within(heading.parentElement!);
    };
    let result = await results();
    expect(result.getByText('AWS')).toBeVisible();
    expect(result.getByText('AccessDenied')).toBeVisible();
    expect(result.getByText(test.subject)).toBeVisible();
    expect(result.getByText(test.trust)).toBeVisible();
    expect(result.getByText(test.notes[0]!)).toBeVisible();
    expect(result.queryByText('MCP server')).toBeNull();
    // A trust of the namespace also covers the test.
    expect(result.queryByText(/^If the provider refused/)).toBeNull();

    mocks.routes['POST /connections/{name}/test'] = () => ({
      services: [{ service: '', ok: true }],
      identity: { ...test, principal: 'arn:aws:sts::111122223333:etl' },
    });
    result = await results();
    expect(
      await result.findByText('Accepted as arn:aws:sts::111122223333:etl')
    ).toBeVisible();

    // The token of an oidc identity goes to no provider.
    mocks.routes['POST /connections/{name}/test'] = () => ({
      services: [{ service: '', ok: true }],
      identity: test,
    });
    result = await results();
    expect(await result.findByText(/no provider checked it/)).toBeVisible();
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
    mocks.routes['POST /connections/{name}/test'] = () => {
      hasKey = true;
      return { services: [{ service: '', ok: false, error: 'AccessDenied' }] };
    };
    renderAt('/connections/warehouse?workspace=ops');
    expect(await screen.findByText(/has no signing key yet/)).toBeVisible();
    await user.click(screen.getByRole('button', { name: 'Test' }));
    expect(await screen.findByText(/^terraform for/)).toBeVisible();
    expect(screen.queryByText(/has no signing key yet/)).toBeNull();
  });

  it('says that a trust of one DAG refuses the test', async () => {
    const user = userEvent.setup();
    const note = 'A DAG has another sub.';
    mocks.routes['POST /connections/{name}/test'] = () => ({
      services: [{ service: '', ok: false, error: 'AccessDenied' }],
      identity: {
        issuer: ISSUER,
        subject: `${NAMESPACE}:test:warehouse`,
        audience: 'sts.amazonaws.com',
        trust: 'The trust policy must accept the provider.',
        notes: [note],
      },
    });
    renderAt('/connections/warehouse?workspace=ops');
    await user.click(await screen.findByRole('button', { name: 'Test' }));
    expect(await screen.findByText('AccessDenied')).toBeVisible();
    expect(screen.getByText('The test failed.')).toBeVisible();
    // The answer does not tell a refusal from a provider that is down.
    expect(screen.getByText(/^If the provider refused the/)).toBeVisible();
    expect(screen.getByText(note)).toBeVisible();
  });

  // Bare, each of these names would be a number to the server's parser, which
  // reads the numbers of YAML 1.1 and 1.2.
  it.each(['2026', '0b1', '0o7'])(
    'quotes %s in the YAML for steps',
    async (name) => {
      mocks.routes['GET /connections/{name}'] = () =>
        identityConnection({ name });
      renderAt(`/connections/${name}?workspace=ops`);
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
      cloudFormation: undefined,
      error: 'the server has no issuer',
    });
    renderAt('/connections/warehouse?workspace=ops');
    expect(await screen.findByRole('alert')).toHaveTextContent(
      'the server has no issuer'
    );
    expect(screen.queryByLabelText('DAG to trust')).toBeNull();
    expect(setupBodies()).toEqual([{ connection: 'warehouse' }]);
    expect(screen.queryByRole('tab')).toBeNull();
  });

  it('asks for no setup while a name is typed', async () => {
    const user = userEvent.setup();
    renderAt('/connections/warehouse?workspace=ops');
    const field = await screen.findByLabelText('DAG to trust');
    await user.type(field, 'dai');
    await typingSettles();
    expect(setupBodies()).toEqual([]);

    await user.type(field, 'ly');
    expect(await screen.findByText(`${NAMESPACE}:dag:daily`)).toBeVisible();
    // The next name takes the setup away before it is complete.
    await user.type(field, '-re');
    expect(screen.queryByText(/^terraform for/)).toBeNull();
    await typingSettles();
    expect(setupBodies()).toEqual([{ connection: 'warehouse', dag: 'daily' }]);
  });

  // The list holds only the first names that match.
  it('takes a name that Enter confirms', async () => {
    const user = userEvent.setup();
    renderAt('/connections/warehouse?workspace=ops');
    await user.type(await screen.findByLabelText('DAG to trust'), 'etl{Enter}');
    expect(await screen.findByText(`${NAMESPACE}:dag:etl`)).toBeVisible();
  });

  it('offers the library DAGs of a namespace', async () => {
    const user = userEvent.setup();
    mocks.routes['GET /dags'] = ({ params }) => ({
      dags: (params as { query: { library?: string } }).query.library
        ? [{ fileName: 'shared' }]
        : [{ fileName: 'daily' }],
    });
    mocks.routes['POST /identity/setup'] = ({ body }) => ({
      ...awsSetup(body as SetupRequest),
      subject: `${NAMESPACE}:library:shared`,
    });
    renderSetup(ConnectionProviderName.aws, ConnectionIdentityScope.dag, {
      namespaces: true,
    });
    await user.click(screen.getByLabelText('DAG to trust'));
    expect(await screen.findByText('daily')).toBeVisible();
    await user.click(await screen.findByText('shared'));
    expect(
      await screen.findByText(`${NAMESPACE}:library:shared`)
    ).toBeVisible();
    expect(setupBodies()).toEqual([{ connection: 'warehouse', dag: 'shared' }]);
  });

  it('explains the errors and notes that it knows', async () => {
    mocks.routes['POST /identity/setup'] = ({ body }) => ({
      ...awsSetup(body as SetupRequest),
      error: 'no key',
      errorCode: IdentitySetupErrorCode.no_key,
      notes: [
        { code: IdentitySetupNoteCode.inline_subject, message: 'inline' },
        { code: 'newer', message: 'A note of a newer server.' },
      ],
    });
    renderSetup(ConnectionProviderName.aws, ConnectionIdentityScope.namespace);
    expect(await screen.findByRole('alert')).toHaveTextContent(
      /^This server has no signing key yet/
    );
    expect(
      screen.getByText(/^The sub holds only the name of this DAG/)
    ).toBeVisible();
    expect(screen.getByText('A note of a newer server.')).toBeVisible();
  });

  it('says that the server is not connected to Dagu Cloud', async () => {
    mocks.routes['POST /identity/setup'] = ({ body }) => ({
      ...awsSetup(body as SetupRequest),
      error: 'not connected',
      errorCode: IdentitySetupErrorCode.not_connected,
    });
    renderSetup(ConnectionProviderName.aws, ConnectionIdentityScope.namespace);
    expect(await screen.findByRole('alert')).toHaveTextContent(
      /^This server is not connected to Dagu Cloud/
    );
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
    expect(screen.getByText(/can mint a token with any sub/)).toBeVisible();
    // This handler raises the notices in the corner of the page.
    expect(onError).not.toHaveBeenCalled();
  });

  it('says how new keys reach an auth mount that exists', async () => {
    const user = userEvent.setup();
    mocks.routes['POST /identity/setup'] = ({ body }) => ({
      ...awsSetup(body as SetupRequest),
      provider: ConnectionProviderName.vault,
      cloudFormation: undefined,
    });
    renderSetup(
      ConnectionProviderName.vault,
      ConnectionIdentityScope.namespace
    );
    expect(await screen.findByText(/apply a new one from this/)).toBeVisible();
    await user.click(
      screen.getByRole('checkbox', { name: /auth method exists/ })
    );
    expect(await screen.findByText(/^This form holds no keys/)).toBeVisible();
    await user.click(screen.getByRole('tab', { name: 'CLI' }));
    expect(screen.getByText(/check above that the provider/)).toBeVisible();
    // The script for a new mount stops at the one that it made.
    await user.click(
      screen.getByRole('checkbox', { name: /auth method exists/ })
    );
    expect(
      await screen.findByText(/check above that the provider/)
    ).toBeVisible();
  });

  it.each([
    [{}, /DAGU_PROJECT and DAGU_ROLE/],
    [{ project: 'etl' }, /in DAGU_ROLE/],
    [{ serviceAccount: 'loader@etl.example.com' }, /no permission beyond/],
  ])('says what the setup for %o grants', async (identity, text) => {
    mocks.routes['POST /identity/setup'] = ({ body }) => ({
      ...awsSetup(body as SetupRequest),
      provider: ConnectionProviderName.gcp,
      identity,
    });
    renderSetup(ConnectionProviderName.gcp, ConnectionIdentityScope.namespace);
    expect(await screen.findByText(text)).toBeVisible();
  });

  it('asks for a managed identity by its bare names', async () => {
    const user = userEvent.setup();
    renderSetup(
      ConnectionProviderName.azure,
      ConnectionIdentityScope.namespace
    );
    await user.click(
      screen.getByRole('checkbox', { name: /managed identity/ })
    );
    await fill(user, screen.getByLabelText('Resource group'), 'rg1 ');
    await fill(
      user,
      screen.getByLabelText('Name of the managed identity'),
      ' loader'
    );
    await waitFor(() =>
      expect(setupBodies()).toContainEqual({
        connection: 'warehouse',
        managedIdentity: { resourceGroup: 'rg1', name: 'loader' },
      })
    );
  });

  // The server then sends neither the issuer nor the sub.
  it('shows no setup while workload identity is off', async () => {
    mocks.routes['GET /connections/{name}'] = () =>
      identityConnection({ issuer: undefined, subjectPrefix: undefined });
    renderAt('/connections/warehouse?workspace=ops');
    expect(await screen.findByText(ROLE)).toBeVisible();
    await waitFor(() =>
      expect(screen.queryByText('Trust this server')).toBeNull()
    );
    expect(setupBodies()).toEqual([]);
  });
});
