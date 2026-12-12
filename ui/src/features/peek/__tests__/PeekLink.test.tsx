// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

import { fireEvent, render, screen } from '@testing-library/react';
import React from 'react';
import { MemoryRouter, useLocation } from 'react-router-dom';
import { describe, expect, it, vi } from 'vitest';
import { ProjectContext } from '@/contexts/ProjectContext';
import { projectsOn, WithProjectsOn } from '@/test/projects';
import { PeekLink } from '../PeekLink';
import { PeekContext } from '../PeekContext';

function Location(): React.ReactElement {
  const location = useLocation();
  return (
    <output data-testid="location">{`${location.pathname}${location.search}`}</output>
  );
}

describe('PeekLink', () => {
  // A copied link address opens the workflow in its project, not in a
  // project of the same workflow name that the reader selected.
  it('names the project of the workflow in its address', () => {
    render(
      <MemoryRouter>
        <WithProjectsOn>
          <PeekLink peek={{ dag: 'etl', run: 'r1' }}>etl</PeekLink>
        </WithProjectsOn>
      </MemoryRouter>
    );

    expect(screen.getByRole('link', { name: 'etl' })).toHaveAttribute(
      'href',
      expect.stringContaining('project=payments')
    );
  });

  // A list that shows the runs of every project, as the workers do, names
  // the project of each run.
  it('names the project of a target in another project', () => {
    render(
      <MemoryRouter>
        <WithProjectsOn>
          <PeekLink peek={{ dag: 'etl', run: 'r1' }} project="infra">
            etl
          </PeekLink>
        </WithProjectsOn>
      </MemoryRouter>
    );

    expect(screen.getByRole('link', { name: 'etl' })).toHaveAttribute(
      'href',
      expect.stringContaining('project=infra')
    );
  });

  // The peek of the page shows its own project, so a target of another
  // project opens its page there, selected before the page first renders.
  it('opens a target of another project on its page', () => {
    const open = vi.fn();
    const selectProject = vi.fn();
    render(
      <MemoryRouter>
        <ProjectContext.Provider value={{ ...projectsOn, selectProject }}>
          <PeekContext.Provider value={{ open } as never}>
            <PeekLink peek={{ dag: 'etl', run: 'r1' }} project="infra">
              etl
            </PeekLink>
          </PeekContext.Provider>
          <Location />
        </ProjectContext.Provider>
      </MemoryRouter>
    );

    fireEvent.click(screen.getByRole('link', { name: 'etl' }));
    expect(open).not.toHaveBeenCalled();
    expect(selectProject).toHaveBeenCalledWith('infra');
    expect(screen.getByTestId('location').textContent).toContain(
      'project=infra'
    );
  });
});
