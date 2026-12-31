// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { fireEvent, render, screen } from '@testing-library/react';
import React from 'react';
import { MemoryRouter } from 'react-router-dom';
import { beforeEach, describe, expect, it, vi } from 'vitest';
import { AppBarContext } from '@/contexts/AppBarContext';
import { ConfigContext, type Config } from '@/contexts/ConfigContext';
import IntegrationsPage from '..';

const useCanManageWebhooksMock = vi.fn();
const useIsAdminMock = vi.fn();

vi.mock('@/contexts/AuthContext', () => ({
  useCanManageWebhooks: () => useCanManageWebhooksMock(),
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
  useCanManageWebhooksMock.mockReturnValue(true);
  useIsAdminMock.mockReturnValue(false);
});

function renderPage(
  connectionsEnabled: boolean,
  authMode: Config['authMode'] = 'none',
  address = '/integrations'
) {
  const setTitle = vi.fn();

  render(
    <MemoryRouter initialEntries={[address]}>
      <ConfigContext.Provider
        value={{ connectionsEnabled, authMode } as Config}
      >
        <AppBarContext.Provider value={{ setTitle } as never}>
          <IntegrationsPage />
        </AppBarContext.Provider>
      </ConfigContext.Provider>
    </MemoryRouter>
  );

  return { setTitle };
}

describe('IntegrationsPage', () => {
  it('renders integration links', () => {
    const { setTitle } = renderPage(true);

    expect(
      screen.getByRole('heading', { name: /integrations/i })
    ).toBeVisible();
    expect(screen.getByRole('link', { name: /connections/i })).toHaveAttribute(
      'href',
      '/connections'
    );
    expect(screen.getByRole('link', { name: /webhooks/i })).toHaveAttribute(
      'href',
      '/webhooks'
    );
    expect(
      screen.getByRole('link', { name: /api reference/i })
    ).toHaveAttribute('href', '/api-docs');
    expect(
      screen.getByText('Trigger workflows from external systems.')
    ).toBeVisible();
    expect(
      screen.getByText('Explore authenticated REST API endpoints.')
    ).toBeVisible();
    expect(setTitle).toHaveBeenCalledWith('Integrations');
  });

  it('leaves out Connections while connections are off', () => {
    renderPage(false);

    expect(
      screen.queryByRole('link', { name: /connections/i })
    ).not.toBeInTheDocument();
    expect(screen.getByRole('link', { name: /webhooks/i })).toBeVisible();
  });

  it('leaves out Webhooks for users who cannot manage them', () => {
    useCanManageWebhooksMock.mockReturnValue(false);
    renderPage(true);

    expect(
      screen.queryByRole('link', { name: /webhooks/i })
    ).not.toBeInTheDocument();
  });

  // Only an admin under built-in authentication creates the agent's key.
  it('offers AI agents to an admin with built-in authentication', () => {
    useIsAdminMock.mockReturnValue(true);
    renderPage(true, 'builtin');

    fireEvent.click(screen.getByRole('link', { name: /ai agents/i }));
    expect(screen.getByRole('dialog')).toBeVisible();
    fireEvent.click(screen.getByRole('button', { name: 'Close' }));
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument();
  });

  it('leaves out AI agents for users who cannot create keys', () => {
    renderPage(true, 'builtin', '/integrations?connect=agent');

    expect(
      screen.queryByRole('link', { name: /ai agents/i })
    ).not.toBeInTheDocument();
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument();
  });
});
