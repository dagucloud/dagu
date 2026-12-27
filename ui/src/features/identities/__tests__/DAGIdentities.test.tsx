// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { render, screen, within } from '@testing-library/react';
import userEvent from '@/test/userEvent';
import React from 'react';
import { MemoryRouter } from 'react-router-dom';
import { SWRConfig } from 'swr';
import { beforeEach, describe, expect, it, vi } from 'vitest';
import {
  ConnectionIdentityScope,
  ConnectionProviderName,
  IdentitySetupErrorCode,
  type components,
} from '@/api/v1/schema';
import { AppBarContext } from '@/contexts/AppBarContext';
import { DAGIdentities } from '../DAGIdentities';

type DAG = components['schemas']['DAGDetails'];
type Setup = components['schemas']['IdentitySetup'];

type Call = { path: string; params: unknown; body: unknown };

const mocks = vi.hoisted(() => ({
  requests: [] as Call[],
  setup: {} as unknown,
  test: {} as unknown,
  status: 200,
  isAdmin: false,
}));

vi.mock('@/hooks/api', () => ({
  useClient: () => ({
    POST: async (path: string, { params, body }: Omit<Call, 'path'>) => {
      mocks.requests.push({ path, params, body });
      return mocks.status === 200
        ? {
            data: path === '/identity/test' ? mocks.test : mocks.setup,
            response: { status: 200 },
          }
        : { error: {}, response: { status: mocks.status } };
    },
  }),
  useQuery: () => ({}),
}));
vi.mock('@/contexts/AuthContext', () => ({
  useAuth: () => ({ user: null }),
  useIsAdmin: () => mocks.isAdmin,
  useCanWriteForWorkspace: () => true,
  useCanExecuteForWorkspace: () => true,
}));
vi.mock('@/contexts/ConfigContext', () => ({
  useConfig: () => ({ authMode: 'none' }),
}));

const VAULT = {
  address: 'https://vault.example.com:8200',
  role: 'etl',
  audience: 'vault',
  scope: ConnectionIdentityScope.dag,
};

const dag = {
  name: 'nightly',
  identities: [
    {
      name: 'warehouse',
      connection: 'warehouse',
      ofDag: true,
      steps: ['extract', 'onFailure'],
      secrets: ['DB_PASSWORD'],
    },
    {
      name: 'https://vault.example.com:8200/etl',
      provider: ConnectionProviderName.vault,
      identity: VAULT,
      ofDag: false,
      steps: ['load'],
      secrets: [],
    },
  ],
} as DAG;

const TRUST_BOUNDARY = /can use this identity.*use separate servers/;

const SETUP: Setup = {
  provider: ConnectionProviderName.vault,
  identity: VAULT,
  issuer: 'https://console.example.com/oidc/servers/0198',
  subject: 'server:0198:namespace:ops:dag:nightly',
  terraform: 'the configuration',
  cli: 'the script',
  keys: 'the script of the keys',
  trustBoundary: 'The server is one trust domain.',
  notes: [],
};

function renderDAG(value: DAG, remoteNode = 'local') {
  return render(
    <SWRConfig value={{ provider: () => new Map(), dedupingInterval: 0 }}>
      <AppBarContext.Provider
        value={{ selectedRemoteNode: remoteNode } as never}
      >
        <MemoryRouter>
          <DAGIdentities dag={value} fileName="nightly" workspace="ops" />
        </MemoryRouter>
      </AppBarContext.Provider>
    </SWRConfig>
  );
}

beforeEach(() => {
  mocks.requests = [];
  mocks.setup = SETUP;
  mocks.status = 200;
  mocks.isAdmin = false;
});

describe('DAGIdentities', () => {
  it('shows nothing for a DAG that names no identity', () => {
    renderDAG({ name: 'plain' } as DAG);
    expect(screen.queryByText('Identities')).toBeNull();
  });

  it('asks for the setup of an identity once it is opened', async () => {
    const user = userEvent.setup();
    renderDAG(dag);
    const items = screen.getAllByRole('listitem');
    expect(items).toHaveLength(2);
    expect(items[0]).toHaveTextContent('Steps: extract, onFailure');
    expect(items[0]).toHaveTextContent('Secrets: DB_PASSWORD');
    expect(items[0]).toHaveTextContent('DAG default');
    expect(items[1]).toHaveTextContent('Steps: load');
    expect(items[1]).not.toHaveTextContent('DAG default');
    expect(screen.queryByRole('alert')).toBeNull();
    expect(mocks.requests).toEqual([]);

    const vault = within(items[1]!);
    await user.click(vault.getByRole('button', { name: /load/ }));
    expect(await vault.findByText(SETUP.subject!)).toBeVisible();
    expect(vault.getByText(VAULT.address)).toBeVisible();
    expect(vault.getByText(TRUST_BOUNDARY)).toBeVisible();
    // Vault holds the keys that it verifies with.
    expect(vault.getByText(/After a key rotation, run/)).toBeVisible();
    // The workspace is the file's: a DAG inside another's file has no label.
    const request = {
      params: { query: { remoteNode: 'local', workspace: 'ops' } },
      body: { identity: dag.identities![1]!.name, dag: 'nightly' },
    };
    expect(mocks.requests).toEqual([{ path: '/identity/setup', ...request }]);

    // The test is one of the same DAG.
    mocks.requests = [];
    mocks.test = { ok: true, principal: 'etl with policies db', notes: [] };
    await user.click(vault.getByRole('button', { name: 'Test' }));
    expect(
      await vault.findByText('Accepted as etl with policies db')
    ).toBeVisible();
    expect(mocks.requests).toContainEqual({
      path: '/identity/test',
      ...request,
    });
  });

  it('says once, with every row closed, that the server is not connected', async () => {
    const user = userEvent.setup();
    const errorCode = IdentitySetupErrorCode.not_connected;
    mocks.isAdmin = true;
    mocks.setup = { ...SETUP, error: 'not connected', errorCode };
    renderDAG({ ...dag, identityErrorCode: errorCode });
    expect(screen.getByRole('alert')).toHaveTextContent(
      /^This server is not connected to Dagu Cloud/
    );
    expect(
      screen.getByRole('link', { name: 'Plan & features' })
    ).toHaveAttribute('href', '/settings');
    expect(mocks.requests).toEqual([]);

    // An opened row leaves it to the section.
    await user.click(screen.getByRole('button', { name: /load/ }));
    expect(await screen.findByText(SETUP.subject!)).toBeVisible();
    expect(screen.getAllByRole('alert')).toHaveLength(1);
  });

  it('leaves the plan page to an admin', () => {
    renderDAG({
      ...dag,
      identityErrorCode: IdentitySetupErrorCode.not_connected,
    });
    expect(screen.getByRole('alert')).toBeVisible();
    expect(screen.queryByRole('link', { name: 'Plan & features' })).toBeNull();
  });

  // No server lets another one test its identities.
  it('offers no test of a DAG on a remote node', async () => {
    const user = userEvent.setup();
    renderDAG(dag, 'plant');
    await user.click(screen.getByRole('button', { name: /load/ }));
    expect(await screen.findByText(SETUP.subject!)).toBeVisible();
    expect(screen.queryByRole('button', { name: 'Test' })).toBeNull();
  });

  // Dagu refuses the setup of a remote node to everyone but an admin.
  it('says where to open the setup of a DAG on a remote node', async () => {
    const user = userEvent.setup();
    mocks.status = 403;
    renderDAG(dag, 'plant');
    await user.click(screen.getByRole('button', { name: /load/ }));
    expect(await screen.findByRole('alert')).toHaveTextContent(
      'Open this page on that server instead.'
    );
  });

  it('tells the provider of a connection once the answer does', async () => {
    const user = userEvent.setup();
    mocks.setup = { ...SETUP, provider: ConnectionProviderName.azure };
    renderDAG(dag);
    await user.click(screen.getByRole('button', { name: /warehouse/ }));
    expect(
      screen.getByRole('link', { name: 'Open the connection' })
    ).toHaveAttribute('href', '/connections/warehouse?workspace=ops');
    expect(await screen.findByText('Microsoft Entra ID')).toBeVisible();
    expect(mocks.requests.map((request) => request.body)).toEqual([
      { identity: 'warehouse', dag: 'nightly' },
    ]);
  });
});
