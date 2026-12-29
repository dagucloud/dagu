// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { render, screen } from '@testing-library/react';
import userEvent from '@/test/userEvent';
import { MemoryRouter } from 'react-router-dom';
import { beforeEach, describe, expect, it, vi } from 'vitest';
import {
  ConnectionIdentityScope,
  ConnectionProviderName,
  type components,
} from '@/api/v1/schema';
import { RemoteNodeProvider } from '@/contexts/RemoteNodeContext';
import type { DAGPageData } from '../../contracts';
import {
  WorkspaceDataContext,
  type WorkspaceDataValue,
} from '../../data/context';
import {
  WorkflowDeleteButton,
  WorkflowRenameButton,
} from '../WorkflowEditButtons';

type DAGIdentity = components['schemas']['DAGIdentity'];

const mocks = vi.hoisted(() => ({
  canWrite: true,
  query: vi.fn(),
  connections: {} as { data?: unknown; error?: unknown },
}));

vi.mock('@/contexts/AuthContext', () => ({
  useCanWrite: () => mocks.canWrite,
}));
vi.mock('@/hooks/api', () => ({
  useClient: () => ({ POST: vi.fn(), PUT: vi.fn(), DELETE: vi.fn() }),
  useQuery: (path: string, init: unknown) => {
    if (init === null) return {};
    mocks.query(path, init);
    return mocks.connections;
  },
}));
vi.mock('@/components/ui/error-modal', () => ({
  useErrorModal: () => ({ showError: vi.fn() }),
}));

function buttons({
  remoteNode = 'local',
  identities,
  localIdentities,
}: {
  remoteNode?: string;
  identities?: DAGIdentity[];
  /** Those of a DAG defined in the same file. */
  localIdentities?: DAGIdentity[];
} = {}) {
  const dagData = {
    dag: { name: 'etl', identities },
    localDags: [
      { name: 'load', errors: [], dag: { identities: localIdentities } },
    ],
  } as unknown as DAGPageData;
  return (
    <MemoryRouter initialEntries={['/dags/etl']}>
      <RemoteNodeProvider remoteNode={remoteNode}>
        <WorkspaceDataContext.Provider
          value={{ dagData, remoteNode } as WorkspaceDataValue}
        >
          <WorkflowRenameButton fileName="etl" />
          <WorkflowDeleteButton fileName="etl" />
        </WorkspaceDataContext.Provider>
      </RemoteNodeProvider>
    </MemoryRouter>
  );
}

const renderButtons = (options?: Parameters<typeof buttons>[0]) =>
  render(buttons(options));

beforeEach(() => {
  mocks.canWrite = true;
  mocks.query.mockReset();
  mocks.connections = {};
});

describe('WorkflowRenameButton and WorkflowDeleteButton', () => {
  it('shows Rename and Delete as icon buttons with a name and a tooltip', () => {
    renderButtons();
    for (const name of ['Rename', 'Delete']) {
      const button = screen.getByRole('button', { name });
      expect(button).toHaveAttribute('title', name);
      expect(button.querySelector('svg')).not.toBeNull();
      expect(button).toHaveTextContent('');
    }
  });

  it('puts Rename before Delete', () => {
    renderButtons();
    const rename = screen.getByRole('button', { name: 'Rename' });
    const remove = screen.getByRole('button', { name: 'Delete' });
    expect(
      rename.compareDocumentPosition(remove) & Node.DOCUMENT_POSITION_FOLLOWING
    ).toBeTruthy();
  });

  // The default focus colour of the accent gives red text a contrast under
  // 4.5:1 in light mode.
  it('keeps Delete readable with the destructive colour', () => {
    renderButtons();
    expect(screen.getByRole('button', { name: 'Delete' })).toHaveClass(
      'text-destructive'
    );
  });

  // parity:edit-rename
  it('opens the rename dialog', async () => {
    renderButtons();
    await userEvent.click(screen.getByRole('button', { name: 'Rename' }));
    expect(
      await screen.findByRole('dialog', { name: 'Rename workflow' })
    ).toBeInTheDocument();
    expect(screen.getByLabelText('Workflow name')).toHaveValue('etl');
  });

  // parity:edit-delete
  it('opens the delete confirmation', async () => {
    renderButtons();
    await userEvent.click(screen.getByRole('button', { name: 'Delete' }));
    expect(
      await screen.findByText('Do you really want to delete this workflow?')
    ).toBeInTheDocument();
  });

  // parity:edit-permission
  it('shows neither button without write permission', () => {
    mocks.canWrite = false;
    renderButtons();
    expect(screen.queryByRole('button', { name: 'Rename' })).toBeNull();
    expect(screen.queryByRole('button', { name: 'Delete' })).toBeNull();
  });
});

describe('the rename dialog of a workflow with identities', () => {
  const use = { ofDag: true, steps: [], secrets: [] };
  const target = (
    provider: ConnectionProviderName,
    scope?: ConnectionIdentityScope
  ): DAGIdentity => ({ ...use, name: provider, provider, identity: { scope } });
  const warehouse: DAGIdentity = {
    ...use,
    name: 'warehouse',
    connection: 'warehouse',
  };
  const { aws, azure } = ConnectionProviderName;
  const { dag, namespace } = ConnectionIdentityScope;

  const listOf = (scope: ConnectionIdentityScope) => ({
    connections: [
      { name: 'other', provider: aws, identity: { scope: dag } },
      { name: 'warehouse', provider: aws, identity: { scope } },
    ],
  });

  async function openRename() {
    await userEvent.click(screen.getByRole('button', { name: 'Rename' }));
    await screen.findByRole('dialog', { name: 'Rename workflow' });
  }
  const warning = () => screen.queryByText(/trusts this DAG by its file name/);

  // Without a scope, that of azure is the namespace and that of others the DAG.
  it.each([
    { name: 'the default of aws', identities: [target(aws)], warns: true },
    { name: 'the default of azure', identities: [target(azure)], warns: false },
    { name: 'dag', identities: [target(azure, dag)], warns: true },
    { name: 'namespace', identities: [target(aws, namespace)], warns: false },
    {
      name: 'dag, besides a connection',
      identities: [target(aws), warehouse],
      warns: true,
    },
  ])(
    'warns only if the sub names the file: scope $name',
    async ({ identities, warns }) => {
      renderButtons({ identities });
      await openRename();
      expect(warning() !== null).toBe(warns);
      expect(screen.getByRole('button', { name: 'Rename' })).toBeEnabled();
      expect(mocks.query).not.toHaveBeenCalled();
    }
  );

  it('warns for the identity of a DAG defined in the same file', async () => {
    renderButtons({ localIdentities: [target(aws)] });
    await openRename();
    expect(warning()).toBeInTheDocument();
  });

  it('shows no warning and sends no request without an identity', async () => {
    renderButtons();
    await openRename();
    expect(warning()).toBeNull();
    expect(mocks.query).not.toHaveBeenCalled();
  });

  it.each([
    { scope: dag, warns: true },
    { scope: namespace, warns: false },
  ])(
    'reads the scope $scope of a connection once the dialog opens',
    async ({ scope, warns }) => {
      mocks.connections = { data: listOf(scope) };
      renderButtons({ identities: [warehouse] });
      expect(mocks.query).not.toHaveBeenCalled();
      await openRename();
      expect(mocks.query).toHaveBeenCalledWith('/connections', {
        params: { query: { remoteNode: 'local' } },
      });
      expect(warning() !== null).toBe(warns);
    }
  );

  it.each([
    { name: 'without an earlier answer', data: undefined },
    { name: 'after an answer of another scope', data: listOf(namespace) },
  ])('warns if the read of the connections fails $name', async ({ data }) => {
    mocks.connections = { data, error: { message: 'no access' } };
    renderButtons({ identities: [warehouse] });
    await openRename();
    expect(warning()).toBeInTheDocument();
  });

  it('warns for a connection that was removed', async () => {
    mocks.connections = { data: { connections: [] } };
    renderButtons({ identities: [warehouse] });
    await openRename();
    expect(warning()).toBeInTheDocument();
  });

  // The focus is on the name when the dialog opens.
  it('describes the name with a warning that is there on open', async () => {
    renderButtons({ identities: [target(aws)] });
    await openRename();
    const name = screen.getByLabelText('Workflow name');
    expect(name).toHaveFocus();
    expect(name).toHaveAccessibleDescription(/trusts this DAG/);
  });

  // A screen reader announces only what changes in a status that it knows.
  it('announces a warning that comes after the dialog opened', async () => {
    const { rerender } = renderButtons({ identities: [warehouse] });
    await openRename();
    const status = screen.getByRole('status');
    expect(status).toBeEmptyDOMElement();
    mocks.connections = { data: listOf(dag) };
    rerender(buttons({ identities: [warehouse] }));
    expect(status).toHaveTextContent(/trusts this DAG/);
  });

  // No server forwards a request for connections to a remote node.
  it('warns without a request for a connection of a remote node', async () => {
    renderButtons({ remoteNode: 'remote-a', identities: [warehouse] });
    await openRename();
    expect(warning()).toBeInTheDocument();
    expect(mocks.query).not.toHaveBeenCalled();
  });
});
