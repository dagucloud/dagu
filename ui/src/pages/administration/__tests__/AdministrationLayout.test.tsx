// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { fireEvent, render, screen, within } from '@testing-library/react';
import { MemoryRouter, Route, Routes } from 'react-router-dom';
import { beforeEach, describe, expect, it, vi } from 'vitest';
import { ConfigContext, type Config } from '@/contexts/ConfigContext';
import {
  AdministrationLayout,
  AdministrationRedirect,
} from '../AdministrationLayout';

const useIsAdminMock = vi.fn();

vi.mock('@/contexts/AuthContext', () => ({
  useIsAdmin: () => useIsAdminMock(),
}));

function renderAt(address: string, config: Partial<Config> = {}): void {
  render(
    <MemoryRouter initialEntries={[address]}>
      <ConfigContext.Provider
        value={
          { authMode: 'builtin', terminalEnabled: true, ...config } as Config
        }
      >
        <Routes>
          <Route path="/administration" element={<AdministrationRedirect />} />
          <Route element={<AdministrationLayout fallback={null} />}>
            <Route path="/namespaces" element={<h1>Namespaces page</h1>} />
            <Route path="/api-keys" element={<h1>API keys page</h1>} />
            <Route
              path="/service-accounts/:id"
              element={<h1>Account page</h1>}
            />
          </Route>
        </Routes>
      </ConfigContext.Provider>
    </MemoryRouter>
  );
}

function tabs() {
  return within(screen.getByRole('navigation', { name: 'Administration' }));
}

beforeEach(() => {
  useIsAdminMock.mockReturnValue(true);
});

describe('AdministrationLayout', () => {
  it('opens the first tab and switches pages below the same tabs', () => {
    renderAt('/administration');
    expect(
      screen.getByRole('heading', { name: 'Namespaces page' })
    ).toBeVisible();
    const nav = screen.getByRole('navigation', { name: 'Administration' });

    fireEvent.click(tabs().getByRole('link', { name: 'API Keys' }));

    expect(
      screen.getByRole('heading', { name: 'API keys page' })
    ).toBeVisible();
    expect(tabs().getByRole('link', { name: 'API Keys' })).toHaveAttribute(
      'aria-current',
      'page'
    );
    expect(screen.getByRole('navigation', { name: 'Administration' })).toBe(
      nav
    );
  });

  it('marks the tab of a page below it', () => {
    renderAt('/service-accounts/bot');

    expect(
      tabs().getByRole('link', { name: 'Service Accounts' })
    ).toHaveAttribute('aria-current', 'page');
  });

  it('leaves out pages that the server does not offer', () => {
    renderAt('/namespaces', { authMode: 'none', terminalEnabled: false });

    expect(
      tabs()
        .getAllByRole('link')
        .map((link) => link.textContent)
    ).toEqual(['Namespaces', 'Settings']);
  });

  // A manager may open API keys without being an admin.
  it('shows the page alone to a user who is no admin', () => {
    useIsAdminMock.mockReturnValue(false);
    renderAt('/api-keys');

    expect(
      screen.getByRole('heading', { name: 'API keys page' })
    ).toBeVisible();
    expect(screen.queryByRole('navigation')).not.toBeInTheDocument();
  });
});
