// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

import { render, screen, within } from '@testing-library/react';
import userEvent from '@/test/userEvent';
import React from 'react';
import { MemoryRouter } from 'react-router-dom';
import { beforeEach, describe, expect, it, vi } from 'vitest';
import { ProjectState, UserRole } from '@/api/v1/schema';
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
  state: ProjectState = ProjectState.active
): Project {
  return {
    name,
    displayName,
    createdAt: '2026-01-01T00:00:00Z',
    state,
    role: UserRole.admin,
  };
}

function answer(list: { data?: unknown; error?: unknown }) {
  useQueryMock.mockReturnValue({ ...list, mutate: vi.fn() });
}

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
    answer({
      data: {
        projects: [
          project('default', 'Default'),
          project('ops', 'Operations', ProjectState.missing),
        ],
      },
    });
    renderPage();

    const row = screen.getByText('Operations').closest('tr');
    expect(row).not.toBeNull();
    const cells = within(row as HTMLElement);
    expect(cells.getByText('ops')).toBeVisible();
    expect(cells.getByText('Missing')).toBeVisible();
    expect(cells.getByText(/Its DAG directory is gone/)).toBeVisible();
  });

  it('offers no delete of the default project', async () => {
    answer({ data: { projects: [project('default', 'Default')] } });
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
    answer({ error: { code: 'forbidden', message: 'admin role required' } });
    renderPage();

    expect(screen.getByRole('alert')).toHaveTextContent('admin role required');
    // The page keeps its heading; only a loaded list allows a new project.
    expect(screen.getByRole('heading', { name: 'Projects' })).toBeVisible();
    expect(screen.getByRole('button', { name: 'New project' })).toBeDisabled();
  });
});
