// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { render, screen } from '@testing-library/react';
import { MemoryRouter, Route, Routes } from 'react-router-dom';
import { describe, expect, it, vi } from 'vitest';
import { NamespaceState, UserRole } from '@/api/v1/schema';
import { ConfigContext, type Config } from '@/contexts/ConfigContext';
import {
  NamespaceContext,
  type NamespaceContextValue,
} from '@/contexts/NamespaceContext';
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

function namespaces(namespace: string): NamespaceContextValue {
  const entry = (name: string, role: UserRole) => ({
    name,
    displayName: name,
    createdAt: '2026-01-01T00:00:00Z',
    state: NamespaceState.active,
    role,
  });
  return {
    enabled: true,
    namespaces: [
      entry('payments', UserRole.developer),
      entry('infra', UserRole.viewer),
    ],
    loaded: true,
    error: null,
    namespace,
    selectNamespace: () => undefined,
    refresh: () => undefined,
  };
}

function renderAt(namespace: string, namespaceScoped: boolean): void {
  render(
    <ConfigContext.Provider value={{ authMode: 'builtin' } as Config}>
      <NamespaceContext.Provider value={namespaces(namespace)}>
        <MemoryRouter initialEntries={['/base-config']}>
          <Routes>
            <Route path="/" element={<h1>Home</h1>} />
            <Route
              path="/base-config"
              element={
                <ProtectedRoute
                  requiredRole={UserRole.developer}
                  namespaceScoped={namespaceScoped}
                >
                  <h1>Base config</h1>
                </ProtectedRoute>
              }
            />
          </Routes>
        </MemoryRouter>
      </NamespaceContext.Provider>
    </ConfigContext.Provider>
  );
}

describe('ProtectedRoute', () => {
  it('opens a namespace page by the role in the selected namespace', () => {
    renderAt('payments', true);
    expect(screen.getByRole('heading', { name: 'Base config' })).toBeVisible();
  });

  it('sends the user home from a namespace where the role is too low', () => {
    renderAt('infra', true);
    expect(screen.getByRole('heading', { name: 'Home' })).toBeVisible();
  });

  it('checks the server-wide role for a page of the whole server', () => {
    renderAt('payments', false);
    expect(screen.getByRole('heading', { name: 'Home' })).toBeVisible();
  });
});
