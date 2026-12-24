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
  type components,
} from '@/api/v1/schema';
import { AppBarContext } from '@/contexts/AppBarContext';
import { DAGIdentities } from '../DAGIdentities';

type DAG = components['schemas']['DAGDetails'];
type Setup = components['schemas']['IdentitySetup'];

const mocks = vi.hoisted(() => ({
  requests: [] as { params: unknown; body: unknown }[],
  setup: {} as unknown,
  status: 200,
}));

vi.mock('@/hooks/api', () => ({
  useClient: () => ({
    POST: async (_path: string, init: { params: unknown; body: unknown }) => {
      mocks.requests.push(init);
      return mocks.status === 200
        ? { data: mocks.setup, response: { status: 200 } }
        : { error: {}, response: { status: mocks.status } };
    },
  }),
  useQuery: () => ({}),
}));
vi.mock('@/contexts/AuthContext', () => ({
  useAuth: () => ({ user: null }),
  useIsAdmin: () => false,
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
      connection: 'warehouse',
      ofDag: true,
      steps: ['extract', 'onFailure'],
      secrets: ['DB_PASSWORD'],
    },
    {
      provider: ConnectionProviderName.vault,
      identity: VAULT,
      ofDag: false,
      steps: ['load'],
      secrets: [],
    },
  ],
} as DAG;

const SETUP: Setup = {
  provider: ConnectionProviderName.vault,
  identity: VAULT,
  issuer: 'https://console.example.com/oidc/servers/0198',
  subject: 'server:0198:namespace:ops:dag:nightly',
  terraform: 'the configuration',
  cli: 'the script',
  trustBoundary: 'The Dagu server and its workers are one trust domain.',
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
    expect(mocks.requests).toEqual([]);

    const vault = within(items[1]!);
    await user.click(vault.getByRole('button', { name: /load/ }));
    expect(await vault.findByText(SETUP.subject!)).toBeVisible();
    expect(vault.getByText(VAULT.address)).toBeVisible();
    expect(vault.getByText(/can mint a token with any sub/)).toBeVisible();
    expect(vault.getByText(/^The role trusts one DAG/)).toBeVisible();
    // Vault holds the keys that it verifies with.
    expect(vault.getByText(/apply a new one from this page/)).toBeVisible();
    // The workspace is the file's: a DAG inside another's file has no label.
    expect(mocks.requests).toEqual([
      {
        params: { query: { remoteNode: 'local', workspace: 'ops' } },
        body: { provider: 'vault', identity: VAULT, dag: 'nightly' },
      },
    ]);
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

  // A connection tells its provider only in the answer. A managed identity
  // needs its resource group and its name, so half of it asks for nothing.
  it('asks what the client ID of an Azure connection belongs to', async () => {
    const user = userEvent.setup();
    mocks.setup = { ...SETUP, provider: ConnectionProviderName.azure };
    renderDAG(dag);
    await user.click(screen.getByRole('button', { name: /warehouse/ }));
    expect(
      screen.getByRole('link', { name: 'Open the connection' })
    ).toHaveAttribute('href', '/connections/warehouse?workspace=ops');
    await user.click(
      await screen.findByRole('checkbox', { name: /a managed identity/ })
    );
    expect(screen.getByText('Microsoft Entra ID')).toBeVisible();
    await user.type(screen.getByLabelText('Resource group'), 'plant');
    expect(screen.queryByText('the configuration')).toBeNull();
    await user.type(
      screen.getByLabelText('Name of the managed identity'),
      'loader'
    );
    expect(await screen.findByText('the configuration')).toBeVisible();
    expect(mocks.requests.map((request) => request.body)).toEqual([
      { connection: 'warehouse', dag: 'nightly' },
      {
        connection: 'warehouse',
        dag: 'nightly',
        managedIdentity: { resourceGroup: 'plant', name: 'loader' },
      },
    ]);
  });
});
