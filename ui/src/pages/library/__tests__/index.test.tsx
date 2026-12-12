// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

import { render, screen, waitFor } from '@testing-library/react';
import userEvent from '@/test/userEvent';
import React from 'react';
import { MemoryRouter } from 'react-router-dom';
import { beforeEach, describe, expect, it, vi } from 'vitest';
import type { components } from '@/api/v1/schema';
import { AppBarContext } from '@/contexts/AppBarContext';
import { useQuery } from '@/hooks/api';
import LibraryPage from '..';

vi.mock('@/hooks/api', () => ({ useQuery: vi.fn() }));

const useQueryMock = useQuery as unknown as ReturnType<typeof vi.fn>;

type DAGFile = components['schemas']['DAGFile'];

function dagFile(fileName: string, overrides: Partial<DAGFile> = {}): DAGFile {
  return {
    fileName,
    dag: { name: fileName },
    latestDAGRun: {} as DAGFile['latestDAGRun'],
    suspended: false,
    pinned: false,
    errors: [],
    ...overrides,
  };
}

function answer(list: { data?: unknown; error?: unknown }) {
  useQueryMock.mockReturnValue({ ...list, mutate: vi.fn() });
}

function renderPage(remoteNode = 'local') {
  render(
    <MemoryRouter>
      <AppBarContext.Provider
        value={{ setTitle: vi.fn(), selectedRemoteNode: remoteNode } as never}
      >
        <LibraryPage />
      </AppBarContext.Provider>
    </MemoryRouter>
  );
}

function lastQuery(): Record<string, unknown> | undefined {
  const calls = useQueryMock.mock.calls;
  return calls[calls.length - 1]?.[1]?.params?.query;
}

describe('LibraryPage', () => {
  beforeEach(() => {
    useQueryMock.mockReset();
  });

  it('lists the library DAGs and links each to its page', () => {
    answer({
      data: {
        dags: [
          dagFile('etl', {
            dag: {
              name: 'etl',
              description: 'Loads the ledger',
              labels: ['team=data'],
            },
          }),
          dagFile('broken', { errors: ['steps: invalid'] }),
        ],
        errors: [],
        pagination: { totalPages: 1 },
      },
    });
    renderPage();

    expect(lastQuery()).toMatchObject({ library: 'true' });
    expect(screen.getByRole('link', { name: 'etl' })).toHaveAttribute(
      'href',
      '/library/etl'
    );
    expect(screen.getByText('Loads the ledger')).toBeVisible();
    expect(screen.getByText('team=data')).toBeVisible();
    expect(screen.getByText('steps: invalid')).toBeVisible();
  });

  // No project schedules a library DAG, as dagu validate warns.
  it('warns that the schedule of a library DAG never starts a run', () => {
    answer({
      data: {
        dags: [
          dagFile('score', {
            dag: { name: 'score', schedule: [{ expression: '0 * * * *' }] },
          }),
          dagFile('etl'),
        ],
        errors: [],
        pagination: { totalPages: 1 },
      },
    });
    renderPage();

    expect(
      screen.getAllByText(
        'Library DAGs are not scheduled, so the schedule of this DAG never starts a run.'
      )
    ).toHaveLength(1);
  });

  it('searches the library by name', async () => {
    answer({
      data: { dags: [dagFile('etl')], errors: [], pagination: {} },
    });
    renderPage();

    await userEvent.type(screen.getByLabelText('Search by name...'), 'et');
    await waitFor(() => expect(lastQuery()).toMatchObject({ name: 'et' }));
  });

  it('says how to set up a library when none is configured', () => {
    answer({
      error: { code: 'not_found', message: 'no library is configured' },
    });
    renderPage();

    expect(screen.getByText('No library is set up')).toBeVisible();
    expect(screen.getByText('paths.alt_dags_dir')).toBeVisible();
  });

  it('says that an empty library has no DAGs', () => {
    answer({ data: { dags: [], errors: [], pagination: {} } });
    renderPage();

    expect(screen.getByText('The library has no DAGs')).toBeVisible();
    expect(screen.queryByLabelText('Search by name...')).toBeNull();
  });

  it('says why a library that has files lists no DAG', () => {
    answer({
      data: {
        dags: [],
        errors: ['skip /library/shared: permission denied'],
        pagination: {},
      },
    });
    renderPage();

    expect(screen.getByRole('status')).toHaveTextContent('permission denied');
    expect(screen.getByText('The library has no DAGs')).toBeVisible();
  });

  it('reports a list that fails to load', () => {
    answer({ error: { message: 'disk unavailable' } });
    renderPage();

    expect(screen.getByRole('alert')).toHaveTextContent('disk unavailable');
  });

  // The server refuses library requests that name a remote node, so the page
  // asks for nothing there.
  it('asks for nothing while a remote node is selected', () => {
    answer({});
    renderPage('node-2');

    expect(useQueryMock.mock.calls.every((call) => call[1] === null)).toBe(
      true
    );
    expect(
      screen.getByText('The library is not served through remote nodes')
    ).toBeVisible();
  });
});
