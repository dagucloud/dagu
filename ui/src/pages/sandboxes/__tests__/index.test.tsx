// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import {
  act,
  cleanup,
  render,
  screen,
  waitFor,
  within,
} from '@testing-library/react';
import React from 'react';
import userEvent from '@/test/userEvent';
import { MemoryRouter, Route, Routes, useLocation } from 'react-router-dom';
import { beforeEach, describe, expect, it, vi } from 'vitest';
import {
  SandboxHostSettingSourceKind,
  SandboxState,
  UserRole,
  type components,
} from '@/api/v1/schema';
import { AppBarContext } from '@/contexts/AppBarContext';
import {
  NamespaceContext,
  type NamespaceContextValue,
} from '@/contexts/NamespaceContext';
import { useClient, useQuery } from '@/hooks/api';
import { sandboxSettings } from '@/test/sandboxSettings';
import SandboxesPage, { FIRST_SANDBOX_YAML } from '..';

vi.mock('@/hooks/api', () => ({ useQuery: vi.fn(), useClient: vi.fn() }));
// The terminal shows the query of its socket.
vi.mock('@/features/terminal/WebTerminal', () => ({
  WebTerminal: ({ params }: { params: Record<string, string> }) => (
    <div data-testid="terminal">{JSON.stringify(params)}</div>
  ),
}));
const session = vi.hoisted(() => ({
  role: 'admin' as string,
  authMode: 'builtin' as string,
  sandboxSupported: true,
  runDags: true,
}));
vi.mock('@/contexts/AuthContext', () => ({
  useAuth: () => ({ user: { username: 'alice', role: session.role } }),
  useIsAdmin: () => session.role === 'admin',
}));
vi.mock('@/contexts/ConfigContext', () => ({
  useConfig: () => ({
    authMode: session.authMode,
    // The shell of the host stays off, as by default: a shell in a sandbox
    // needs no setting (Spec 117).
    terminalEnabled: false,
    sandboxSupported: session.sandboxSupported,
    permissions: { writeDags: true, runDags: session.runDags },
  }),
}));

const useQueryMock = useQuery as unknown as ReturnType<typeof vi.fn>;
const useClientMock = useClient as unknown as ReturnType<typeof vi.fn>;

type Sandbox = components['schemas']['Sandbox'];
type SandboxHost = components['schemas']['SandboxHost'];
type SandboxHostNeed = components['schemas']['SandboxHostNeed'];
type SandboxSignIn = components['schemas']['SandboxSignIn'];

const MIB = 1024 ** 2;
const GIB = 1024 ** 3;
const DAY = 24 * 60 * 60;

// The settings that each host answers, and the mutation of them.
let hostSettings = sandboxSettings();
const mutateSettings = vi.fn();

function sandbox(name: string, overrides: Partial<Sandbox> = {}): Sandbox {
  return {
    namespace: 'default',
    name,
    state: SandboxState.stopped,
    image: 'node:26',
    digest: 'sha256:abc',
    size: 0,
    uses: [],
    ...overrides,
  };
}

// The list and the host check that the server answers, and the mutation
// of the list, which shows the sandboxes that it is given.
function answer(
  sandboxes: Sandbox[] | undefined,
  missing: SandboxHostNeed[] = [],
  supported = true
) {
  const list = { sandboxes, rerenders: new Set<() => void>() };
  const mutateList = vi.fn(async (data?: { sandboxes: Sandbox[] }) => {
    if (data) list.sandboxes = data.sandboxes;
    for (const rerender of list.rerenders) rerender();
  });
  useQueryMock.mockImplementation((path: string, request: unknown) => {
    const [, rerender] = React.useReducer((count: number) => count + 1, 0);
    if (path === '/sandboxes/sign-ins') {
      return { data: { signIns: [] }, mutate: vi.fn() };
    }
    if (path === '/sandboxes/settings') {
      return request === null
        ? { mutate: mutateSettings }
        : { data: hostSettings, mutate: mutateSettings };
    }
    if (path !== '/sandboxes') {
      return { data: { supported, missing }, mutate: vi.fn() };
    }
    list.rerenders.add(rerender);
    return {
      data: list.sandboxes && { sandboxes: list.sandboxes },
      mutate: mutateList,
    };
  });
  return mutateList;
}

// The hosts that the server lists: its own, and those of workers, with the
// sandboxes of each by ID, or the error of the read of them. missing is
// what the host of the server lacks, and workersError why the hosts of
// some workers are missing. signIns are the sign-ins of each host by ID,
// none by default, which mutateSignIns reads again.
function answerHosts(
  hosts: SandboxHost[],
  lists: Record<string, Sandbox[] | { code: string; message: string }>,
  missing: SandboxHostNeed[] = [],
  workersError?: string,
  signIns: Record<string, SandboxSignIn[]> = {},
  mutateSignIns = vi.fn()
) {
  const mutate = vi.fn();
  useQueryMock.mockImplementation(
    (
      path: string,
      request: { params: { query: { host?: string } } } | null
    ) => {
      if (path === '/sandboxes/hosts') {
        return { data: { hosts, workersError }, mutate };
      }
      if (path === '/sandboxes/check') return { data: { missing }, mutate };
      if (request === null) return { mutate };
      if (path === '/sandboxes/settings') {
        return { data: hostSettings, mutate: mutateSettings };
      }
      if (path === '/sandboxes/sign-ins') {
        const host = request.params.query.host ?? 'server';
        return {
          data: { signIns: signIns[host] ?? [] },
          mutate: mutateSignIns,
        };
      }
      const read = lists[request.params.query.host ?? 'server'];
      return Array.isArray(read)
        ? { data: { sandboxes: read }, mutate }
        : { error: read, mutate };
    }
  );
  return mutate;
}

function host(id: string, overrides: Partial<SandboxHost> = {}): SandboxHost {
  return {
    id,
    name: id,
    server: false,
    ready: true,
    connected: true,
    workers: [`${id}@100`],
    ...overrides,
  };
}

const SERVER_HOST = host('server', { server: true, ready: undefined });

// The client of the New sandbox dialog, which reads the sandboxes again
// before it makes one.
function serveList(sandboxes: Sandbox[]) {
  useClientMock.mockReturnValue({
    GET: vi.fn().mockResolvedValue({ data: { sandboxes } }),
  });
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
    <MemoryRouter initialEntries={['/sandboxes']}>
      <Routes>
        <Route
          path="/sandboxes"
          element={
            namespaces ? (
              <NamespaceContext.Provider
                value={namespaces as NamespaceContextValue}
              >
                {page}
              </NamespaceContext.Provider>
            ) : (
              page
            )
          }
        />
        <Route path="/sandboxes/:name" element={<LocationProbe />} />
      </Routes>
    </MemoryRouter>
  );
}

// Stands in for the page of a sandbox, with where the list led.
function LocationProbe() {
  const location = useLocation();
  return (
    <output aria-label="location">
      {location.pathname + location.search} {JSON.stringify(location.state)}
    </output>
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
    session.authMode = 'builtin';
    session.sandboxSupported = true;
    session.runDags = true;
    hostSettings = sandboxSettings();
    mutateSettings.mockReset();
  });

  it('lists each sandbox with the steps that use it, linked to their runs', () => {
    answer([
      sandbox('dev', {
        state: SandboxState.running,
        image: 'ubuntu:24.04',
        size: 2048,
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

    expect(useQueryMock).toHaveBeenCalledWith(
      '/sandboxes',
      { params: { query: { remoteNode: 'local' } } },
      undefined
    );
    const row = screen.getByText('dev').closest('tr') as HTMLElement;
    expect(within(row).getByRole('link', { name: 'dev' })).toHaveAttribute(
      'href',
      '/sandboxes/dev?remoteNode=local'
    );
    expect(within(row).getByText('Running')).toBeVisible();
    expect(within(row).getByText('ubuntu:24.04')).toBeVisible();
    expect(within(row).getByText('2.0 KB')).toBeVisible();
    expect(
      within(row).getByRole('link', { name: 'etl / build' })
    ).toHaveAttribute(
      'href',
      '/dags/etl?remoteNode=local&run=run-1&step=build'
    );
  });

  // The limits count all sandboxes of the host together. An admin sets
  // them, what a new sandbox gets, and when an unused one goes in one
  // dialog, where the configuration makes its own values read-only and an
  // empty field returns to the default.
  it('shows the use of each limit, and saves the settings of the host', async () => {
    hostSettings = sandboxSettings({
      maxMemory: {
        ...hostSettings.maxMemory,
        value: 12 * GIB,
        source: {
          kind: SandboxHostSettingSourceKind.env,
          name: 'DAGU_SANDBOX_MAX_MEMORY',
        },
      },
      keepUnused: {
        value: 14 * DAY,
        source: { kind: SandboxHostSettingSourceKind.ui },
      },
    });
    answer([sandbox('dev')]);
    const saved = sandboxSettings();
    const PUT = vi.fn().mockResolvedValue({
      data: saved,
      response: { status: 200 },
    });
    useClientMock.mockReturnValue({ PUT });
    renderPage();

    expect(useQueryMock).toHaveBeenCalledWith(
      '/sandboxes/settings',
      { params: { query: { remoteNode: 'local' } } },
      undefined
    );
    for (const text of [
      'Memory 4 of 12 GiB',
      'CPUs 2, no limit',
      'Disk 12 of 60 GiB',
      'Unused sandboxes deleted after 14 days',
    ]) {
      expect(screen.getByText(text)).toBeVisible();
    }

    await userEvent.click(screen.getByRole('button', { name: 'Settings' }));
    const dialog = screen.getByRole('dialog', { name: 'Sandbox settings' });
    const limits = within(dialog).getByRole('group', {
      name: 'All sandboxes together',
    });
    const fresh = within(dialog).getByRole('group', { name: 'New sandboxes' });
    const memory = within(limits).getByLabelText('Memory');
    expect(memory).toHaveValue('12');
    expect(memory).toHaveAttribute('readonly');
    expect(memory).toHaveAccessibleDescription(
      'Set by DAGU_SANDBOX_MAX_MEMORY'
    );
    const cpus = within(limits).getByLabelText('CPUs');
    expect(cpus).toHaveValue('');
    expect(cpus).toHaveAccessibleDescription('Default: no limit');
    expect(within(limits).getByLabelText('Disk')).toHaveAttribute(
      'placeholder',
      '60'
    );
    expect(within(fresh).getByLabelText('Image')).toHaveAccessibleDescription(
      'Default: node:26'
    );
    expect(within(fresh).getByLabelText('Memory')).toHaveAccessibleDescription(
      'Default: 4 GiB'
    );
    const keep = within(dialog).getByLabelText(
      'Delete an unused sandbox after'
    );
    expect(keep).toHaveValue('14');
    expect(keep).toHaveAccessibleDescription('Default: never');

    await userEvent.type(cpus, '1.5');
    await userEvent.click(within(dialog).getByRole('button', { name: 'Save' }));
    expect(cpus).toHaveAccessibleDescription(
      'Enter a whole number, such as 8, or 0 for no limit.'
    );
    expect(PUT).not.toHaveBeenCalled();

    await userEvent.clear(cpus);
    await userEvent.type(cpus, '8');
    await userEvent.type(within(fresh).getByLabelText('Memory'), '0,5');
    await userEvent.clear(keep);
    await userEvent.click(within(dialog).getByRole('button', { name: 'Save' }));

    // The value that the configuration sets and the emptied deletion are
    // left out, which returns the latter to its default.
    expect(PUT).toHaveBeenCalledWith('/sandboxes/settings', {
      params: { query: { remoteNode: 'local' } },
      body: { maxCpus: 8, defaultMemory: GIB / 2 },
    });
    await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull());
    expect(mutateSettings).toHaveBeenCalledWith(saved, { revalidate: false });
  });

  // The dialog shows sizes in GiB and deletion in days, both rounded, and
  // the host takes a size in whole MiB. A limit set to none has no value.
  it('keeps the values that a person did not change, and saves sizes in whole MiB', async () => {
    hostSettings = sandboxSettings({
      maxCpus: {
        ...hostSettings.maxCpus,
        source: { kind: SandboxHostSettingSourceKind.ui },
      },
      keepUnused: {
        value: 3600,
        source: { kind: SandboxHostSettingSourceKind.ui },
      },
      defaultDisk: {
        ...hostSettings.defaultDisk,
        value: 100 * MIB,
        source: { kind: SandboxHostSettingSourceKind.ui },
      },
    });
    answer([sandbox('dev')]);
    const PUT = vi.fn().mockResolvedValue({
      data: hostSettings,
      response: { status: 200 },
    });
    useClientMock.mockReturnValue({ PUT });
    renderPage();

    await userEvent.click(screen.getByRole('button', { name: 'Settings' }));
    const dialog = screen.getByRole('dialog', { name: 'Sandbox settings' });
    const fresh = within(dialog).getByRole('group', { name: 'New sandboxes' });
    const limits = within(dialog).getByRole('group', {
      name: 'All sandboxes together',
    });
    expect(within(limits).getByLabelText('CPUs')).toHaveValue('0');
    expect(within(fresh).getByLabelText('Disk')).toHaveValue('0.1');
    expect(
      within(dialog).getByLabelText('Delete an unused sandbox after')
    ).toHaveValue('0.04');
    await userEvent.type(within(fresh).getByLabelText('Memory'), '1.3');
    await userEvent.click(within(dialog).getByRole('button', { name: 'Save' }));

    expect(PUT).toHaveBeenCalledWith('/sandboxes/settings', {
      params: { query: { remoteNode: 'local' } },
      body: {
        maxCpus: 0,
        keepUnused: 3600,
        defaultMemory: 1331 * MIB,
        defaultDisk: 100 * MIB,
      },
    });
  });

  it('shows the settings of the host to a viewer, who cannot change them or open the disk', () => {
    session.role = UserRole.viewer;
    answer([sandbox('dev')]);
    renderPage();

    expect(
      screen.getByText('Unused sandboxes kept until deleted')
    ).toBeVisible();
    expect(screen.getByText('Disk 12 of 60 GiB')).toBeVisible();
    expect(screen.queryByRole('button', { name: 'Settings' })).toBeNull();
    expect(screen.queryByRole('button', { name: /^Disk/ })).toBeNull();
  });

  // A stop saves the files of the sandbox first, which can take minutes.
  // The list reads the sandboxes again only while one of them stops.
  it('shows a sandbox that stops, and reads the list again until it stopped', async () => {
    vi.useFakeTimers();
    try {
      const mutateList = answer([
        sandbox('dev', { state: SandboxState.stopping }),
      ]);
      renderPage();

      const row = screen.getByText('dev').closest('tr') as HTMLElement;
      expect(within(row).getByText('Stopping')).toBeVisible();
      await act(() => vi.advanceTimersByTimeAsync(5_000));
      expect(mutateList).toHaveBeenCalledWith();
      await act(() => mutateList({ sandboxes: [sandbox('dev')] }));
      mutateList.mockClear();
      await act(() => vi.advanceTimersByTimeAsync(20_000));
      expect(mutateList).not.toHaveBeenCalled();
    } finally {
      vi.useRealTimers();
    }
  });

  it('closes the dialog of a stop that goes on, and reads the list again', async () => {
    const mutateList = answer([
      sandbox('dev', { state: SandboxState.running }),
    ]);
    const POST = vi.fn().mockResolvedValue({ response: { status: 202 } });
    useClientMock.mockReturnValue({ POST, DELETE: vi.fn() });
    renderPage();

    await openActions('dev');
    await userEvent.click(screen.getByRole('menuitem', { name: 'Stop' }));
    await userEvent.click(
      within(
        screen.getByRole('dialog', { name: 'Stop sandbox dev' })
      ).getByRole('button', { name: 'Stop' })
    );

    await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull());
    expect(mutateList).toHaveBeenCalled();
    await act(() =>
      mutateList({
        sandboxes: [sandbox('dev', { state: SandboxState.stopping })],
      })
    );
    await openActions('dev');
    expect(screen.getByRole('menuitem', { name: 'Stop' })).toHaveAttribute(
      'aria-disabled',
      'true'
    );
    expect(
      screen.getByRole('menuitem', { name: 'Delete' })
    ).not.toHaveAttribute('aria-disabled');
  });

  it('says why the kept files of a stopped sandbox may lack changes', () => {
    const reason = 'save the files of the sandbox: no space left on device';
    answer([sandbox('dev', { unsaved: reason })]);
    renderPage();

    const row = screen.getByText('dev').closest('tr') as HTMLElement;
    expect(within(row).getByText('Stopped')).toBeVisible();
    expect(within(row).getByText('May lack changes')).toHaveAttribute(
      'title',
      `Its kept files may lack changes that steps made: ${reason}`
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

  describe('where Dagu never starts a sandbox', () => {
    const windows: SandboxHostNeed[] = [
      {
        what: 'Sandboxes do not run on Windows.',
        fix: 'Run the sandboxed steps on Linux, or on a Mac with Apple silicon.',
      },
    ];

    it('says why, and offers neither a new sandbox nor a first one', () => {
      session.sandboxSupported = false;
      answer([], windows, false);
      renderPage();

      const check = screen.getByRole('region', {
        name: 'This host cannot run a sandbox',
      });
      expect(
        within(check).getByText('Each sandboxed step fails here.')
      ).toBeVisible();
      expect(
        within(check).getByText('Sandboxes do not run on Windows.')
      ).toBeVisible();
      expect(screen.queryByRole('button', { name: 'New sandbox' })).toBeNull();
      expect(screen.queryByText('No sandboxes yet')).toBeNull();
    });

    // The host of a remote node is not that of this server.
    it('offers nothing on a remote node whose check says so', () => {
      answer([], windows, false);
      renderPage('edge-1');

      expect(screen.getByText('Each sandboxed step fails here.')).toBeVisible();
      expect(screen.queryByRole('button', { name: 'New sandbox' })).toBeNull();
      expect(screen.queryByText('No sandboxes yet')).toBeNull();
    });
  });

  // The page config tells whether a sandbox ever runs on the host of this
  // server. For a remote node, the page cannot tell it until the check of
  // that node answers.
  it('waits for the check of a remote node before it offers a sandbox', () => {
    const pending = { data: undefined, mutate: vi.fn() };
    const failed = { error: new Error('check failed'), mutate: vi.fn() };
    for (const check of [pending, failed]) {
      useQueryMock.mockImplementation((path: string) =>
        path === '/sandboxes'
          ? { data: { sandboxes: [] }, mutate: vi.fn() }
          : check
      );
      renderPage('edge-1');
      expect(screen.queryByRole('button', { name: 'New sandbox' })).toBeNull();
      expect(screen.queryByText('No sandboxes yet')).toBeNull();
      cleanup();

      renderPage();
      expect(screen.getByRole('button', { name: 'New sandbox' })).toBeVisible();
      expect(screen.getByText('No sandboxes yet')).toBeVisible();
      cleanup();
    }

    answer([]);
    renderPage('edge-1');
    expect(screen.getByRole('button', { name: 'New sandbox' })).toBeVisible();
    expect(screen.getByText('No sandboxes yet')).toBeVisible();
  });

  // A check that answers without supported, as that of an older node,
  // leaves it unknown for good, so the page stops waiting and offers nothing.
  it('offers nothing on a remote node whose check does not tell', () => {
    useQueryMock.mockImplementation((path: string) => {
      if (path === '/sandboxes') {
        return { data: { sandboxes: [] }, mutate: vi.fn() };
      }
      if (path === '/sandboxes/sign-ins') {
        return { data: { signIns: [] }, mutate: vi.fn() };
      }
      if (path === '/sandboxes/settings') return { mutate: vi.fn() };
      return { data: { missing: [] }, mutate: vi.fn() };
    });
    renderPage('edge-1');

    expect(screen.queryByRole('status', { name: 'Loading...' })).toBeNull();
    expect(screen.queryByRole('button', { name: 'New sandbox' })).toBeNull();
    expect(screen.queryByText('No sandboxes yet')).toBeNull();
  });

  it('says that tools and sign-ins go before it deletes a sandbox', async () => {
    const mutateList = answer([sandbox('dev')]);
    const DELETE = vi.fn().mockResolvedValue({ response: { status: 204 } });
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
  it('links and stops a sandbox of a deleted namespace by its ID', async () => {
    const deletedNamespaceId = '0b6d1a3e-5c1f-4e7a-9d0b-2f8c1e6a7b3d';
    answer([
      sandbox('dev', { namespace: 'team', state: SandboxState.running }),
      sandbox('dev', {
        namespace: 'team',
        deletedNamespaceId,
        state: SandboxState.running,
      }),
    ]);
    const POST = vi.fn().mockResolvedValue({ response: { status: 204 } });
    useClientMock.mockReturnValue({ POST, DELETE: vi.fn() });
    renderPage('local', {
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
    expect(within(created!).getByRole('link', { name: 'dev' })).toHaveAttribute(
      'href',
      '/sandboxes/dev?remoteNode=local&namespace=team'
    );
    within(deleted!).getByText('Deleted');
    expect(within(deleted!).getByRole('link', { name: 'dev' })).toHaveAttribute(
      'href',
      `/sandboxes/dev?remoteNode=local&deletedNamespace=${deletedNamespaceId}`
    );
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
    expect(screen.queryByRole('button', { name: 'New sandbox' })).toBeNull();
  });

  // The page of the sandbox makes it and opens its terminal: the list only
  // leads there with what the dialog asked for.
  it('leads from the dialog to the page of the new sandbox', async () => {
    answer([sandbox('dev')]);
    serveList([sandbox('dev')]);
    renderPage();

    await userEvent.click(screen.getByRole('button', { name: 'New sandbox' }));
    const dialog = screen.getByRole('dialog', { name: 'New sandbox' });
    await userEvent.type(within(dialog).getByLabelText('Name'), 'build');
    await userEvent.type(within(dialog).getByLabelText('Image'), 'alpine:3');
    await userEvent.click(
      within(dialog).getByRole('button', { name: 'Create' })
    );

    expect(
      await screen.findByRole('status', { name: 'location' })
    ).toHaveTextContent(
      '/sandboxes/build?remoteNode=local {"createSandbox":{"image":"alpine:3"}}'
    );
  });

  // A step may make the sandbox after the page read the sandboxes.
  it('reads the sandboxes again before it makes one', async () => {
    answer([]);
    serveList([sandbox('dev')]);
    renderPage();

    await userEvent.click(screen.getByRole('button', { name: 'New sandbox' }));
    const dialog = screen.getByRole('dialog', { name: 'New sandbox' });
    await userEvent.type(within(dialog).getByLabelText('Name'), 'dev');
    await userEvent.click(
      within(dialog).getByRole('button', { name: 'Create' })
    );

    expect(await within(dialog).findByRole('alert')).toHaveTextContent(
      'A sandbox of this name exists.'
    );
    expect(
      within(dialog).getByRole('button', { name: 'Create' })
    ).toBeDisabled();
    expect(screen.queryByRole('status', { name: 'location' })).toBeNull();
  });

  it('makes no sandbox while it cannot read the sandboxes', async () => {
    answer([]);
    useClientMock.mockReturnValue({
      GET: vi.fn().mockResolvedValue({
        error: { code: 'internal', message: 'the disk is full' },
      }),
    });
    renderPage();

    await userEvent.click(screen.getByRole('button', { name: 'New sandbox' }));
    const dialog = screen.getByRole('dialog', { name: 'New sandbox' });
    await userEvent.type(within(dialog).getByLabelText('Name'), 'dev');
    await userEvent.click(
      within(dialog).getByRole('button', { name: 'Create' })
    );

    expect(await within(dialog).findByRole('alert')).toHaveTextContent(
      'the disk is full'
    );
    expect(screen.queryByRole('status', { name: 'location' })).toBeNull();
  });

  it('links to the sandbox of a name that exists instead of making one', async () => {
    answer([sandbox('dev')]);
    renderPage();

    await userEvent.click(screen.getByRole('button', { name: 'New sandbox' }));
    const dialog = screen.getByRole('dialog', { name: 'New sandbox' });
    await userEvent.type(within(dialog).getByLabelText('Name'), 'dev');

    expect(within(dialog).getByRole('alert')).toHaveTextContent(
      'A sandbox of this name exists.'
    );
    expect(
      within(dialog).getByRole('button', { name: 'Create' })
    ).toBeDisabled();
    await userEvent.click(
      within(dialog).getByRole('link', { name: 'Open its page' })
    );
    expect(screen.getByRole('status', { name: 'location' })).toHaveTextContent(
      '/sandboxes/dev?remoteNode=local null'
    );
  });

  // Without built-in authentication, the server opens no web terminal.
  it('gives the command that makes the sandbox without built-in authentication', async () => {
    session.authMode = 'basic';
    answer([]);
    renderPage();

    await userEvent.click(screen.getByRole('button', { name: 'New sandbox' }));
    const dialog = screen.getByRole('dialog', { name: 'New sandbox' });
    await userEvent.type(within(dialog).getByLabelText('Name'), 'build');
    await userEvent.type(within(dialog).getByLabelText('Image'), 'alpine:3');

    expect(
      within(dialog).getByText(
        'The web terminal opens only with built-in authentication, which tells people apart. On the host of this server, run:'
      )
    ).toBeVisible();
    expect(
      within(dialog).getByText('dagu sandbox shell --image alpine:3 build')
    ).toBeVisible();
    expect(within(dialog).queryByRole('button', { name: 'Create' })).toBeNull();
  });

  // A pasted command runs in the shell of the host, so each value stays one
  // word of it, and a name that no sandbox can have stays out.
  it('keeps each value of the command one word of the shell', async () => {
    session.authMode = 'basic';
    answer([]);
    renderPage();

    await userEvent.click(screen.getByRole('button', { name: 'New sandbox' }));
    const dialog = screen.getByRole('dialog', { name: 'New sandbox' });
    await userEvent.type(within(dialog).getByLabelText('Name'), 'x;id');
    await userEvent.type(within(dialog).getByLabelText('Image'), "it's; id");

    expect(
      within(dialog).getByText(`dagu sandbox shell --image 'it'\\''s; id' NAME`)
    ).toBeVisible();
  });

  // A worker that does not answer, or is not connected, hides neither the
  // sandboxes of the server nor those of the other workers, and a host that
  // is not connected is not asked.
  it('lists the sandboxes of each host, and says which did not answer', () => {
    answerHosts(
      [
        SERVER_HOST,
        host('gpu-1'),
        host('slow-1'),
        host('off-1', { connected: false }),
      ],
      {
        server: [sandbox('dev')],
        'gpu-1': [sandbox('train', { state: SandboxState.running })],
        'slow-1': { code: 'timeout', message: 'the worker did not answer' },
      }
    );
    renderPage();

    const [table] = screen.getAllByRole('table');
    const groups = within(table!).getAllByRole('rowgroup').slice(1);
    expect(groups).toHaveLength(4);
    const [server, gpu, slow, off] = groups as HTMLElement[];
    within(server!).getByText('This server');
    expect(within(server!).getByRole('link', { name: 'dev' })).toHaveAttribute(
      'href',
      '/sandboxes/dev?remoteNode=local'
    );
    within(gpu!).getByText('gpu-1@100');
    expect(within(gpu!).getByRole('link', { name: 'train' })).toHaveAttribute(
      'href',
      '/sandboxes/train?remoteNode=local&host=gpu-1'
    );
    expect(within(slow!).getByRole('alert')).toHaveTextContent(
      'slow-1 did not answer in time.'
    );
    within(slow!).getByRole('button', { name: 'Try again' });
    within(off!).getByText('Not connected');
    within(off!).getByText('No worker of this host is connected.');
    expect(useQueryMock).not.toHaveBeenCalledWith(
      '/sandboxes',
      { params: { query: { remoteNode: 'local', host: 'off-1' } } },
      expect.anything()
    );
  });

  // The server takes a worker that stopped for connected until its
  // heartbeats are missed for some seconds.
  it('shows on a retry that a worker that did not answer is gone', async () => {
    let connected = true;
    useQueryMock.mockImplementation((path: string, request: unknown) => {
      const [, rerender] = React.useReducer((count: number) => count + 1, 0);
      if (path === '/sandboxes/hosts') {
        const hosts = [SERVER_HOST, host('gpu-1', { connected })];
        const mutate = async () => {
          connected = false;
          rerender();
        };
        return { data: { hosts }, mutate };
      }
      if (path === '/sandboxes/check') {
        return { data: { missing: [] }, mutate: vi.fn() };
      }
      if (path === '/sandboxes/sign-ins') {
        return { data: { signIns: [] }, mutate: vi.fn() };
      }
      if (path === '/sandboxes/settings') return { mutate: vi.fn() };
      return JSON.stringify(request).includes('gpu-1')
        ? { error: { code: 'timeout', message: 'late' }, mutate: vi.fn() }
        : { data: { sandboxes: [] }, mutate: vi.fn() };
    });
    renderPage();

    await userEvent.click(screen.getByRole('button', { name: 'Try again' }));
    await screen.findByText('Not connected');
    expect(screen.queryByText('gpu-1 did not answer in time.')).toBeNull();
  });

  // Each host that answers shows its own settings; one that is not
  // connected is not asked. The worker may have saved the settings before
  // its answer was lost, so the page reads them again.
  it('shows and saves the settings of each host', async () => {
    answerHosts(
      [SERVER_HOST, host('gpu-1'), host('off-1', { connected: false })],
      { server: [], 'gpu-1': [] }
    );
    const PUT = vi.fn().mockResolvedValue({
      error: { code: 'bad_gateway', message: 'the answer was lost' },
      response: { status: 502 },
    });
    useClientMock.mockReturnValue({ PUT });
    renderPage();

    const [table] = screen.getAllByRole('table');
    const [server, gpu, off] = within(table!)
      .getAllByRole('rowgroup')
      .slice(1) as HTMLElement[];
    within(server!).getByText('Memory 4 of 8 GiB');
    within(gpu!).getByText('Memory 4 of 8 GiB');
    expect(within(off!).queryByText('Memory 4 of 8 GiB')).toBeNull();
    expect(useQueryMock).not.toHaveBeenCalledWith(
      '/sandboxes/settings',
      { params: { query: { remoteNode: 'local', host: 'off-1' } } },
      expect.anything()
    );

    await userEvent.click(
      within(gpu!).getByRole('button', { name: 'Sandbox settings of gpu-1' })
    );
    const dialog = screen.getByRole('dialog', { name: 'Sandbox settings' });
    within(dialog).getByText(/^For the sandboxes of the host gpu-1\./);
    await userEvent.click(within(dialog).getByRole('button', { name: 'Save' }));

    expect(PUT).toHaveBeenCalledWith('/sandboxes/settings', {
      params: { query: { remoteNode: 'local', host: 'gpu-1' } },
      body: {},
    });
    expect(await within(dialog).findByRole('alert')).toHaveTextContent(
      'The answer of the worker was lost, so whether the settings changed is unknown.'
    );
    expect(mutateSettings).toHaveBeenCalledWith();
  });

  // The worker may have deleted the sandbox before its answer was lost, so
  // the dialog never sends the request again: the list shows the outcome.
  it('names the host of a deletion, and reports an answer that was lost', async () => {
    const mutate = answerHosts([SERVER_HOST, host('gpu-1')], {
      server: [],
      'gpu-1': [sandbox('train')],
    });
    const DELETE = vi.fn().mockResolvedValue({
      error: { code: 'bad_gateway', message: 'the answer was lost' },
    });
    useClientMock.mockReturnValue({ DELETE, POST: vi.fn() });
    renderPage();

    await openActions('train');
    await userEvent.click(screen.getByRole('menuitem', { name: 'Delete' }));
    const dialog = screen.getByRole('dialog', { name: 'Delete sandbox train' });
    within(dialog).getByText('It is on the host gpu-1.');
    await userEvent.click(
      within(dialog).getByRole('button', { name: 'Delete' })
    );

    expect(await within(dialog).findByRole('alert')).toHaveTextContent(
      'The answer of the worker was lost, so whether it happened is unknown.'
    );
    expect(
      within(dialog).getByRole('button', { name: 'Delete' })
    ).toBeDisabled();
    expect(DELETE).toHaveBeenCalledOnce();
    expect(DELETE).toHaveBeenCalledWith('/sandboxes/{namespace}/{name}', {
      params: {
        path: { namespace: 'default', name: 'train' },
        query: { remoteNode: 'local', host: 'gpu-1' },
      },
    });
    expect(mutate).toHaveBeenCalled();
  });

  // The hosts of the workers that a coordinator holds are missing while it
  // does not answer, and the page says so.
  it('says that the hosts of some workers are missing, and reads them again', async () => {
    const mutate = answerHosts(
      [SERVER_HOST, host('gpu-1')],
      { server: [], 'gpu-1': [] },
      [],
      'a coordinator did not list its workers'
    );
    renderPage();

    const alert = screen.getByRole('alert');
    expect(alert).toHaveTextContent(
      'The hosts of some workers are missing: a coordinator did not list its workers'
    );
    mutate.mockClear();
    await userEvent.click(
      within(alert).getByRole('button', { name: 'Try again' })
    );
    expect(mutate).toHaveBeenCalledOnce();
  });

  // Deletes the sandbox train of the host gpu-1, to which the server
  // answers with error and status, and returns the dialog.
  async function deleteOnWorker(error: unknown, status: number) {
    answerHosts([SERVER_HOST, host('gpu-1')], {
      server: [],
      'gpu-1': [sandbox('train')],
    });
    const DELETE = vi.fn().mockResolvedValue({ error, response: { status } });
    useClientMock.mockReturnValue({ DELETE, POST: vi.fn() });
    renderPage();

    await openActions('train');
    await userEvent.click(screen.getByRole('menuitem', { name: 'Delete' }));
    const dialog = screen.getByRole('dialog', { name: 'Delete sandbox train' });
    await userEvent.click(
      within(dialog).getByRole('button', { name: 'Delete' })
    );
    return dialog;
  }

  // A worker that did not take the request did nothing, so the person can
  // send it again.
  it('says that nothing changed when no worker of the host took the action', async () => {
    const dialog = await deleteOnWorker(
      { code: 'timeout', message: 'gpu-1 did not take the call' },
      504
    );

    expect(await within(dialog).findByRole('alert')).toHaveTextContent(
      'Nothing changed on the host: gpu-1 did not take the call'
    );
    expect(
      within(dialog).getByRole('button', { name: 'Delete' })
    ).toBeEnabled();
  });

  // A proxy in front of the server answers 504 also after it passed the
  // request on, so only the answer of Dagu tells that nothing changed.
  it('does not say that nothing changed for a 504 of a proxy', async () => {
    const dialog = await deleteOnWorker(
      '<html><body>504 Gateway Time-out</body></html>',
      504
    );

    expect(await within(dialog).findByRole('alert')).toHaveTextContent(
      /^The request failed\.$/
    );
  });

  // The server that cannot run a sandbox is no default for a new one. The
  // sizes of the new sandbox are the defaults of the host within its
  // limits.
  it('makes a new sandbox on a host that can run it', async () => {
    hostSettings = sandboxSettings({
      maxCpus: {
        value: 1,
        source: { kind: SandboxHostSettingSourceKind.ui },
        used: 0,
        total: 8,
      },
    });
    answerHosts(
      [SERVER_HOST, host('off-1', { connected: false }), host('gpu-1')],
      { server: [], 'gpu-1': [] },
      [{ what: 'KVM' }]
    );
    serveList([]);
    renderPage();

    within(
      screen.getByRole('region', {
        name: 'The host server cannot run a sandbox',
      })
    ).getByText('KVM');
    await userEvent.click(screen.getByRole('button', { name: 'New sandbox' }));
    const dialog = screen.getByRole('dialog', { name: 'New sandbox' });
    expect(
      within(dialog).getByRole('combobox', { name: 'Host' })
    ).toHaveTextContent('gpu-1');
    // It shows the defaults of the host that makes the sandbox.
    expect(useQueryMock).toHaveBeenCalledWith(
      '/sandboxes/settings',
      { params: { query: { remoteNode: 'local', host: 'gpu-1' } } },
      expect.anything()
    );
    expect(within(dialog).getByLabelText('Image')).toHaveAccessibleDescription(
      'Empty for node:26, the default of this host.'
    );
    within(dialog).getByText(
      'Its sizes are the defaults of this host: CPUs 1, memory 4 GiB, disk 20 GiB.'
    );
    await userEvent.type(within(dialog).getByLabelText('Name'), 'build');
    await userEvent.click(
      within(dialog).getByRole('button', { name: 'Create' })
    );

    expect(
      await screen.findByRole('status', { name: 'location' })
    ).toHaveTextContent(
      '/sandboxes/build?remoteNode=local&host=gpu-1 {"createSandbox":{"image":""}}'
    );
  });

  // A worker runs sandboxes on its own host, also where the host of the
  // server never runs one, as when the server runs in a container.
  it('makes a new sandbox on the host of a worker where the server runs none', async () => {
    session.sandboxSupported = false;
    answerHosts([SERVER_HOST, host('gpu-1')], { server: [], 'gpu-1': [] }, [
      { what: 'Dagu runs in a container.' },
    ]);
    serveList([]);
    renderPage();

    within(
      screen.getByRole('region', {
        name: 'The host server cannot run a sandbox',
      })
    ).getByText('Each sandboxed step fails here.');
    await userEvent.click(screen.getByRole('button', { name: 'New sandbox' }));
    const dialog = screen.getByRole('dialog', { name: 'New sandbox' });
    const choice = within(dialog).getByRole('combobox', { name: 'Host' });
    expect(choice).toHaveTextContent('gpu-1');
    await userEvent.click(choice);
    expect(screen.getByRole('option', { name: /^server/ })).toHaveAttribute(
      'aria-disabled',
      'true'
    );
  });

  // The sign-ins of each host show for the selected namespace, with the
  // actions of an admin: a sign-in opens in the terminal of the host, and a
  // sign-out asks first. A host whose workers are not connected is not
  // asked.
  it('lists the sign-ins of each host, and signs CLIs in and out', async () => {
    const mutateSignIns = vi.fn();
    answerHosts(
      [SERVER_HOST, host('gpu-1'), host('off-1', { connected: false })],
      { server: [], 'gpu-1': [] },
      [],
      undefined,
      {
        server: [
          { cli: 'claude', signedIn: true },
          { cli: 'codex', signedIn: false },
        ],
        'gpu-1': [{ cli: 'claude', signedIn: false }],
      },
      mutateSignIns
    );
    const DELETE = vi.fn().mockResolvedValue({});
    useClientMock.mockReturnValue({ DELETE, POST: vi.fn() });
    renderPage();

    const section = screen.getByRole('region', { name: 'Agent sign-ins' });
    const [server, gpu, off] = within(section)
      .getAllByRole('rowgroup')
      .slice(1) as HTMLElement[];
    within(server!).getByText('This server');
    expect(within(server!).getByText('Signed in')).toBeVisible();
    within(server!).getByRole('button', { name: 'Sign in codex' });
    expect(
      within(server!).queryByRole('button', { name: 'Sign out codex' })
    ).toBeNull();
    within(gpu!).getByText('Not signed in');
    within(off!).getByText('No worker of this host is connected.');

    await userEvent.click(
      within(server!).getByRole('button', { name: 'Sign out claude' })
    );
    const signOut = screen.getByRole('dialog', { name: 'Sign out claude' });
    await userEvent.click(
      within(signOut).getByRole('button', { name: 'Sign out' })
    );
    expect(DELETE).toHaveBeenCalledWith('/sandboxes/sign-ins', {
      params: { query: { remoteNode: 'local', cli: 'claude' } },
    });
    await waitFor(() => expect(mutateSignIns).toHaveBeenCalled());

    await userEvent.click(
      within(gpu!).getByRole('button', { name: 'Sign in claude' })
    );
    const signIn = screen.getByRole('dialog', { name: 'Sign in claude' });
    within(signIn).getByText('It is on the host gpu-1.');
    expect(within(signIn).getByTestId('terminal')).toHaveTextContent(
      JSON.stringify({ signIn: 'claude', host: 'gpu-1' })
    );
  });

  it('shows the sign-ins to a viewer without actions', () => {
    session.role = UserRole.viewer;
    answerHosts(
      [SERVER_HOST, host('gpu-1')],
      { server: [], 'gpu-1': [] },
      [],
      undefined,
      {
        server: [{ cli: 'claude', signedIn: true }],
      }
    );
    renderPage();

    const section = screen.getByRole('region', { name: 'Agent sign-ins' });
    within(section).getByText('Signed in');
    expect(within(section).queryByRole('button')).toBeNull();
  });
});
