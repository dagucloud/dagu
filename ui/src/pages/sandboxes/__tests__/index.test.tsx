// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { render, screen, waitFor, within } from '@testing-library/react';
import userEvent from '@/test/userEvent';
import { MemoryRouter } from 'react-router-dom';
import { beforeEach, describe, expect, it, vi } from 'vitest';
import { SandboxState, UserRole, type components } from '@/api/v1/schema';
import { AppBarContext } from '@/contexts/AppBarContext';
import {
  NamespaceContext,
  type NamespaceContextValue,
} from '@/contexts/NamespaceContext';
import { useClient, useQuery } from '@/hooks/api';
import SandboxesPage, { FIRST_SANDBOX_YAML } from '..';

vi.mock('@/hooks/api', () => ({ useQuery: vi.fn(), useClient: vi.fn() }));
const session = vi.hoisted(() => ({
  role: 'admin' as string,
  terminalEnabled: true,
  runDags: true,
}));
vi.mock('@/contexts/AuthContext', () => ({
  useAuth: () => ({ user: { username: 'alice', role: session.role } }),
  useIsAdmin: () => session.role === 'admin',
}));
vi.mock('@/contexts/ConfigContext', () => ({
  useConfig: () => ({
    authMode: 'builtin',
    terminalEnabled: session.terminalEnabled,
    permissions: { runDags: session.runDags },
  }),
}));

const useQueryMock = useQuery as unknown as ReturnType<typeof vi.fn>;
const useClientMock = useClient as unknown as ReturnType<typeof vi.fn>;

type Sandbox = components['schemas']['Sandbox'];
type SandboxHostNeed = components['schemas']['SandboxHostNeed'];

function sandbox(name: string, overrides: Partial<Sandbox> = {}): Sandbox {
  return {
    namespace: 'default',
    name,
    state: SandboxState.stopped,
    image: 'node:26',
    digest: 'sha256:abc',
    size: 0,
    kept: false,
    uses: [],
    ...overrides,
  };
}

// The list and the host check that the server answers, and the mutations
// that the page calls to read them again.
function answer(
  sandboxes: Sandbox[] | undefined,
  missing: SandboxHostNeed[] = []
) {
  const mutateList = vi.fn();
  useQueryMock.mockImplementation((path: string) =>
    path === '/sandboxes'
      ? { data: sandboxes && { sandboxes }, mutate: mutateList }
      : { data: { missing }, mutate: vi.fn() }
  );
  return mutateList;
}

function renderPage(
  remoteNode = 'local',
  namespaces?: Partial<NamespaceContextValue>
) {
  const page = (
    <AppBarContext.Provider
      value={{ setTitle: vi.fn(), selectedRemoteNode: remoteNode } as never}
    >
      <SandboxesPage />
    </AppBarContext.Provider>
  );
  render(
    <MemoryRouter>
      {namespaces ? (
        <NamespaceContext.Provider value={namespaces as NamespaceContextValue}>
          {page}
        </NamespaceContext.Provider>
      ) : (
        page
      )}
    </MemoryRouter>
  );
}

async function openActions(name: string) {
  await userEvent.click(
    screen.getByRole('button', { name: `Actions for ${name}` })
  );
}

describe('SandboxesPage', () => {
  beforeEach(() => {
    useQueryMock.mockReset();
    useClientMock.mockReset();
    session.role = UserRole.admin;
    session.terminalEnabled = true;
    session.runDags = true;
  });

  it('lists each sandbox with the steps that use it, linked to their runs', () => {
    answer([
      sandbox('dev', {
        state: SandboxState.running,
        image: 'ubuntu:24.04',
        size: 2048,
        kept: true,
        uses: [
          {
            dagName: 'etl',
            dagRunName: 'etl',
            dagRunId: 'run-1',
            stepName: 'build',
          },
        ],
      }),
    ]);
    renderPage();

    expect(useQueryMock).toHaveBeenCalledWith('/sandboxes', {
      params: { query: { remoteNode: 'local' } },
    });
    const row = screen.getByText('dev').closest('tr') as HTMLElement;
    expect(within(row).getByText('Running')).toBeVisible();
    expect(within(row).getByText('Kept')).toBeVisible();
    expect(within(row).getByText('ubuntu:24.04')).toBeVisible();
    expect(within(row).getByText('2.0 KB')).toBeVisible();
    expect(
      within(row).getByRole('link', { name: 'etl / build' })
    ).toHaveAttribute(
      'href',
      '/dags/etl?remoteNode=local&run=run-1&step=build'
    );
  });

  it('shows the YAML of a first sandbox while there is none', () => {
    answer([]);
    renderPage();

    expect(screen.getByText('No sandboxes yet')).toBeVisible();
    expect(screen.getByText(/sandbox: \{ name: dev \}/)).toHaveTextContent(
      FIRST_SANDBOX_YAML.replace(/\n/g, ' ').replace(/\s+/g, ' ')
    );
  });

  it('says what the host lacks to run a sandbox, with the commands to copy', () => {
    answer(
      [],
      [
        { what: 'KVM', fix: 'sudo modprobe kvm' },
        { what: 'this system does not run sandboxes' },
      ]
    );
    renderPage();

    const check = screen.getByRole('region', {
      name: 'This host cannot run a sandbox',
    });
    expect(within(check).getByText('KVM')).toBeVisible();
    expect(within(check).getByText('sudo modprobe kvm')).toBeVisible();
    expect(
      within(check).getByText('this system does not run sandboxes')
    ).toBeVisible();
    expect(
      within(check).getAllByRole('button', { name: 'Copy the commands' })
    ).toHaveLength(1);
  });

  it('says that tools and sign-ins go before it deletes a sandbox', async () => {
    const mutateList = answer([sandbox('dev')]);
    const DELETE = vi.fn().mockResolvedValue({});
    useClientMock.mockReturnValue({ DELETE, POST: vi.fn() });
    renderPage();

    await openActions('dev');
    await userEvent.click(screen.getByRole('menuitem', { name: 'Delete' }));
    const dialog = screen.getByRole('dialog', { name: 'Delete sandbox dev' });
    expect(
      within(dialog).getByText(
        /the tools installed in it and the sign-ins in it/
      )
    ).toBeVisible();
    await userEvent.click(
      within(dialog).getByRole('button', { name: 'Delete' })
    );

    expect(DELETE).toHaveBeenCalledWith('/sandboxes/{namespace}/{name}', {
      params: {
        path: { namespace: 'default', name: 'dev' },
        query: { remoteNode: 'local' },
      },
    });
    await waitFor(() => expect(mutateList).toHaveBeenCalled());
  });

  // A namespace delete leaves the sandboxes of the namespace, which a user
  // with a role in every namespace stops and deletes with that role. The
  // page and its dialog tell them from those of a namespace created again
  // under the same name, and the request names the deleted namespace by its
  // ID.
  it('stops a sandbox of a deleted namespace by its ID, and opens no terminal in it', async () => {
    const deletedNamespaceId = '0b6d1a3e-5c1f-4e7a-9d0b-2f8c1e6a7b3d';
    answer([
      sandbox('dev', { namespace: 'team', state: SandboxState.running }),
      sandbox('dev', {
        namespace: 'team',
        deletedNamespaceId,
        state: SandboxState.running,
      }),
    ]);
    const POST = vi.fn().mockResolvedValue({});
    useClientMock.mockReturnValue({ POST, DELETE: vi.fn() });
    renderPage('local', {
      enabled: true,
      namespaces: ['default', 'team'].map(
        (name) =>
          ({
            name,
            displayName: '',
            state: 'active',
            role: UserRole.admin,
          }) as never
      ),
    });

    const [, created, deleted] = screen.getAllByRole('row');
    expect(within(created!).queryByText('Deleted')).toBeNull();
    within(deleted!).getByText('Deleted');
    await userEvent.click(
      within(deleted!).getByRole('button', { name: 'Actions for dev' })
    );
    expect(
      screen.getAllByRole('menuitem').map((item) => item.textContent)
    ).toEqual(['Stop', 'Delete']);
    await userEvent.click(screen.getByRole('menuitem', { name: 'Stop' }));
    const dialog = screen.getByRole('dialog', { name: 'Stop sandbox dev' });
    within(dialog).getByText('It belongs to the deleted namespace team.');
    await userEvent.click(within(dialog).getByRole('button', { name: 'Stop' }));

    expect(POST).toHaveBeenCalledWith('/sandboxes/{namespace}/{name}/stop', {
      params: {
        path: { namespace: deletedNamespaceId, name: 'dev' },
        query: { remoteNode: 'local' },
      },
    });
  });

  it('shows why the server refused a stop', async () => {
    answer([sandbox('dev', { state: SandboxState.running })]);
    const POST = vi.fn().mockResolvedValue({
      error: { code: 'conflict', message: 'sandbox dev is in use' },
    });
    useClientMock.mockReturnValue({ POST, DELETE: vi.fn() });
    renderPage();

    await openActions('dev');
    await userEvent.click(screen.getByRole('menuitem', { name: 'Stop' }));
    await userEvent.click(
      within(
        screen.getByRole('dialog', { name: 'Stop sandbox dev' })
      ).getByRole('button', { name: 'Stop' })
    );

    expect(await screen.findByRole('alert')).toHaveTextContent(
      'sandbox dev is in use'
    );
  });

  it('offers an operator only the stop', async () => {
    session.role = UserRole.operator;
    answer([sandbox('dev', { state: SandboxState.running })]);
    renderPage();

    await openActions('dev');
    expect(
      screen.getAllByRole('menuitem').map((item) => item.textContent)
    ).toEqual(['Stop']);
    expect(screen.queryByRole('button', { name: 'Open terminal' })).toBeNull();
  });

  it('opens the terminal of a sandbox for an admin', async () => {
    answer([sandbox('dev')]);
    renderPage();

    await openActions('dev');
    expect(
      screen.getByRole('menuitem', { name: 'Open terminal' })
    ).toHaveAttribute('href', '/terminal?sandbox=dev');
  });

  it('says why a sandbox of a remote node opens no terminal here', async () => {
    answer([sandbox('dev')]);
    renderPage('edge-1');

    await openActions('dev');
    const items = screen.getAllByRole('menuitem');
    expect(items[0]).toHaveTextContent(
      'The terminal opens on this server, not on edge-1. Open the UI of edge-1 for a terminal in its sandboxes.'
    );
    expect(items[0]).toHaveAttribute('aria-disabled', 'true');
  });

  it('says how to turn the web terminal on while it is off', async () => {
    session.terminalEnabled = false;
    answer([sandbox('dev')]);
    renderPage();

    await openActions('dev');
    const items = screen.getAllByRole('menuitem');
    expect(items[0]).toHaveTextContent(
      'The web terminal is off. Set DAGU_TERMINAL_ENABLED=true on the server to open terminals.'
    );
    expect(items[0]).toHaveAttribute('aria-disabled', 'true');
  });
});
