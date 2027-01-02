// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { act, render, screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import React from 'react';
import { MemoryRouter, useLocation, useNavigate } from 'react-router-dom';
import { beforeEach, describe, expect, it, vi } from 'vitest';
import { NamespaceState, UserRole } from '@/api/v1/schema';
import { useIsAdmin } from '@/contexts/AuthContext';
import {
  useLeaveGuardHost,
  type LeaveGuard,
} from '@/contexts/LeaveGuardHostContext';
import {
  NamespaceProvider,
  type NamespaceContextValue,
} from '@/contexts/NamespaceContext';
import type { Namespace } from '@/lib/namespace';
import { NamespaceSelector } from '../NamespaceSelector';

const clientGET = vi.hoisted(() => vi.fn());
const clientPOST = vi.hoisted(() => vi.fn());

vi.mock('@/hooks/api', () => ({
  useClient: () => ({ GET: clientGET, POST: clientPOST }),
}));

vi.mock('@/contexts/AuthContext', () => ({
  useIsAdmin: vi.fn(),
}));

const useIsAdminMock = vi.mocked(useIsAdmin);

function namespace(name: string, displayName: string): Namespace {
  return {
    name,
    displayName,
    createdAt: '2026-01-01T00:00:00Z',
    state: NamespaceState.active,
    role: UserRole.developer,
  };
}

const OPS = namespace('ops', 'Operations');
const INFRA = namespace('infra', 'Infrastructure Team');
const PAYMENTS = namespace('payments-team', 'Payments Team');

function Location(): React.ReactElement {
  const location = useLocation();
  const navigate = useNavigate();
  return (
    <>
      <output data-testid="location">{`${location.pathname}${location.search}`}</output>
      <button type="button" onClick={() => navigate('/queues')}>
        Queues
      </button>
    </>
  );
}

// A page with a draft, which registers its leave guard as the editor does.
function DraftPage({ guard }: { guard: LeaveGuard }): null {
  const host = useLeaveGuardHost();
  React.useEffect(() => host?.register(guard), [host, guard]);
  return null;
}

function renderSelector(
  path: string,
  overrides: Partial<NamespaceContextValue> = {},
  guard?: LeaveGuard,
  collapsed = false
) {
  const selectNamespace = vi.fn();
  const value: NamespaceContextValue = {
    namespaces: [OPS, INFRA],
    loaded: true,
    error: null,
    namespace: 'ops',
    selectNamespace,
    refresh: vi.fn(),
    ...overrides,
  };
  render(
    <MemoryRouter initialEntries={[path]}>
      <NamespaceProvider value={value}>
        <NamespaceSelector collapsed={collapsed} />
        <Location />
        {guard && <DraftPage guard={guard} />}
      </NamespaceProvider>
    </MemoryRouter>
  );
  return { selectNamespace };
}

async function choose(displayName: string): Promise<void> {
  const user = userEvent.setup();
  await user.click(screen.getByRole('combobox', { name: 'Namespace' }));
  await user.click(screen.getByRole('option', { name: displayName }));
}

function location(): string {
  return screen.getByTestId('location').textContent ?? '';
}

// Holds the list as the app does: reading it again after a create finds
// the new namespace.
function NamespacesHost({
  selectNamespace,
  children,
}: {
  selectNamespace: (name: string) => void;
  children: React.ReactNode;
}): React.ReactElement {
  const [namespaces, setNamespaces] = React.useState([OPS]);
  const value: NamespaceContextValue = {
    namespaces,
    loaded: true,
    error: null,
    namespace: 'ops',
    selectNamespace,
    refresh: () => setNamespaces([OPS, PAYMENTS]),
  };
  return <NamespaceProvider value={value}>{children}</NamespaceProvider>;
}

describe('NamespaceSelector', () => {
  beforeEach(() => {
    clientGET.mockReset();
    clientGET.mockResolvedValue({ response: { status: 200 } });
    clientPOST.mockReset();
    useIsAdminMock.mockReturnValue(false);
  });

  it('shows nothing to a non-admin who sees one namespace', () => {
    renderSelector('/dags', { namespaces: [OPS] });
    expect(screen.queryByRole('combobox')).not.toBeInTheDocument();
  });

  // An admin creates and manages namespaces from the selector, so it shows
  // while the install has only one.
  it('offers an admin who sees one namespace to create and manage namespaces', async () => {
    useIsAdminMock.mockReturnValue(true);
    renderSelector('/dags', { namespaces: [OPS] });
    const user = userEvent.setup();
    await user.click(screen.getByRole('combobox', { name: 'Namespace' }));
    expect(
      screen.getAllByRole('option').map((option) => option.textContent)
    ).toEqual(['Operations', 'New namespace…', 'Manage namespaces']);

    await user.click(screen.getByRole('option', { name: 'Manage namespaces' }));
    await waitFor(() => expect(location()).toBe('/namespaces'));
  });

  it('asks a page with a draft before it opens the namespaces page', async () => {
    useIsAdminMock.mockReturnValue(true);
    const guard = vi.fn<LeaveGuard>();
    renderSelector('/dags/etl', { namespaces: [OPS] }, guard);
    const user = userEvent.setup();
    await user.click(screen.getByRole('combobox', { name: 'Namespace' }));
    await user.click(screen.getByRole('option', { name: 'Manage namespaces' }));

    await waitFor(() => expect(guard).toHaveBeenCalledTimes(1));
    expect(location()).toBe('/dags/etl');
    // The user accepts that the draft is lost.
    act(() => guard.mock.calls[0]![0]());
    expect(location()).toBe('/namespaces');
  });

  // A closed selector picks the next match of a typed letter at once; the
  // list opened and closed after it runs nothing either.
  it('runs no admin item from a letter typed on the closed selector', async () => {
    useIsAdminMock.mockReturnValue(true);
    renderSelector('/dags', { namespaces: [OPS] });
    const selector = screen.getByRole('combobox', { name: 'Namespace' });
    selector.focus();
    const user = userEvent.setup();
    await user.keyboard('m');
    await user.click(selector);
    await user.keyboard('{Escape}');

    await waitFor(() => expect(selector).toHaveFocus());
    expect(location()).toBe('/dags');
  });

  it('switches to a namespace created from the selector', async () => {
    useIsAdminMock.mockReturnValue(true);
    clientPOST.mockResolvedValue({ data: PAYMENTS });
    const selectNamespace = vi.fn();
    render(
      <MemoryRouter initialEntries={['/dags']}>
        <NamespacesHost selectNamespace={selectNamespace}>
          <NamespaceSelector />
          <Location />
        </NamespacesHost>
      </MemoryRouter>
    );
    const user = userEvent.setup();
    await user.click(screen.getByRole('combobox', { name: 'Namespace' }));
    await user.click(screen.getByRole('option', { name: 'New namespace…' }));
    // The dialog keeps the focus that the closing list gives back.
    const displayName = await screen.findByLabelText('Display name');
    await waitFor(() => expect(displayName).toHaveFocus());
    await user.keyboard('Payments Team');
    await user.click(screen.getByRole('button', { name: 'Create namespace' }));

    expect(clientPOST).toHaveBeenCalledWith('/namespaces', {
      params: { query: { remoteNode: 'local' } },
      body: { name: 'payments-team', displayName: 'Payments Team' },
    });
    await waitFor(() =>
      expect(selectNamespace).toHaveBeenCalledWith('payments-team')
    );
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument();
    expect(location()).toBe('/dags');
  });

  // A non-admin's list holds the namespaces alone.
  it('lists the namespaces by display name', async () => {
    renderSelector('/dags');
    expect(
      screen.getByRole('combobox', { name: 'Namespace' })
    ).toHaveTextContent('Operations');
    const user = userEvent.setup();
    await user.click(screen.getByRole('combobox', { name: 'Namespace' }));
    expect(
      screen.getAllByRole('option').map((option) => option.textContent)
    ).toEqual(['Operations', 'Infrastructure Team']);
  });

  // The icon rail has no room for the name: it shows the initials of the
  // namespace, names it in the tooltip, and opens the list.
  it('shows the initials of the namespace in the icon rail', async () => {
    const { selectNamespace } = renderSelector(
      '/dags',
      { namespace: 'infra' },
      undefined,
      true
    );
    const selector = screen.getByRole('combobox', { name: 'Namespace' });
    expect(selector).toHaveTextContent(/^IT$/);
    expect(selector).toHaveAttribute('title', 'Infrastructure Team');

    await choose('Operations');
    await waitFor(() => expect(selectNamespace).toHaveBeenCalledWith('ops'));
  });

  // A vowel sign or a separate accent stays with its letter, a letter that
  // is two in upper case still gives two, and a leading emoji is no word.
  it.each([
    ['Operations', 'OP'],
    ['किरण', 'किर'],
    ['ßeta', 'SS'],
    ['E\u0301quipe Production', 'E\u0301P'],
    ['\u2699\ufe0f Infrastructure Team', 'IT'],
  ])('shows %s as %s in the icon rail', (name, letters) => {
    renderSelector(
      '/dags',
      { namespaces: [namespace('ops', name), INFRA] },
      undefined,
      true
    );
    expect(
      screen.getByRole('combobox', { name: 'Namespace' }).textContent
    ).toBe(letters);
  });

  it('keeps a workflow page that the other namespace has', async () => {
    const { selectNamespace } = renderSelector('/dags/etl/spec?run=r1');
    await choose('Infrastructure Team');

    await waitFor(() => expect(selectNamespace).toHaveBeenCalledWith('infra'));
    expect(clientGET).toHaveBeenCalledWith('/dags/{fileName}', {
      params: {
        path: { fileName: 'etl' },
        query: { remoteNode: 'local', namespace: 'infra' },
      },
    });
    await waitFor(() =>
      expect(location()).toBe('/dags/etl/spec?namespace=infra')
    );
  });

  // The sidebar shows local; the page reads the workflow on edge.
  it('keeps the node of a workflow page', async () => {
    renderSelector('/dags/etl?remoteNode=edge&run=r1');
    await choose('Infrastructure Team');

    await waitFor(() =>
      expect(location()).toBe('/dags/etl?remoteNode=edge&namespace=infra')
    );
    expect(clientGET).toHaveBeenCalledWith('/dags/{fileName}', {
      params: {
        path: { fileName: 'etl' },
        query: { remoteNode: 'edge', namespace: 'infra' },
      },
    });
  });

  // The draft is made while the other namespace is still being checked; the
  // guard leaves only when there is no draft, as the editor's does.
  it('asks a page with a draft first, and stays when the user keeps it', async () => {
    let answer: (value: unknown) => void = () => undefined;
    clientGET.mockReturnValue(new Promise((resolve) => (answer = resolve)));
    let draft = false;
    const guard = vi.fn<LeaveGuard>((leave) => {
      if (!draft) leave();
    });
    const { selectNamespace } = renderSelector('/dags/etl', {}, guard);
    await choose('Infrastructure Team');
    draft = true;
    answer({ response: { status: 200 } });

    await waitFor(() => expect(guard).toHaveBeenCalledTimes(1));
    expect(selectNamespace).not.toHaveBeenCalled();
    expect(location()).toBe('/dags/etl');

    // The user accepts that the draft is lost.
    guard.mock.calls[0]![0]();
    await waitFor(() => expect(selectNamespace).toHaveBeenCalledWith('infra'));
  });

  it('drops a switch whose check answers after the user left the page', async () => {
    let answer: (value: unknown) => void = () => undefined;
    clientGET.mockReturnValue(new Promise((resolve) => (answer = resolve)));
    const { selectNamespace } = renderSelector('/dags/etl');
    await choose('Infrastructure Team');
    await userEvent
      .setup()
      .click(screen.getByRole('button', { name: 'Queues' }));
    answer({ response: { status: 200 } });

    await new Promise((resolve) => setTimeout(resolve, 0));
    expect(selectNamespace).not.toHaveBeenCalled();
    expect(location()).toBe('/queues');
  });

  it('shows the workflow list when the other namespace lacks the workflow', async () => {
    clientGET.mockResolvedValue({ response: { status: 404 } });
    const { selectNamespace } = renderSelector('/dags/etl');
    await choose('Infrastructure Team');

    await waitFor(() => expect(selectNamespace).toHaveBeenCalledWith('infra'));
    await waitFor(() => expect(location()).toBe('/dags'));
  });

  it('leaves the log of a run for its workflow', async () => {
    renderSelector('/dags/etl/dagRun-log');
    await choose('Infrastructure Team');

    await waitFor(() => expect(location()).toBe('/dags/etl?namespace=infra'));
  });

  // A wiki link may end in .md; the page is named without it.
  it('keeps a wiki page that the other namespace has', async () => {
    const { selectNamespace } = renderSelector('/wiki/ops/deploy.md');
    await choose('Infrastructure Team');

    await waitFor(() => expect(selectNamespace).toHaveBeenCalledWith('infra'));
    expect(clientGET).toHaveBeenCalledWith('/wiki/page', {
      params: {
        query: { remoteNode: 'local', namespace: 'infra', path: 'ops/deploy' },
      },
    });
    expect(location()).toBe('/wiki/ops/deploy.md?namespace=infra');
  });

  it('shows the queue list when the other namespace lacks the queue', async () => {
    clientGET.mockResolvedValue({ response: { status: 404 } });
    const { selectNamespace } = renderSelector('/queues/auction');
    await choose('Infrastructure Team');

    await waitFor(() => expect(selectNamespace).toHaveBeenCalledWith('infra'));
    expect(clientGET).toHaveBeenCalledWith('/queues/{name}', {
      params: {
        path: { name: 'auction' },
        query: { remoteNode: 'local', namespace: 'infra' },
      },
    });
    await waitFor(() => expect(location()).toBe('/queues'));
  });

  // A queue defined in config.yaml serves every namespace.
  it('keeps a queue page that the other namespace has', async () => {
    const { selectNamespace } = renderSelector('/queues/shared');
    await choose('Infrastructure Team');

    await waitFor(() => expect(selectNamespace).toHaveBeenCalledWith('infra'));
    await waitFor(() =>
      expect(location()).toBe('/queues/shared?namespace=infra')
    );
  });

  it('shows the connection list when the other namespace lacks the connection', async () => {
    clientGET.mockResolvedValue({ response: { status: 404 } });
    renderSelector('/connections/tracker');
    await choose('Infrastructure Team');

    await waitFor(() => expect(location()).toBe('/connections'));
    expect(clientGET).toHaveBeenCalledWith('/connections/{name}', {
      params: {
        path: { name: 'tracker' },
        query: { remoteNode: 'local', namespace: 'infra' },
      },
    });
  });

  it('shows the overview instead of a saved view of the namespace shown before', async () => {
    renderSelector('/views/v1');
    await choose('Infrastructure Team');

    await waitFor(() => expect(location()).toBe('/'));
    expect(clientGET).not.toHaveBeenCalled();
  });

  it('shows the run list instead of a run of the namespace shown before', async () => {
    renderSelector('/dag-runs/etl/r1');
    await choose('Infrastructure Team');

    await waitFor(() => expect(location()).toBe('/dag-runs'));
    expect(clientGET).not.toHaveBeenCalled();
  });

  // A link's namespace names the new one: the one shown before would be
  // selected again.
  it('keeps a list page and its filters, and names the new namespace in a link', async () => {
    renderSelector('/dag-runs?status=4&namespace=ops');
    await choose('Infrastructure Team');

    await waitFor(() =>
      expect(location()).toBe('/dag-runs?status=4&namespace=infra')
    );
  });

  // These pages are the same in every namespace, so staying on one would look
  // as if nothing was switched. The list of sandboxes also shows the sign-ins
  // of the namespace.
  it.each([
    ['/calendars/jp', '/'],
    ['/license', '/'],
    ['/sandboxes', '/sandboxes'],
    ['/Sandboxes', '/Sandboxes'],
  ])('leads from %s of the server to %s', async (page, next) => {
    const { selectNamespace } = renderSelector(page);
    await choose('Infrastructure Team');

    await waitFor(() => expect(selectNamespace).toHaveBeenCalledWith('infra'));
    expect(location()).toBe(next);
  });

  it('shows nothing on a node that lists no namespaces', () => {
    renderSelector('/dags', { namespaces: [], namespace: '' });
    expect(screen.queryByRole('alert')).not.toBeInTheDocument();
    expect(screen.queryByRole('combobox')).not.toBeInTheDocument();
  });

  it('says why a user sees no namespace', () => {
    renderSelector('/dags', { namespaces: [] });
    expect(screen.getByRole('alert')).toHaveTextContent(
      'You have no role in any namespace.'
    );
  });

  it('says why the namespaces failed to load, and reads them again', async () => {
    const refresh = vi.fn();
    renderSelector('/dags', { error: new Error('server down'), refresh });
    expect(screen.getByRole('alert')).toHaveTextContent(
      'Namespaces failed to load: server down'
    );
    await userEvent
      .setup()
      .click(screen.getByRole('button', { name: 'Retry' }));
    expect(refresh).toHaveBeenCalled();
  });
});
