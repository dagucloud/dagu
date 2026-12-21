// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { render, screen } from '@testing-library/react';
import React from 'react';
import { MemoryRouter } from 'react-router-dom';
import { describe, expect, it, vi } from 'vitest';
import { AppBarContext } from '@/contexts/AppBarContext';
import { ConfigContext, type Config } from '@/contexts/ConfigContext';
import {
  NamespaceProvider,
  type NamespaceContextValue,
} from '@/contexts/NamespaceContext';
import AdministrationPage from '..';

const config = {
  authMode: 'builtin',
  terminalEnabled: true,
} as Config;

function renderPage(
  configOverride: Partial<Config> = {},
  namespacesEnabled = false
) {
  const setTitle = vi.fn();
  const namespaces = {
    enabled: namespacesEnabled,
    namespaces: [],
    loaded: true,
    error: null,
    namespace: namespacesEnabled ? 'default' : '',
    selectNamespace: vi.fn(),
    refresh: vi.fn(),
  } satisfies NamespaceContextValue;

  render(
    <MemoryRouter>
      <ConfigContext.Provider value={{ ...config, ...configOverride }}>
        <AppBarContext.Provider value={{ setTitle } as never}>
          <NamespaceProvider value={namespaces}>
            <AdministrationPage />
          </NamespaceProvider>
        </AppBarContext.Provider>
      </ConfigContext.Provider>
    </MemoryRouter>
  );

  return { setTitle };
}

describe('AdministrationPage', () => {
  it('renders administration links by section', () => {
    const { setTitle } = renderPage();

    expect(
      screen.getByRole('heading', { name: /administration/i })
    ).toBeVisible();
    expect(screen.getByRole('link', { name: /users/i })).toHaveAttribute(
      'href',
      '/users'
    );
    expect(screen.getByRole('link', { name: /api keys/i })).toHaveAttribute(
      'href',
      '/api-keys'
    );
    expect(screen.getByRole('link', { name: /remote nodes/i })).toHaveAttribute(
      'href',
      '/settings#remote-nodes'
    );
    expect(screen.getByText('Manage accounts and roles.')).toBeVisible();
    expect(
      screen.getByText('Issue access tokens for automation.')
    ).toBeVisible();
    expect(
      screen.getByText('Configure distributed execution targets.')
    ).toBeVisible();
    expect(screen.getByText('Open a server-side shell.')).toBeVisible();
    expect(
      screen.getByText(
        'License, Dagu Cloud connection, monitoring, and remote MCP.'
      )
    ).toBeVisible();
    expect(setTitle).toHaveBeenCalledWith('Administration');
  });

  it('links the namespaces page only while namespaces are on', () => {
    renderPage({}, true);
    expect(screen.getByRole('link', { name: /^namespaces/i })).toHaveAttribute(
      'href',
      '/namespaces'
    );
  });

  it('leaves the namespaces page out while namespaces are off', () => {
    renderPage();
    expect(screen.queryByRole('link', { name: /^namespaces/i })).toBeNull();
  });
});
