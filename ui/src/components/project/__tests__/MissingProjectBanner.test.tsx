// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { render, screen } from '@testing-library/react';
import { MemoryRouter } from 'react-router-dom';
import { beforeEach, describe, expect, it, vi } from 'vitest';
import { NamespaceState, UserRole } from '@/api/v1/schema';
import { useIsAdmin } from '@/contexts/AuthContext';
import { ProjectContext } from '@/contexts/ProjectContext';
import { UserPreferencesProvider } from '@/contexts/UserPreference';
import { I18nProvider } from '@/i18n/I18nProvider';
import type { Project } from '@/lib/project';
import { preloadStaticCatalogs } from '@/test/catalogs';
import { MissingProjectBanner } from '../MissingProjectBanner';

preloadStaticCatalogs();

vi.mock('@/contexts/AuthContext', () => ({
  useIsAdmin: vi.fn(),
}));

const useIsAdminMock = vi.mocked(useIsAdmin);

function project(state: NamespaceState): Project {
  return {
    name: 'weather',
    displayName: 'Weather',
    createdAt: '2026-01-01T00:00:00Z',
    state,
    role: UserRole.manager,
  };
}

function renderBanner(selected: Project, path = '/dags') {
  return render(
    <UserPreferencesProvider>
      <I18nProvider>
        <MemoryRouter initialEntries={[path]}>
          <ProjectContext.Provider
            value={{
              enabled: true,
              projects: [selected],
              loaded: true,
              error: null,
              project: selected.name,
              selectProject: vi.fn(),
              refresh: vi.fn(),
            }}
          >
            <MissingProjectBanner />
          </ProjectContext.Provider>
        </MemoryRouter>
      </I18nProvider>
    </UserPreferencesProvider>
  );
}

describe('MissingProjectBanner', () => {
  beforeEach(() => {
    useIsAdminMock.mockReturnValue(true);
  });

  it('tells an admin the DAG directory is missing and links to Projects', () => {
    renderBanner(project(NamespaceState.missing));

    expect(screen.getByRole('status')).toHaveTextContent(
      'The DAG directory of Weather is missing'
    );
    expect(screen.getByRole('link', { name: 'Open Projects' })).toHaveAttribute(
      'href',
      '/projects'
    );
  });

  it('asks other users to turn to an admin', () => {
    useIsAdminMock.mockReturnValue(false);
    renderBanner(project(NamespaceState.missing));

    expect(screen.getByRole('status')).toHaveTextContent(
      'Ask an admin to restore its directory.'
    );
    expect(screen.queryByRole('link')).not.toBeInTheDocument();
  });

  it('shows nothing for a project that has its directory', () => {
    const { container } = renderBanner(project(NamespaceState.active));

    expect(container).toBeEmptyDOMElement();
  });
});
