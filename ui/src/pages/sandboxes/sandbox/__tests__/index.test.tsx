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
import {
  Link,
  MemoryRouter,
  Route,
  Routes,
  useLocation,
  type InitialEntry,
} from 'react-router-dom';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { parse } from 'yaml';
import {
  NamespaceState,
  SandboxState,
  UserRole,
  type components,
} from '@/api/v1/schema';
import { NamespaceLinkGate } from '@/components/namespace/NamespaceLinkGate';
import { NamespaceLinkSync } from '@/components/namespace/NamespaceLinkSync';
import { RemoteNodeLinkGate } from '@/components/RemoteNodeLinkGate';
import { AppBarContext } from '@/contexts/AppBarContext';
import {
  NamespaceContext,
  NamespaceProvider,
  useRequestNamespace,
  type NamespaceContextValue,
} from '@/contexts/NamespaceContext';
import { useClient, useQuery } from '@/hooks/api';
import { useNamespaceState } from '@/hooks/useNamespaceState';
import { stringToBase64 } from '@/features/terminal/encoding';
import SandboxesPage from '../..';
import { createState } from '../../paths';
import SandboxPage from '..';

vi.mock('@/hooks/api', () => ({ useQuery: vi.fn(), useClient: vi.fn() }));
const showToast = vi.hoisted(() => vi.fn());
vi.mock('@/components/ui/simple-toast', () => ({
  useSimpleToast: () => ({ showToast }),
}));
vi.mock('@xterm/xterm', () => ({
  Terminal: class {
    cols = 80;
    rows = 24;
    options = {};
    loadAddon() {}
    open() {}
    focus() {}
    onData() {
      return { dispose() {} };
    }
    onBinary() {
      return { dispose() {} };
    }
    write() {}
    dispose() {}
  },
}));
vi.mock('@xterm/addon-fit', () => ({
  FitAddon: class {
    fit() {}
  },
}));
vi.mock('@xterm/addon-web-links', () => ({ WebLinksAddon: class {} }));
vi.mock('@/contexts/UserPreference', () => ({
  useResolvedTheme: () => 'light',
}));
const session = vi.hoisted(() => ({
  role: 'admin' as string,
  authMode: 'builtin' as string,
  sandboxSupported: true,
  permissions: { writeDags: true, runDags: true },
}));
vi.mock('@/contexts/AuthContext', () => ({
  useAuth: () => ({ user: { username: 'alice', role: session.role } }),
  useIsAdmin: () => session.role === 'admin',
}));
vi.mock('@/contexts/ConfigContext', () => ({
  useConfig: () => ({
    basePath: '',
    authMode: session.authMode,
    // The shell of the host stays off, as by default: a shell in a sandbox
    // needs no setting (Spec 117).
    terminalEnabled: false,
    sandboxSupported: session.sandboxSupported,
    permissions: session.permissions,
  }),
}));

const useQueryMock = useQuery as unknown as ReturnType<typeof vi.fn>;
const useClientMock = useClient as unknown as ReturnType<typeof vi.fn>;

type Sandbox = components['schemas']['Sandbox'];
type SandboxHostCheck = components['schemas']['SandboxHostCheck'];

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

type SandboxHost = components['schemas']['SandboxHost'];

const HOSTS: SandboxHost[] = [
  {
    id: 'host-of-server',
    name: 'server',
    server: true,
    connected: true,
    workers: [],
  },
  {
    id: 'gpu',
    name: 'gpu-1',
    server: false,
    ready: true,
    connected: true,
    workers: ['gpu-1@100'],
  },
];

// The hosts of the server and of the worker gpu-1, whose host has the
// sandboxes of read, or fails its read and its check with the error read.
// The host of the server has none. Neither host has sign-ins.
function answerWorker(read: Sandbox[] | { code: string; message: string }) {
  const mutate = vi.fn();
  useQueryMock.mockImplementation(
    (path: string, request?: { params?: { query?: { host?: string } } }) => {
      if (path === '/sandboxes/hosts') {
        return { data: { hosts: HOSTS }, mutate };
      }
      if (path === '/sandboxes/sign-ins') {
        return { data: { signIns: [] }, mutate };
      }
      // The settings of the hosts are not read yet.
      if (path === '/sandboxes/settings') return { mutate };
      const onWorker = request?.params?.query?.host === 'gpu';
      if (path === '/sandboxes/check') {
        return onWorker && !Array.isArray(read)
          ? { error: read, mutate }
          : { data: { supported: true, missing: [] }, mutate };
      }
      if (!onWorker) return { data: { sandboxes: [] }, mutate };
      return Array.isArray(read)
        ? { data: { sandboxes: read }, mutate }
        : { error: read, mutate };
    }
  );
  const DELETE = vi.fn().mockResolvedValue({ response: { status: 204 } });
  useClientMock.mockReturnValue({ GET: vi.fn(), POST: vi.fn(), DELETE });
  return { mutate, DELETE };
}

// A request of the API client or of useQuery, with the node it addresses.
type NodeRequest = { params?: { query?: { remoteNode?: string } } };

// The namespaces of the node of a request to /namespaces: a node without
// an entry has them off, and answers 404.
function namespacesAnswer(
  namespaces: Record<string, string[]>,
  request: NodeRequest | undefined
) {
  const names = namespaces[request?.params?.query?.remoteNode ?? ''];
  if (!names) {
    return { error: { message: 'not found' }, response: { status: 404 } };
  }
  return {
    data: {
      namespaces: names.map((name) => ({
        name,
        displayName: name,
        createdAt: '2026-01-01T00:00:00Z',
        state: NamespaceState.active,
        role: UserRole.admin,
      })),
    },
    response: { status: 200 },
  };
}

// The sandboxes that the server lists, and the client that reads them and
// stops and deletes them. A change of them shows once a page reads them
// again with mutate, or puts what it read with mutate. With node, only
// that node lists them. The client also answers the namespaces of each
// node, for the tree of the app, and check is the check of the host, which
// has no sign-ins.
function answer(
  sandboxes: Sandbox[],
  {
    node,
    namespaces = { local: ['default', 'team'] },
    check = { supported: true, missing: [] },
  }: {
    node?: string;
    namespaces?: Record<string, string[]>;
    check?: SandboxHostCheck;
  } = {}
) {
  const server = { sandboxes, rerenders: new Set<() => void>() };
  const read = (request?: NodeRequest) => ({
    sandboxes:
      !node || request?.params?.query?.remoteNode === node
        ? server.sandboxes
        : [],
  });
  type List = { sandboxes: Sandbox[] };
  // As SWR, mutate takes the data, or a function of the current data.
  const mutate = vi.fn(async (update?: List | ((data: List) => List)) => {
    const data = typeof update === 'function' ? update(read()) : update;
    if (data) server.sandboxes = data.sandboxes;
    for (const rerender of server.rerenders) rerender();
    return read();
  });
  useQueryMock.mockImplementation((path: string, request?: NodeRequest) => {
    const [, rerender] = React.useReducer((count: number) => count + 1, 0);
    if (path === '/sandboxes/sign-ins') {
      return { data: { signIns: [] }, mutate: vi.fn() };
    }
    // The settings of the host are not read yet.
    if (path === '/sandboxes/settings') return { mutate: vi.fn() };
    if (path !== '/sandboxes') {
      return { data: check, mutate: vi.fn() };
    }
    server.rerenders.add(rerender);
    return { data: read(request), mutate };
  });
  const client = {
    GET: vi.fn(async (path: string, request?: NodeRequest) =>
      path === '/namespaces'
        ? namespacesAnswer(namespaces, request)
        : { data: read(request) }
    ),
    POST: vi.fn(),
    DELETE: vi.fn(),
  };
  useClientMock.mockReturnValue(client);
  return {
    mutate,
    client,
    set(next: Sandbox[]) {
      server.sandboxes = next;
    },
  };
}

type Socket = {
  url: string;
  readyState: number;
  send: () => void;
  close: () => void;
  onopen: (() => void) | null;
  onmessage: ((event: { data: string }) => void) | null;
  onclose: ((event: { code: number }) => void) | null;
};

// Records each WebSocket of a terminal that the page opens.
function recordSockets(): Socket[] {
  const sockets: Socket[] = [];
  vi.stubGlobal(
    'WebSocket',
    Object.assign(
      vi.fn(function (url: string) {
        const socket: Socket = {
          url,
          readyState: 0,
          send: vi.fn(),
          close: vi.fn(),
          onopen: null,
          onmessage: null,
          onclose: null,
        };
        sockets.push(socket);
        return socket;
      }),
      { CONNECTING: 0, OPEN: 1 }
    )
  );
  return sockets;
}

function socketQuery(socket: Socket | undefined): string {
  return socket ? new URL(socket.url).search : '';
}

// Records each text that the page shows from now on, also one that a later
// render replaces at once. The returned function stops and gives them.
function recordShownTexts(): () => string {
  const texts: string[] = [];
  const record = (records: MutationRecord[]) => {
    for (const item of records) {
      if (item.oldValue !== null) texts.push(item.oldValue);
      for (const node of item.addedNodes) texts.push(node.textContent ?? '');
    }
  };
  const observer = new MutationObserver(record);
  observer.observe(document.body, {
    childList: true,
    subtree: true,
    characterData: true,
    characterDataOldValue: true,
  });
  return () => {
    record(observer.takeRecords());
    observer.disconnect();
    return texts.join('\n');
  };
}

const namespacesOn = {
  enabled: true,
  namespace: 'default',
  namespaces: ['default', 'team'].map(
    (name) =>
      ({
        name,
        displayName: name,
        state: 'active',
        role: UserRole.admin,
      }) as never
  ),
} as Partial<NamespaceContextValue>;

function renderPage(
  entry: InitialEntry,
  {
    remoteNode = 'local',
    namespaces,
  }: { remoteNode?: string; namespaces?: Partial<NamespaceContextValue> } = {}
) {
  const routes = (
    <Routes>
      <Route path="/sandboxes" element={<p>Sandboxes list</p>} />
      <Route
        path="/sandboxes/:name"
        element={
          <>
            <SandboxPage />
            <LocationProbe />
          </>
        }
      />
    </Routes>
  );
  render(
    <MemoryRouter initialEntries={[entry]}>
      <AppBarContext.Provider
        value={{ setTitle: vi.fn(), selectedRemoteNode: remoteNode } as never}
      >
        {namespaces ? (
          <NamespaceContext.Provider
            value={namespaces as NamespaceContextValue}
          >
            {routes}
          </NamespaceContext.Provider>
        ) : (
          routes
        )}
      </AppBarContext.Provider>
    </MemoryRouter>
  );
}

// The node of the last read of the sandboxes.
function listedNode(): unknown {
  const calls = useQueryMock.mock.calls.filter(
    (call: unknown[]) => call[0] === '/sandboxes'
  );
  return calls[calls.length - 1]?.[1]?.params?.query?.remoteNode;
}

// Shows the state of the history entry, which a reload opens again.
function LocationProbe() {
  const location = useLocation();
  return <output aria-label="state">{JSON.stringify(location.state)}</output>;
}

const NODES = ['local', 'edge-1', 'edge-2'];
const setTitle = vi.fn();

// The routes of the app, which mount a page anew in another namespace.
function AppRoutes() {
  const namespace = useRequestNamespace();
  return (
    <Routes key={namespace}>
      <Route path="/sandboxes" element={<SandboxesPage />} />
      <Route path="/sandboxes/:name" element={<SandboxPage />} />
    </Routes>
  );
}

function AddressProbe() {
  const location = useLocation();
  return (
    <output aria-label="address">{`${location.pathname}${location.search}`}</output>
  );
}

// The tree of the app: the node that the app bar selects, with a button
// for each node that picks it, the namespaces that the app reads for that
// node, the selection of the node and the namespace that a link names, and
// the routes. With link, a link to it shows on every page.
function renderApp(
  entry: InitialEntry,
  { node = 'local', link }: { node?: string; link?: string } = {}
) {
  function App() {
    const [selected, setSelected] = React.useState(node);
    const namespaces = useNamespaceState({
      enabled: true,
      remoteNode: selected,
      canFetch: true,
    });
    return (
      <AppBarContext.Provider
        value={
          {
            setTitle,
            remoteNodes: NODES,
            selectedRemoteNode: selected,
            selectRemoteNode: setSelected,
          } as never
        }
      >
        <NamespaceProvider value={namespaces}>
          <MemoryRouter initialEntries={[entry]}>
            {NODES.map((item) => (
              <button key={item} onClick={() => setSelected(item)}>
                {`Pick ${item}`}
              </button>
            ))}
            <output aria-label="node">{selected}</output>
            <output aria-label="namespaces">
              {namespaces.loaded ? 'loaded' : 'loading'}
            </output>
            {link && <Link to={link}>Follow the link</Link>}
            <AddressProbe />
            <NamespaceLinkSync />
            <RemoteNodeLinkGate>
              <NamespaceLinkGate>
                <AppRoutes />
              </NamespaceLinkGate>
            </RemoteNodeLinkGate>
          </MemoryRouter>
        </NamespaceProvider>
      </AppBarContext.Provider>
    );
  }
  render(<App />);
}

describe('SandboxPage', () => {
  beforeEach(() => {
    useQueryMock.mockReset();
    useClientMock.mockReset();
    showToast.mockReset();
    session.role = UserRole.admin;
    session.authMode = 'builtin';
    session.sandboxSupported = true;
    session.permissions = { writeDags: true, runDags: true };
  });

  afterEach(() => {
    vi.useRealTimers();
    vi.unstubAllGlobals();
    // The app keeps the namespace selected last.
    localStorage.clear();
  });

  it('shows the sandbox, the YAML that uses it, and opens its terminal on a click', async () => {
    answer([
      sandbox('dev', {
        namespace: 'team',
        image: 'ubuntu:24.04',
        cpus: 2,
        memory: 4 * 1024 ** 3,
        disk: 20 * 1024 ** 3,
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
    const sockets = recordSockets();
    renderPage('/sandboxes/dev?namespace=team', { namespaces: namespacesOn });

    expect(screen.getByRole('heading', { name: 'dev' })).toBeVisible();
    expect(screen.getByText('Stopped')).toBeVisible();
    expect(screen.getByRole('link', { name: 'etl / build' })).toHaveAttribute(
      'href',
      '/dags/etl?remoteNode=local&run=run-1&step=build&namespace=team'
    );
    expect(
      screen.getByText('sandbox: { name: "dev", image: "ubuntu:24.04" }')
    ).toBeVisible();
    // The sizes that the sandbox got when Dagu made it.
    const details = screen.getByText('Image').closest('dl') as HTMLElement;
    expect(within(details).getByText('CPUs').nextSibling).toHaveTextContent(
      '2'
    );
    expect(within(details).getByText('Memory').nextSibling).toHaveTextContent(
      '4 GiB'
    );
    expect(within(details).getByText('Disk').nextSibling).toHaveTextContent(
      '20 GiB'
    );
    // A look at the page never starts the sandbox.
    expect(sockets).toEqual([]);

    await userEvent.click(
      screen.getByRole('button', { name: 'Open terminal' })
    );
    expect(socketQuery(sockets[0])).toBe(
      '?sandbox=dev&namespace=team&image=ubuntu%3A24.04'
    );
  });

  it('makes the sandbox that the dialog asked for and shows it once it runs', () => {
    vi.useFakeTimers();
    const server = answer([]);
    const sockets = recordSockets();
    renderPage({ pathname: '/sandboxes/dev', state: createState('alpine:3') });

    expect(socketQuery(sockets[0])).toBe('?sandbox=dev&image=alpine%3A3');
    expect(screen.getByText('Not created yet')).toBeVisible();
    // A reload of the page opens no terminal again.
    expect(screen.getByRole('status', { name: 'state' })).toHaveTextContent(
      'null'
    );

    const socket = sockets[0]!;
    act(() => {
      socket.readyState = 1;
      socket.onopen?.();
      socket.onmessage?.({
        data: JSON.stringify({ type: 'output', data: stringToBase64('$ ') }),
      });
    });
    server.set([sandbox('dev', { state: SandboxState.running })]);
    act(() => vi.advanceTimersByTime(500));

    expect(server.mutate).toHaveBeenCalledTimes(1);
    expect(screen.getByText('Running')).toBeVisible();
  });

  it('offers to change the image after the sandbox could not be made', async () => {
    answer([]);
    const sockets = recordSockets();
    renderPage({ pathname: '/sandboxes/dev', state: createState('nope:1') });

    const socket = sockets[0]!;
    act(() => {
      socket.readyState = 1;
      socket.onopen?.();
      socket.onmessage?.({
        data: JSON.stringify({
          type: 'error',
          data: 'Failed to start shell: pull nope:1: not found',
        }),
      });
      socket.readyState = 3;
      socket.onclose?.({ code: 1006 });
    });
    expect(screen.getByRole('alert')).toHaveTextContent(
      'Failed to start shell: pull nope:1: not found'
    );

    await userEvent.click(screen.getByRole('button', { name: 'Try again' }));
    const dialog = screen.getByRole('dialog', { name: 'New sandbox' });
    expect(within(dialog).getByLabelText('Name')).toHaveValue('dev');
    const image = within(dialog).getByLabelText('Image');
    expect(image).toHaveValue('nope:1');
    await userEvent.clear(image);
    await userEvent.type(image, 'alpine:3');
    await userEvent.click(
      within(dialog).getByRole('button', { name: 'Create' })
    );
    await waitFor(() =>
      expect(socketQuery(sockets[1])).toBe('?sandbox=dev&image=alpine%3A3')
    );
  });

  // The server refuses a stop or a deletion while a shell is open in the
  // sandbox.
  it('stops the sandbox once the person closed its terminal', async () => {
    const server = answer([sandbox('dev', { state: SandboxState.running })]);
    server.client.POST.mockResolvedValue({ response: { status: 204 } });
    const sockets = recordSockets();
    renderPage('/sandboxes/dev');

    await userEvent.click(
      screen.getByRole('button', { name: 'Open terminal' })
    );
    expect(screen.getByRole('button', { name: 'Stop' })).toBeDisabled();
    expect(
      screen.getByText('Close the terminal to stop or delete the sandbox.')
    ).toBeVisible();
    await userEvent.click(screen.getByRole('button', { name: 'Close' }));
    act(() => sockets[0]!.onclose?.({ code: 1000 }));
    expect(server.mutate).toHaveBeenCalledTimes(1);
    expect(screen.getByRole('button', { name: 'Open terminal' })).toBeVisible();

    await userEvent.click(screen.getByRole('button', { name: 'Stop' }));
    await userEvent.click(
      within(
        screen.getByRole('dialog', { name: 'Stop sandbox dev' })
      ).getByRole('button', { name: 'Stop' })
    );
    expect(server.client.POST).toHaveBeenCalledWith(
      '/sandboxes/{namespace}/{name}/stop',
      {
        params: {
          path: { namespace: 'default', name: 'dev' },
          query: { remoteNode: 'local' },
        },
      }
    );
    await waitFor(() => expect(server.mutate).toHaveBeenCalledTimes(2));
  });

  it('returns to the list after the deletion', async () => {
    answer([sandbox('dev')]).client.DELETE.mockResolvedValue({
      response: { status: 204 },
    });
    renderPage('/sandboxes/dev');

    await userEvent.click(screen.getByRole('button', { name: 'Delete' }));
    await userEvent.click(
      within(
        screen.getByRole('dialog', { name: 'Delete sandbox dev' })
      ).getByRole('button', { name: 'Delete' })
    );

    expect(await screen.findByText('Sandboxes list')).toBeVisible();
  });

  // A deletion that the sandbox agreed to goes on while it stops, and the
  // list shows it stopping until it is gone.
  it('shows that the sandbox stops, and leaves it in the list while its deletion goes on', async () => {
    const server = answer([sandbox('dev', { state: SandboxState.stopping })]);
    server.client.DELETE.mockResolvedValue({ response: { status: 202 } });
    renderPage('/sandboxes/dev');

    expect(screen.getByText('Stopping')).toBeVisible();
    expect(screen.getByRole('button', { name: 'Stop' })).toBeDisabled();
    await userEvent.click(screen.getByRole('button', { name: 'Delete' }));
    await userEvent.click(
      within(
        screen.getByRole('dialog', { name: 'Delete sandbox dev' })
      ).getByRole('button', { name: 'Delete' })
    );

    expect(await screen.findByText('Sandboxes list')).toBeVisible();
    expect(server.mutate).toHaveBeenCalledWith();
  });

  it('says why the kept files of the sandbox may lack changes', () => {
    const reason = 'the sandbox ended before Dagu saved them';
    answer([sandbox('dev', { unsaved: reason })]);
    renderPage('/sandboxes/dev');

    const note = screen.getByRole('region', {
      name: 'Its kept files may lack changes that steps made',
    });
    expect(within(note).getByText(reason)).toBeVisible();
  });

  // A link from elsewhere never makes a sandbox without a click.
  it('offers to make a sandbox of a name that has none', async () => {
    answer([sandbox('dev', { namespace: 'team' })]);
    const sockets = recordSockets();
    renderPage('/sandboxes/dev?namespace=default', {
      namespaces: namespacesOn,
    });

    expect(
      screen.getByRole('heading', { name: 'No sandbox named dev' })
    ).toBeVisible();
    expect(
      screen.getByText('The namespace default has no sandbox of this name.')
    ).toBeVisible();
    expect(sockets).toEqual([]);

    await userEvent.click(
      screen.getByRole('button', { name: 'Create sandbox dev' })
    );
    await userEvent.click(
      within(screen.getByRole('dialog', { name: 'New sandbox' })).getByRole(
        'button',
        { name: 'Create' }
      )
    );
    await waitFor(() =>
      expect(socketQuery(sockets[0])).toBe('?sandbox=dev&namespace=default')
    );
  });

  it('gives the command of the shell where the web terminal cannot open it', () => {
    answer([sandbox('dev')]);
    renderPage('/sandboxes/dev', { remoteNode: 'edge-1' });

    expect(screen.queryByRole('button', { name: 'Open terminal' })).toBeNull();
    expect(screen.getByText('dagu sandbox shell dev')).toBeVisible();
    expect(screen.getAllByText('edge-1')[0]?.parentElement).toHaveTextContent(
      'The web terminal opens shells on this server, not on edge-1. On the host of edge-1, run:'
    );
  });

  // Without built-in authentication, the server opens no web terminal.
  it('gives the command of the shell, and why, without built-in authentication', () => {
    session.authMode = 'basic';
    answer([sandbox('dev')]);
    const sockets = recordSockets();
    renderPage('/sandboxes/dev');

    expect(screen.queryByRole('button', { name: 'Open terminal' })).toBeNull();
    expect(
      screen.getByText(
        'The web terminal opens only with built-in authentication, which tells people apart. On the host of this server, run:'
      )
    ).toBeVisible();
    expect(screen.getByText('dagu sandbox shell dev')).toBeVisible();
    expect(sockets).toEqual([]);
  });

  // A shell runs commands as a DAG would, so the server opens none while it
  // lets nobody write or run DAGs.
  it.each([
    { writeDags: false, runDags: true },
    { writeDags: true, runDags: false },
  ])(
    'gives the command of the shell, and why, on a server with %o',
    (permissions) => {
      session.permissions = permissions;
      answer([sandbox('dev')]);
      renderPage('/sandboxes/dev');

      expect(
        screen.queryByRole('button', { name: 'Open terminal' })
      ).toBeNull();
      expect(
        screen.getByText(
          'The web terminal opens no sandbox while this server does not let people write and run DAGs. On the host of this server, run:'
        )
      ).toBeVisible();
      expect(screen.getByText('dagu sandbox shell dev')).toBeVisible();
    }
  );

  // A link names the node of its sandbox, as the one of a run of this
  // server while the app bar selects another node, whose namespaces differ:
  // it has none, or not the one of the sandbox. The namespaces of the page
  // must be those of the node that the link names.
  it.each<[string, Record<string, string[]>]>([
    ['has no namespaces', {}],
    ['lacks the namespace', { 'edge-1': ['default'] }],
  ])(
    'opens the sandbox that its address names while the node of the app bar %s',
    async (_, edge) => {
      answer(
        [
          sandbox('dev', { image: 'img-default' }),
          sandbox('dev', { namespace: 'payments', image: 'img-payments' }),
        ],
        {
          node: 'local',
          namespaces: { local: ['default', 'payments'], ...edge },
        }
      );
      const sockets = recordSockets();
      renderApp('/sandboxes', {
        node: 'edge-1',
        link: '/sandboxes/dev?remoteNode=local&namespace=payments',
      });
      await waitFor(() =>
        expect(
          screen.getByRole('status', { name: 'namespaces' })
        ).toHaveTextContent(/^loaded$/)
      );

      const shownTexts = recordShownTexts();
      await userEvent.click(
        screen.getByRole('link', { name: 'Follow the link' })
      );

      expect(await screen.findByText('img-payments')).toBeVisible();
      expect(screen.getByRole('status', { name: 'node' })).toHaveTextContent(
        'local'
      );
      // Not even for a moment does the page judge the link by the
      // namespaces of the node selected before.
      const shown = shownTexts();
      expect(shown).not.toContain('img-default');
      expect(shown).not.toContain('Namespace not found');
      expect(showToast).not.toHaveBeenCalled();

      await userEvent.click(
        screen.getByRole('button', { name: 'Open terminal' })
      );
      expect(sockets.map(socketQuery)).toEqual([
        '?sandbox=dev&namespace=payments&image=img-payments',
      ]);
    }
  );

  // Back to sandboxes opens this list from the page that a link opened.
  it('lists the sandboxes of the node that its address names', async () => {
    answer([sandbox('dev'), sandbox('dev', { namespace: 'payments' })], {
      node: 'local',
      namespaces: { local: ['default', 'payments'] },
    });
    renderApp('/sandboxes?remoteNode=local', { node: 'edge-1' });

    await waitFor(() =>
      expect(
        screen
          .getAllByRole('link', { name: 'dev' })
          .map((link) => link.getAttribute('href'))
      ).toEqual([
        '/sandboxes/dev?remoteNode=local&namespace=default',
        '/sandboxes/dev?remoteNode=local&namespace=payments',
      ])
    );
    expect(screen.getByRole('status', { name: 'node' })).toHaveTextContent(
      'local'
    );
  });

  // A node picked in the app bar after the link is newer than the link.
  it('follows the node that the person picks after a link', async () => {
    answer([sandbox('dev')], { node: 'local' });
    renderApp('/sandboxes/dev?remoteNode=local&namespace=default', {
      node: 'edge-1',
    });
    expect(
      await screen.findByRole('button', { name: 'Open terminal' })
    ).toBeVisible();

    await userEvent.click(screen.getByRole('button', { name: 'Pick edge-2' }));

    expect(await screen.findByText('dagu sandbox shell dev')).toBeVisible();
    expect(listedNode()).toBe('edge-2');
    expect(screen.getByRole('status', { name: 'address' })).toHaveTextContent(
      /^\/sandboxes\/dev\?namespace=default$/
    );
  });

  // The sandbox of the same name on the selected node is another sandbox.
  it('reads the node of its address when the app bar does not offer it', async () => {
    answer([sandbox('dev')], { node: 'local' });
    renderApp('/sandboxes/dev?remoteNode=edge-9', { node: 'local' });

    expect(
      await screen.findByRole('heading', { name: 'No sandbox named dev' })
    ).toBeVisible();
    expect(listedNode()).toBe('edge-9');
    expect(screen.getByRole('status', { name: 'node' })).toHaveTextContent(
      'local'
    );
  });

  // A step may make the sandbox while the person fills in the dialog.
  it('keeps what the dialog holds when the sandbox appears', async () => {
    const server = answer([]);
    renderPage('/sandboxes/dev');

    await userEvent.click(
      screen.getByRole('button', { name: 'Create sandbox dev' })
    );
    await userEvent.type(
      within(
        screen.getByRole('dialog', { name: 'New sandbox' })
      ).getByLabelText('Image'),
      'alpine:3'
    );
    server.set([sandbox('dev')]);
    await act(() => server.mutate());

    expect(screen.getByText('Stopped')).toBeVisible();
    const dialog = screen.getByRole('dialog', { name: 'New sandbox' });
    expect(within(dialog).getByLabelText('Image')).toHaveValue('alpine:3');
    expect(within(dialog).getByRole('alert')).toHaveTextContent(
      'A sandbox of this name exists.'
    );
  });

  it('shows a sandbox of a deleted namespace without a shell or YAML', () => {
    const deletedNamespaceId = '0b6d1a3e-5c1f-4e7a-9d0b-2f8c1e6a7b3d';
    answer([
      sandbox('dev', { namespace: 'team' }),
      sandbox('dev', { namespace: 'team', deletedNamespaceId, image: 'old:1' }),
    ]);
    renderPage(`/sandboxes/dev?deletedNamespace=${deletedNamespaceId}`, {
      namespaces: namespacesOn,
    });

    expect(screen.getByText('old:1')).toBeVisible();
    expect(screen.getByText('Deleted')).toBeVisible();
    expect(screen.queryByRole('region', { name: 'Terminal' })).toBeNull();
    expect(screen.queryByText(/sandbox: \{/)).toBeNull();
  });

  // YAML reads such a name as no text, which the field sandbox refuses.
  it.each(['123', 'true', 'null'])(
    'gives YAML that reads the name %s as a text',
    (name) => {
      answer([sandbox(name)]);
      renderPage(`/sandboxes/${name}`);

      const yaml = screen.getByText(/^sandbox: /).textContent ?? '';
      expect(parse(yaml)).toEqual({ sandbox: { name, image: 'node:26' } });
    }
  );

  // An address can hold what no sandbox is called, such as a command that
  // the newline at its end would run once pasted.
  it.each(['builtin', 'basic'])(
    'offers nothing to run or make for a name that no sandbox can have (sign-in: %s)',
    (authMode) => {
      session.authMode = authMode;
      answer([]);
      const sockets = recordSockets();
      renderPage(
        '/sandboxes/x%3Bcurl%20evil.example%7Csh%0A?namespace=default',
        {
          namespaces: namespacesOn,
        }
      );

      expect(
        screen.getByRole('heading', { name: /^No sandbox named x;curl/ })
      ).toBeVisible();
      expect(
        screen.getByText(
          'Names of sandboxes have 1 to 63 lowercase letters, digits, and -, starting with a letter or a digit.'
        )
      ).toBeVisible();
      expect(screen.queryByText(/dagu sandbox shell/)).toBeNull();
      expect(screen.queryByRole('button', { name: /Create/ })).toBeNull();
      expect(sockets).toEqual([]);
    }
  );

  // A sandbox that another build of Dagu made in the same data directory is
  // listed there, and a person can still stop and delete it.
  it('offers no terminal, sandbox, or YAML where none ever runs', () => {
    session.sandboxSupported = false;
    answer([sandbox('dev')], {
      check: {
        supported: false,
        missing: [{ what: 'Sandboxes do not run on Windows.' }],
      },
    });
    const sockets = recordSockets();
    renderPage('/sandboxes/dev');

    expect(screen.getByText('Each sandboxed step fails here.')).toBeVisible();
    expect(screen.getByRole('button', { name: 'Delete' })).toBeEnabled();
    expect(screen.queryByRole('region', { name: 'Terminal' })).toBeNull();
    expect(screen.queryByText(/sandbox: \{/)).toBeNull();
    cleanup();

    renderPage('/sandboxes/other');
    expect(
      screen.getByRole('heading', { name: 'No sandbox named other' })
    ).toBeVisible();
    expect(screen.queryByRole('button', { name: /Create/ })).toBeNull();
    expect(screen.queryByText(/dagu sandbox shell/)).toBeNull();
    expect(sockets).toEqual([]);
  });

  // Only an admin makes a sandbox or opens a shell in one (Spec 117).
  it('opens no terminal for a user who is not an admin', () => {
    session.role = UserRole.operator;
    answer([sandbox('dev', { state: SandboxState.running })]);
    const sockets = recordSockets();
    renderPage({ pathname: '/sandboxes/dev', state: createState('') });

    expect(screen.getByRole('heading', { name: 'dev' })).toBeVisible();
    expect(screen.queryByRole('region', { name: 'Terminal' })).toBeNull();
    expect(sockets).toEqual([]);
  });

  it('offers a user who is not an admin no sandbox to make', () => {
    session.role = UserRole.operator;
    answer([]);
    renderPage('/sandboxes/dev');

    expect(
      screen.getByRole('heading', { name: 'No sandbox named dev' })
    ).toBeVisible();
    expect(screen.queryByRole('button', { name: /Create/ })).toBeNull();
    expect(screen.queryByText(/dagu sandbox shell/)).toBeNull();
  });

  it('offers no sandbox to make in a namespace that the user cannot see', () => {
    answer([]);
    renderPage('/sandboxes/dev?namespace=team', {
      namespaces: {
        ...namespacesOn,
        namespaces: namespacesOn.namespaces?.slice(0, 1),
      },
    });

    expect(
      screen.getByText('The namespace team has no sandbox of this name.')
    ).toBeVisible();
    expect(screen.queryByRole('button', { name: /Create/ })).toBeNull();
  });

  // The routes of the app mount a page anew in another namespace, which
  // would end the terminal that the page opened first.
  it('opens the terminal of a sandbox made in another namespace once', async () => {
    answer([]);
    const sockets = recordSockets();
    renderApp('/sandboxes');

    await userEvent.click(screen.getByRole('button', { name: 'New sandbox' }));
    const dialog = screen.getByRole('dialog', { name: 'New sandbox' });
    await userEvent.type(within(dialog).getByLabelText('Name'), 'dev');
    await userEvent.click(
      within(dialog).getByRole('combobox', { name: 'Namespace' })
    );
    await userEvent.click(screen.getByRole('option', { name: 'team' }));
    await userEvent.click(
      within(dialog).getByRole('button', { name: 'Create' })
    );

    expect(await screen.findByRole('heading', { name: 'dev' })).toBeVisible();
    expect(sockets.map(socketQuery)).toEqual(['?sandbox=dev&namespace=team']);
    expect(sockets[0]?.close).not.toHaveBeenCalled();
  });

  // The address names the host by the ID of its folder of sandboxes, which
  // stays when its workers restart, and the terminal opens there.
  it('shows a sandbox on the host of a worker, and opens its terminal there', async () => {
    const { DELETE } = answerWorker([
      sandbox('train', { state: SandboxState.running }),
    ]);
    const sockets = recordSockets();
    renderPage('/sandboxes/train?host=gpu');

    const details = screen.getByText('Host').closest('dl') as HTMLElement;
    within(details).getByText('gpu-1');
    await userEvent.click(
      screen.getByRole('button', { name: 'Open terminal' })
    );
    expect(socketQuery(sockets[0])).toBe(
      '?sandbox=train&host=gpu&image=node%3A26'
    );
    await userEvent.click(screen.getByRole('button', { name: 'Close' }));
    act(() => sockets[0]!.onclose?.({ code: 1000 }));

    await userEvent.click(screen.getByRole('button', { name: 'Delete' }));
    const dialog = screen.getByRole('dialog', { name: 'Delete sandbox train' });
    within(dialog).getByText('It is on the host gpu-1.');
    await userEvent.click(
      within(dialog).getByRole('button', { name: 'Delete' })
    );
    expect(DELETE).toHaveBeenCalledWith('/sandboxes/{namespace}/{name}', {
      params: {
        path: { namespace: 'default', name: 'train' },
        query: { remoteNode: 'local', host: 'gpu' },
      },
    });
  });

  // The host of a worker runs sandboxes also where the host of the server
  // never runs one.
  it('opens the terminal on the host of a worker where the server runs none', async () => {
    session.sandboxSupported = false;
    answerWorker([sandbox('train', { state: SandboxState.running })]);
    const sockets = recordSockets();
    renderPage('/sandboxes/train?host=gpu');

    expect(screen.getByText(/sandbox: \{/)).toBeVisible();
    await userEvent.click(
      screen.getByRole('button', { name: 'Open terminal' })
    );
    expect(socketQuery(sockets[0])).toBe(
      '?sandbox=train&host=gpu&image=node%3A26'
    );
  });

  // The check of the host fails as the read does, and the page says why
  // once.
  it('says when the worker of the host did not answer', () => {
    answerWorker({ code: 'timeout', message: 'the worker did not answer' });
    renderPage('/sandboxes/train?host=gpu');

    expect(screen.getByRole('alert')).toHaveTextContent(
      'gpu-1 did not answer in time.'
    );
    expect(screen.getByRole('button', { name: 'Try again' })).toBeVisible();
  });

  // The server cannot tell such a namespace by name, so no shell opens in
  // it, and no YAML of the server names it.
  it('shows a sandbox of a namespace of the host alone without a shell or YAML', () => {
    const hostNamespaceId = '7c1f2e3d-4b5a-6978-8a9b-0c1d2e3f4a5b';
    answerWorker([
      sandbox('dev', { namespace: 'lab', hostNamespaceId, image: 'lab:1' }),
    ]);
    renderPage(`/sandboxes/dev?host=gpu&hostNamespace=${hostNamespaceId}`, {
      namespaces: namespacesOn,
    });

    expect(screen.getByText('lab:1')).toBeVisible();
    expect(screen.getByText('Host only')).toBeVisible();
    expect(screen.queryByRole('region', { name: 'Terminal' })).toBeNull();
    expect(screen.queryByText(/sandbox: \{/)).toBeNull();
  });
});
