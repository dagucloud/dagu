// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { render, screen } from '@testing-library/react';
import { MemoryRouter, Route, Routes } from 'react-router-dom';
import { afterEach, describe, expect, it, vi } from 'vitest';
import { NamespaceState, UserRole } from '@/api/v1/schema';
import { ConfigContext, type Config } from '@/contexts/ConfigContext';
import {
  NamespaceContext,
  type NamespaceContextValue,
} from '@/contexts/NamespaceContext';
import { ProtectedRoute } from '../ProtectedRoute';

const auth = vi.hoisted(() => ({ isAuthenticated: true }));

// A server-wide viewer who is developer in payments only.
vi.mock('@/contexts/AuthContext', async (importOriginal) => ({
  ...(await importOriginal<typeof import('@/contexts/AuthContext')>()),
  useAuth: () => ({
    isAuthenticated: auth.isAuthenticated,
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
            <Route path="/login" element={<h1>Sign in</h1>} />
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
  afterEach(() => {
    auth.isAuthenticated = true;
    vi.unstubAllGlobals();
  });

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

  it('sends a user who is not signed in to the sign-in page', () => {
    auth.isAuthenticated = false;
    renderAt('payments', true);
    expect(screen.getByRole('heading', { name: 'Sign in' })).toBeVisible();
  });

  // An update replaces Dagu as the page loads. The app signs the user in, and
  // its window refuses passwords.
  it('reloads a page of Dagu Desktop that lost Dagu', () => {
    auth.isAuthenticated = false;
    const reload = vi.fn();
    vi.stubGlobal('location', { origin: window.location.origin, reload });
    vi.stubGlobal('daguDesktop', {
      openEventSource: vi.fn(),
      openWebSocket: vi.fn(),
    });

    renderAt('payments', true);

    expect(reload).toHaveBeenCalledOnce();
    expect(screen.queryByRole('heading')).not.toBeInTheDocument();
  });
});
