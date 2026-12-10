// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

import { render, screen } from '@testing-library/react';
import React from 'react';
import { MemoryRouter } from 'react-router-dom';
import { describe, expect, it, vi } from 'vitest';
import { AppBarContext } from '@/contexts/AppBarContext';
import { ConfigContext, type Config } from '@/contexts/ConfigContext';
import {
  ProjectProvider,
  type ProjectContextValue,
} from '@/contexts/ProjectContext';
import AdministrationPage from '..';

const config = {
  authMode: 'builtin',
  terminalEnabled: true,
} as Config;

function renderPage(
  configOverride: Partial<Config> = {},
  projectsEnabled = false
) {
  const setTitle = vi.fn();
  const projects = {
    enabled: projectsEnabled,
    projects: [],
    loaded: true,
    error: null,
    project: projectsEnabled ? 'default' : '',
    selectProject: vi.fn(),
    refresh: vi.fn(),
  } satisfies ProjectContextValue;

  render(
    <MemoryRouter>
      <ConfigContext.Provider value={{ ...config, ...configOverride }}>
        <AppBarContext.Provider value={{ setTitle } as never}>
          <ProjectProvider value={projects}>
            <AdministrationPage />
          </ProjectProvider>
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

  it('links the projects page only while projects are on', () => {
    renderPage({}, true);
    expect(screen.getByRole('link', { name: /^projects/i })).toHaveAttribute(
      'href',
      '/projects'
    );
  });

  it('leaves the projects page out while projects are off', () => {
    renderPage();
    expect(screen.queryByRole('link', { name: /^projects/i })).toBeNull();
  });
});
