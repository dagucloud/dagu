// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { render, screen } from '@testing-library/react';
import { MemoryRouter } from 'react-router-dom';
import { describe, expect, it, vi } from 'vitest';

import { AppBarContext } from '@/contexts/AppBarContext';
import {
  NamespaceContext,
  type NamespaceContextValue,
} from '@/contexts/NamespaceContext';
import type { Namespace } from '@/lib/namespace';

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
      screen.getByText('Choose where Global and workspace incidents go.')
    ).toBeVisible();
    expect(setTitle).toHaveBeenCalledWith('Incidents');
  });
});

describe('IncidentPoliciesPage', () => {
  // While namespaces are on, the selected namespace's routing stands in for
  // Global routing, and no workspace layer exists.
  it('names the selected namespace while namespaces are on', () => {
    const namespaces = {
      enabled: true,
      namespaces: [{ name: 'payments', displayName: 'Payments' } as Namespace],
      loaded: true,
      error: null,
      namespace: 'payments',
      selectNamespace: () => undefined,
      refresh: () => undefined,
    } satisfies NamespaceContextValue;

    render(
      <MemoryRouter>
        <AppBarContext.Provider
          value={
            {
              setTitle: vi.fn(),
              selectedRemoteNode: 'local',
              workspaceSelection: { kind: 'all' },
            } as never
          }
        >
          <NamespaceContext.Provider value={namespaces}>
            <IncidentPoliciesPage />
          </NamespaceContext.Provider>
        </AppBarContext.Provider>
      </MemoryRouter>
    );

    expect(
      screen.getByText('Effective order is workflow, then namespace.')
    ).toBeVisible();
    // The scope card and the routing editor both name it.
    expect(screen.getAllByText('Payments namespace')).toHaveLength(2);
    expect(screen.queryByText('Global')).not.toBeInTheDocument();
    expect(screen.queryByText('Workspace')).not.toBeInTheDocument();
  });
});

describe('IncidentProvidersPage', () => {
  // While namespaces are on, namespace and workflow routing select connections.
  it('leaves Global and workspace routing out while namespaces are on', () => {
    render(
      <MemoryRouter>
        <AppBarContext.Provider
          value={{ setTitle: vi.fn(), selectedRemoteNode: 'local' } as never}
        >
          <WithNamespacesOn>
            <IncidentProvidersPage />
          </WithNamespacesOn>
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
