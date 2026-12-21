// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { render, screen, within } from '@testing-library/react';
import userEvent from '@/test/userEvent';
import React from 'react';
import { MemoryRouter } from 'react-router-dom';
import { beforeEach, describe, expect, it, vi } from 'vitest';
import { NamespaceState, UserRole } from '@/api/v1/schema';
import { AppBarContext } from '@/contexts/AppBarContext';
import {
  ProjectProvider,
  type ProjectContextValue,
} from '@/contexts/ProjectContext';
import { useQuery } from '@/hooks/api';
import type { Project } from '@/lib/project';
import ProjectsPage from '..';

vi.mock('@/hooks/api', () => ({
  useQuery: vi.fn(),
  useClient: () => ({ POST: vi.fn(), PATCH: vi.fn(), DELETE: vi.fn() }),
}));

const useQueryMock = useQuery as unknown as ReturnType<typeof vi.fn>;

function project(
  name: string,
  displayName: string,
  state: NamespaceState = NamespaceState.active
): Project {
  return {
    name,
    displayName,
    createdAt: '2026-01-01T00:00:00Z',
    state,
    role: UserRole.admin,
  };
}

type Answer = { data?: unknown; error?: unknown };

function answer(list: Answer, report: Answer) {
  useQueryMock.mockImplementation((path: string) => ({
    ...(path === '/namespaces' ? list : report),
    mutate: vi.fn(),
  }));
}

const NOT_FOUND = { code: 'not_found', message: 'no report' };

function renderPage() {
  const context: ProjectContextValue = {
    enabled: true,
    projects: [],
    loaded: true,
    error: null,
    project: 'default',
    selectProject: vi.fn(),
    refresh: vi.fn(),
  };
  render(
    <MemoryRouter>
      <AppBarContext.Provider
        value={{ setTitle: vi.fn(), selectedRemoteNode: 'local' } as never}
      >
        <ProjectProvider value={context}>
          <ProjectsPage />
        </ProjectProvider>
      </AppBarContext.Provider>
    </MemoryRouter>
  );
}

describe('ProjectsPage', () => {
  beforeEach(() => {
    useQueryMock.mockReset();
  });

  it('lists every project and says what a missing one means', () => {
    answer(
      {
        data: {
          namespaces: [
            project('default', 'Default'),
            project('ops', 'Operations', NamespaceState.missing),
          ],
        },
      },
      { error: NOT_FOUND }
    );
    renderPage();

    const row = screen.getByText('Operations').closest('tr');
    expect(row).not.toBeNull();
    const cells = within(row as HTMLElement);
    expect(cells.getByText('ops')).toBeVisible();
    expect(cells.getByText('Missing')).toBeVisible();
    expect(cells.getByText(/Its DAG directory is gone/)).toBeVisible();
    // An install with no report shows no notice of one.
    expect(screen.queryByText('Migration report')).toBeNull();
  });

  // A fresh install records a report with no workspace and nothing to do,
  // which the page leaves out.
  it('shows no notice of a report with no workspaces and nothing to do', () => {
    answer(
      { data: { namespaces: [project('default', 'Default')] } },
      { data: { namespaces: [], moves: [], attention: [] } }
    );
    renderPage();

    expect(screen.getByText('Default')).toBeVisible();
    expect(screen.queryByText('Migration report')).toBeNull();
  });

  // A remote node of a release with projects names the list and the report's
  // namespaces projects.
  it('reads the list and report of a remote node that names them projects', () => {
    answer(
      { data: { projects: [project('ops', 'Operations')] } },
      {
        data: {
          projects: [],
          moves: [{ from: '/old', to: '/new' }],
          attention: [],
        },
      }
    );
    renderPage();

    expect(screen.getByText('Operations')).toBeVisible();
    expect(screen.getByRole('link', { name: 'Open report' })).toBeVisible();
  });

  // An upgrade without workspaces still moved the default project's state,
  // which the report lists.
  it('points to a report that lists moves', () => {
    answer(
      { data: { namespaces: [project('default', 'Default')] } },
      {
        data: {
          namespaces: [],
          moves: [{ from: '/old', to: '/new' }],
          attention: [],
        },
      }
    );
    renderPage();

    expect(screen.getByRole('link', { name: 'Open report' })).toBeVisible();
  });

  it('points to the migration report with what needs attention', () => {
    answer(
      { data: { namespaces: [project('default', 'Default')] } },
      {
        data: {
          namespaces: [],
          moves: [],
          attention: [
            {
              kind: 'cancelled-run',
              title: 'Runs that migration cancelled',
              action: 'Retry each run.',
              items: ['etl/run-1'],
            },
          ],
        },
      }
    );
    renderPage();

    expect(
      screen.getByText(
        'Workspaces made into projects: 0. Groups that need your attention: 1.'
      )
    ).toBeVisible();
    expect(screen.getByRole('link', { name: 'Open report' })).toHaveAttribute(
      'href',
      '/projects/migration-report'
    );
  });

  it('shows admins what needs their attention besides the projects', async () => {
    const user = userEvent.setup();
    answer(
      {
        data: {
          namespaces: [
            {
              ...project('legacy', 'Legacy'),
              inPlaceFiles: ['/srv/dags/etl.yaml'],
            },
          ],
          unattachedStateDirs: [
            { path: '/logs/.projects/intraday', name: 'intraday' },
            { path: '/data/projects/intraday', name: 'intraday' },
          ],
          warnings: ['paths.projects_dir and paths.dags_dir differ'],
        },
      },
      { error: NOT_FOUND }
    );
    renderPage();

    expect(
      screen.getByRole('region', { name: 'Path settings to check' })
    ).toHaveTextContent('paths.projects_dir and paths.dags_dir differ');
    const unattached = screen.getByRole('region', {
      name: 'State of projects that are not registered',
    });
    expect(within(unattached).getAllByRole('listitem')).toHaveLength(3);
    expect(unattached).toHaveTextContent('/data/projects/intraday');

    await user.click(screen.getByText('Files that run in place: 1'));
    expect(screen.getByText('/srv/dags/etl.yaml')).toBeVisible();

    await user.click(screen.getByRole('button', { name: 'Restore intraday' }));
    expect(
      screen.getByRole('dialog', { name: 'Restore project' })
    ).toBeVisible();
  });

  it('offers no delete of the default project', async () => {
    answer(
      { data: { namespaces: [project('default', 'Default')] } },
      { error: NOT_FOUND }
    );
    renderPage();

    const user = userEvent.setup();
    await user.click(
      screen.getByRole('button', { name: 'Actions for Default' })
    );
    expect(
      screen.getByRole('menuitem', {
        name: 'The default project cannot be deleted',
      })
    ).toHaveAttribute('aria-disabled', 'true');
  });

  it('reports a list that fails to load', () => {
    answer(
      { error: { code: 'forbidden', message: 'admin role required' } },
      { error: NOT_FOUND }
    );
    renderPage();

    expect(screen.getByRole('alert')).toHaveTextContent('admin role required');
    // The page keeps its heading; only a loaded list allows a new project.
    expect(screen.getByRole('heading', { name: 'Projects' })).toBeVisible();
    expect(screen.getByRole('button', { name: 'New project' })).toBeDisabled();
  });
});
