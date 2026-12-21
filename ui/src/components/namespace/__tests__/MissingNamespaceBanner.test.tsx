// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { render, screen } from '@testing-library/react';
import { MemoryRouter } from 'react-router-dom';
import { beforeEach, describe, expect, it, vi } from 'vitest';
import { NamespaceState, UserRole } from '@/api/v1/schema';
import { useIsAdmin } from '@/contexts/AuthContext';
import { NamespaceContext } from '@/contexts/NamespaceContext';
import { UserPreferencesProvider } from '@/contexts/UserPreference';
import { I18nProvider } from '@/i18n/I18nProvider';
import type { Namespace } from '@/lib/namespace';
import { preloadStaticCatalogs } from '@/test/catalogs';
import { MissingNamespaceBanner } from '../MissingNamespaceBanner';

preloadStaticCatalogs();

vi.mock('@/contexts/AuthContext', () => ({
  useIsAdmin: vi.fn(),
}));

const useIsAdminMock = vi.mocked(useIsAdmin);

function namespace(state: NamespaceState): Namespace {
  return {
    name: 'weather',
    displayName: 'Weather',
    createdAt: '2026-01-01T00:00:00Z',
    state,
    role: UserRole.manager,
  };
}

function renderBanner(selected: Namespace, path = '/dags') {
  return render(
    <UserPreferencesProvider>
      <I18nProvider>
        <MemoryRouter initialEntries={[path]}>
          <NamespaceContext.Provider
            value={{
              enabled: true,
              namespaces: [selected],
              loaded: true,
              error: null,
              namespace: selected.name,
              selectNamespace: vi.fn(),
              refresh: vi.fn(),
            }}
          >
            <MissingNamespaceBanner />
          </NamespaceContext.Provider>
        </MemoryRouter>
      </I18nProvider>
    </UserPreferencesProvider>
  );
}

describe('MissingNamespaceBanner', () => {
  beforeEach(() => {
    useIsAdminMock.mockReturnValue(true);
  });

  it('tells an admin the DAG directory is missing and links to Namespaces', () => {
    renderBanner(namespace(NamespaceState.missing));

    expect(screen.getByRole('status')).toHaveTextContent(
      'The DAG directory of Weather is missing'
    );
    expect(
      screen.getByRole('link', { name: 'Open Namespaces' })
    ).toHaveAttribute('href', '/namespaces');
  });

  it('asks other users to turn to an admin', () => {
    useIsAdminMock.mockReturnValue(false);
    renderBanner(namespace(NamespaceState.missing));

    expect(screen.getByRole('status')).toHaveTextContent(
      'Ask an admin to restore its directory.'
    );
    expect(screen.queryByRole('link')).not.toBeInTheDocument();
  });

  it('shows nothing for a namespace that has its directory', () => {
    const { container } = renderBanner(namespace(NamespaceState.active));

    expect(container).toBeEmptyDOMElement();
  });
});
