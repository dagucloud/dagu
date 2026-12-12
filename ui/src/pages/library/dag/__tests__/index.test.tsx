// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

import { fireEvent, render, screen, waitFor } from '@testing-library/react';
import userEvent from '@/test/userEvent';
import React from 'react';
import { MemoryRouter, Route, Routes } from 'react-router-dom';
import { beforeEach, describe, expect, it, vi } from 'vitest';
import { AppBarContext } from '@/contexts/AppBarContext';
import { useQuery } from '@/hooks/api';
import LibraryDAGPage from '..';

const mocks = vi.hoisted(() => ({
  put: vi.fn(),
  mutate: vi.fn(),
  showError: vi.fn(),
  isAdmin: { current: true },
}));

vi.mock('@/hooks/api', () => ({
  useClient: () => ({ PUT: mocks.put }),
  useQuery: vi.fn(),
}));
vi.mock('@/contexts/AuthContext', () => ({
  useIsAdmin: () => mocks.isAdmin.current,
}));
vi.mock('@/contexts/ConfigContext', () => ({
  useConfig: () => ({ permissions: { writeDags: true } }),
}));
vi.mock('@/components/ui/error-modal', () => ({
  useErrorModal: () => ({ showError: mocks.showError }),
}));
vi.mock('@/features/dags/components/dag-editor/DAGEditorWithDocs', () => ({
  default: (props: {
    value: string;
    readOnly?: boolean;
    onChange?: (value: string) => void;
    headerActions?: React.ReactNode;
  }) => (
    <div>
      {props.headerActions}
      <textarea
        aria-label="DAG file"
        value={props.value}
        readOnly={props.readOnly}
        onChange={(event) => props.onChange?.(event.target.value)}
      />
    </div>
  ),
}));

const useQueryMock = useQuery as unknown as ReturnType<typeof vi.fn>;

const SPEC = 'steps:\n  - run: echo library\n';

function answer(result: { data?: unknown; error?: unknown }) {
  useQueryMock.mockReturnValue({ ...result, mutate: mocks.mutate });
}

function renderPage() {
  return render(
    <MemoryRouter initialEntries={['/library/etl']}>
      <AppBarContext.Provider
        value={{ setTitle: vi.fn(), selectedRemoteNode: 'local' } as never}
      >
        <Routes>
          <Route path="/library/:fileName" element={<LibraryDAGPage />} />
        </Routes>
      </AppBarContext.Provider>
    </MemoryRouter>
  );
}

function edit(text: string) {
  fireEvent.change(screen.getByLabelText('DAG file'), {
    target: { value: text },
  });
}

describe('LibraryDAGPage', () => {
  beforeEach(() => {
    useQueryMock.mockReset();
    mocks.put.mockReset();
    mocks.mutate.mockReset();
    mocks.showError.mockReset();
    mocks.isAdmin.current = true;
    localStorage.clear();
    answer({ data: { spec: SPEC, sha256: 'abc', errors: [] } });
  });

  it('saves the library file with the hash of the version read', async () => {
    mocks.put.mockResolvedValue({
      data: { errors: [], sha256: 'def' },
      response: { status: 200 },
    });
    renderPage();

    expect(useQueryMock.mock.calls[0]?.[1]).toMatchObject({
      params: { path: { fileName: 'etl' }, query: { library: 'true' } },
    });
    edit('steps:\n  - run: echo changed\n');
    await userEvent.click(screen.getByRole('button', { name: 'Save' }));

    expect(mocks.put).toHaveBeenCalledWith('/dags/{fileName}/spec', {
      params: {
        path: { fileName: 'etl' },
        query: { remoteNode: 'local', library: 'true' },
      },
      body: {
        spec: 'steps:\n  - run: echo changed\n',
        expectedSha256: 'abc',
      },
    });
    await waitFor(() =>
      expect(screen.getByRole('button', { name: 'Save' })).toBeDisabled()
    );
    expect(mocks.showError).not.toHaveBeenCalled();
  });

  it('keeps the edits when the file changed since it was read', async () => {
    mocks.put.mockResolvedValue({
      error: { message: 'changed' },
      response: { status: 409 },
    });
    renderPage();

    edit('steps:\n  - run: echo changed\n');
    await userEvent.click(screen.getByRole('button', { name: 'Save' }));

    expect(mocks.showError).toHaveBeenCalledWith(
      'The file changed on disk',
      'A newer version was saved. Review it before you save again.'
    );
    expect(mocks.mutate).toHaveBeenCalled();
    expect(screen.getByLabelText('DAG file')).toHaveValue(
      'steps:\n  - run: echo changed\n'
    );
  });

  it('shows the errors of a spec that the server did not save', async () => {
    mocks.put.mockResolvedValue({
      data: { errors: ['steps: required'], sha256: 'abc' },
      response: { status: 200 },
    });
    renderPage();

    edit('name: etl\n');
    await userEvent.click(screen.getByRole('button', { name: 'Save' }));

    expect(mocks.showError).toHaveBeenCalledWith(
      'The spec was not saved',
      undefined,
      'Validation errors',
      ['steps: required']
    );
    await waitFor(() =>
      expect(screen.getByRole('button', { name: 'Save' })).toBeEnabled()
    );
  });

  it('offers the unsaved edits back on the next visit', async () => {
    const draft = 'steps:\n  - run: echo draft\n';
    const { unmount } = renderPage();
    edit(draft);
    unmount();

    renderPage();
    await userEvent.click(screen.getByRole('button', { name: /Restore/ }));

    expect(screen.getByLabelText('DAG file')).toHaveValue(draft);
    expect(screen.getByRole('button', { name: 'Save' })).toBeEnabled();
  });

  it('tells a user who is not an admin that the page is read-only', () => {
    mocks.isAdmin.current = false;
    renderPage();

    expect(screen.getByRole('note')).toHaveTextContent(
      'only admins change them'
    );
    expect(screen.getByLabelText('DAG file')).toHaveAttribute('readonly');
    expect(screen.queryByRole('button', { name: 'Save' })).toBeNull();
  });

  it('warns that the schedule of the DAG never starts a run', () => {
    answer({
      data: {
        spec: SPEC,
        sha256: 'abc',
        errors: [],
        dag: { name: 'etl', schedule: [{ expression: '0 * * * *' }] },
      },
    });
    renderPage();

    expect(
      screen.getByText(
        'Library DAGs are not scheduled, so the schedule of this DAG never starts a run.'
      )
    ).toBeVisible();
  });

  it('explains a name that the library does not have', () => {
    answer({ error: { code: 'not_found', message: 'not found' } });
    renderPage();

    expect(screen.getByText('Library DAG not found')).toBeVisible();
    expect(
      screen.getByRole('link', { name: 'Back to library' })
    ).toHaveAttribute('href', '/library');
  });
});
