// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { fireEvent, render, screen, within } from '@testing-library/react';
import { MemoryRouter, Route, Routes } from 'react-router-dom';
import { beforeEach, describe, expect, it, vi } from 'vitest';
import { ConfigContext, type Config } from '@/contexts/ConfigContext';
import { AccessLayout, AccessRedirect } from '../AccessLayout';

const useIsAdminMock = vi.fn();
const useCanManageAPIKeysMock = vi.fn();

vi.mock('@/contexts/AuthContext', () => ({
  useIsAdmin: () => useIsAdminMock(),
  useCanManageAPIKeys: () => useCanManageAPIKeysMock(),
}));

function renderAt(
  address: string,
  authMode: Config['authMode'] = 'builtin'
): void {
  render(
    <MemoryRouter initialEntries={[address]}>
      <ConfigContext.Provider value={{ authMode } as Config}>
        <Routes>
          <Route path="/namespaces" element={<h1>Namespaces</h1>} />
          <Route path="/access" element={<AccessRedirect />} />
          <Route element={<AccessLayout fallback={null} />}>
            <Route path="/users" element={<p>The users</p>} />
            <Route path="/api-keys" element={<p>The keys</p>} />
          </Route>
        </Routes>
      </ConfigContext.Provider>
    </MemoryRouter>
  );
}

function tabs(): HTMLElement {
  return screen.getByRole('navigation', { name: 'Access' });
}

beforeEach(() => {
  useIsAdminMock.mockReturnValue(true);
  useCanManageAPIKeysMock.mockReturnValue(true);
});

describe('AccessLayout', () => {
  it('opens the first tab and switches below the same title and tabs', () => {
    renderAt('/access');
    expect(screen.getByRole('heading', { name: 'Access' })).toBeVisible();
    expect(screen.getByText('The users')).toBeVisible();
    const before = tabs();

    fireEvent.click(within(before).getByRole('link', { name: 'API Keys' }));

    expect(screen.getByText('The keys')).toBeVisible();
    expect(tabs()).toBe(before);
    expect(
      within(before).getByRole('link', { name: 'API Keys' })
    ).toHaveAttribute('aria-current', 'page');
  });

  // The users are an admin's, and a manager of a namespace has its keys.
  it('opens the keys for a user who is no admin but manages keys', () => {
    useIsAdminMock.mockReturnValue(false);
    renderAt('/access');

    expect(screen.getByText('The keys')).toBeVisible();
    expect(
      within(tabs())
        .getAllByRole('link')
        .map((link) => link.textContent)
    ).toEqual(['API Keys', 'Service Accounts']);
  });

  it('leads to the namespaces of a server that keeps no accounts', () => {
    renderAt('/access', 'none');

    expect(screen.getByRole('heading', { name: 'Namespaces' })).toBeVisible();
  });
});
