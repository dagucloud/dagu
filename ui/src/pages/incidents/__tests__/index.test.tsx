// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { render, screen } from '@testing-library/react';
import { MemoryRouter } from 'react-router-dom';
import { describe, expect, it, vi } from 'vitest';

import { AppBarContext } from '@/contexts/AppBarContext';

vi.hoisted(() => {
  vi.stubGlobal('getConfig', () => ({
    apiURL: '/api/v1',
    authMode: 'builtin',
  }));
});

vi.mock('@/hooks/api', () => ({
  useClient: () => ({ PUT: vi.fn() }),
  useQuery: () => ({ isLoading: false, mutate: vi.fn() }),
}));

vi.mock('@/components/ui/simple-toast', async (importOriginal) => ({
  ...(await importOriginal<typeof import('@/components/ui/simple-toast')>()),
  useSimpleToast: () => ({ showToast: vi.fn() }),
}));

import IncidentsPage, { IncidentPoliciesPage, IncidentProvidersPage } from '..';
import { WithNamespacesOn } from '@/test/namespaces';

function renderPage() {
  const setTitle = vi.fn();

  render(
    <MemoryRouter>
      <AppBarContext.Provider value={{ setTitle } as never}>
        <IncidentsPage />
      </AppBarContext.Provider>
    </MemoryRouter>
  );

  return { setTitle };
}

describe('IncidentsPage', () => {
  it('renders connection and routing setup links in order', () => {
    const { setTitle } = renderPage();

    expect(screen.getByRole('heading', { name: /^incidents$/i })).toBeVisible();
    const connectionsLink = screen.getByRole('link', {
      name: /^connections/i,
    });
    const routingLink = screen.getByRole('link', { name: /^routing/i });
    expect(connectionsLink).toHaveAttribute('href', '/incident-providers');
    expect(routingLink).toHaveAttribute('href', '/incident-policies');
    expect(
      connectionsLink.compareDocumentPosition(routingLink) &
        Node.DOCUMENT_POSITION_FOLLOWING
    ).toBeTruthy();
    expect(
      screen.getByText('Connect PagerDuty or SolarWinds Incident Response.')
    ).toBeVisible();
    expect(
      screen.getByText('Choose where incidents of the selected namespace go.')
    ).toBeVisible();
    expect(setTitle).toHaveBeenCalledWith('Incidents');
  });
});

describe('IncidentPoliciesPage', () => {
  // The selected namespace's routing has no Global or workspace layer.
  it('names the selected namespace', () => {
    render(
      <MemoryRouter>
        <AppBarContext.Provider
          value={{ setTitle: vi.fn(), selectedRemoteNode: 'local' } as never}
        >
          <WithNamespacesOn>
            <IncidentPoliciesPage />
          </WithNamespacesOn>
        </AppBarContext.Provider>
      </MemoryRouter>
    );

    expect(
      screen.getByText('Effective order is workflow, then namespace.')
    ).toBeVisible();
    expect(screen.getByText('Payments namespace')).toBeVisible();
    expect(screen.queryByText('Global')).not.toBeInTheDocument();
    expect(screen.queryByText('Workspace')).not.toBeInTheDocument();
  });
});

describe('IncidentProvidersPage', () => {
  // Namespace and workflow routing select connections.
  it('leaves Global and workspace routing out', () => {
    render(
      <MemoryRouter>
        <AppBarContext.Provider
          value={{ setTitle: vi.fn(), selectedRemoteNode: 'local' } as never}
        >
          <IncidentProvidersPage />
        </AppBarContext.Provider>
      </MemoryRouter>
    );

    expect(
      screen.getByText(
        'Connections are configured once, then selected by namespace or workflow incident routing.'
      )
    ).toBeVisible();
  });
});
