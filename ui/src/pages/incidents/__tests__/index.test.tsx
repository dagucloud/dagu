// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

import { render, screen } from '@testing-library/react';
import { MemoryRouter } from 'react-router-dom';
import { describe, expect, it, vi } from 'vitest';

import { AppBarContext } from '@/contexts/AppBarContext';
import {
  ProjectContext,
  type ProjectContextValue,
} from '@/contexts/ProjectContext';
import type { Project } from '@/lib/project';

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
import { WithProjectsOn } from '@/test/projects';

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
  // While projects are on, the selected project's routing stands in for
  // Global routing, and no workspace layer exists.
  it('names the selected project while projects are on', () => {
    const projects = {
      enabled: true,
      projects: [{ name: 'payments', displayName: 'Payments' } as Project],
      loaded: true,
      error: null,
      project: 'payments',
      selectProject: () => undefined,
      refresh: () => undefined,
    } satisfies ProjectContextValue;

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
          <ProjectContext.Provider value={projects}>
            <IncidentPoliciesPage />
          </ProjectContext.Provider>
        </AppBarContext.Provider>
      </MemoryRouter>
    );

    expect(
      screen.getByText('Effective order is workflow, then project.')
    ).toBeVisible();
    // The scope card and the routing editor both name it.
    expect(screen.getAllByText('Payments project')).toHaveLength(2);
    expect(screen.queryByText('Global')).not.toBeInTheDocument();
    expect(screen.queryByText('Workspace')).not.toBeInTheDocument();
  });
});

describe('IncidentProvidersPage', () => {
  // While projects are on, project and workflow routing select connections.
  it('leaves Global and workspace routing out while projects are on', () => {
    render(
      <MemoryRouter>
        <AppBarContext.Provider
          value={{ setTitle: vi.fn(), selectedRemoteNode: 'local' } as never}
        >
          <WithProjectsOn>
            <IncidentProvidersPage />
          </WithProjectsOn>
        </AppBarContext.Provider>
      </MemoryRouter>
    );

    expect(
      screen.getByText(
        'Connections are configured once, then selected by project or workflow incident routing.'
      )
    ).toBeVisible();
  });
});
