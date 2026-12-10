// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

import { render, screen } from '@testing-library/react';
import userEvent from '@/test/userEvent';
import { MemoryRouter } from 'react-router-dom';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import { UserAuthProvider, UserRole } from '@/api/v1/schema';
import { UserMenu } from '../UserMenu';

const mocks = vi.hoisted(() => ({
  useAuth: vi.fn(),
}));

vi.mock('@/contexts/AuthContext', () => ({
  useAuth: mocks.useAuth,
}));

vi.mock('@/contexts/ConfigContext', () => ({
  useConfig: () => ({ authMode: 'builtin' }),
}));

function renderMenu(authProvider: UserAuthProvider) {
  mocks.useAuth.mockReturnValue({
    user: {
      id: 'user-id',
      username: 'test-user',
      role: UserRole.viewer,
      workspaceAccess: { all: true, grants: [] },
      authProvider,
      createdAt: '2026-07-20T00:00:00Z',
      updatedAt: '2026-07-20T00:00:00Z',
    },
    logout: vi.fn(),
    isAuthenticated: true,
  });

  render(
    <MemoryRouter>
      <UserMenu />
    </MemoryRouter>
  );
}

describe('UserMenu', () => {
  beforeEach(() => {
    vi.clearAllMocks();
  });

  afterEach(() => {
    vi.unstubAllGlobals();
  });

  it('does not offer password changes to OIDC users', async () => {
    const user = userEvent.setup();
    renderMenu(UserAuthProvider.oidc);

    await user.click(screen.getByRole('button', { name: 'test-user' }));

    expect(
      screen.queryByRole('menuitem', { name: 'Change Password' })
    ).not.toBeInTheDocument();
    expect(screen.getByRole('menuitem', { name: 'Sign Out' })).toBeVisible();
  });

  it('does not offer password changes to proxy users', async () => {
    const user = userEvent.setup();
    renderMenu(UserAuthProvider.proxy);

    await user.click(screen.getByRole('button', { name: 'test-user' }));

    expect(
      screen.queryByRole('menuitem', { name: 'Change Password' })
    ).not.toBeInTheDocument();
  });

  it('offers password changes to local users', async () => {
    const user = userEvent.setup();
    renderMenu(UserAuthProvider.builtin);

    await user.click(screen.getByRole('button', { name: 'test-user' }));

    expect(
      screen.getByRole('menuitem', { name: 'Change Password' })
    ).toBeVisible();
  });

  // The window acts as one user; password changes are in the browser.
  it('offers neither sign out nor password changes in a desktop session', async () => {
    vi.stubGlobal('daguDesktop', {
      openEventSource: vi.fn(),
      openWebSocket: vi.fn(),
    });
    const user = userEvent.setup();
    renderMenu(UserAuthProvider.builtin);

    await user.click(screen.getByRole('button', { name: 'test-user' }));

    expect(screen.getByText(UserRole.viewer)).toBeVisible();
    expect(
      screen.queryByRole('menuitem', { name: 'Change Password' })
    ).not.toBeInTheDocument();
    expect(
      screen.queryByRole('menuitem', { name: 'Sign Out' })
    ).not.toBeInTheDocument();
  });
});
