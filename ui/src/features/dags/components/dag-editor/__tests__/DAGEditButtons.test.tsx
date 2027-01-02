// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { fireEvent, render, screen, waitFor } from '@testing-library/react';
import { useEffect, useRef } from 'react';
import { MemoryRouter, useLocation } from 'react-router-dom';
import useSWR, { SWRConfig } from 'swr';
import { beforeEach, describe, expect, it, vi } from 'vitest';
import { RemoteNodeProvider } from '@/contexts/RemoteNodeContext';
import {
  SettingsLeaveGuardProvider,
  useSettingsLeaveGuard,
} from '@/features/workflow-workspace/settings/useSettingsLeaveGuard';
import DAGEditButtons, { useDAGEditActions } from '../DAGEditButtons';

const mocks = vi.hoisted(() => ({
  post: vi.fn(),
  del: vi.fn(),
  showError: vi.fn(),
  canWrite: true,
}));

vi.mock('@/hooks/api', () => ({
  useClient: () => ({ POST: mocks.post, DELETE: mocks.del }),
}));

vi.mock('@/contexts/AuthContext', () => ({
  useCanWrite: () => mocks.canWrite,
}));

vi.mock('@/components/ui/error-modal', () => ({
  useErrorModal: () => ({ showError: mocks.showError }),
}));

beforeEach(() => {
  mocks.post.mockReset().mockResolvedValue({});
  mocks.del.mockReset().mockResolvedValue({});
  mocks.showError.mockReset();
  mocks.canWrite = true;
});

function ShownURL() {
  const { pathname, search } = useLocation();
  return <output data-testid="url">{`${pathname}${search}`}</output>;
}

function shownURL() {
  return screen.getByTestId('url').textContent;
}

// Any trigger can open the dialogs: here two plain buttons, like a menu.
function MenuHarness() {
  const { canWrite, openRename, openDelete, dialogs } =
    useDAGEditActions('etl');
  return (
    <>
      <output data-testid="can-write">{String(canWrite)}</output>
      <button type="button" onClick={openRename}>
        open rename
      </button>
      <button type="button" onClick={openDelete}>
        open delete
      </button>
      {dialogs}
    </>
  );
}

// A draft in the editor of the workflow page, which a leave would lose.
function UnsavedDraft() {
  const { setEditorDirty } = useSettingsLeaveGuard();
  useEffect(() => setEditorDirty(true), [setEditorDirty]);
  return null;
}

// The cached DAG list of a namespace, which each read after the first leaves
// as it is.
function ListOf({ namespace }: { namespace?: string }) {
  const query = { remoteNode: 'remote-a', namespace };
  const read = useRef(false);
  const { data } = useSWR(['/', '/dags', { params: { query } }], () => {
    if (read.current) return new Promise<never>(() => undefined);
    read.current = true;
    return { dags: [{ fileName: 'etl' }, { fileName: 'load' }] };
  });
  return (
    <output data-testid={`list ${namespace ?? 'default'}`}>
      {data?.dags.map((dag) => dag.fileName).join()}
    </output>
  );
}

function renderHarness({ unsaved = false } = {}) {
  return render(
    <MemoryRouter initialEntries={['/dags/etl']}>
      <RemoteNodeProvider remoteNode="remote-a">
        <SettingsLeaveGuardProvider>
          <ShownURL />
          {unsaved && <UnsavedDraft />}
          <SWRConfig value={{ provider: () => new Map() }}>
            <ListOf />
            <ListOf namespace="infra" />
            <MenuHarness />
          </SWRConfig>
        </SettingsLeaveGuardProvider>
      </RemoteNodeProvider>
    </MemoryRouter>
  );
}

function submitRename(name: string) {
  fireEvent.click(screen.getByRole('button', { name: 'open rename' }));
  fireEvent.change(screen.getByLabelText('Workflow name'), {
    target: { value: name },
  });
  fireEvent.click(screen.getByRole('button', { name: 'Rename' }));
}

// parity:dag-edit-buttons-header
describe('useDAGEditActions', () => {
  it('renames the workflow and loads its new page', async () => {
    renderHarness();
    submitRename('etl_v2');

    await waitFor(() =>
      expect(shownURL()).toBe('/dags/etl_v2?remoteNode=remote-a')
    );
    expect(mocks.post).toHaveBeenCalledWith('/dags/{fileName}/rename', {
      params: { path: { fileName: 'etl' }, query: { remoteNode: 'remote-a' } },
      body: { newFileName: 'etl_v2' },
    });
  });

  // A question after the request would leave the page of a name that is gone.
  it('asks about unsaved edits before it renames', async () => {
    renderHarness({ unsaved: true });
    submitRename('etl_v2');

    const leave = await screen.findByRole('button', { name: 'Leave' });
    expect(mocks.post).not.toHaveBeenCalled();
    fireEvent.click(leave);
    await waitFor(() =>
      expect(shownURL()).toBe('/dags/etl_v2?remoteNode=remote-a')
    );
  });

  it('asks about unsaved edits before it deletes', async () => {
    renderHarness({ unsaved: true });
    fireEvent.click(screen.getByRole('button', { name: 'open delete' }));
    fireEvent.click(screen.getByRole('button', { name: 'Delete' }));

    const leave = await screen.findByRole('button', { name: 'Leave' });
    expect(mocks.del).not.toHaveBeenCalled();
    fireEvent.click(leave);
    await waitFor(() => expect(shownURL()).toBe('/dags/?remoteNode=remote-a'));
  });

  it('asks again after a rename that failed', async () => {
    mocks.post.mockResolvedValue({ error: { message: 'name is taken' } });
    renderHarness({ unsaved: true });
    submitRename('taken');
    fireEvent.click(await screen.findByRole('button', { name: 'Leave' }));
    expect(await screen.findByText('name is taken')).toBeInTheDocument();
    await waitFor(() =>
      expect(screen.queryByRole('button', { name: 'Leave' })).toBeNull()
    );

    fireEvent.click(screen.getByRole('button', { name: 'Rename' }));

    expect(
      await screen.findByRole('button', { name: 'Leave' })
    ).toBeInTheDocument();
    expect(mocks.post).toHaveBeenCalledTimes(1);
  });

  it('shows the server error of a rename and stays on the page', async () => {
    mocks.post.mockResolvedValue({ error: { message: 'name is taken' } });
    renderHarness();
    submitRename('taken');

    expect(await screen.findByText('name is taken')).toBeInTheDocument();
    expect(screen.getByRole('dialog')).toBeInTheDocument();
    expect(shownURL()).toBe('/dags/etl');
  });

  it('deletes the workflow after the confirm and loads the list', async () => {
    renderHarness();
    fireEvent.click(screen.getByRole('button', { name: 'open delete' }));
    expect(
      screen.getByText('Do you really want to delete this workflow?')
    ).toBeInTheDocument();
    expect(mocks.del).not.toHaveBeenCalled();

    fireEvent.click(screen.getByRole('button', { name: 'Delete' }));

    await waitFor(() => expect(shownURL()).toBe('/dags/?remoteNode=remote-a'));
    expect(mocks.del).toHaveBeenCalledWith('/dags/{fileName}', {
      params: { path: { fileName: 'etl' }, query: { remoteNode: 'remote-a' } },
    });
  });

  it('takes the workflow out of the cached list of its namespace only', async () => {
    renderHarness();
    await waitFor(() =>
      expect(screen.getByTestId('list infra')).toHaveTextContent('etl,load')
    );

    fireEvent.click(screen.getByRole('button', { name: 'open delete' }));
    fireEvent.click(screen.getByRole('button', { name: 'Delete' }));

    await waitFor(() =>
      expect(screen.getByTestId('list default')).toHaveTextContent(/^load$/)
    );
    expect(screen.getByTestId('list infra')).toHaveTextContent('etl,load');
  });

  it('reports a failed delete and keeps the page', async () => {
    mocks.del.mockResolvedValue({ error: { message: 'locked' } });
    renderHarness();
    fireEvent.click(screen.getByRole('button', { name: 'open delete' }));
    fireEvent.click(screen.getByRole('button', { name: 'Delete' }));

    await waitFor(() =>
      expect(mocks.showError).toHaveBeenCalledWith(
        'locked',
        'Please try again or check the server connection.'
      )
    );
    expect(shownURL()).toBe('/dags/etl');
  });

  it('gives no dialogs without write permission', () => {
    mocks.canWrite = false;
    renderHarness();
    expect(screen.getByTestId('can-write')).toHaveTextContent('false');
    fireEvent.click(screen.getByRole('button', { name: 'open delete' }));
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument();
  });
});

describe('DAGEditButtons', () => {
  it('opens the rename and delete dialogs from its icon buttons', () => {
    render(<DAGEditButtons fileName="etl" />, { wrapper: MemoryRouter });
    fireEvent.click(screen.getByRole('button', { name: 'Rename' }));
    expect(
      screen.getByRole('dialog', { name: 'Rename workflow' })
    ).toBeInTheDocument();
  });

  it('renders nothing without write permission', () => {
    mocks.canWrite = false;
    const { container } = render(<DAGEditButtons fileName="etl" />, {
      wrapper: MemoryRouter,
    });
    expect(container).toBeEmptyDOMElement();
  });
});
