// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

import { render, screen } from '@testing-library/react';
import { MemoryRouter, Route, Routes } from 'react-router-dom';
import { describe, expect, it, vi } from 'vitest';
import { ProjectState, UserRole } from '@/api/v1/schema';
import { ConfigContext, type Config } from '@/contexts/ConfigContext';
import {
  ProjectContext,
  type ProjectContextValue,
} from '@/contexts/ProjectContext';
import { ProtectedRoute } from '../ProtectedRoute';

// A server-wide viewer who is developer in payments only.
vi.mock('@/contexts/AuthContext', async (importOriginal) => ({
  ...(await importOriginal<typeof import('@/contexts/AuthContext')>()),
  useAuth: () => ({
    isAuthenticated: true,
    isLoading: false,
    setupRequired: false,
    user: { id: 'u1', username: 'alice', role: UserRole.viewer },
  }),
}));

function projects(project: string): ProjectContextValue {
  const entry = (name: string, role: UserRole) => ({
    name,
    displayName: name,
    createdAt: '2026-01-01T00:00:00Z',
    state: ProjectState.active,
    role,
  });
  return {
    enabled: true,
    projects: [
      entry('payments', UserRole.developer),
      entry('infra', UserRole.viewer),
    ],
    loaded: true,
    error: null,
    project,
    selectProject: () => undefined,
    refresh: () => undefined,
  };
}

function renderAt(project: string, projectScoped: boolean): void {
  render(
    <ConfigContext.Provider value={{ authMode: 'builtin' } as Config}>
      <ProjectContext.Provider value={projects(project)}>
        <MemoryRouter initialEntries={['/base-config']}>
          <Routes>
            <Route path="/" element={<h1>Home</h1>} />
            <Route
              path="/base-config"
              element={
                <ProtectedRoute
                  requiredRole={UserRole.developer}
                  projectScoped={projectScoped}
                >
                  <h1>Base config</h1>
                </ProtectedRoute>
              }
            />
          </Routes>
        </MemoryRouter>
      </ProjectContext.Provider>
    </ConfigContext.Provider>
  );
}

describe('ProtectedRoute', () => {
  it('opens a project page by the role in the selected project', () => {
    renderAt('payments', true);
    expect(screen.getByRole('heading', { name: 'Base config' })).toBeVisible();
  });

  it('sends the user home from a project where the role is too low', () => {
    renderAt('infra', true);
    expect(screen.getByRole('heading', { name: 'Home' })).toBeVisible();
  });

  it('checks the server-wide role for a page of the whole server', () => {
    renderAt('payments', false);
    expect(screen.getByRole('heading', { name: 'Home' })).toBeVisible();
  });
});
