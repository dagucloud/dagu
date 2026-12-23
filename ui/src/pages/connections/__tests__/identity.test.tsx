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
  IdentityIssuerSource,
  UserRole,
  type components,
} from '@/api/v1/schema';
import { AppBarContext } from '@/contexts/AppBarContext';
import { IdentitySetup } from '@/features/identities/IdentitySetup';
import ConnectionsPage from '..';
import ConnectionPage from '../ConnectionPage';

type Connection = components['schemas']['Connection'];
type SetupRequest = components['schemas']['IdentitySetupRequest'];
type Setup = components['schemas']['IdentitySetup'];
type Handler = (init: { params?: unknown; body?: unknown }) => unknown;

const ROLE = 'arn:aws:iam::111122223333:role/dagu-etl';
const ISSUER = 'https://dagu.example.com/oidc';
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
    issuerSource: IdentityIssuerSource.server,
    issuerPinned: false,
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
    'GET /dags': () => ({ dags: [{ fileName: 'etl/daily' }] }),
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
});

describe('identity connection page', () => {
  it('shows the setup of the DAG that the person picks', async () => {
    const user = userEvent.setup();
    renderAt('/connections/warehouse?workspace=ops');
    expect(
      await screen.findByText(`${NAMESPACE}:dag:<path of the DAG’s file>`)
    ).toBeVisible();
    expect(screen.getByText(ISSUER)).toBeVisible();
    expect(screen.queryByText('Account')).toBeNull();
    expect(screen.queryByRole('heading', { name: 'Tools' })).toBeNull();
    // The sub of this scope names one DAG, so there is no setup without it.
    expect(setupBodies()).toEqual([]);

    await user.click(screen.getByLabelText('DAG to trust'));
    await user.click(await screen.findByText('etl/daily'));
    expect(await screen.findByText(`${NAMESPACE}:dag:etl/daily`)).toBeVisible();
    expect(setupBodies()).toEqual([
      { connection: 'warehouse', dag: 'etl/daily' },
    ]);
    expect(screen.getByText(/can mint a token with any sub/)).toBeVisible();
    expect(screen.getByText(/The issuer is not pinned yet/)).toBeVisible();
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

    // Another answer shows in the form that was picked.
    await user.click(
      screen.getByRole('checkbox', { name: /already has an IAM OIDC provider/ })
    );
    expect(
      await screen.findByRole('link', { name: /Create the stack/ })
    ).toBeVisible();
  });

  // The first token of a server pins its issuer, so the page asks again.
  it('shows the token that a test minted and what the provider said', async () => {
    const user = userEvent.setup();
    mocks.routes['GET /connections/{name}'] = () =>
      identityConnection({
        identity: { roleArn: ROLE, scope: ConnectionIdentityScope.namespace },
      });
    let pinned = false;
    mocks.routes['POST /identity/setup'] = ({ body }) => ({
      ...awsSetup(body as SetupRequest),
      issuerPinned: pinned,
    });
    const test = {
      issuer: ISSUER,
      subject: `${NAMESPACE}:tested`,
      audience: 'sts.amazonaws.com',
      trust: 'The trust policy must accept the provider.',
      notes: ['This sub names the test.'],
    };
    mocks.routes['POST /connections/{name}/test'] = () => {
      pinned = true;
      return {
        services: [{ service: '', ok: false, error: 'AccessDenied' }],
        identity: test,
      };
    };
    renderAt('/connections/warehouse?workspace=ops');
    expect(await screen.findByText(/The issuer is not pinned/)).toBeVisible();
    const results = async () => {
      await user.click(screen.getByRole('button', { name: 'Test' }));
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
    await waitFor(() =>
      expect(screen.queryByText(/The issuer is not pinned/)).toBeNull()
    );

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

  it('shows what to know of the subject', async () => {
    const user = userEvent.setup();
    mocks.routes['POST /identity/setup'] = ({ body }) => ({
      ...awsSetup(body as SetupRequest),
      notes: ['An inline spec can get the same sub.'],
    });
    renderAt('/connections/warehouse?workspace=ops');
    await fill(user, await screen.findByLabelText('DAG to trust'), 'linked');
    expect(
      await screen.findByText('An inline spec can get the same sub.')
    ).toBeVisible();
  });

  // Dagu refuses the setup of a remote node to everyone but an admin.
  it.each([
    ['plant', /only to admins/],
    ['local', 'Insufficient permissions'],
  ])('says why the setup of the node %s is refused', async (node, reason) => {
    mocks.routes['POST /identity/setup'] = () => FORBIDDEN;
    render(
      <SWRConfig value={{ provider: () => new Map() }}>
        <IdentitySetup
          identity={{ connection: 'warehouse' }}
          provider={ConnectionProviderName.aws}
          scope={ConnectionIdentityScope.namespace}
          workspace="ops"
          remoteNode={node}
        />
      </SWRConfig>
    );
    expect(await screen.findByRole('alert')).toHaveTextContent(reason);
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
