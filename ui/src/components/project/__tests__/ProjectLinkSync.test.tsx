// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

import { render, screen, waitFor } from '@testing-library/react';
import React from 'react';
import { MemoryRouter, useLocation } from 'react-router-dom';
import { beforeEach, describe, expect, it, vi } from 'vitest';
import { ProjectState, UserRole } from '@/api/v1/schema';
import {
  ProjectContext,
  type ProjectContextValue,
} from '@/contexts/ProjectContext';
import type { Project } from '@/lib/project';
import { ProjectLinkSync } from '../ProjectLinkSync';

const showToast = vi.hoisted(() => vi.fn());

vi.mock('@/components/ui/simple-toast', () => ({
  useSimpleToast: () => ({ showToast }),
}));

const INFRA: Project = {
  name: 'infra',
  displayName: 'Infrastructure',
  createdAt: '2026-01-01T00:00:00Z',
  state: ProjectState.active,
  role: UserRole.viewer,
};

const DEFAULT: Project = { ...INFRA, name: 'default', displayName: 'default' };

function Location(): React.ReactElement {
  const location = useLocation();
  return (
    <>
      <output data-testid="location">{`${location.pathname}${location.search}`}</output>
      <output data-testid="state">{JSON.stringify(location.state)}</output>
    </>
  );
}

function location(): string {
  return screen.getByTestId('location').textContent ?? '';
}

function renderLink(path: string, state?: unknown, selected = 'default') {
  const selectProject = vi.fn();
  const value: ProjectContextValue = {
    projects: selected ? [DEFAULT, INFRA] : [],
    loaded: true,
    error: null,
    project: selected,
    selectProject,
    refresh: vi.fn(),
  };
  render(
    <MemoryRouter
      initialEntries={[
        state === undefined
          ? path
          : { pathname: path.split('?')[0], search: '', state },
      ]}
    >
      <ProjectContext.Provider value={value}>
        <ProjectLinkSync />
        <Location />
      </ProjectContext.Provider>
    </MemoryRouter>
  );
  return { selectProject };
}

describe('ProjectLinkSync', () => {
  beforeEach(() => {
    showToast.mockReset();
  });

  it('selects the project a link names', () => {
    const { selectProject } = renderLink('/dags/etl?project=Infra');
    expect(selectProject).toHaveBeenCalledWith('infra');
    expect(showToast).not.toHaveBeenCalled();
  });

  // A link opens the page in its project from the first render; selecting
  // it keeps it for the next visit.
  it('keeps the project of a link that the page opened in', () => {
    const { selectProject } = renderLink(
      '/dags/etl?project=infra',
      undefined,
      'infra'
    );
    expect(selectProject).toHaveBeenCalledWith('infra');
  });

  it('says so when the user cannot see the project a link names', () => {
    const { selectProject } = renderLink('/dags/etl?project=secret');
    expect(selectProject).not.toHaveBeenCalled();
    expect(showToast).toHaveBeenCalledTimes(1);
    expect(showToast.mock.calls[0]?.[0]).toContain('secret');
  });

  // A copied address opens the same workflow, never one of the same name in
  // the reader's own project.
  it('names the selected project in the address of a workflow page', async () => {
    renderLink('/dags/etl?run=r1');
    await waitFor(() =>
      expect(location()).toBe('/dags/etl?run=r1&project=default')
    );
  });

  // A skill of the same name in another project is another skill.
  it('names the selected project in the address of a skill', async () => {
    renderLink('/skills/pdf');
    await waitFor(() => expect(location()).toBe('/skills/pdf?project=default'));
  });

  // A saved view belongs to its project too.
  it('names the selected project in the address of a saved view', async () => {
    renderLink('/views/v1');
    await waitFor(() => expect(location()).toBe('/views/v1?project=default'));
  });

  // A list page that shows a saved view addresses the view, whose ID is its
  // own project's.
  it.each(['/dag-runs', '/dags', '/artifacts'])(
    'names the selected project in the address of %s with a saved view',
    async (list) => {
      renderLink(`${list}?view=v1`);
      await waitFor(() =>
        expect(location()).toBe(`${list}?view=v1&project=default`)
      );
    }
  );

  // Naming another project in its place would point the address at a page
  // of the same name there.
  it('keeps a link to a project the user cannot see', () => {
    renderLink('/wiki/runbook?project=secret');
    expect(location()).toBe('/wiki/runbook?project=secret');
    expect(showToast).toHaveBeenCalledTimes(1);
  });
  // A run opened over a list keeps the list behind it.
  it('keeps the state of the page it names the project in', async () => {
    renderLink('/dags/etl', { background: 'runs' });
    await waitFor(() => expect(location()).toBe('/dags/etl?project=default'));
    expect(screen.getByTestId('state')).toHaveTextContent(
      '"background":"runs"'
    );
  });

  it('leaves the address of a list page as it is', () => {
    renderLink('/dags?view=all&labels=nightly');
    expect(location()).toBe('/dags?view=all&labels=nightly');
  });

  it('ignores a link on a node that lists no projects', () => {
    const { selectProject } = renderLink(
      '/dags/etl?project=infra',
      undefined,
      ''
    );
    expect(selectProject).not.toHaveBeenCalled();
    expect(showToast).not.toHaveBeenCalled();
  });
});
