// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { fireEvent, render, screen } from '@testing-library/react';
import React from 'react';
import { MemoryRouter } from 'react-router-dom';
import { beforeEach, describe, expect, it, vi } from 'vitest';
import { AppBarContext } from '@/contexts/AppBarContext';
import { ConfigContext, type Config } from '@/contexts/ConfigContext';
import IntegrationsPage from '..';

const useIsAdminMock = vi.fn();

vi.mock('@/contexts/AuthContext', () => ({
  useIsAdmin: () => useIsAdminMock(),
}));

vi.mock('@/features/mcp-clients/ConnectAgentDialog', () => ({
  ConnectAgentDialog: ({ onClose }: { onClose: () => void }) => (
    <div role="dialog">
      <button onClick={onClose}>Close</button>
    </div>
  ),
}));

beforeEach(() => {
  useIsAdminMock.mockReturnValue(false);
});

function renderPage(
  authMode: Config['authMode'] = 'none',
  address = '/integrations'
) {
  const setTitle = vi.fn();

  render(
    <MemoryRouter initialEntries={[address]}>
      <ConfigContext.Provider value={{ authMode } as Config}>
        <AppBarContext.Provider value={{ setTitle } as never}>
          <IntegrationsPage />
        </AppBarContext.Provider>
      </ConfigContext.Provider>
    </MemoryRouter>
  );

  return { setTitle };
}

describe('IntegrationsPage', () => {
  it('links the API reference', () => {
    const { setTitle } = renderPage();

    expect(
      screen.getByRole('link', { name: /api reference/i })
    ).toHaveAttribute('href', '/api-docs');
    expect(setTitle).toHaveBeenCalledWith('Integrations');
  });

  // Only an admin under built-in authentication creates the agent's key.
  it('offers AI agents to an admin with built-in authentication', () => {
    useIsAdminMock.mockReturnValue(true);
    renderPage('builtin');

    fireEvent.click(screen.getByRole('link', { name: /ai agents/i }));
    expect(screen.getByRole('dialog')).toBeVisible();
    fireEvent.click(screen.getByRole('button', { name: 'Close' }));
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument();
  });

  it('leaves out AI agents for users who cannot create keys', () => {
    renderPage('builtin', '/integrations?connect=agent');

    expect(
      screen.queryByRole('link', { name: /ai agents/i })
    ).not.toBeInTheDocument();
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument();
  });
});
